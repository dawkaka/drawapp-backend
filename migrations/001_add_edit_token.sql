-- Run this once against the production database BEFORE deploying the
-- edit-token change. Existing links keep a NULL hash and stay editable
-- without a token; every new link gets one.
ALTER TABLE link ADD COLUMN edit_token_hash CHAR(64) NULL;
