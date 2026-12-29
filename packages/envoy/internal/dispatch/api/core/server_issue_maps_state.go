package core

import (
	"context"
	"time"
)

type ServerIssueMapsState struct {
	IssueMapWalkLimit   int
	DuplicateBound      time.Duration
	BeforeDuplicateRead func(ctx context.Context) error
	NearCopyRowID       func() string
}
