-- +goose Up
-- unipost:safety reversible
ALTER TABLE connect_sessions
  ADD COLUMN callback_claimed_at TIMESTAMPTZ,
  ADD COLUMN error_code TEXT,
  ADD COLUMN failed_at TIMESTAMPTZ;
ALTER TABLE connect_sessions DROP CONSTRAINT IF EXISTS connect_sessions_status_check;
ALTER TABLE connect_sessions ADD CONSTRAINT connect_sessions_status_check
  CHECK (status IN ('pending', 'completed', 'expired', 'cancelled', 'failed'));

-- +goose Down
UPDATE connect_sessions SET status = 'expired' WHERE status = 'failed';
ALTER TABLE connect_sessions DROP CONSTRAINT IF EXISTS connect_sessions_status_check;
ALTER TABLE connect_sessions ADD CONSTRAINT connect_sessions_status_check
  CHECK (status IN ('pending', 'completed', 'expired', 'cancelled'));
ALTER TABLE connect_sessions DROP COLUMN callback_claimed_at, DROP COLUMN error_code, DROP COLUMN failed_at;
