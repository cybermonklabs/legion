package core

import (
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	CiPassWindow     = 24 * time.Hour
	CiReconcileLease = "ci-reconcile"
)

type ciPassState string

const (
	ciPassRunning   ciPassState = "running"
	ciPassAbandoned ciPassState = "ended_without_completing"
)

type PassRecord struct {
	ID        int64       `json:"id"`
	Instance  string      `json:"instance"`
	StartedAt time.Time   `json:"started_at"`
	EndedAt   *time.Time  `json:"ended_at"`
	State     ciPassState `json:"state"`
	Counts    *passCounts `json:"counts"`
}

type passCounts struct {
	RESTRequests int `json:"rest_requests"`
	Records      int `json:"records"`
	Heads        int `json:"heads"`
	HeadsKnown   int `json:"heads_known"`
}

func CiPassStateOf(pass PassRecord, running bool) ciPassState {
	switch {
	case pass.EndedAt != nil:
		return pass.State
	case running:
		return ciPassRunning
	default:
		return ciPassAbandoned
	}
}

func ScanCIPass(row pgx.Row, more ...any) (pass PassRecord, live bool, err error) {
	var outcome *string
	var counts passCounts
	columns := append([]any{&pass.ID, &pass.Instance, &pass.StartedAt, &pass.EndedAt, &outcome,
		&counts.RESTRequests, &counts.Records, &counts.Heads, &counts.HeadsKnown, &live}, more...)
	if err := row.Scan(columns...); err != nil {
		return PassRecord{}, false, fmt.Errorf("read the CI reconcile passes: %w", err)
	}
	if outcome != nil {
		pass.State = ciPassState(*outcome)
		pass.Counts = &counts
	}
	return pass, live, nil
}
