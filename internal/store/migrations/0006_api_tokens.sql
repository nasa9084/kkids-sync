-- Tokens that let a family member's own AI agent (Muse, for example) read
-- their shelf through the MCP endpoint. Only a SHA-256 of each token is
-- kept; the token itself is shown once when issued.
CREATE TABLE api_tokens (
    id           INTEGER PRIMARY KEY,
    member_id    INTEGER NOT NULL REFERENCES members(id) ON DELETE CASCADE,
    token_hash   TEXT NOT NULL UNIQUE,
    label        TEXT NOT NULL DEFAULT '',
    created_at   TEXT NOT NULL,
    last_used_at TEXT
);
