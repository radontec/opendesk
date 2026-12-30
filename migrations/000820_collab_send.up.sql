ALTER TABLE api_keys ADD COLUMN send_account_ids uuid[] NOT NULL DEFAULT '{}';

-- One row per draft saved here, with what was saved. Saving replaces the message row, so a
-- new version starts without an attempt and a version can be submitted once.
CREATE TABLE collab_draft_sends (
    draft_id uuid PRIMARY KEY REFERENCES collab_messages(id) ON DELETE CASCADE,
    workspace_id uuid NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    account_id uuid NOT NULL REFERENCES collab_accounts(id) ON DELETE CASCADE,
    raw_sha256 bytea NOT NULL,
    fields_sha256 bytea NOT NULL,
    attempted_at timestamptz
);
