package documents

import "encoding/json"

// SchemaLimits is the part of the answer to GET /api/v2/schema that holds the bounds Dispatch
// holds each write to, a LimitSet kept as Dispatch sent it.
type SchemaLimits struct {
	Limits json.RawMessage `json:"limits"`
}

// LimitSet is the bounds Dispatch holds each write to: the limits object of GET /api/v2/schema and
// the answer of GET /api/v2/limit-set. Fields named Units count UTF-16 code units, and fields named
// Bytes count bytes. FileTooLarge is the text Dispatch refuses a larger upload with.
type LimitSet struct {
	BlockUnits           int64  `json:"block_units"`
	ItemBlocks           int64  `json:"item_blocks"`
	AskOptions           int64  `json:"ask_options"`
	AskUnits             int64  `json:"ask_units"`
	AskQuestionUnits     int64  `json:"ask_question_units"`
	ApprovalSummaryUnits int64  `json:"approval_summary_units"`
	EventBodyUnits       int64  `json:"event_body_units"`
	RequestBytes         int64  `json:"request_bytes"`
	DocumentBytes        int64  `json:"document_bytes"`
	HandoffBytes         int64  `json:"handoff_bytes"`
	FileBytes            int64  `json:"file_bytes"`
	FileTooLarge         string `json:"file_too_large"`
}
