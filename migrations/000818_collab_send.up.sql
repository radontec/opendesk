ALTER TABLE api_keys ADD COLUMN send_account_ids uuid[] NOT NULL DEFAULT '{}';

-- Saving replaces the message row, invalidating the approval even on an identical edit.
CREATE TABLE collab_draft_sends (
    draft_id uuid PRIMARY KEY REFERENCES collab_messages(id) ON DELETE CASCADE,
    workspace_id uuid NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    account_id uuid NOT NULL REFERENCES collab_accounts(id) ON DELETE CASCADE,
    raw_sha256 bytea NOT NULL,
    fields_sha256 bytea NOT NULL,
    api_key_id uuid REFERENCES api_keys(id) ON DELETE SET NULL,
    approved_by uuid REFERENCES users(id) ON DELETE SET NULL,
    approved_at timestamptz,
    attempted_at timestamptz
);
CREATE INDEX collab_draft_sends_key ON collab_draft_sends (workspace_id, api_key_id) WHERE api_key_id IS NOT NULL;
