package core

import (
	"context"
	"time"
)

type ServerIssueMapsState struct {
	IssueMapWalkLimit   int                             `json:"-" dispatch:"private"`
	DuplicateBound      time.Duration                   `json:"-" dispatch:"private"`
	BeforeDuplicateRead func(ctx context.Context) error `json:"-" dispatch:"private"`
	NearCopyRowID       func() string                   `json:"-" dispatch:"private"`
	NearCopyGateRun     func()                          `json:"-" dispatch:"private"`
}
