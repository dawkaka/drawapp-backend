# drawapp-backend

Serverless API for [Draaaw](https://github.com/dawkaka/drawapp). It stores drawings so they can be shared by link.

Runs as a Vercel Go function (`api/link.go`) backed by MySQL.

## Endpoints

All requests go to `/api/link`.

| Method | Query | Body | Notes |
| --- | --- | --- | --- |
| `POST` | | `{"label": "...", "data": [...]}` | Returns `{"insertedID", "editToken"}`. Keep the token: it is shown only once. |
| `GET` | `id` | | Public. Anyone with the link can view the drawing. |
| `PUT` | `id` | `{"data": [...]}` | Needs header `X-Edit-Token`. |
| `DELETE` | `id` | | Needs header `X-Edit-Token`. |

Bodies over 4 MiB are rejected with `413`.

Links created before edit tokens existed have no token and can still be edited without one.

## Setup

1. Create a MySQL database and a `link` table with `linkID`, `label`, `data` (JSON), `created_at` and `updated_at` columns.
2. Apply the files in `migrations/` in order.
3. Set `DSN` to the MySQL connection string, for example `user:pass@tcp(host:3306)/drawapp?tls=true`.
4. Deploy with `vercel`.

## Deploying the edit-token change

Run `migrations/001_add_edit_token.sql` first, then deploy this API, then deploy the matching Draaaw frontend. If the API goes out before the migration, saving new links fails.
