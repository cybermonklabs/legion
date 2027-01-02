package legion

import "time"

const (
	StateReadTransferWindow = 60 * time.Second
	StateReadMaxBytes       = 64 << 20
)

type CheckIn struct {
	Build         string `json:"build"`
	PodUID        string `json:"podUid"`
	StateContract int    `json:"stateContract"`
	StateID       string `json:"stateId"`
	StateRun      string `json:"stateRun"`
	StateSeq      int64  `json:"stateSeq"`
}

type StateReadGrant struct {
	RequestID string    `json:"requestId"`
	UploadBy  time.Time `json:"uploadBy"`
}
