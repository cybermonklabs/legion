package hook

import (
	"context"
	"time"
)

// DeviceLoginRead names the read that a device login leaves to the detached reader.
const DeviceLoginRead = "the read with this machine's device login, which a process of its own makes,"

// ReaderRequest is a read that a hook leaves to the detached answers-refresh process.
type ReaderRequest struct {
	Session     string
	Cwd         string
	DispatchURL string
	What        string
	DeviceLogin bool
	// By is the end of the wait, counted from this process's start.
	By time.Duration
	// Since is the earliest finished_at (and, for OpenAsks, open_asks.started_at) that counts.
	Since    time.Time
	OpenAsks bool
}

// ReaderOutcome is answers-refresh.json.
type ReaderOutcome struct {
	FinishedAt  float64
	DispatchURL *string
	Text        *string
	Notice      *string
	Snapshot    any
	Reason      *string
	OpenAsks    *ReaderOpenAsks
}

// ReaderOpenAsks is the open-asks read that answers-refresh.json holds.
type ReaderOpenAsks struct {
	Snapshot  any
	AsOf      *string
	Failure   *string
	StartedAt float64
}

// AwaitReader is awaitReader: it starts the detached answers-refresh once its lock is free and waits
// until By for an outcome that counts. It gives the outcome, or the reason there is none.
func AwaitReader(ctx context.Context, run *Run, request ReaderRequest) (*ReaderOutcome, string) {
	return nil, "the detached reader is not ported yet"
}
