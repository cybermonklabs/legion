package statekit

import (
	"time"
)

type ServerIssueListState struct {
	IssueStreamBlockSize        int           `json:"-" dispatch:"private"`
	IssueStreamBlockCap         int           `json:"-" dispatch:"private"`
	IssueStreamRun              int           `json:"-" dispatch:"private"`
	IssueStreamStatementTimeout time.Duration `json:"-" dispatch:"private"`
}
