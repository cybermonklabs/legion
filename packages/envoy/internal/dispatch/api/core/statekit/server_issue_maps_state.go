package statekit

import (
	"time"
)

type ServerIssueMapsState struct {
	IssueMapWalkLimit int           `json:"-" dispatch:"private"`
	DuplicateBound    time.Duration `json:"-" dispatch:"private"`
	NearCopyRowID     func() string `json:"-" dispatch:"private"`
}
