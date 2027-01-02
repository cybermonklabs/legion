package wirekit

type BroadcastExclusion struct {
	SessionID string `json:"session_id"`
	Title     string `json:"title"`
	Reason    string `json:"reason"`
}

type BroadcastRecovery struct {
	BroadcastID string               `json:"broadcast_id"`
	Excluded    []BroadcastExclusion `json:"excluded"`
}
