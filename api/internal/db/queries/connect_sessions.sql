-- name: CreateConnectSession :one
INSERT INTO connect_sessions (
  profile_id, platform, external_user_id, external_user_email,
  return_url, oauth_state, pkce_verifier, expires_at, allow_quickstart_creds,
  x_app_mode
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
RETURNING id, profile_id, platform, external_user_id, external_user_email,
  return_url, status, completed_social_account_id, oauth_state, pkce_verifier,
  expires_at, created_at, completed_at, allow_quickstart_creds, x_app_mode, callback_claimed_at, error_code, failed_at;

-- name: GetConnectSessionByID :one
SELECT id, profile_id, platform, external_user_id, external_user_email,
  return_url, status, completed_social_account_id, oauth_state, pkce_verifier,
  expires_at, created_at, completed_at, allow_quickstart_creds, x_app_mode, callback_claimed_at, error_code, failed_at
FROM connect_sessions
WHERE id = $1 AND profile_id = $2;

-- name: GetConnectSessionByIDOnly :one
-- API-key callers authenticate at the workspace level, not the profile
-- level. Handlers fetch the session by id here and then verify the
-- session's profile belongs to the caller's workspace.
SELECT id, profile_id, platform, external_user_id, external_user_email,
  return_url, status, completed_social_account_id, oauth_state, pkce_verifier,
  expires_at, created_at, completed_at, allow_quickstart_creds, x_app_mode, callback_claimed_at, error_code, failed_at
FROM connect_sessions
WHERE id = $1;

-- name: GetConnectSessionByOAuthState :one
SELECT id, profile_id, platform, external_user_id, external_user_email,
  return_url, status, completed_social_account_id, oauth_state, pkce_verifier,
  expires_at, created_at, completed_at, allow_quickstart_creds, x_app_mode, callback_claimed_at, error_code, failed_at
FROM connect_sessions
WHERE oauth_state = $1;

-- name: SetConnectSessionXAppModeIfNull :one
UPDATE connect_sessions
SET x_app_mode = $2
WHERE id = $1 AND x_app_mode IS NULL
RETURNING id, profile_id, platform, external_user_id, external_user_email,
  return_url, status, completed_social_account_id, oauth_state, pkce_verifier,
  expires_at, created_at, completed_at, allow_quickstart_creds, x_app_mode, callback_claimed_at, error_code, failed_at;

-- name: MarkConnectSessionCompleted :one
UPDATE connect_sessions
SET status = 'completed',
    error_code = NULL,
    failed_at = NULL,
    completed_social_account_id = $2,
    completed_at = NOW()
WHERE id = $1 AND status = 'pending'
RETURNING id, profile_id, platform, external_user_id, external_user_email,
  return_url, status, completed_social_account_id, oauth_state, pkce_verifier,
  expires_at, created_at, completed_at, allow_quickstart_creds, x_app_mode, callback_claimed_at, error_code, failed_at;

-- name: MarkConnectSessionCancelled :one
UPDATE connect_sessions
SET status = 'cancelled',
    completed_at = NOW()
WHERE id = $1 AND status = 'pending'
RETURNING id, profile_id, platform, external_user_id, external_user_email,
  return_url, status, completed_social_account_id, oauth_state, pkce_verifier,
  expires_at, created_at, completed_at, allow_quickstart_creds, x_app_mode, callback_claimed_at, error_code, failed_at;

-- name: ExpireConnectSession :exec
UPDATE connect_sessions
SET status = 'expired'
WHERE id = $1 AND status = 'pending' AND expires_at < NOW();

-- name: RecordConnectSessionFailure :execrows
UPDATE connect_sessions
SET status = CASE WHEN @terminal::BOOLEAN THEN 'failed' ELSE 'pending' END,
    error_code = @error_code::TEXT,
    failed_at = NOW(),
    callback_claimed_at = CASE WHEN @terminal::BOOLEAN THEN callback_claimed_at ELSE NULL END
WHERE id = @id AND status = 'pending' AND expires_at > NOW();

-- name: ClaimConnectSessionCallback :execrows
UPDATE connect_sessions
SET callback_claimed_at = NOW()
WHERE id = $1 AND status = 'pending' AND expires_at > NOW()
  AND callback_claimed_at IS NULL;
