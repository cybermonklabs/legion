package record

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestFailedArchitectRecheckCannotCarryAnotherTaskOrTarget(t *testing.T) {
	const issue = "LEGION-208"
	at := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	launch := uint64(0)
	plain := SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleArchitect, Generation: 2, RecheckFailedLaunch: &launch}
	for _, tc := range []struct {
		name   string
		change func(*SuperviseRequest)
	}{
		{"existing architect at launch zero", nil},
		{"a second task", func(r *SuperviseRequest) { r.Task = "duplicate" }},
		{"a child's architect", func(r *SuperviseRequest) { r.Tree = "LEGION-209" }},
		{"a fresh session", func(r *SuperviseRequest) { r.FreshSession = true }},
		{"a different operation", func(r *SuperviseRequest) { r.Op = "suspend" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := plain
			if tc.change != nil {
				tc.change(&payload)
			}
			row, err := NewOutboxRow(issue, payload, at)
			if (err == nil) != (tc.change == nil) {
				t.Fatalf("queue recheck: %v", err)
			}
			if err == nil {
				got, err := DecodeOutboxPayload(row)
				if err != nil || got.(SuperviseRequest).RecheckFailedLaunch == nil || *got.(SuperviseRequest).RecheckFailedLaunch != 0 {
					t.Fatalf("decode launch zero: %+v, %v", got, err)
				}
			}
		})
	}
}

var errReportQueryReached = errors.New("the report query reached PostgreSQL")

type architectReportQuery struct {
	pgx.Tx
	calls int
	keys  []string
}

func (q *architectReportQuery) Query(_ context.Context, _ string, args ...any) (pgx.Rows, error) {
	q.calls++
	q.keys = args[1].([]string)
	return nil, errReportQueryReached
}

func TestArchitectStallReportLookupSkipsRetryOnlyBatches(t *testing.T) {
	for _, tc := range []struct {
		name  string
		keys  []string
		calls int
	}{
		{"no stalls", nil, 0},
		{"retries only", []string{"", ""}, 0},
		{"retry and report", []string{"", "legion-legion-legion-208-architect:architect-unreachable:launch:2"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := &architectReportQuery{}
			reports, err := ArchitectStallReports(t.Context(), tx, "architect-stall-action", tc.keys)
			if tx.calls != tc.calls {
				t.Fatalf("sent %d SQL queries, want %d", tx.calls, tc.calls)
			}
			if tc.calls == 0 {
				if err != nil || len(reports) != 0 {
					t.Fatalf("no report keys yielded %v, %v; want no reports or error", reports, err)
				}
				return
			}
			if !errors.Is(err, errReportQueryReached) || !slices.Equal(tx.keys, tc.keys) {
				t.Fatalf("mixed batch reached the query with %v, %v; want keys %v and the query's error", tx.keys, err, tc.keys)
			}
		})
	}
}
