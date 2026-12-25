package census

// ReasonCode names why a census gives no reading.
type ReasonCode string

const (
	ReasonInvalidInput        ReasonCode = "invalid_input"
	ReasonReadFailed          ReasonCode = "read_failed"
	ReasonRunningCensus       ReasonCode = "running_census"
	ReasonJobFailed           ReasonCode = "job_failed"
	ReasonJobDeadline         ReasonCode = "job_deadline"
	ReasonLayoutUnreadable    ReasonCode = "layout_unreadable"
	ReasonLayoutHold          ReasonCode = "layout_hold"
	ReasonLayoutChanged       ReasonCode = "layout_changed"
	ReasonLayoutRecentRelease ReasonCode = "layout_recent_release"
	ReasonHoldUnreadable      ReasonCode = "hold_unreadable"
	ReasonHoldActive          ReasonCode = "hold_active"
	ReasonHoldChanged         ReasonCode = "hold_changed"
	ReasonHoldRecentRelease   ReasonCode = "hold_recent_release"
	ReasonTokenMint           ReasonCode = "token_mint"
	ReasonTokenExpiry         ReasonCode = "token_expiry"
	ReasonCensusOutput        ReasonCode = "census_output"
	ReasonServerMissing       ReasonCode = "server_missing"
	ReasonServerRecentChange  ReasonCode = "server_recent_change"
	ReasonClosedRecent        ReasonCode = "closed_recent"
	ReasonClosedWindow        ReasonCode = "closed_window"
	ReasonServerBuild         ReasonCode = "server_build"
	ReasonGateChanged         ReasonCode = "gate_changed"
)

// ConnectionClass is the class the census record gives a connection.
type ConnectionClass string

const (
	ClassAuthService ConnectionClass = "auth-service"
	ClassStaticUser  ConnectionClass = "static-user"
	ClassSessionUser ConnectionClass = "session-user"
	ClassNoUser      ConnectionClass = "no-user"
)
