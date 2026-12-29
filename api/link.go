package handler

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
)

// maxBodyBytes caps the size of a saved drawing. Vercel serverless functions
// reject request bodies above ~4.5 MB anyway, so we fail early with a clear
// error instead of reading an unbounded body into memory.
const maxBodyBytes = 4 << 20 // 4 MiB

// editTokenHeader carries the secret that proves the caller created the link.
// Anyone with the share link can view a drawing, but only the holder of the
// edit token can overwrite or delete it.
const editTokenHeader = "X-Edit-Token"

var db *sql.DB

func init() {
	var err error
	db, err = sql.Open("mysql", os.Getenv("DSN"))
	if err != nil {
		panic(err)
	}
	db.SetMaxOpenConns(10)                 // set maximum number of open connections
	db.SetMaxIdleConns(5)                  // set maximum number of idle connections
	db.SetConnMaxLifetime(time.Minute * 1) // set maximum connection lifetime
}

func NewHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, "+editTokenHeader)

	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	}

	switch r.Method {
	case http.MethodPost:
		createLink(w, r)
	case http.MethodGet:
		getLink(w, r)
	case http.MethodPut:
		updateLink(w, r)
	case http.MethodDelete:
		deleteLink(w, r)
	default:
		w.Header().Set("Allow", "GET, POST, PUT, DELETE, OPTIONS")
		w.WriteHeader(http.StatusMethodNotAllowed)
		fmt.Fprintf(w, "Method %s Not Allowed", r.Method)
	}
}

func createLink(w http.ResponseWriter, r *http.Request) {
	var data map[string]interface{}
	if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
		badBody(w, err)
		return
	}

	label, ok := data["label"].(string)
	if !ok || label == "" || len(label) > 100 {
		http.Error(w, "Invalid label", http.StatusBadRequest)
		return
	}

	dataJSON, err := json.Marshal(data["data"])
	if err != nil {
		http.Error(w, "Invalid data", http.StatusBadRequest)
		return
	}

	token, err := newEditToken()
	if err != nil {
		http.Error(w, "Something went wrong", http.StatusInternalServerError)
		return
	}

	id := uuid.NewString()
	query := "INSERT INTO link (linkID, label, data, edit_token_hash) VALUES (?, ?, ?, ?)"
	if _, err := db.ExecContext(r.Context(), query, id, label, dataJSON, hashToken(token)); err != nil {
		http.Error(w, "Something went wrong", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{
		"insertedID": id,
		"editToken":  token,
	})
}

func getLink(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		http.Error(w, "Missing id parameter", http.StatusBadRequest)
		return
	}

	var label string
	var dataJSON []byte
	query := "SELECT label, data FROM link WHERE linkID = ?"
	row := db.QueryRowContext(r.Context(), query, id)
	if err := row.Scan(&label, &dataJSON); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "Link not found", http.StatusNotFound)
		} else {
			http.Error(w, "Something went wrong", http.StatusInternalServerError)
		}
		return
	}

	var data interface{}
	if err := json.Unmarshal(dataJSON, &data); err != nil {
		http.Error(w, "Invalid data", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"id":    id,
		"label": label,
		"data":  data,
	})
}

func updateLink(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		http.Error(w, "Missing id parameter", http.StatusBadRequest)
		return
	}
	if !authorize(w, r, id) {
		return
	}

	var data map[string]interface{}
	if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
		badBody(w, err)
		return
	}

	dataJSON, err := json.Marshal(data["data"])
	if err != nil {
		http.Error(w, "Invalid data", http.StatusBadRequest)
		return
	}

	query := "UPDATE link SET data = ?, updated_at = NOW() WHERE linkID = ?"
	if _, err := db.ExecContext(r.Context(), query, dataJSON, id); err != nil {
		http.Error(w, "Something went wrong", http.StatusInternalServerError)
		return
	}
	fmt.Fprintf(w, "Data updated successfully")
}

func deleteLink(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		http.Error(w, "Missing id parameter", http.StatusBadRequest)
		return
	}
	if !authorize(w, r, id) {
		return
	}

	query := "DELETE FROM link WHERE linkID = ?"
	if _, err := db.ExecContext(r.Context(), query, id); err != nil {
		http.Error(w, "Something went wrong", http.StatusInternalServerError)
		return
	}
	fmt.Fprintf(w, "Data deleted successfully")
}

// authorize checks the caller's edit token against the stored hash. It writes
// the error response itself and returns false when the request must stop.
//
// Links saved before edit tokens existed have no stored hash. They stay
// editable without a token so that their creators are not locked out; every
// link created from now on is protected.
func authorize(w http.ResponseWriter, r *http.Request, id string) bool {
	var stored sql.NullString
	row := db.QueryRowContext(r.Context(), "SELECT edit_token_hash FROM link WHERE linkID = ?", id)
	if err := row.Scan(&stored); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "Link not found", http.StatusNotFound)
		} else {
			http.Error(w, "Something went wrong", http.StatusInternalServerError)
		}
		return false
	}
	if !stored.Valid || stored.String == "" {
		return true // legacy link, see above
	}

	given := r.Header.Get(editTokenHeader)
	if given == "" {
		http.Error(w, "Missing edit token", http.StatusUnauthorized)
		return false
	}
	if subtle.ConstantTimeCompare([]byte(hashToken(given)), []byte(stored.String)) != 1 {
		http.Error(w, "Invalid edit token", http.StatusForbidden)
		return false
	}
	return true
}

func newEditToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func badBody(w http.ResponseWriter, err error) {
	// http.MaxBytesError needs Go 1.19; this module targets 1.18.
	if err != nil && strings.Contains(err.Error(), "request body too large") {
		http.Error(w, "Drawing is too large to save", http.StatusRequestEntityTooLarge)
		return
	}
	http.Error(w, "Invalid request body", http.StatusBadRequest)
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	body, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "Something went wrong", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(body)
}
