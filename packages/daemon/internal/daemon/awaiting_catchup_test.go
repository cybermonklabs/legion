package daemon

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type awaitingDispatch struct {
	outboxDispatch
	issue  dispatch.Issue
	events []json.RawMessage
	afters []int64
}

func (d *awaitingDispatch) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	if d.issue.Key != "" && d.issue.Key != key {
		return dispatch.Issue{Key: key}, nil
	}
	return d.issue, nil
}
func (d *awaitingDispatch) EventsAfter(_ context.Context, _ string, after int64) ([]json.RawMessage, error) {
	d.afters = append(d.afters, after)
	var events []json.RawMessage
	for _, raw := range d.events {
		var event struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			return nil, err
		}
		if event.Seq > after {
			events = append(events, raw)
		}
	}
	return events, nil
}

func (d *awaitingDispatch) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return storedEvent(d.events, key, id)
}

func storedEvent(events []json.RawMessage, key string, id int64) (json.RawMessage, bool, error) {
	for _, raw := range events {
		var event struct {
			ID       int64  `json:"id"`
			IssueKey string `json:"issue_key"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			return nil, false, err
		}
		if event.ID == id && event.IssueKey == key {
			return raw, true, nil
		}
	}
	return nil, false, nil
}

func askEvent(seq int64, eventType string, actor dispatch.Actor, payload map[string]any) json.RawMessage {
	return issueEvent("CAPTURE-100", seq, eventType, actor, payload)
}

func issueEvent(key string, seq int64, eventType string, actor dispatch.Actor, payload map[string]any) json.RawMessage {
	raw, err := json.Marshal(map[string]any{
		"id": 1000 + seq, "issue_key": key, "seq": seq, "type": eventType, "notify": true,
		"actor": map[string]any{"kind": actor.Kind, "id": actor.ID}, "created_at": time.Date(2026, 10, 23, 17, 0, int(seq), 0, time.UTC),
		"payload": payload,
	})
	if err != nil {
		panic(err)
	}
	return raw
}

func askOpened(seq int64, ask string) json.RawMessage {
	return askEvent(seq, "ask.opened", architectSession, map[string]any{"id": ask, "kind": "question",
		"author": map[string]any{"kind": architectSession.Kind, "id": architectSession.ID}})
}

func askClosed(seq int64, state, ask, kind string, actor dispatch.Actor) json.RawMessage {
	return askEvent(seq, "ask."+state, actor, map[string]any{"id": ask, "kind": kind})
}

func askReplied(seq int64, ask, waitingOn string, actor dispatch.Actor) json.RawMessage {
	return askEvent(seq, "comment.created", actor, map[string]any{"ask_id": ask, "ask_waiting_on": waitingOn})
}

func specApproved(seq int64, version int) json.RawMessage {
	return askEvent(seq, "artifact.approved", alice, map[string]any{"artifact_id": "artifact-root", "version": version})
}

func specChanges(seq int64, version int, reason string) json.RawMessage {
	return askEvent(seq, "artifact.changes_requested", alice, map[string]any{"artifact_id": "artifact-root", "version": version, "reason": reason})
}

var (
	alice            = dispatch.Actor{Kind: "user", ID: "alice"}
	architectSession = dispatch.Actor{Kind: "session", ID: "session-architect"}
	settler          = dispatch.Actor{Kind: "system", ID: "document-settlement"}
)

const catchUpHandout int64 = 6

func catchUpClock() time.Time { return time.Date(2026, 10, 23, 18, 0, 0, 0, time.UTC) }

func justAdmitted() time.Time { return time.Now().UTC() }

func catchUpRig(t *testing.T, client dispatch.Client, cap int) (*store.Pool, *workflowRuntime) {
	t.Helper()
	return catchUpRigLogging(t, client, cap, quietLogger())
}

func catchUpRigLogging(t *testing.T, client dispatch.Client, cap int, log *slog.Logger) (*store.Pool, *workflowRuntime) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	return pool, catchUpRigOn(t, pool, client, cap, log)
}

func catchUpRigOn(t *testing.T, pool *store.Pool, client dispatch.Client, cap int, log *slog.Logger) *workflowRuntime {
	t.Helper()
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Clock: catchUpClock}, log, workflowtest.Core)
	admission := admit.New(records, engine, cap, "CAPTURE", log)
	return &workflowRuntime{pool: pool, records: records, dispatch: client, dispatchProject: "CAPTURE", engine: engine, admission: admission,
		handlers: []intake.Handler{engine, admission}, log: log, bootID: "boot-1", catchUpRetryDelay: time.Millisecond}
}

func bootCatchUp(t *testing.T, w *workflowRuntime) error {
	t.Helper()
	if err := store.Transact(context.Background(), w.pool, func(ctx context.Context, tx pgx.Tx) error { return w.holdForCatchUp(context.Background(), tx) }); err != nil {
		t.Fatalf("hold the roots to catch up: %v", err)
	}
	if err := w.catchUpAwaiting(testwait.Context(t)); err != nil {
		return err
	}
	drainFixtureRank(t, w.pool, w.admission, w.dispatch, w.engine, w.admission)
	return nil
}

func seedCatchUp(t *testing.T, pool *store.Pool, put func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error) {
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error { return put(ctx, tx, record.NewStore()) }); err != nil {
		t.Fatalf("seed: %v", err)
	}
}

func captureRoot(at phase.Phase, waiting *record.Awaiting) record.Issue {
	return record.Issue{Key: "CAPTURE-100", Tree: "CAPTURE-100", Project: "CAPTURE", Title: "root", Phase: at,
		Generation: 1, Status: "in_progress", Rank: "A", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Awaiting: waiting, LastDispatchSeq: catchUpHandout}
}

func readIssue(t *testing.T, pool *store.Pool, key string) *record.Issue {
	t.Helper()
	var got *record.Issue
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		var err error
		got, err = records.Issue(ctx, tx, key)
		return err
	})
	return got
}

func catchUpAwaitingRoot(t *testing.T, waiting record.Awaiting, client *awaitingDispatch) *record.Issue {
	t.Helper()
	pool, w := catchUpRig(t, client, 0)
	root := captureRoot(phase.AwaitingPerson, &waiting)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if _, err := seedIssueAt(ctx, tx, records, root, root.Phase); err != nil {
			return err
		}
		return records.StartHandout(ctx, tx, root.Key)
	})
	client.issue = dispatch.Issue{Key: root.Key, LastSeq: 20}
	if err := bootCatchUp(t, w); err != nil {
		t.Fatalf("catch up awaiting root: %v", err)
	}
	return readIssue(t, pool, root.Key)
}

func TestCatchUpReadsAnAdmittedRootsAsksFromItsLastHandout(t *testing.T) {
	t.Parallel()
	client := &awaitingDispatch{issue: dispatch.Issue{Key: "CAPTURE-100", LastSeq: 9}, events: []json.RawMessage{askOpened(9, "ask-q")}}
	pool, w := catchUpRig(t, client, 0)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := recordtest.WriteIssue(ctx, tx, records, captureRoot(phase.Admitted, nil)); err != nil {
			return err
		}
		if err := records.StartHandout(ctx, tx, "CAPTURE-100"); err != nil {
			return err
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: "CAPTURE-100", Index: 0, AdmittedAt: justAdmitted()}); err != nil {
			return err
		}
		if err := openTreeTx(ctx, tx, "CAPTURE", "CAPTURE-100"); err != nil {
			return err
		}
		return seedCaptureArchitect(ctx, tx, true)
	})
	if err := bootCatchUp(t, w); err != nil {
		t.Fatalf("catch up: %v", err)
	}
	if len(client.afters) != 1 || client.afters[0] != catchUpHandout {
		t.Fatalf("event log read after %v, want one read after the last handout %d", client.afters, catchUpHandout)
	}
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		got, err := records.Issue(ctx, tx, "CAPTURE-100")
		if err != nil {
			return err
		}
		ask, err := records.RootAsk(ctx, tx, "CAPTURE-100", "ask-q")
		if err != nil {
			return err
		}
		if got.DeclaredSeq != 9 || ask == nil || !ask.WithHuman() || !ask.ByTree {
			t.Fatalf("root after the catch-up = %#v with ask %#v, want the question mirrored with the person and declared at 9", got, ask)
		}
		cursor, set, err := records.CaughtUpSeq(ctx, tx, "CAPTURE-100")
		if err != nil || !set || cursor != 9 {
			t.Fatalf("catch-up cursor = %d (set %t, %v), want 9", cursor, set, err)
		}
		return nil
	})
}

func seedCaptureArchitect(ctx context.Context, tx pgx.Tx, confirmed bool) error {
	if _, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ('legion-capture-capture-100-architect', 'CAPTURE', 'CAPTURE-100', 'CAPTURE-100', 'architect', 1, 'session-architect', '', 'working', 0, 0, 0, 0)`); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, generation, phase, confirmed_at)
		values ('legion-capture-capture-100-architect', 'outbox:7', 'Decompose it.', now(), 1, 'admitted', case when $1 then now() end)`, confirmed)
	return err
}

type catchUpRefuser struct {
	awaitingDispatch
	status int
	reads  int
}

func (d *catchUpRefuser) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	if key == "CAPTURE-1" {
		d.reads++
		return dispatch.Issue{}, &dispatch.Error{Status: d.status, Message: http.StatusText(d.status)}
	}
	return dispatch.Issue{Key: key, LastSeq: 9}, nil
}

func waitingRoots(t *testing.T, pool *store.Pool, keys ...string) {
	t.Helper()
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		for i, key := range keys {
			if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Tree: key, Project: "CAPTURE", Title: key, Phase: phase.AwaitingPerson,
				Generation: 1, Status: "in_progress", Rank: string(rune('A' + i)), HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main",
				GitHubRepo: "acme/widgets", Awaiting: &record.Awaiting{Ask: "ask-" + key}}, phase.AwaitingPerson); err != nil {
				return err
			}
		}
		return nil
	})
}

func answeredIn(key string, seq int64) json.RawMessage {
	return issueEvent(key, seq, "ask.answered", alice, map[string]any{"id": "ask-" + key, "kind": "question"})
}

func TestCatchUpSkipsARootDispatchKeepsRefusing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status int
		reads  int
	}{
		{status: http.StatusBadGateway, reads: catchUpAttempts},
		{status: http.StatusServiceUnavailable, reads: catchUpAttempts},
		{status: http.StatusRequestTimeout, reads: catchUpAttempts},
		{status: http.StatusTooManyRequests, reads: catchUpAttempts},
		{status: http.StatusUnauthorized, reads: 1},
		{status: http.StatusForbidden, reads: 1},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			client := &catchUpRefuser{status: tc.status, awaitingDispatch: awaitingDispatch{events: []json.RawMessage{answeredIn("CAPTURE-2", 9)}}}
			pool, w := catchUpRig(t, client, 0)
			waitingRoots(t, pool, "CAPTURE-1", "CAPTURE-2")
			if err := bootCatchUp(t, w); err != nil {
				t.Fatalf("catch up with a root Dispatch refuses = %v, want the root skipped", err)
			}
			if client.reads != tc.reads {
				t.Fatalf("reads of the refused root = %d, want %d", client.reads, tc.reads)
			}
			if got := readIssue(t, pool, "CAPTURE-2"); got == nil || !got.Answered() {
				t.Fatalf("the root after the refused one = %#v, want its answer caught up", got)
			}
			if held := w.admission.CatchUpHeld(); len(held) != 0 {
				t.Fatalf("roots still held = %v, want the skipped one released too", held)
			}
		})
	}
}

func TestCatchUpAwaitingAppliesAPersonsAnswerMissedAtBoot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		awaiting record.Awaiting
		events   []json.RawMessage
	}{
		{name: "a person's answer", awaiting: record.Awaiting{Ask: "ask-root"}, events: []json.RawMessage{askClosed(9, "answered", "ask-root", "question", alice)}},
		{name: "a person's resolution", awaiting: record.Awaiting{Ask: "ask-root"}, events: []json.RawMessage{askClosed(9, "resolved", "ask-root", "question", alice)}},
		{name: "a person's reply handing the open ask to the agent", awaiting: record.Awaiting{Ask: "ask-root"},
			events: []json.RawMessage{askReplied(9, "ask-root", "agent", alice)}},
		{name: "a person's reply under an ask a session resolved", awaiting: record.Awaiting{Ask: "ask-root"},
			events: []json.RawMessage{askClosed(9, "resolved", "ask-root", "question", architectSession), askReplied(10, "ask-root", "", alice)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := catchUpAwaitingRoot(t, tc.awaiting, &awaitingDispatch{events: tc.events})
			if got == nil || !got.Answered() {
				t.Fatalf("caught-up root = %#v, want it answered", got)
			}
		})
	}
}

func TestCatchUpAwaitingLeavesARootNoPersonAnswered(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		awaiting record.Awaiting
		events   []json.RawMessage
	}{
		{name: "an ask still waiting on the person", awaiting: record.Awaiting{Ask: "ask-root"},
			events: []json.RawMessage{askReplied(9, "ask-root", "human", architectSession)}},
		{name: "a session's resolution of another ask", awaiting: record.Awaiting{Ask: "ask-root"},
			events: []json.RawMessage{askClosed(9, "resolved", "ask-other", "question", architectSession)}},
		{name: "a session's progress note on another ask", awaiting: record.Awaiting{Ask: "ask-root"},
			events: []json.RawMessage{askReplied(9, "ask-other", "agent", architectSession)}},
		{name: "a person's answer Dispatch recorded before the wait began", awaiting: record.Awaiting{Ask: "ask-root", Since: record.EventMark{Seq: 10}},
			events: []json.RawMessage{askClosed(9, "answered", "ask-root", "question", alice)}},
		{name: "a person's approval of a document while the root waits on its question", awaiting: record.Awaiting{Ask: "ask-root"},
			events: []json.RawMessage{specApproved(9, 3)}},
		{name: "a person's changes request on a document while the root waits on its question", awaiting: record.Awaiting{Ask: "ask-root"},
			events: []json.RawMessage{specChanges(9, 3, "name the rollback path")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &awaitingDispatch{events: tc.events}
			got := catchUpAwaitingRoot(t, tc.awaiting, client)
			if got == nil || !got.AwaitingPerson() || got.Answered() {
				t.Fatalf("root after the catch-up = %#v, want it still waiting on the person", got)
			}
			if len(client.afters) != 1 || client.afters[0] != got.HandoutSeq {
				t.Fatalf("event log read after %v, want one read after the root's last handout %d", client.afters, got.HandoutSeq)
			}
		})
	}
}

func deletedReply(seq int64, ask, waitingOn string, actor dispatch.Actor) json.RawMessage {
	return askEvent(seq, "comment.created", actor, map[string]any{"id": "comment-reply", "ask_id": ask, "ask_state": "open",
		"ask_waiting_on": waitingOn, "deleted_at": "2026-10-23T17:30:00Z", "deleted_by": map[string]any{"kind": actor.Kind, "id": actor.ID}})
}

func postCorrections(seq int64, ask string, actor dispatch.Actor) []json.RawMessage {
	const at = "2026-10-23T17:30:00Z"
	by := map[string]any{"kind": actor.Kind, "id": actor.ID}
	return []json.RawMessage{
		askEvent(seq, "comment.edited", actor, map[string]any{"id": "comment-reply", "ask_id": ask, "body": "Go ahead once the rollback is named.", "edited_at": at}),
		askEvent(seq+1, "comment.deleted", actor, map[string]any{"id": "comment-reply", "ask_id": ask, "body": "", "deleted_at": at, "deleted_by": by}),
		askEvent(seq+2, "message.edited", actor, map[string]any{"id": "message-note", "body": "The staging run is green again.", "edited_at": at}),
		askEvent(seq+3, "message.deleted", actor, map[string]any{"id": "message-note", "body": "", "deleted_at": at, "deleted_by": by}),
	}
}

func TestCatchUpAppliesADeletedReplysTurnAndPassesOverTheCorrections(t *testing.T) {
	t.Parallel()
	t.Run("a deleted reply handing the open ask to the agent", func(t *testing.T) {
		events := append([]json.RawMessage{deletedReply(9, "ask-root", "agent", alice)}, postCorrections(10, "ask-root", alice)...)
		got := catchUpAwaitingRoot(t, record.Awaiting{Ask: "ask-root"}, &awaitingDispatch{events: events})
		if got == nil || !got.Answered() {
			t.Fatalf("caught-up root = %#v, want it answered by the deleted reply", got)
		}
	})
	t.Run("the corrections alone", func(t *testing.T) {
		got := catchUpAwaitingRoot(t, record.Awaiting{Ask: "ask-root"}, &awaitingDispatch{events: postCorrections(9, "ask-root", alice)})
		if got == nil || !got.AwaitingPerson() || got.Answered() {
			t.Fatalf("root after the catch-up = %#v, want it still waiting on the person", got)
		}
	})
}

type unreachableEvents struct{ awaitingDispatch }

func (*unreachableEvents) EventsAfter(context.Context, string, int64) ([]json.RawMessage, error) {
	return nil, &dispatch.TransientError{Err: context.DeadlineExceeded}
}

func (*unreachableEvents) IssueEvent(context.Context, string, int64) (json.RawMessage, bool, error) {
	return nil, false, &dispatch.TransientError{Err: context.DeadlineExceeded}
}

func TestCatchUpAwaitingFailsWhileDispatchIsDown(t *testing.T) {
	t.Parallel()
	client := &unreachableEvents{awaitingDispatch{issue: dispatch.Issue{Key: "CAPTURE-2", LastSeq: 9}}}
	pool, w := catchUpRig(t, client, 0)
	waitingRoots(t, pool, "CAPTURE-2")
	if err := bootCatchUp(t, w); !dispatch.Unreachable(err) {
		t.Fatalf("catch up with Dispatch down = %v, want an unreachable error the boot retries", err)
	}
	if held := w.admission.CatchUpHeld(); !slices.Equal(held, []string{"CAPTURE-2"}) {
		t.Fatalf("roots still held = %v, want the root it could not read", held)
	}
}

type refusingEvents struct {
	awaitingDispatch
	refusal error
}

func (d *refusingEvents) EventsAfter(_ context.Context, key string, _ int64) ([]json.RawMessage, error) {
	return nil, fmt.Errorf("call Dispatch GET /api/v1/issues/%s/events: %w", key, d.refusal)
}

func (d *refusingEvents) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return nil, false, fmt.Errorf("call Dispatch GET /api/v1/issues/%s/events?ids=%d: %w", key, id, d.refusal)
}

func dispatchTLSAlert() error {
	return &net.OpError{Op: "remote error", Err: errors.New("tls: protocol version not supported")}
}

func TestCatchUpAwaitingStopsTheStartOnATLSFailureOfDispatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		refusal error
	}{
		{name: "a TLS alert", refusal: dispatchTLSAlert()},
		{name: "a certificate the daemon cannot verify", refusal: &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}},
		{name: "an https URL on a plain-HTTP port", refusal: http.ErrSchemeMismatch},
		{name: "an https URL on a port that answers in neither TLS nor HTTP", refusal: tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &refusingEvents{awaitingDispatch: awaitingDispatch{issue: dispatch.Issue{Key: "CAPTURE-2", LastSeq: 9}}, refusal: tc.refusal}
			var logs syncBuffer
			pool, w := catchUpRigLogging(t, client, 0, slog.New(slog.NewJSONHandler(&logs, nil)))
			waitingRoots(t, pool, "CAPTURE-2")
			err := bootCatchUp(t, w)
			if err == nil || !errors.Is(err, tc.refusal) || dispatch.Unreachable(err) {
				t.Fatalf("catch up with a TLS failure of Dispatch = %v, want the catch-up's error %v, which the boot refuses rather than wait out", err, tc.refusal)
			}
			if held := w.admission.CatchUpHeld(); !slices.Equal(held, []string{"CAPTURE-2"}) {
				t.Fatalf("roots still held = %v, want the root it could not read", held)
			}
			if strings.Contains(logs.String(), "skipped a root") {
				t.Fatalf("the catch-up logged a skip, want none:\n%s", logs.String())
			}
		})
	}
}

type boundedCatchUpEvents struct {
	refusingEvents
	arrived chan struct{}
}

func (d *boundedCatchUpEvents) EventsAfter(ctx context.Context, key string, _ int64) ([]json.RawMessage, error) {
	return nil, d.heldRead(ctx, key)
}

func (d *boundedCatchUpEvents) EventsPage(ctx context.Context, key string, _ int64) (dispatch.EventPage, error) {
	return dispatch.EventPage{}, d.heldRead(ctx, key)
}

func (d *boundedCatchUpEvents) heldRead(ctx context.Context, key string) error {
	select {
	case d.arrived <- struct{}{}:
	default:
	}
	<-ctx.Done()
	if d.refusal != nil {
		return fmt.Errorf("call Dispatch GET /api/v1/issues/%s/events: %w", key, d.refusal)
	}
	return ctx.Err()
}

func boundedCatchUpRig(t *testing.T, log *slog.Logger) (*workflowRuntime, *boundedCatchUpEvents) {
	t.Helper()
	client := &boundedCatchUpEvents{arrived: make(chan struct{}, 1)}
	client.issue = dispatch.Issue{Key: "CAPTURE-2", LastSeq: 9}
	pool, w := catchUpRigLogging(t, client, 0, log)
	waitingRoots(t, pool, "CAPTURE-2")
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := records.StartHandout(ctx, tx, "CAPTURE-2"); err != nil {
			return err
		}
		return w.holdForCatchUp(ctx, tx)
	})
	return w, client
}

func TestCatchUpAttemptRetriesOnlyItsOwnBound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		tls            bool
		parentDeadline bool
	}{
		{name: "its own bound"},
		{name: "a TLS refusal joined with its own deadline", tls: true},
		{name: "its parent's bound", parentDeadline: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, client := boundedCatchUpRig(t, quietLogger())
			if tc.tls {
				client.refusal = dispatchTLSAlert()
			}
			parent := testwait.Context(t)
			var attempt context.Context
			var pass func(error)
			var cancelAttempt context.CancelFunc
			if tc.parentDeadline {
				var cancelParent context.CancelFunc
				parent, pass, cancelParent = testwait.StandInDeadline(parent)
				defer cancelParent()
				attempt, cancelAttempt = context.WithCancel(parent)
			} else {
				attempt, pass, cancelAttempt = testwait.StandInDeadline(parent)
			}
			defer cancelAttempt()
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				select {
				case <-client.arrived:
					pass(nil)
				case <-attempt.Done():
				}
			}()
			err := w.catchUpAttempt(parent)(attempt)
			cancelAttempt()
			<-ended
			var transient *dispatch.TransientError
			switch {
			case tc.parentDeadline:
				if !errors.Is(parent.Err(), context.DeadlineExceeded) ||
					!errors.Is(err, context.DeadlineExceeded) || dispatch.Unreachable(err) || errors.As(err, &transient) {
					t.Fatalf("catch-up error = %v with parent error %v, want the parent's deadline, not a transient", err, parent.Err())
				}
			case tc.tls:
				if !dispatch.TransportRefusal(err) || dispatch.Unreachable(err) || !errors.Is(err, client.refusal) ||
					!errors.Is(err, context.DeadlineExceeded) || errors.As(err, &transient) {
					t.Fatalf("catch-up error = %v, want the TLS refusal joined with the deadline, unchanged and not marked transient", err)
				}
			default:
				if !dispatch.Unreachable(err) || !errors.As(err, &transient) ||
					!strings.Contains(err.Error(), "the catch-up attempt reached its own bound while the daemon runs") {
					t.Fatalf("catch-up error = %v, want the attempt's own bound marked transient", err)
				}
			}
			if !tc.parentDeadline && parent.Err() != nil {
				t.Fatalf("the daemon's context ended: %v", parent.Err())
			}
			if held := w.admission.CatchUpHeld(); !slices.Equal(held, []string{"CAPTURE-2"}) {
				t.Fatalf("roots still held = %v, want CAPTURE-2", held)
			}
		})
	}
}

func TestCheckStatesAttemptRetriesOnlyItsOwnBound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		tls            bool
		parentDeadline bool
	}{
		{name: "its own bound"},
		{name: "a TLS refusal joined with its own deadline", tls: true},
		{name: "its parent's bound", parentDeadline: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, client := boundedCatchUpRig(t, quietLogger())
			if tc.tls {
				client.refusal = dispatchTLSAlert()
			}
			parent := testwait.Context(t)
			var attempt context.Context
			var pass func(error)
			var cancelAttempt context.CancelFunc
			if tc.parentDeadline {
				var cancelParent context.CancelFunc
				parent, pass, cancelParent = testwait.StandInDeadline(parent)
				defer cancelParent()
				attempt, cancelAttempt = context.WithCancel(parent)
			} else {
				attempt, pass, cancelAttempt = testwait.StandInDeadline(parent)
			}
			defer cancelAttempt()
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				select {
				case <-client.arrived:
					pass(nil)
				case <-attempt.Done():
				}
			}()
			err := w.checkStatesAttempt(parent)(attempt)
			cancelAttempt()
			<-ended
			var transient *dispatch.TransientError
			switch {
			case tc.parentDeadline:
				if !errors.Is(parent.Err(), context.DeadlineExceeded) ||
					!errors.Is(err, context.DeadlineExceeded) || dispatch.Unreachable(err) || errors.As(err, &transient) {
					t.Fatalf("check-states catch-up error = %v with parent error %v, want the parent's deadline, not a transient", err, parent.Err())
				}
			case tc.tls:
				if !dispatch.TransportRefusal(err) || dispatch.Unreachable(err) || !errors.Is(err, client.refusal) ||
					!errors.Is(err, context.DeadlineExceeded) || errors.As(err, &transient) {
					t.Fatalf("check-states catch-up error = %v, want the TLS refusal joined with the deadline, unchanged and not marked transient", err)
				}
			default:
				if !dispatch.Unreachable(err) || !errors.As(err, &transient) || !errors.Is(err, context.DeadlineExceeded) ||
					!strings.Contains(err.Error(), "the catch-up attempt reached its own bound while the daemon runs") {
					t.Fatalf("check-states catch-up error = %v, want the attempt's own bound marked transient", err)
				}
			}
			if !tc.parentDeadline && parent.Err() != nil {
				t.Fatalf("the daemon's context ended: %v", parent.Err())
			}
		})
	}
}

func TestCatchUpAttemptStopsWhenItsParentIsCancelled(t *testing.T) {
	t.Parallel()
	w, client := boundedCatchUpRig(t, quietLogger())
	parent, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		select {
		case <-client.arrived:
			cancel()
		case <-parent.Done():
		}
	}()
	attempts := 0
	attempt := readinessAttempt(w.catchUpAttempt(parent), 3*time.Second, dispatch.Unreachable)
	err := bootprobe.Run(parent, "catch up the roots that run or wait on a person", readinessRetry, quietLogger(), func(ctx context.Context) bootprobe.Outcome {
		attempts++
		outcome := attempt(ctx)
		if outcome.Detail != "" || !errors.Is(outcome.Refusal, context.Canceled) {
			t.Errorf("cancelled attempt = %+v, want a cancellation, not a transient", outcome)
		}
		return outcome
	})
	cancel()
	<-ended
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "probe was abandoned") || attempts != 1 {
		t.Fatalf("boot probe = %v after %d attempts, want an abandoned cancellation after one", err, attempts)
	}
}

type slowFirstRoot struct {
	awaitingDispatch
	stalled bool
	asked   []string
}

func (d *slowFirstRoot) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	d.asked = append(d.asked, key)
	if key == "CAPTURE-1" && !d.stalled {
		d.stalled = true
		<-ctx.Done()
		return dispatch.Issue{}, ctx.Err()
	}
	return dispatch.Issue{Key: key, LastSeq: 9}, nil
}

func (d *slowFirstRoot) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	if key != "CAPTURE-2" {
		return nil, nil
	}
	return d.awaitingDispatch.EventsAfter(ctx, key, after)
}

func (d *slowFirstRoot) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	if key != "CAPTURE-2" {
		return nil, false, nil
	}
	return d.awaitingDispatch.IssueEvent(ctx, key, id)
}

func TestCatchUpAwaitingBoundsEachRootAndResumesAfterTheRootsItFinished(t *testing.T) {
	t.Parallel()
	client := &slowFirstRoot{awaitingDispatch: awaitingDispatch{events: []json.RawMessage{answeredIn("CAPTURE-2", 9)}}}
	pool, w := catchUpRig(t, client, 0)
	w.catchUpRootTimeout = 3 * time.Second
	waitingRoots(t, pool, "CAPTURE-0", "CAPTURE-1", "CAPTURE-2")

	if err := bootCatchUp(t, w); !dispatch.Unreachable(err) {
		t.Fatalf("catch up with a root past its deadline = %v, want a transient error the boot retries", err)
	}
	if err := w.catchUpAwaiting(context.Background()); err != nil {
		t.Fatalf("the retry = %v, want it to finish", err)
	}
	if want := []string{"CAPTURE-0", "CAPTURE-1", "CAPTURE-1", "CAPTURE-2"}; !slices.Equal(client.asked, want) {
		t.Fatalf("roots read = %v, want %v: the retry resumes at the root whose deadline passed", client.asked, want)
	}
	if got := readIssue(t, pool, "CAPTURE-2"); got == nil || !got.Answered() {
		t.Fatalf("CAPTURE-2 after the retry = %#v, want the answer in its event log caught up", got)
	}
	if held := w.admission.CatchUpHeld(); len(held) != 0 {
		t.Fatalf("roots still held = %v, want every root released", held)
	}
}

func TestCatchUpAnswersWithAPersonsActOnAnyAskOfTheRoot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		events []json.RawMessage
	}{
		{name: "a person resolved the approval request", events: []json.RawMessage{askClosed(9, "resolved", "ask-approval", "approval", alice)}},
		{name: "a person answered another ask of the root", events: []json.RawMessage{askClosed(9, "answered", "ask-question", "question", alice)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := catchUpAwaitingRoot(t, record.Awaiting{Ask: "ask-root"}, &awaitingDispatch{events: tc.events})
			if got == nil || !got.Answered() {
				t.Fatalf("root after the catch-up = %#v, want a person's act to have answered its wait", got)
			}
		})
	}
}

func captureArchitectOps(t *testing.T, pool *store.Pool) []string {
	t.Helper()
	var ops []string
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, _ *record.Postgres) error {
		rows, err := tx.Query(ctx, `select payload->>'op' from outbox where issue = 'CAPTURE-100' and kind = 'supervise'
			and payload->>'role' = 'architect' order by id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var op string
			if err := rows.Scan(&op); err != nil {
				return err
			}
			ops = append(ops, op)
		}
		return rows.Err()
	})
	return ops
}

func captureNotices(t *testing.T, pool *store.Pool) []string {
	t.Helper()
	var kinds []string
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, _ *record.Postgres) error {
		rows, err := tx.Query(ctx, `select kind || ':' || coalesce(payload->>'kind', '') from outbox where issue = 'CAPTURE-100'
			and kind in ('notice', 'controller_notice') order by id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var kind string
			if err := rows.Scan(&kind); err != nil {
				return err
			}
			kinds = append(kinds, kind)
		}
		return rows.Err()
	})
	return kinds
}

func slottedCapture(t *testing.T, pool *store.Pool, cursor *int64) {
	t.Helper()
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := recordtest.WriteIssue(ctx, tx, records, captureRoot(phase.Admitted, nil)); err != nil {
			return err
		}
		if err := records.StartHandout(ctx, tx, "CAPTURE-100"); err != nil {
			return err
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: "CAPTURE-100", Index: 0, AdmittedAt: justAdmitted()}); err != nil {
			return err
		}
		if err := openTreeTx(ctx, tx, "CAPTURE", "CAPTURE-100"); err != nil {
			return err
		}
		if err := recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: "CAPTURE-200", Tree: "CAPTURE-200", Project: "CAPTURE", Title: "next", Phase: phase.Admitted,
			Generation: 1, Status: "todo", Rank: "B", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", LastDispatchSeq: 1}); err != nil {
			return err
		}
		if cursor == nil {
			if _, err := tx.Exec(ctx, `update issues set caught_up_seq = null where key = 'CAPTURE-100'`); err != nil {
				return err
			}
		} else if err := records.SetCaughtUp(ctx, tx, "CAPTURE-100", *cursor); err != nil {
			return err
		}
		return seedCaptureArchitect(ctx, tx, true)
	})
}

func assertCaptureKeptItsSlot(t *testing.T, pool *store.Pool) *record.Issue {
	t.Helper()
	got := readIssue(t, pool, "CAPTURE-100")
	if got == nil || got.Phase != phase.Planning || got.Awaiting != nil {
		t.Fatalf("root after the catch-up = %#v, want it at its first phase, planning, with no wait", got)
	}
	var slotted []string
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		slots, err := records.Slots(ctx, tx)
		for _, slot := range slots {
			slotted = append(slotted, slot.Issue)
		}
		return err
	})
	if !slices.Equal(slotted, []string{"CAPTURE-100"}) {
		t.Fatalf("slots = %v, want CAPTURE-100 alone to hold the one slot", slotted)
	}
	if ops := captureArchitectOps(t, pool); len(ops) != 0 {
		t.Fatalf("architect operations = %v, want neither a suspend nor a start", ops)
	}
	return got
}

func TestTheFirstBootAfterTheUpgradeReplaysNothing(t *testing.T) {
	t.Parallel()
	client := &awaitingDispatch{issue: dispatch.Issue{Key: "CAPTURE-100", LastSeq: 9},
		events: []json.RawMessage{askOpened(3, "ask-q1"), askClosed(5, "answered", "ask-q1", "question", alice), askOpened(8, "ask-q2"),
			specChanges(9, 3, "name the rollback path")}}
	pool, w := catchUpRig(t, client, 1)
	slottedCapture(t, pool, nil)
	if err := bootCatchUp(t, w); err != nil {
		t.Fatalf("catch up: %v", err)
	}
	assertCaptureKeptItsSlot(t, pool)
	if len(client.afters) != 0 {
		t.Fatalf("event log read after %v, want no read on the first boot", client.afters)
	}
	if notices := captureNotices(t, pool); len(notices) != 0 {
		t.Fatalf("notices = %v, want none", notices)
	}
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		cursor, set, err := records.CaughtUpSeq(ctx, tx, "CAPTURE-100")
		if err != nil || !set || cursor != 9 {
			t.Fatalf("catch-up cursor = %d (set %t, %v), want the issue's latest sequence 9", cursor, set, err)
		}
		return nil
	})
}

func TestTheCatchUpReadsAnAdmittedRootThatLeftTheWorkflowButNotALingeringOne(t *testing.T) {
	t.Parallel()
	cursor := catchUpHandout
	until := catchUpClock().Add(time.Hour)
	for _, tc := range []struct {
		name   string
		linger *time.Time
		want   []int64
	}{
		{"admitted", nil, []int64{cursor}},
		{"lingering", &until, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := &awaitingDispatch{issue: dispatch.Issue{Key: "CAPTURE-100", LastSeq: 9},
				events: []json.RawMessage{askOpened(7, "ask-q1")}}
			pool, w := catchUpRig(t, client, 1)
			slottedCapture(t, pool, &cursor)
			seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
				parked := captureRoot(phase.Admitted, nil)
				parked.Status, parked.DispatchStatus = "backlog", "backlog"
				parked.LingerUntil = tc.linger
				return recordtest.WriteIssue(ctx, tx, records, parked)
			})
			if err := bootCatchUp(t, w); err != nil {
				t.Fatalf("catch up: %v", err)
			}
			if !slices.Equal(client.afters, tc.want) {
				t.Fatalf("event log read after %v, want %v: an admitted root out of the workflow is read, a lingering one is not",
					client.afters, tc.want)
			}
		})
	}
}

func TestTheBootCatchesUpAnAdmittedRootThatHoldsNoSlot(t *testing.T) {
	t.Parallel()
	client := &awaitingDispatch{issue: dispatch.Issue{Key: "CAPTURE-100", LastSeq: 9}, events: []json.RawMessage{askOpened(9, "ask-q")}}
	pool, w := catchUpRig(t, client, 0)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := recordtest.WriteIssue(ctx, tx, records, captureRoot(phase.Admitted, nil)); err != nil {
			return err
		}
		return records.StartHandout(ctx, tx, "CAPTURE-100")
	})
	if err := bootCatchUp(t, w); err != nil {
		t.Fatalf("catch up: %v", err)
	}
	if want := []int64{catchUpHandout}; !slices.Equal(client.afters, want) {
		t.Fatalf("event log read after %v, want %v: a root admitted with no slot is caught up from its last handout", client.afters, want)
	}
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		cursor, set, err := records.CaughtUpSeq(ctx, tx, "CAPTURE-100")
		if err != nil || !set || cursor != 9 {
			t.Fatalf("catch-up cursor = %d (set %t, %v), want 9", cursor, set, err)
		}
		return nil
	})
}

func TestAnOutageWindowIsDecidedOnceAfterItsCatchUp(t *testing.T) {
	t.Parallel()
	cursor := catchUpHandout
	t.Run("answered within the window", func(t *testing.T) {
		client := &awaitingDispatch{issue: dispatch.Issue{Key: "CAPTURE-100", LastSeq: 9},
			events: []json.RawMessage{askOpened(7, "ask-q1"), askClosed(9, "answered", "ask-q1", "question", alice)}}
		pool, w := catchUpRig(t, client, 1)
		slottedCapture(t, pool, &cursor)
		if err := bootCatchUp(t, w); err != nil {
			t.Fatalf("catch up: %v", err)
		}
		if got := assertCaptureKeptItsSlot(t, pool); got.DeclaredSeq != 0 {
			t.Fatalf("declared_seq = %d, want the answered hand-back taken in", got.DeclaredSeq)
		}
		if notices := captureNotices(t, pool); !slices.Equal(notices, []string{"notice:phase-finished"}) {
			t.Fatalf("notices = %v, want only the admitted phase's end as the first phase starts", notices)
		}
	})
	t.Run("a second question left with the person", func(t *testing.T) {
		client := &awaitingDispatch{issue: dispatch.Issue{Key: "CAPTURE-100", LastSeq: 11},
			events: []json.RawMessage{askOpened(7, "ask-q1"), askClosed(9, "answered", "ask-q1", "question", alice), askOpened(11, "ask-q2")}}
		pool, w := catchUpRig(t, client, 1)
		slottedCapture(t, pool, &cursor)
		if err := bootCatchUp(t, w); err != nil {
			t.Fatalf("catch up: %v", err)
		}
		got := readIssue(t, pool, "CAPTURE-100")
		if got == nil || !got.AwaitingPerson() || got.Awaiting.Ask != "ask-q2" || got.Awaiting.Since.Seq != 11 || got.Answered() {
			t.Fatalf("root after the catch-up = %#v, want it waiting on ask-q2 from 11, unanswered", got)
		}
		if ops := captureArchitectOps(t, pool); len(ops) != 0 {
			t.Fatalf("architect operations = %v, want none while the root waits", ops)
		}
	})
}

func applyLive(t *testing.T, w *workflowRuntime, events ...json.RawMessage) {
	t.Helper()
	for i, event := range events {
		fact, _, err := intake.DecodeDispatchEvent(w.dispatchProject, "CAPTURE-100", event)
		if err != nil || fact == nil {
			t.Fatalf("decode live event %d: %v (fact %v)", i, err, fact)
		}
		if _, err := intake.ApplyFact(context.Background(), w.pool, "dispatch", fmt.Sprintf("live-%d", i), fact, w.handlers...); err != nil {
			t.Fatalf("apply live event %d: %v", i, err)
		}
		settleOwedPasses(t, w.pool, w.handlers...)
	}
}

func TestARootRecordedBeforeTheCursorGetsOneAtItsFirstHandout(t *testing.T) {
	t.Parallel()
	window := []json.RawMessage{askOpened(7, "ask-q1"), askClosed(9, "answered", "ask-q1", "question", alice)}
	client := &awaitingDispatch{issue: dispatch.Issue{Key: "CAPTURE-100", LastSeq: 9}, events: window}
	pool, w := catchUpRig(t, client, 1)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := recordtest.WriteIssue(ctx, tx, records, captureRoot(phase.Admitted, nil)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update issues set caught_up_seq = null where key = 'CAPTURE-100'`); err != nil {
			return err
		}
		if err := records.StartHandout(ctx, tx, "CAPTURE-100"); err != nil {
			return err
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: "CAPTURE-100", Index: 0, AdmittedAt: catchUpClock()}); err != nil {
			return err
		}
		if err := openTreeTx(ctx, tx, "CAPTURE", "CAPTURE-100"); err != nil {
			return err
		}
		if err := recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: "CAPTURE-200", Tree: "CAPTURE-200", Project: "CAPTURE", Title: "next", Phase: phase.Admitted,
			Generation: 1, Status: "todo", Rank: "B", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", LastDispatchSeq: 1}); err != nil {
			return err
		}
		return seedCaptureArchitect(ctx, tx, true)
	})
	if err := bootCatchUp(t, w); err != nil {
		t.Fatalf("catch up: %v", err)
	}
	afters := slices.Clone(client.afters)
	applyLive(t, w, window...)
	if got := assertCaptureKeptItsSlot(t, pool); got.DeclaredSeq != 0 {
		t.Fatalf("declared_seq = %d, want the answered hand-back taken in", got.DeclaredSeq)
	}
	if !slices.Equal(afters, []int64{catchUpHandout}) {
		t.Fatalf("event log read after %v, want one read after the handout %d", afters, catchUpHandout)
	}
}

func TestAReadmittedRootStartsItsFirstPhaseWithItsCatchUpCursorReset(t *testing.T) {
	t.Parallel()
	const readmittedAt int64 = 50
	client := &awaitingDispatch{issue: dispatch.Issue{Key: "CAPTURE-100", LastSeq: readmittedAt + 1},
		events: []json.RawMessage{askOpened(readmittedAt+1, "ask-after-readmission")}}
	pool, w := catchUpRig(t, client, 1)
	lingers := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		root := captureRoot(phase.Done, nil)
		root.Status, root.DispatchStatus, root.LingerUntil = "done", "done", &lingers
		if _, err := seedIssueAt(ctx, tx, records, root, root.Phase); err != nil {
			return err
		}
		if err := records.SetCaughtUp(ctx, tx, root.Key, 10); err != nil {
			return err
		}
		return records.ConfirmNeverMerged(ctx, tx, root.Key)
	})
	applyFact(t, pool, "dispatch", "reopen", intake.DispatchIssue{Key: "CAPTURE-100", ResolvedRepo: "acme/widgets",
		Seq: readmittedAt, Type: "issue.updated", Status: "todo", Title: "root", Rank: "A", HandedOver: true}, w.handlers...)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		got, err := records.Issue(ctx, tx, "CAPTURE-100")
		if err != nil {
			return err
		}
		if got.Generation != 2 || got.Phase != phase.Planning {
			t.Fatalf("reopened root = %#v, want generation 2 at its first phase, planning", got)
		}
		if cursor, set, err := records.CaughtUpSeq(ctx, tx, "CAPTURE-100"); err != nil || !set || cursor != 0 {
			t.Errorf("catch-up cursor after the re-admission = %d (set %t, %v), want 0", cursor, set, err)
		}
		return nil
	})
	if err := bootCatchUp(t, w); err != nil {
		t.Fatalf("catch up: %v", err)
	}
	if len(client.afters) != 0 {
		t.Errorf("event log read after %v, want no read: the root runs its first phase, which no catch-up reads", client.afters)
	}
}

func TestACatchUpReadsFromACursorBelowTheLastHandout(t *testing.T) {
	t.Parallel()
	const cursor, handout int64 = 4, 8
	client := &awaitingDispatch{issue: dispatch.Issue{Key: "CAPTURE-100", LastSeq: 9},
		events: []json.RawMessage{askOpened(7, "ask-late"), askReplied(9, "ask-late", "agent", alice)}}
	pool, w := catchUpRig(t, client, 1)
	c := cursor
	slottedCapture(t, pool, &c)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if _, err := tx.Exec(ctx, `update issues set last_dispatch_seq = $1 where key = 'CAPTURE-100'`, handout); err != nil {
			return err
		}
		if err := records.StartHandout(ctx, tx, "CAPTURE-100"); err != nil {
			return err
		}
		got, set, err := records.CaughtUpSeq(ctx, tx, "CAPTURE-100")
		if err != nil || !set || got != cursor {
			t.Fatalf("catch-up cursor after the handout = %d (set %t, %v), want %d kept", got, set, err, cursor)
		}
		return nil
	})
	if got := readIssue(t, pool, "CAPTURE-100"); got.HandoutSeq != handout {
		t.Fatalf("handout_seq = %d, want %d", got.HandoutSeq, handout)
	}
	if err := bootCatchUp(t, w); err != nil {
		t.Fatalf("catch up: %v", err)
	}
	if !slices.Equal(client.afters, []int64{cursor}) {
		t.Fatalf("event log read after %v, want one read after the cursor %d, below the handout %d", client.afters, cursor, handout)
	}
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		ask, err := records.RootAsk(ctx, tx, "CAPTURE-100", "ask-late")
		if err != nil {
			return err
		}
		if ask == nil || ask.WaitingOn != "agent" {
			t.Errorf("ask-late after the catch-up = %#v, want it mirrored on the architect's turn", ask)
		}
		return nil
	})
}

type failingFact struct{ seq int64 }

func (f failingFact) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if opened, ok := fact.(intake.DispatchAskOpened); ok && opened.Mark.Seq == f.seq {
		return intake.Result{}, errors.New("this event fails to apply")
	}
	return intake.Result{}, nil
}

func TestAnEventThatFailsToApplyDoesNotStopTheCatchUp(t *testing.T) {
	t.Parallel()
	client := &awaitingDispatch{issue: dispatch.Issue{Key: "CAPTURE-100", LastSeq: 11},
		events: []json.RawMessage{askOpened(7, "ask-broken"), askOpened(9, "ask-q"), askClosed(11, "answered", "ask-q", "question", alice)}}
	pool, w := catchUpRig(t, client, 1)
	w.handlers = append([]intake.Handler{failingFact{seq: 7}}, w.handlers...)
	cursor := catchUpHandout
	slottedCapture(t, pool, &cursor)
	if err := bootCatchUp(t, w); err != nil {
		t.Fatalf("catch up: %v", err)
	}
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		ask, err := records.RootAsk(ctx, tx, "CAPTURE-100", "ask-q")
		if err != nil {
			return err
		}
		if ask == nil || ask.Open {
			t.Fatalf("ask-q after the catch-up = %#v, want it mirrored closed by the answer after the failing event", ask)
		}
		got, set, err := records.CaughtUpSeq(ctx, tx, "CAPTURE-100")
		if err != nil || !set || got != catchUpHandout {
			t.Fatalf("catch-up cursor = %d (set %t, %v), want %d, below the failing event at 7", got, set, err, catchUpHandout)
		}
		return nil
	})
}

func TestAnEventThatFailedOnceIsAppliedAtTheNextBoot(t *testing.T) {
	t.Parallel()
	client := &awaitingDispatch{issue: dispatch.Issue{Key: "CAPTURE-100", LastSeq: 13},
		events: []json.RawMessage{askOpened(7, "ask-lost"), askOpened(9, "ask-q"), askClosed(11, "answered", "ask-q", "question", alice),
			askOpened(13, "ask-later")}}
	pool, w := catchUpRig(t, client, 1)
	healthy := w.handlers
	w.handlers = append([]intake.Handler{failingFact{seq: 7}}, healthy...)
	cursor := catchUpHandout
	slottedCapture(t, pool, &cursor)
	if err := bootCatchUp(t, w); err != nil {
		t.Fatalf("first boot's catch-up: %v", err)
	}
	w.handlers, w.caughtUp, w.bootID = healthy, nil, "boot-2"
	if err := bootCatchUp(t, w); err != nil {
		t.Fatalf("second boot's catch-up: %v", err)
	}
	if !slices.Equal(client.afters, []int64{catchUpHandout, catchUpHandout}) {
		t.Errorf("event log read after %v, want both boots to read after %d, below the failed event", client.afters, catchUpHandout)
	}
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		lost, err := records.RootAsk(ctx, tx, "CAPTURE-100", "ask-lost")
		if err != nil {
			return err
		}
		if lost == nil || !lost.Open {
			t.Errorf("ask-lost after two boots = %#v, want it mirrored open by the second boot", lost)
		}
		got, set, err := records.CaughtUpSeq(ctx, tx, "CAPTURE-100")
		if err != nil || !set || got != 13 {
			t.Errorf("catch-up cursor after the second boot = %d (set %t, %v), want 13", got, set, err)
		}
		return nil
	})
}

func TestTwoEventsThatFailInOneWindowStopTheCursorBelowTheFirst(t *testing.T) {
	t.Parallel()
	client := &awaitingDispatch{issue: dispatch.Issue{Key: "CAPTURE-100", LastSeq: 11},
		events: []json.RawMessage{askOpened(7, "ask-a"), askOpened(9, "ask-b"), askOpened(11, "ask-c")}}
	pool, w := catchUpRig(t, client, 1)
	healthy := w.handlers
	w.handlers = append([]intake.Handler{failingFact{seq: 7}, failingFact{seq: 9}}, healthy...)
	cursor := catchUpHandout
	slottedCapture(t, pool, &cursor)
	if err := bootCatchUp(t, w); err != nil {
		t.Fatalf("first boot's catch-up: %v", err)
	}
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		got, set, err := records.CaughtUpSeq(ctx, tx, "CAPTURE-100")
		if err != nil || !set || got != catchUpHandout {
			t.Fatalf("catch-up cursor after the first boot = %d (set %t, %v), want %d, below the first failed event at 7", got, set, err, catchUpHandout)
		}
		return nil
	})
	w.handlers, w.caughtUp, w.bootID = healthy, nil, "boot-2"
	if err := bootCatchUp(t, w); err != nil {
		t.Fatalf("second boot's catch-up: %v", err)
	}
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		for _, id := range []string{"ask-a", "ask-b", "ask-c"} {
			ask, err := records.RootAsk(ctx, tx, "CAPTURE-100", id)
			if err != nil {
				return err
			}
			if ask == nil || !ask.Open {
				t.Errorf("%s after two boots = %#v, want it mirrored open", id, ask)
			}
		}
		got, set, err := records.CaughtUpSeq(ctx, tx, "CAPTURE-100")
		if err != nil || !set || got != 11 {
			t.Errorf("catch-up cursor after the second boot = %d (set %t, %v), want 11", got, set, err)
		}
		return nil
	})
}

type catchUpApplies struct {
	mu  sync.Mutex
	ids []string
	all bool
}

func (c *catchUpApplies) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "insert into processed_events") && len(data.Args) == 2 {
		if id, ok := data.Args[1].(string); ok &&
			(strings.HasPrefix(id, catchUpEventID("event:")) || c.all && strings.HasPrefix(id, catchUpEventID("caught-up:"))) {
			c.mu.Lock()
			c.ids = append(c.ids, id)
			c.mu.Unlock()
		}
	}
	return ctx
}

func (c *catchUpApplies) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *catchUpApplies) appliedIDs() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.ids)
}

func TestAnEventThatFailsAtEveryBootLeavesTheNextBootOnlyItsOwnApply(t *testing.T) {
	t.Parallel()
	client := &awaitingDispatch{issue: dispatch.Issue{Key: "CAPTURE-100", LastSeq: 13},
		events: []json.RawMessage{askOpened(7, "ask-broken"), askOpened(9, "ask-q"), askClosed(11, "answered", "ask-q", "question", alice),
			askOpened(13, "ask-later")}}
	pool, w := catchUpRig(t, client, 1)
	w.handlers = append([]intake.Handler{failingFact{seq: 7}}, w.handlers...)
	cursor := catchUpHandout
	slottedCapture(t, pool, &cursor)
	if err := bootCatchUp(t, w); err != nil {
		t.Fatalf("first boot's catch-up: %v", err)
	}
	applies := &catchUpApplies{}
	config := pool.Config().Copy()
	config.ConnConfig.Tracer = applies
	counted, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open the counted pool: %v", err)
	}
	t.Cleanup(counted.Close)
	w.pool, w.caughtUp, w.bootID = testpg.ForProject(counted).(*store.Pool), nil, "boot-2"
	if err := bootCatchUp(t, w); err != nil {
		t.Fatalf("second boot's catch-up: %v", err)
	}
	if got, want := applies.appliedIDs(), []string{catchUpEventID("event:CAPTURE-100:1:7")}; !slices.Equal(got, want) {
		t.Errorf("second boot applied %v, want only the failed event %v", got, want)
	}
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		got, set, err := records.CaughtUpSeq(ctx, tx, "CAPTURE-100")
		if err != nil || !set || got != catchUpHandout {
			t.Errorf("catch-up cursor after the second boot = %d (set %t, %v), want %d, still below the failed event", got, set, err, catchUpHandout)
		}
		return nil
	})
}
