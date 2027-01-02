package dispatchwire

// ReviewerCall is one call of the model that rewrites questions and defines words.
type ReviewerCall struct {
	Purpose          string `json:"purpose"`
	Deployment       string `json:"deployment"`
	Attempts         int    `json:"attempts,omitempty"`
	Served           string `json:"served"`
	InputTokens      int    `json:"input_tokens"`
	OutputTokens     int    `json:"output_tokens"`
	CacheWriteTokens int    `json:"cache_write_tokens"`
	CacheReadTokens  int    `json:"cache_read_tokens"`
	QueuedMS         int64  `json:"queued_ms"`
	ElapsedMS        int64  `json:"elapsed_ms"`
	Fault            string `json:"fault,omitempty"`
}
