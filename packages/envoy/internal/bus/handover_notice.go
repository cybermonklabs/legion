package bus

// NoticeIdentity holds the three independently minted identifiers of a listener notice.
// A kept cursor stores it before its first publish.
type NoticeIdentity struct {
	Nonce     string `json:"nonce"`
	EventID   string `json:"event_id"`
	DedupeKey string `json:"dedupe_key"`
}
