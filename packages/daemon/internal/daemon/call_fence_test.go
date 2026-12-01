package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// fencedDispatch is Dispatch's fence on a status write as the PATCH route keeps it: a write whose
// reading is not at the issue's last_seq is refused 409 ISSUE_CHANGED and changes nothing, and any
// other is written, the issue's sequence moved on by one. It answers events, the issue's log after
// any sequence the outbox asks from, and keeps the sequence each write was fenced on.
type fencedDispatch struct {
	outboxDispatch
	events []json.RawMessage
	at     []int64
}

func (d *fencedDispatch) SetStatusAt(_ context.Context, reading dispatch.Issue, status string) (dispatch.Issue, error) {
	d.at = append(d.at, reading.LastSeq)
	if reading.LastSeq != d.issue.LastSeq {
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CHANGED", Message: "the issue changed since the sequence you read"}
	}
	d.statuses = append(d.statuses, status)
	d.issue.Status, d.issue.LastSeq = status, d.issue.LastSeq+1
	return d.issue, nil
}

func (d *fencedDispatch) EventsAfter(context.Context, string, int64) ([]json.RawMessage, error) {
	return d.events, nil
}

// fencedEvent is one event of key's Dispatch log at seq, of type, by actor (`<kind>:<id>`), as
// Dispatch's event routes serve it.
func fencedEvent(t *testing.T, key string, seq int64, kind, actor string, changed ...string) json.RawMessage {
	t.Helper()
	actorKind, actorID, _ := strings.Cut(actor, ":")
	raw, err := json.Marshal(map[string]any{"id": seq, "issue_key": key, "seq": seq, "type": kind,
		"actor": map[string]string{"kind": actorKind, "id": actorID}, "payload": map[string]any{"changed": changed}})
	if err != nil {
		t.Fatalf("encode the event at %d: %v", seq, err)
	}
	return raw
}

// The controller's set_status backlog of an issue in Legion's work is fenced on its reading at
// sequence 5 (the daemon's callFence). The call's own stop queued the release of the issue's
// Dispatch claim before the status row, and that release, the daemon's own event, moved the issue
// to 6 before the row runs. The rule: events after the caller's sequence that are all the
// daemon's own refuse nothing, and the row writes at the sequence of the newest of them, so the
// backlog lands at 6 and the write's line names its caller. The control is a person's move to
// icebox after the caller's reading: the row writes at the caller's 5, Dispatch refuses it
// ISSUE_CHANGED and keeps the icebox, and the refusal is Dispatch's refusal of the write
// (decision 12): the record takes back its count, the controller is told, and the write's line
// names ISSUE_CHANGED.
func TestAStatusCallsWriteIsFencedOnItsCallersReading(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// event is the one event after the caller's reading, at sequence 6, and status what
		// Dispatch shows of the issue at 6.
		event  func(t *testing.T, key string) json.RawMessage
		status string
		// at is the sequence of each write Dispatch was sent, written the ones it took.
		at      []int64
		written []string
		refused bool
	}{
		{name: "the daemon's own claim release after the caller's reading", status: "in_progress",
			event: func(t *testing.T, key string) json.RawMessage {
				return fencedEvent(t, key, 6, "issue.released", "session:"+dispatch.DaemonSession(key))
			},
			at: []int64{6}, written: []string{"backlog"}},
		{name: "a person's icebox after the caller's reading", status: "icebox",
			event: func(t *testing.T, key string) json.RawMessage {
				return fencedEvent(t, key, 6, "issue.updated", "user:person", "status")
			},
			at: []int64{5}, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const key = "LEGION-771"
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger())
			admission := admit.New(records, engine, 1, "LEGION", quietLogger())
			// The issue as the call counted it: its backlog taken by the record before Dispatch
			// echoes it, Dispatch last seen in progress at the caller's reading.
			putOutboxIssue(t, pool, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: key, Title: key, Phase: phase.Implementing, Generation: 1, Status: "backlog", DispatchStatus: "in_progress",
				LastDispatchSeq: 5, SeenSeq: 6, HandedOver: true})
			payload := record.OrdinaryStatusWrite("backlog", "in_progress", "")
			payload.Controller, payload.ObservedSeq, payload.Call, payload.Caller = true, 5, "set_status", "controller session ses_controller"
			var row record.OutboxRow
			if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				row, err = record.NewFencedRow(ctx, tx, records, key, payload, time.Now())
				return err
			}); err != nil {
				t.Fatalf("queue the call's status row: %v", err)
			}
			client := &fencedDispatch{outboxDispatch: outboxDispatch{issue: dispatch.Issue{Key: key, Project: "LEGION", Status: tc.status, Title: key,
				ResolvedRepo: "acme/widgets", LastSeq: 6}}, events: []json.RawMessage{tc.event(t, key)}}
			var logs bytes.Buffer
			runner := &outbox{pool: pool, records: records, dispatch: client, handlers: []intake.Handler{engine, admission},
				log: slog.New(slog.NewJSONHandler(&logs, nil))}

			if err := runner.execute(context.Background(), row); err != nil {
				t.Fatalf("execute the call's status row: %v", err)
			}
			if !slices.Equal(client.at, tc.at) || !slices.Equal(client.statuses, tc.written) {
				t.Fatalf("Dispatch was sent writes at %v and took %v, want writes at %v taking %v", client.at, client.statuses, tc.at, tc.written)
			}
			landed, notLanded := loggedLines(t, logs.String(), intake.StatusWriteLanded), loggedLines(t, logs.String(), intake.StatusWriteNotLanded)
			var notices int
			if err := pool.QueryRow(context.Background(), `select count(*) from outbox where kind = 'controller_notice' and issue = $1
				and payload->>'kind' = 'message-refused' and payload->>'reason' like '%ISSUE_CHANGED%'`, key).Scan(&notices); err != nil {
				t.Fatalf("count the controller's notices: %v", err)
			}
			if !tc.refused {
				if len(landed) != 1 || landed[0]["caller"] != "controller session ses_controller" || landed[0]["sequence"] != float64(6) || len(notLanded) != 0 {
					t.Fatalf("the write's lines are %v landed and %v not, want one landed line naming its caller and sequence 6", landed, notLanded)
				}
				if notices != 0 {
					t.Fatalf("the controller was told %d refusals, want none", notices)
				}
				return
			}
			if len(notLanded) != 1 || notLanded[0]["code"] != "ISSUE_CHANGED" || notLanded[0]["sequence"] != float64(5) || len(landed) != 0 {
				t.Fatalf("the write's lines are %v landed and %v not, want one line of a write not landed naming ISSUE_CHANGED at 5", landed, notLanded)
			}
			if notices != 1 {
				t.Fatalf("the controller was told %d refusals naming ISSUE_CHANGED, want one", notices)
			}
			if client.issue.Status != "icebox" {
				t.Fatalf("Dispatch shows %s %s, want the person's icebox kept", key, client.issue.Status)
			}
		})
	}
}
