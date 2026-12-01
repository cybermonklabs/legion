package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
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
// any sequence the outbox asks from, and keeps the sequence each write was fenced on. landing is
// an event someone else makes right after the outbox's first read of the log, nil for none, and
// moved the status that event leaves the issue at, "" for one that moves no status.
type fencedDispatch struct {
	outboxDispatch
	events  []json.RawMessage
	landing json.RawMessage
	moved   string
	at      []int64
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

// EventsAfter answers the issue's log; the event landing joins it once this read has answered,
// moves the issue's sequence on by one, and leaves the issue at moved where it moves the status.
func (d *fencedDispatch) EventsAfter(context.Context, string, int64) ([]json.RawMessage, error) {
	events := d.events
	if d.landing != nil {
		d.events, d.landing = append(d.events, d.landing), nil
		d.issue.LastSeq++
		if d.moved != "" {
			d.issue.Status = d.moved
		}
	}
	return events, nil
}

// The controller's set_status backlog of an issue in Legion's work is fenced on its reading at
// sequence 5 (the daemon's callFence). The call's own stop queued the release of the issue's
// Dispatch claim before the status row, and that release, the daemon's own event, moved the issue
// to 6 before the row runs. The rule: only a status move by someone other than the daemon after
// the caller's sequence refuses the write, the one change a write made inside the route would
// write over; every other event refuses nothing, and the row writes at the sequence of the newest
// of them. So the backlog lands at 6 after the daemon's release, and at 6 after a person's
// reparent, which moves no status, and the write's line names its caller. The control is a
// person's move to icebox after the caller's reading: the row writes at the caller's 5, Dispatch
// refuses it ISSUE_CHANGED and keeps the icebox, and the refusal is Dispatch's refusal of the
// write (decision 12): the record takes back its count, the controller is told, and the write's
// line names ISSUE_CHANGED. An event that lands at 7, after the fence read the log at 6, is no
// event the fence checked: the row writes at the 6 the fence read, never at a later read the fence
// did not check, so Dispatch refuses it ISSUE_CHANGED and the fence reads the log again. A
// person's status move there makes the write at the caller's 5, Dispatch's refusal of the write
// as before; a person's comment there refuses nothing, and the row writes at 7, which Dispatch
// takes.
func TestAStatusCallsWriteIsFencedOnItsCallersReading(t *testing.T) {
	t.Parallel()
	released := func(key string) json.RawMessage {
		return issueEvent(key, 6, "issue.released", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(key)}, nil)
	}
	for _, tc := range []struct {
		name string
		// event is the one event after the caller's reading, at sequence 6, and status what
		// Dispatch shows of the issue at 6; landing, if any, an event at 7 that lands right
		// after the fence's read of the log, and moved the status it leaves the issue at, "" for
		// one that moves no status.
		event   func(key string) json.RawMessage
		landing func(key string) json.RawMessage
		status  string
		moved   string
		// at is the sequence of each write Dispatch was sent, written the ones it took, and
		// refused the sequence of each write Dispatch refused ISSUE_CHANGED, the write at the
		// last of at being taken where written holds one.
		at      []int64
		written []string
		refused []int64
	}{
		{name: "the daemon's own claim release after the caller's reading", status: "in_progress", event: released,
			at: []int64{6}, written: []string{"backlog"}},
		{name: "a person's icebox after the caller's reading", status: "icebox",
			event: func(key string) json.RawMessage {
				return issueEvent(key, 6, "issue.updated", dispatch.Actor{Kind: "user", ID: "person"}, map[string]any{"changed": []string{"status"}})
			},
			at: []int64{5}, refused: []int64{5}},
		{name: "a person's status move right after the fence read the log", status: "in_progress", event: released, moved: "icebox",
			landing: func(key string) json.RawMessage {
				return issueEvent(key, 7, "issue.updated", dispatch.Actor{Kind: "user", ID: "person"}, map[string]any{"changed": []string{"status"}})
			},
			at: []int64{6, 5}, refused: []int64{6, 5}},
		{name: "a person's comment right after the fence read the log", status: "in_progress", event: released,
			landing: func(key string) json.RawMessage {
				return issueEvent(key, 7, "comment.created", dispatch.Actor{Kind: "user", ID: "person"}, nil)
			},
			at: []int64{6, 7}, written: []string{"backlog"}, refused: []int64{6}},
		{name: "a person's reparent after the caller's reading", status: "in_progress",
			event: func(key string) json.RawMessage {
				return issueEvent(key, 6, "issue.updated", dispatch.Actor{Kind: "user", ID: "person"}, map[string]any{"changed": []string{"parent"}})
			},
			at: []int64{6}, written: []string{"backlog"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const key = "LEGION-771"
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger())
			admission := admit.New(records, engine, 1, "LEGION", quietLogger())
			// The issue as the call counted it: its backlog taken by the record before Dispatch
			// echoes it, Dispatch last seen in progress at the caller's reading. The record has
			// seen each event Dispatch holds, the one that lands after the fence's read too.
			seen := int64(6)
			if tc.landing != nil {
				seen = 7
			}
			putOutboxIssue(t, pool, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: key, Title: key, Phase: phase.Implementing, Generation: 1, Status: "backlog", DispatchStatus: "in_progress",
				LastDispatchSeq: 5, SeenSeq: seen, HandedOver: true})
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
				ResolvedRepo: "acme/widgets", LastSeq: 6}}, events: []json.RawMessage{tc.event(key)}}
			if tc.landing != nil {
				client.landing, client.moved = tc.landing(key), tc.moved
			}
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
			if len(notLanded) != len(tc.refused) {
				t.Fatalf("the write's lines not landed are %v, want one naming ISSUE_CHANGED for each write refused at %v", notLanded, tc.refused)
			}
			for i, line := range notLanded {
				if line["code"] != "ISSUE_CHANGED" || line["sequence"] != float64(tc.refused[i]) {
					t.Fatalf("the write's lines not landed are %v, want each naming ISSUE_CHANGED at %v", notLanded, tc.refused)
				}
			}
			if len(tc.written) != 0 {
				took := tc.at[len(tc.at)-1]
				if len(landed) != 1 || landed[0]["caller"] != "controller session ses_controller" || landed[0]["sequence"] != float64(took) {
					t.Fatalf("the write's landed lines are %v, want one naming its caller and sequence %d", landed, took)
				}
				if notices != 0 {
					t.Fatalf("the controller was told %d refusals, want none", notices)
				}
				return
			}
			if len(landed) != 0 {
				t.Fatalf("the write's landed lines are %v, want none", landed)
			}
			if notices != 1 {
				t.Fatalf("the controller was told %d refusals naming ISSUE_CHANGED, want one", notices)
			}
			kept := tc.status
			if tc.moved != "" {
				kept = tc.moved
			}
			if client.issue.Status != kept {
				t.Fatalf("Dispatch shows %s %s, want its %s kept", key, client.issue.Status, kept)
			}
		})
	}
}

// overtakenKeyRule is the key-rule Dispatch (keyRuleDispatch) whose issue log holds events.
type overtakenKeyRule struct {
	*keyRuleDispatch
	events []json.RawMessage
}

func (d *overtakenKeyRule) EventsAfter(context.Context, string, int64) ([]json.RawMessage, error) {
	return d.events, nil
}

// The controller's set_status backlog with include_children, fenced on its reading at sequence 5,
// which a person's status move overtook, is written at that reading on the status-change route
// (callFence) under its attempt's key, and leaves one log line, at the answer that ends the write
// (daemon API contract entry 20261129202346). A 502 from in front of Dispatch ends nothing: the
// same attempt goes again under its key on the row's next run, so the 502 leaves no line. Taken
// then, the write leaves one line, that it landed.
func TestAStatusCallsOptionWriteAtItsCallersReadingLeavesOneLine(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-41"
	write := record.OrdinaryStatusWrite("backlog", "in_progress", "")
	write.IncludeChildren, write.Controller = true, true
	write.Call, write.Caller, write.ObservedSeq = "set_status", "controller session ses_controller", 5
	row := queueStatusRow(t, isolatedOutboxPool(t), issue, write, nil,
		keyAnswer{err: &dispatch.Error{Status: http.StatusBadGateway, Message: "Bad Gateway"}}, keyAnswer{file: "status_change_include_children.http"})
	row.runner.dispatch = &overtakenKeyRule{keyRuleDispatch: row.client,
		events: []json.RawMessage{issueEvent(issue, 11, "issue.updated", dispatch.Actor{Kind: "user", ID: "person"}, map[string]any{"changed": []string{"status"}})}}
	lines := func() (landed, notLanded []map[string]any) {
		return loggedLines(t, row.logs.String(), intake.StatusWriteLanded), loggedLines(t, row.logs.String(), intake.StatusWriteNotLanded)
	}

	row.run()
	if landed, notLanded := lines(); !row.queued() || len(landed) != 0 || len(notLanded) != 0 {
		t.Fatalf("after the 502, the row is queued %t and its write's lines are %v landed and %v not, want it queued with none", row.queued(), landed, notLanded)
	}
	row.run()
	row.wantKeys(1, 1, 1)
	if sent := row.client.sent; sent[0] != sent[1] || sent[0].ExpectedSequence != 5 {
		t.Fatalf("status changes sent = %+v, want the same body twice, at the caller's reading", sent)
	}
	landed, notLanded := lines()
	if row.queued() || len(landed) != 1 || landed[0]["sequence"] != float64(5) || len(notLanded) != 0 {
		t.Fatalf("the row is queued %t and its write's lines are %v landed and %v not, want it finished with one landed line at 5", row.queued(), landed, notLanded)
	}
}
