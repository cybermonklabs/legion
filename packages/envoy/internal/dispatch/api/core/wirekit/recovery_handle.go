package wirekit

// RequestKeyRecoveryUpdate ends before the condition on the stored recovery, which each user adds.
const RequestKeyRecoveryUpdate = `
	update request_keys set recovery = $4
	where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $5 and status is null and `
