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
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// awaitingDispatch is the Dispatch a boot catch-up reads: the issue, the design document's
// approval, and the root's event log, which it serves past the sequence asked for, as Dispatch's
// events route does, recording each sequence it was asked to read after, and by an event's id
// (IssueEvent), as the read-back reads it.
type awaitingDispatch struct {
	outboxDispatch
	issue    dispatch.Issue
	approval dispatch.Approval
	events   []json.RawMessage
	afters   []int64
}

func (d *awaitingDispatch) IssueRow(context.Context, string) (dispatch.Issue, error) {
	return d.issue, nil
}
func (d *awaitingDispatch) Approval(context.Context, string) (dispatch.Approval, error) {
	return d.approval, nil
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

// IssueEvent reads the event of id on key out of the root's event log (storedEvent).
func (d *awaitingDispatch) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return storedEvent(d.events, key, id)
}

// storedEvent is the event of id on issue key among events, each as Dispatch's events route serves
// it, as Dispatch reads one back (GET /api/v1/issues/{key}/events?ids={id}): the event and true,
// and false where events hold no event of that id on that issue.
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

// askEvent is one event of CAPTURE-100's Dispatch event log, as Dispatch's events route serves
// it: type at seq by actor, carrying payload.
func askEvent(seq int64, eventType string, actor dispatch.Actor, payload map[string]any) json.RawMessage {
	return issueEvent("CAPTURE-100", seq, eventType, actor, payload)
}

// issueEvent is one event of key's Dispatch event log: type at seq by actor, carrying payload.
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

// askOpened is the architect's question ask opened at seq.
func askOpened(seq int64, ask string) json.RawMessage {
	return askEvent(seq, "ask.opened", architectSession, map[string]any{"id": ask, "kind": "question",
		"author": map[string]any{"kind": architectSession.Kind, "id": architectSession.ID}})
}

// askClosed is an answer or resolution (state) of ask at seq, by actor.
func askClosed(seq int64, state, ask, kind string, actor dispatch.Actor) json.RawMessage {
	return askEvent(seq, "ask."+state, actor, map[string]any{"id": ask, "kind": kind})
}

// askReplied is a reply at seq in ask's thread by actor, leaving the turn waitingOn.
func askReplied(seq int64, ask, waitingOn string, actor dispatch.Actor) json.RawMessage {
	return askEvent(seq, "comment.created", actor, map[string]any{"ask_id": ask, "ask_waiting_on": waitingOn})
}

// specApproved is a person's approval at seq of version of CAPTURE-100's spec document.
func specApproved(seq int64, version int) json.RawMessage {
	return askEvent(seq, "artifact.approved", alice, map[string]any{"artifact_id": "artifact-root", "version": version})
}

// specChanges is a person's changes request at seq on version of CAPTURE-100's spec document.
func specChanges(seq int64, version int, reason string) json.RawMessage {
	return askEvent(seq, "artifact.changes_requested", alice, map[string]any{"artifact_id": "artifact-root", "version": version, "reason": reason})
}

var (
	alice            = dispatch.Actor{Kind: "user", ID: "alice"}
	architectSession = dispatch.Actor{Kind: "session", ID: "session-architect"}
	settler          = dispatch.Actor{Kind: "system", ID: "document-settlement"}
)

// catchUpHandout is the sequence of the last handout of the root a catch-up test seeds: the
// record's last observation of it, which StartHandout takes in.
const catchUpHandout int64 = 6

// catchUpClock is the engine clock of the catch-up tests.
func catchUpClock() time.Time { return time.Date(2026, 10, 23, 18, 0, 0, 0, time.UTC) }

// justAdmitted is the moment a slot these fixtures take was taken. It is the real clock's and
// not catchUpClock's, because admission runs its own rules on the real clock (admit.New takes
// none of the rig's): a root admitted at the rig's fixed moment stands at admitted weeks before
// the pass reads it, with no step of its design gate registered, which wakes the project's
// controller (admit's architectStalls).
func justAdmitted() time.Time { return time.Now().UTC() }

// catchUpRig is the daemon's workflow runtime over a fresh store of project CAPTURE, against
// client, with admission at cap: what the boot catch-up runs on.
func catchUpRig(t *testing.T, client dispatch.Client, cap int) (*store.Pool, *workflowRuntime) {
	t.Helper()
	return catchUpRigLogging(t, client, cap, quietLogger())
}

// catchUpRigLogging is catchUpRig writing the runtime's and admission's own lines to log, for a
// test that reads what the daemon logged rather than what the store holds.
func catchUpRigLogging(t *testing.T, client dispatch.Client, cap int, log *slog.Logger) (*store.Pool, *workflowRuntime) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	return pool, catchUpRigOn(t, pool, client, cap, log)
}

// catchUpRigOn is catchUpRigLogging's runtime on pool, a store the test opened itself.
func catchUpRigOn(t *testing.T, pool *store.Pool, client dispatch.Client, cap int, log *slog.Logger) *workflowRuntime {
	t.Helper()
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Clock: catchUpClock}, log, workflowtest.Core)
	admission := admit.New(records, engine, cap, "CAPTURE", log)
	return &workflowRuntime{pool: pool, records: records, dispatch: client, dispatchProject: "CAPTURE", engine: engine, admission: admission,
		gatedSteps: config.DesignGateRootIssues.Steps(),
		handlers:   []intake.Handler{engine, admission}, log: log, bootID: "boot-1", catchUpRetryDelay: time.Millisecond}
}

// bootCatchUp runs the boot's catch-up as the boot does: every root it reads is held in the
// reconcile's transaction (holdForCatchUp), then caught up (catchUpAwaiting).
func bootCatchUp(t *testing.T, w *workflowRuntime) error {
	t.Helper()
	if err := store.Transact(context.Background(), w.pool, func(ctx context.Context, tx pgx.Tx) error { return w.holdForCatchUp(context.Background(), tx) }); err != nil {
		t.Fatalf("hold the roots to catch up: %v", err)
	}
	if err := w.catchUpAwaiting(context.Background()); err != nil {
		return err
	}
	drainFixtureRank(t, w.pool, w.admission, w.dispatch, w.engine, w.admission)
	return nil
}

// seedRecord runs put in a transaction of its own.
func seedCatchUp(t *testing.T, pool *store.Pool, put func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error) {
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error { return put(ctx, tx, record.NewStore()) }); err != nil {
		t.Fatalf("seed: %v", err)
	}
}

// captureRoot is CAPTURE-100, a root of project CAPTURE in phase at, observed last at
// catchUpHandout.
func captureRoot(at phase.Phase, waiting *record.Awaiting) record.Issue {
	return record.Issue{Key: "CAPTURE-100", Tree: "CAPTURE-100", Project: "CAPTURE", Title: "root", Phase: at,
		Generation: 1, Status: "in_progress", Rank: "A", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Awaiting: waiting, LastDispatchSeq: catchUpHandout}
}

// readIssue is key as the record holds it.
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

// A root that runs at admitted when the daemon goes down may have handed work to the person
// meanwhile: the boot catch-up reads its event log from its last handout, so the question its
// architect opened is mirrored and declared as the live event would have left it, and the cursor
// moves to the sequence the read went through.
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

// seedCaptureArchitect records CAPTURE-100's architect claim, running a turn, in session
// session-architect, its task taken when confirmed: a root whose architect owes nothing may start
// its wait on a person.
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

// catchUpRefuser answers every read of CAPTURE-1 with status, and CAPTURE-2's normally.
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

// waitingRoots seeds an unanswered root of project CAPTURE waiting on its question ask-<key> for
// each of keys.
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

// answeredIn is a person's answer at seq of ask-<key> in key's event log.
func answeredIn(key string, seq int64) json.RawMessage {
	return issueEvent(key, seq, "ask.answered", alice, map[string]any{"id": "ask-" + key, "kind": "question"})
}

// A root Dispatch keeps refusing does not hold the boot: an error Dispatch may stop giving (an
// outage: a 5xx, a 408 or a 429) is read again a bounded number of times, a credential refusal
// (401, 403) not at all, and the root is then skipped and released, so the next root is caught up
// and the catch-up finishes.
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

// Replay a person's action on an ordinary question while the daemon was down.
func TestCatchUpAwaitingAppliesAPersonsAnswerMissedAtBoot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		awaiting record.Awaiting
		events   []json.RawMessage
	}{
		{name: "a person's answer", awaiting: record.Awaiting{Ask: "ask-root"}, events: []json.RawMessage{askClosed(9, "answered", "ask-root", "question", alice)}},
		{name: "a person's resolution", awaiting: record.Awaiting{Ask: "ask-root"}, events: []json.RawMessage{askClosed(9, "resolved", "ask-root", "question", alice)}},
		{name: "a person's answer to another question on the root", awaiting: record.Awaiting{Ask: "ask-root"},
			events: []json.RawMessage{askClosed(9, "answered", "ask-other", "question", alice)}},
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

// Replay leaves an unanswered question waiting, including when the window contains an
// unrelated approval or a reply older than the wait.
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
		{name: "a design approval does not answer the question", awaiting: record.Awaiting{Ask: "ask-root"},
			events: []json.RawMessage{specApproved(9, 3)}},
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

func TestCatchUpRecordsApprovalWithoutAnsweringAnOrdinaryQuestion(t *testing.T) {
	t.Parallel()
	waiting := record.Awaiting{Ask: "ask-root", Since: record.EventMark{Seq: 6}}
	root := captureRoot(phase.AwaitingPerson, &waiting)
	client := &awaitingDispatch{
		issue:  dispatch.Issue{Key: root.Key, LastSeq: 9, PrimaryArtifactID: "artifact-root"},
		events: []json.RawMessage{specApproved(9, 3)},
	}
	pool, w := catchUpRig(t, client, 0)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if _, err := seedIssueAt(ctx, tx, records, root, root.Phase); err != nil {
			return err
		}
		return records.StartHandout(ctx, tx, root.Key)
	})
	if err := bootCatchUp(t, w); err != nil {
		t.Fatalf("replay the person's approval: %v", err)
	}
	if !recordedApproval(t, pool, root.Key, "artifact-root", 3) {
		t.Fatal("the approval replay did not record the approved document version")
	}
	if got := readIssue(t, pool, root.Key); got == nil || !got.AwaitingPerson() || got.Awaiting.Ask != waiting.Ask || got.Answered() {
		t.Fatalf("root after approval replay = %+v, want it still waiting on %s", got, waiting.Ask)
	}
}

// deletedReply is the reply askReplied makes, at seq in ask's thread by actor leaving the turn
// waitingOn, deleted since: Dispatch's event log serves its comment.created with deleted_at and
// deleted_by in place of its body (Dispatch's attachPostMarks).
func deletedReply(seq int64, ask, waitingOn string, actor dispatch.Actor) json.RawMessage {
	return askEvent(seq, "comment.created", actor, map[string]any{"id": "comment-reply", "ask_id": ask, "ask_state": "open",
		"ask_waiting_on": waitingOn, "deleted_at": "2026-10-23T17:30:00Z", "deleted_by": map[string]any{"kind": actor.Kind, "id": actor.ID}})
}

// postCorrections are the four corrections an author makes of its posts, by actor at seq and the
// three sequences after it: the edit and the delete of its reply in ask's thread, which carry the
// ask's id and no turn, and the edit and the delete of a message of the issue.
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

// A person's reply deleted since the daemon went down is read from the event log masked, with no
// body, and still hands the ask's turn as its live event would have: Dispatch keeps a deleted
// reply's turn, so the root waiting on that ask is answered. The corrections of a post - the edit
// and the delete of that reply, which carry the ask's id, and of a message - move no turn, so a
// window that holds them alone leaves the root waiting on the person.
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

// Dispatch being unreachable is an error the boot's catch-up returns for its readiness retry to
// wait out, and the root it could not read stays held meanwhile.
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

// refusingEvents makes the event read return the Dispatch transport or route failure.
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

// dispatchTLSAlert is the alert crypto/tls returns over TCP: a *net.OpError naming no network.
func dispatchTLSAlert() error {
	return &net.OpError{Op: "remote error", Err: errors.New("tls: protocol version not supported")}
}

// A TLS failure of Dispatch's transport is an answer no wait fixes, so the boot's catch-up returns
// it rather than skip the root, and the boot's readiness attempt refuses the start on it, as every
// other boot read of Dispatch does, rather than wait. The root it could not read stays held, so no
// admission pass decides it on a mirror of its asks the catch-up never brought up to date.
func TestCatchUpAwaitingStopsTheStartOnATLSFailureOfDispatch(t *testing.T) {
	t.Parallel()
	alert := dispatchTLSAlert()
	for _, tc := range []struct {
		name    string
		refusal error
	}{
		{name: "a TLS alert", refusal: alert},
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

// boundedCatchUpEvents holds event reads until their contexts end.
type boundedCatchUpEvents struct {
	refusingEvents
	arrived chan struct{}
	// holdCalls, when positive, limits the held calls; zero holds every call. Later calls read
	// the normal event window. wrapHeldError gives a held read the real client's transport shape.
	holdCalls     int
	wrapHeldError bool
	eventReads    int
}

func (d *boundedCatchUpEvents) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	d.eventReads++
	if d.holdCalls > 0 && d.eventReads > d.holdCalls {
		if d.refusal != nil {
			return d.refusingEvents.EventsAfter(ctx, key, after)
		}
		return d.awaitingDispatch.EventsAfter(ctx, key, after)
	}
	select {
	case d.arrived <- struct{}{}:
	default:
	}
	<-ctx.Done()
	if d.refusal != nil && d.holdCalls == 0 {
		return nil, errors.Join(d.refusal, ctx.Err())
	}
	if d.wrapHeldError {
		return nil, fmt.Errorf("call Dispatch GET /api/v1/issues/%s/events: %w", key, &dispatch.TransientError{Err: ctx.Err()})
	}
	return nil, ctx.Err()
}

// EventsPage holds a page read of the catch-up of check states as EventsAfter holds the event
// window, and at its end returns refusal, where it is set, as a TLS failure of Dispatch's transport
// met as the read's deadline passed.
func (d *boundedCatchUpEvents) EventsPage(ctx context.Context, key string, _ int64) (dispatch.EventPage, error) {
	select {
	case d.arrived <- struct{}{}:
	default:
	}
	<-ctx.Done()
	if d.refusal != nil {
		return dispatch.EventPage{}, fmt.Errorf("call Dispatch GET /api/v1/issues/%s/events: %w", key, d.refusal)
	}
	return dispatch.EventPage{}, ctx.Err()
}

// The page read of the check-state catch-up can be held on the same fixture.
func boundedCatchUpRig(t *testing.T, refusal error, log *slog.Logger) (*workflowRuntime, *boundedCatchUpEvents) {
	t.Helper()
	client := &boundedCatchUpEvents{arrived: make(chan struct{}, 1)}
	client.issue = dispatch.Issue{Key: "CAPTURE-2", LastSeq: 9}
	client.refusal = refusal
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
			var approval error
			if tc.tls {
				approval = dispatchTLSAlert()
			}
			w, client := boundedCatchUpRig(t, approval, quietLogger())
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
				if !dispatch.TransportRefusal(err) || dispatch.Unreachable(err) || !errors.Is(err, approval) ||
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

// The catch-up of check states classifies its attempt's own bound as the roots' catch-up does
// (catchUpAttemptOf). It reads the log of the rig's root, which is not done and does not linger,
// and the stand-in holds that page read until the read's context ends. When the attempt's own
// deadline passes there while the daemon runs, the attempt fails as transient, a
// *dispatch.TransientError that dispatch.Unreachable reads as Dispatch not answering, so the boot's
// readiness retry runs it again and it reads on after the last event it applied. A TLS refusal
// joined with that deadline is returned unchanged, and refuses the boot; the daemon's own deadline
// is returned as it is, not transient. Control: with the probe's attempt the bare
// catchUpCheckStates, the attempt's own bound returns the bare deadline,
// for which dispatch.Unreachable is false, and readinessAttempt returns it as a refusal that stops
// the boot.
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
			w, client := boundedCatchUpRig(t, nil, quietLogger())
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
	w, client := boundedCatchUpRig(t, nil, quietLogger())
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

// An unanswered event read retries, then the event route's refusal on the next attempt
// releases the root through the ordinary skip path.
func TestCatchUpAttemptRetriesAnAnsweredRefusalJoinedWithItsOwnBound(t *testing.T) {
	t.Parallel()
	const skipLine = "boot catch-up skipped a root Dispatch keeps refusing; its live events still reach it"
	for _, tc := range []struct {
		status int
		code   string
	}{
		{status: http.StatusUnauthorized},
		{status: http.StatusForbidden},
		{status: http.StatusNotFound, code: "NOT_FOUND"},
	} {
		for _, shape := range []struct {
			name    string
			wrapped bool
		}{
			{name: "bare deadline"},
			{name: "Dispatch transport deadline", wrapped: true},
		} {
			t.Run(fmt.Sprintf("%d/%s", tc.status, shape.name), func(t *testing.T) {
				refusal := &dispatch.Error{Status: tc.status, Code: tc.code, Message: http.StatusText(tc.status)}
				if tc.code != "" {
					if _, permanent := dispatch.PermanentRefusal(refusal); !permanent {
						t.Fatalf("the coded refusal %v is not permanent", refusal)
					}
				}
				windowRefusal := fmt.Errorf("call Dispatch GET /api/v1/issues/CAPTURE-2/events: %w", refusal)
				var logs syncBuffer
				w, client := boundedCatchUpRig(t, windowRefusal, slog.New(slog.NewJSONHandler(&logs, nil)))
				client.holdCalls, client.wrapHeldError = 1, shape.wrapped
				parent := testwait.Context(t)
				completions := func() int {
					t.Helper()
					var count int
					if err := w.pool.QueryRow(parent,
						"select count(*) from processed_events where source = $1 and starts_with(event_id, $2)",
						catchUpSource, catchUpEventID("caught-up:CAPTURE-2:")).Scan(&count); err != nil {
						t.Fatalf("read CAPTURE-2's catch-up completions: %v", err)
					}
					return count
				}
				attempt, pass, cancelAttempt := testwait.StandInDeadline(parent)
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
				if parent.Err() != nil || !errors.Is(attempt.Err(), context.DeadlineExceeded) ||
					!errors.Is(err, context.DeadlineExceeded) || !dispatch.Unreachable(err) || !errors.As(err, &transient) {
					t.Fatalf("first attempt = %v, attempt error %v, parent error %v; want a transient own-bound retry", err, attempt.Err(), parent.Err())
				}
				if held := w.admission.CatchUpHeld(); !slices.Equal(held, []string{"CAPTURE-2"}) {
					t.Fatalf("roots held after the first attempt = %v, want CAPTURE-2", held)
				}
				if strings.Contains(logs.String(), "skipped a root") {
					t.Fatalf("the first attempt skipped the root before the window answered:\n%s", logs.String())
				}
				if got := completions(); got != 0 {
					t.Fatalf("completions after the first attempt = %d, want none", got)
				}

				retry, cancelRetry := context.WithCancel(parent)
				defer cancelRetry()
				if err := w.catchUpAttempt(parent)(retry); err != nil {
					t.Fatalf("the retry after the event window answers = %v, want the ordinary root skip", err)
				}
				skips := loggedMessages(t, logs.String(), skipLine)
				if len(skips) != 1 || skips[0]["status"] != float64(tc.status) {
					t.Fatalf("skip lines = %v, want one with status %d", skips, tc.status)
				}
				if held := w.admission.CatchUpHeld(); len(held) != 0 {
					t.Fatalf("roots held after the retry = %v, want none", held)
				}
				if got := completions(); got != 1 {
					t.Fatalf("completions after the retry = %d, want one", got)
				}
				if client.eventReads != 2 {
					t.Fatalf("event reads = %d, want one per attempt", client.eventReads)
				}
			})
		}
	}

	t.Run("base per-root deadline", func(t *testing.T) {
		var logs syncBuffer
		w, client := boundedCatchUpRig(t, nil, slog.New(slog.NewJSONHandler(&logs, nil)))
		client.wrapHeldError = true
		// Match the other per-root deadline test's load margin before its held read begins.
		w.catchUpRootTimeout = 3 * time.Second
		parent := testwait.Context(t)
		attempt, cancelAttempt := context.WithCancel(parent)
		defer cancelAttempt()
		err := w.catchUpAttempt(parent)(attempt)
		select {
		case <-client.arrived:
		default:
			t.Fatalf("the per-root deadline ended before the event read was held: %v", err)
		}
		var transient *dispatch.TransientError
		if parent.Err() != nil || attempt.Err() != nil || !errors.Is(err, context.DeadlineExceeded) ||
			!dispatch.Unreachable(err) || !errors.As(err, &transient) {
			t.Fatalf("per-root deadline = %v, attempt error %v, parent error %v; want a transient while the outer attempt runs", err, attempt.Err(), parent.Err())
		}
		if held := w.admission.CatchUpHeld(); !slices.Equal(held, []string{"CAPTURE-2"}) {
			t.Fatalf("roots held after the per-root deadline = %v, want CAPTURE-2", held)
		}
		if strings.Contains(logs.String(), "skipped a root") {
			t.Fatalf("the per-root deadline skipped the unanswered window:\n%s", logs.String())
		}
	})
}

// slowFirstRoot stalls the first issue read of CAPTURE-1 until its deadline.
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

// EventsAfter serves the answer only in CAPTURE-2's own log.
func (d *slowFirstRoot) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	if key != "CAPTURE-2" {
		return nil, nil
	}
	return d.awaitingDispatch.EventsAfter(ctx, key, after)
}

// IssueEvent reads back an event of CAPTURE-2's own log alone, the only log the fake serves.
func (d *slowFirstRoot) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	if key != "CAPTURE-2" {
		return nil, false, nil
	}
	return d.awaitingDispatch.IssueEvent(ctx, key, id)
}

// The boot's catch-up gives each root a deadline of its own. A root whose deadline passes makes the
// attempt transient, so the boot's readiness retry runs it again, and the retry resumes at that root
// without reading again the roots it finished.
func TestCatchUpAwaitingBoundsEachRootAndResumesAfterTheRootsItFinished(t *testing.T) {
	t.Parallel()
	client := &slowFirstRoot{awaitingDispatch: awaitingDispatch{events: []json.RawMessage{answeredIn("CAPTURE-2", 9)}}}
	pool, w := catchUpRig(t, client, 0)
	// The bound is the stalled root's only wait; the others apply their facts well inside it, each
	// of which runs admission's whole pass, also under a loaded suite.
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
		t.Fatalf("root after the retry = %#v, want the answer in its event log caught up", got)
	}
	if held := w.admission.CatchUpHeld(); len(held) != 0 {
		t.Fatalf("roots still held = %v, want every root released", held)
	}
}

// captureArchitectOps is every supervise operation the outbox holds for CAPTURE-100's architect.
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

// captureNotices counts the outbox rows of CAPTURE-100 that tell anyone anything: architect
// notices and controller notices.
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

// slottedCapture seeds CAPTURE-100 admitted in the one slot with its architect running a task it
// took, and CAPTURE-200 waiting in line behind it, with gate when one is given; cursor names the
// root's catch-up cursor, nil for a root recorded before the cursor existed.
func slottedCapture(t *testing.T, pool *store.Pool, gate *record.DesignGate, cursor *int64) {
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
		if gate != nil {
			if err := records.PutGate(ctx, tx, *gate); err != nil {
				return err
			}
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

// assertCaptureKeptItsSlot fails unless CAPTURE-100 is admitted with no wait and still holds the
// one slot, and its architect was neither suspended nor started.
func assertCaptureKeptItsSlot(t *testing.T, pool *store.Pool) *record.Issue {
	t.Helper()
	got := readIssue(t, pool, "CAPTURE-100")
	if got == nil || got.Phase != phase.Admitted || got.Awaiting != nil {
		t.Fatalf("root after the catch-up = %#v, want it admitted with no wait", got)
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

// The first boot after the upgrade replays nothing of a root recorded before the cursor existed:
// a daemon of the earlier release applied that history live, and replayed through this release's
// handlers it would read a question answered long ago as a fresh hand-back, suspend the running
// architect, put the root in awaiting_person, resume it with a stale task and tell a changes request again. The
// boot only sets the cursor to the issue's latest sequence; the next boot reads from there.
func TestTheFirstBootAfterTheUpgradeReplaysNothing(t *testing.T) {
	t.Parallel()
	gate := &record.DesignGate{Issue: "CAPTURE-100", ArtifactID: "artifact-root", LatestVersion: 3}
	client := &awaitingDispatch{issue: dispatch.Issue{Key: "CAPTURE-100", LastSeq: 9}, approval: dispatch.Approval{State: "changes_requested",
		LatestVersion: 3, Version: new(3), Reason: new("name the rollback path"), Seq: 9},
		events: []json.RawMessage{askOpened(3, "ask-q1"), askClosed(5, "answered", "ask-q1", "question", alice), askOpened(8, "ask-q2"),
			specChanges(9, 3, "name the rollback path")}}
	pool, w := catchUpRig(t, client, 1)
	slottedCapture(t, pool, gate, nil)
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

// The boot does not replay an ordinary ask for an issue already in a worker phase
// or for a root that has never had an admission slot.
func TestTheCatchUpReadsNoRootWhoseArchitectDoesNotHoldTheWork(t *testing.T) {
	t.Parallel()
	cursor := catchUpHandout
	client := &awaitingDispatch{issue: dispatch.Issue{Key: "CAPTURE-100", LastSeq: 9},
		events: []json.RawMessage{askOpened(7, "ask-q1"), askClosed(9, "answered", "ask-q1", "question", alice)}}
	pool, w := catchUpRig(t, client, 1)
	slottedCapture(t, pool, nil, &cursor)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		root := captureRoot(phase.Planning, nil)
		_, err := seedIssueAt(ctx, tx, records, root, root.Phase)
		return err
	})
	if err := bootCatchUp(t, w); err != nil {
		t.Fatalf("catch up: %v", err)
	}
	if len(client.afters) != 0 {
		t.Fatalf("event log read after %v, want no read: neither root's own architect holds its tree's work", client.afters)
	}
	if got := readIssue(t, pool, "CAPTURE-100"); got == nil || got.Phase != phase.Planning || got.Awaiting != nil {
		t.Fatalf("planning root after catch-up = %+v, want it still in planning with no architect wait", got)
	}
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		got, set, err := records.CaughtUpSeq(ctx, tx, "CAPTURE-100")
		if err != nil || !set || got != cursor {
			t.Fatalf("catch-up cursor = %d (set %t, %v), want the cursor %d a root the boot passed over keeps", got, set, err, cursor)
		}
		return nil
	})
}

// A root a person parked, iceboxed or closed has left the workflow, so ReconcileAwaiting moves
// it nowhere however long its slot row outlives that act — admission releases the row in its
// next pass, and the workflow records the linger. The catch-up reads the roots that pass can
// move (record.CanWaitOnPerson), so it opens no Dispatch window for such a root either: the
// window could decide nothing, and the hold would keep the root out of the admission pass that
// is there to take its slot back.
func TestTheCatchUpReadsNoRootThatLeftTheWorkflow(t *testing.T) {
	t.Parallel()
	cursor := catchUpHandout
	client := &awaitingDispatch{issue: dispatch.Issue{Key: "CAPTURE-100", LastSeq: 9},
		events: []json.RawMessage{askOpened(7, "ask-q1")}}
	pool, w := catchUpRig(t, client, 1)
	slottedCapture(t, pool, nil, &cursor)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		parked := captureRoot(phase.Admitted, nil)
		parked.Status, parked.DispatchStatus = "backlog", "backlog"
		return recordtest.WriteIssue(ctx, tx, records, parked)
	})
	if err := bootCatchUp(t, w); err != nil {
		t.Fatalf("catch up: %v", err)
	}
	if len(client.afters) != 0 {
		t.Fatalf("event log read after %v, want no read: the root has left the workflow", client.afters)
	}
}

// A question its architect opened and a person answered while the daemon was down is applied at
// the boot with the root held out of admission's decision until the whole window is in: one pass
// then finds nothing still with the person and takes the hand-back in, so the running architect,
// which had the answer through Dispatch already, receives no new task and keeps its slot. A window
// that leaves a second question with the person is decided once, on that question.
func TestAnOutageWindowIsDecidedOnceAfterItsCatchUp(t *testing.T) {
	t.Parallel()
	cursor := catchUpHandout
	t.Run("answered within the window", func(t *testing.T) {
		client := &awaitingDispatch{issue: dispatch.Issue{Key: "CAPTURE-100", LastSeq: 9},
			events: []json.RawMessage{askOpened(7, "ask-q1"), askClosed(9, "answered", "ask-q1", "question", alice)}}
		pool, w := catchUpRig(t, client, 1)
		slottedCapture(t, pool, nil, &cursor)
		if err := bootCatchUp(t, w); err != nil {
			t.Fatalf("catch up: %v", err)
		}
		if got := assertCaptureKeptItsSlot(t, pool); got.DeclaredSeq != 0 {
			t.Fatalf("declared_seq = %d, want the answered hand-back taken in", got.DeclaredSeq)
		}
		if notices := captureNotices(t, pool); len(notices) != 0 {
			t.Fatalf("notices = %v, want none", notices)
		}
	})
	t.Run("a second question left with the person", func(t *testing.T) {
		client := &awaitingDispatch{issue: dispatch.Issue{Key: "CAPTURE-100", LastSeq: 11},
			events: []json.RawMessage{askOpened(7, "ask-q1"), askClosed(9, "answered", "ask-q1", "question", alice), askOpened(11, "ask-q2")}}
		pool, w := catchUpRig(t, client, 1)
		slottedCapture(t, pool, nil, &cursor)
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

// applyLive applies events as the durable Dispatch consumer delivers them after the boot's
// catch-up: each decoded by the live decoder and applied through the live handlers under an event
// id of its own, never the catch-up's.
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

// A root recorded before the cursor existed that this release then gives work (its admission, a
// re-admission or a resume) gets a cursor at that handout: everything up to it is this release's
// own. At its next outage the boot reads from that handout, so a question opened and answered while
// the daemon was down is applied with the root held and decided once, and the durable consumer's
// redelivery of the same window after the catch-up suspends nothing and gives no slot away.
func TestARootRecordedBeforeTheCursorGetsOneAtItsFirstHandout(t *testing.T) {
	t.Parallel()
	window := []json.RawMessage{askOpened(7, "ask-q1"), askClosed(9, "answered", "ask-q1", "question", alice)}
	client := &awaitingDispatch{issue: dispatch.Issue{Key: "CAPTURE-100", LastSeq: 9}, events: window}
	pool, w := catchUpRig(t, client, 1)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := recordtest.WriteIssue(ctx, tx, records, captureRoot(phase.Admitted, nil)); err != nil {
			return err
		}
		// The row predates migration 0058; then this release admits the root.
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

// The first catch-up of a re-admitted root reads from its new handout, so it does not
// reopen a question from the previous generation.
func TestAReadmittedRootsCatchUpReadsFromItsReadmission(t *testing.T) {
	t.Parallel()
	const readmittedAt int64 = 50
	client := &awaitingDispatch{issue: dispatch.Issue{Key: "CAPTURE-100", LastSeq: readmittedAt + 1},
		events: []json.RawMessage{askOpened(20, "ask-old-generation")}}
	pool, w := catchUpRig(t, client, 1)
	lingers := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		root := captureRoot(phase.Done, nil)
		root.Status, root.DispatchStatus, root.LingerUntil = "done", "done", &lingers
		if _, err := seedIssueAt(ctx, tx, records, root, root.Phase); err != nil {
			return err
		}
		// Generation 1 was caught up through 10 at some boot.
		if err := records.SetCaughtUp(ctx, tx, root.Key, 10); err != nil {
			return err
		}
		// The root closed with no merge in its record: a person's confirmation that its work never
		// merged (D17) is what lets the todo below take today's re-admission.
		return records.ConfirmNeverMerged(ctx, tx, root.Key)
	})
	applyFact(t, pool, "dispatch", "reopen", intake.DispatchIssue{Key: "CAPTURE-100", ResolvedRepo: "acme/widgets",
		Seq: readmittedAt, Type: "issue.updated", Status: "todo", Title: "root", Rank: "A", HandedOver: true}, w.handlers...)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		got, err := records.Issue(ctx, tx, "CAPTURE-100")
		if err != nil {
			return err
		}
		if got.Generation != 2 || got.Phase != phase.Admitted {
			t.Fatalf("reopened root = %#v, want generation 2, admitted", got)
		}
		if cursor, set, err := records.CaughtUpSeq(ctx, tx, "CAPTURE-100"); err != nil || !set || cursor != 0 {
			t.Errorf("catch-up cursor after the re-admission = %d (set %t, %v), want 0", cursor, set, err)
		}
		return nil
	})
	if err := bootCatchUp(t, w); err != nil {
		t.Fatalf("catch up: %v", err)
	}
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		ask, err := records.RootAsk(ctx, tx, "CAPTURE-100", "ask-old-generation")
		if err == nil && ask != nil {
			t.Fatalf("the old question was replayed: %+v", ask)
		}
		return err
	})
	if !slices.Equal(client.afters, []int64{readmittedAt}) {
		t.Errorf("event log read after %v, want one read after the re-admission's handout %d", client.afters, readmittedAt)
	}
}

// A handout keeps a cursor it finds (a resume after the root's last catch-up), and the next boot
// reads from that cursor, not from the later handout: the handout is the highest sequence the
// record held, not proof that every event below it arrived, so an event below the handout the
// durable stream had not delivered (ask-late at 7) is applied at the boot, with the root held.
func TestACatchUpReadsFromACursorBelowTheLastHandout(t *testing.T) {
	t.Parallel()
	const cursor, handout int64 = 4, 8
	client := &awaitingDispatch{issue: dispatch.Issue{Key: "CAPTURE-100", LastSeq: 9},
		events: []json.RawMessage{askOpened(7, "ask-late"), askReplied(9, "ask-late", "agent", alice)}}
	pool, w := catchUpRig(t, client, 1)
	c := cursor
	slottedCapture(t, pool, nil, &c)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		// The root's record reaches the handout's sequence, then the daemon hands it work again.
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

// failingFact fails the ask opening at seq, as a handler that refuses one event would.
type failingFact struct{ seq int64 }

func (f failingFact) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if opened, ok := fact.(intake.DispatchAskOpened); ok && opened.Mark.Seq == f.seq {
		return intake.Result{}, errors.New("this event fails to apply")
	}
	return intake.Result{}, nil
}

// One event the handlers fail on is logged, and the rest of the root's window is still applied, so
// the event does not stop that root's catch-up. The cursor stays below it, so the next boot reads
// it again, as the durable consumer retries it live.
func TestAnEventThatFailsToApplyDoesNotStopTheCatchUp(t *testing.T) {
	t.Parallel()
	client := &awaitingDispatch{issue: dispatch.Issue{Key: "CAPTURE-100", LastSeq: 11},
		events: []json.RawMessage{askOpened(7, "ask-broken"), askOpened(9, "ask-q"), askClosed(11, "answered", "ask-q", "question", alice)}}
	pool, w := catchUpRig(t, client, 1)
	w.handlers = append([]intake.Handler{failingFact{seq: 7}}, w.handlers...)
	cursor := catchUpHandout
	slottedCapture(t, pool, nil, &cursor)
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

// An event whose handlers fail once is read again at the next boot: the cursor stops below it, so
// an event the notification stream no longer holds (an outage longer than its retention) is not
// lost to one transient failure. The events after it are applied at the first boot all the same,
// and the second boot drops them as processed.
func TestAnEventThatFailedOnceIsAppliedAtTheNextBoot(t *testing.T) {
	t.Parallel()
	client := &awaitingDispatch{issue: dispatch.Issue{Key: "CAPTURE-100", LastSeq: 11},
		events: []json.RawMessage{askOpened(7, "ask-lost"), askOpened(9, "ask-q"), askClosed(11, "answered", "ask-q", "question", alice)}}
	pool, w := catchUpRig(t, client, 1)
	healthy := w.handlers
	w.handlers = append([]intake.Handler{failingFact{seq: 7}}, healthy...)
	cursor := catchUpHandout
	slottedCapture(t, pool, nil, &cursor)
	if err := bootCatchUp(t, w); err != nil {
		t.Fatalf("first boot's catch-up: %v", err)
	}
	// The daemon boots again, with the handlers healthy.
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
		if err != nil || !set || got != 11 {
			t.Errorf("catch-up cursor after the second boot = %d (set %t, %v), want 11", got, set, err)
		}
		return nil
	})
}

// Two events that fail in one window stop the cursor below the first of them, not the last: a
// cursor between them would pass the first over for good once an outage outlasts the stream's
// retention. The next boot applies both.
func TestTwoEventsThatFailInOneWindowStopTheCursorBelowTheFirst(t *testing.T) {
	t.Parallel()
	client := &awaitingDispatch{issue: dispatch.Issue{Key: "CAPTURE-100", LastSeq: 11},
		events: []json.RawMessage{askOpened(7, "ask-a"), askOpened(9, "ask-b"), askOpened(11, "ask-c")}}
	pool, w := catchUpRig(t, client, 1)
	healthy := w.handlers
	w.handlers = append([]intake.Handler{failingFact{seq: 7}, failingFact{seq: 9}}, healthy...)
	cursor := catchUpHandout
	slottedCapture(t, pool, nil, &cursor)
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

// catchUpApplies records the id of every catch-up event fact a pool's connections begin to apply:
// each fact transaction's processed_events insert (record.Store.MarkProcessed). all includes
// completion facts too, for a whole boot that must finish each root only once.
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

// appliedIDs is a stable read while the daemon still applies facts.
func (c *catchUpApplies) appliedIDs() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.ids)
}

// An event that fails at every boot keeps the cursor below it, so each boot reads the events after
// it again. Those the first boot applied are passed over in one read, not applied again one fact
// transaction each: the boot's work on the root stays one apply, however many events follow the
// failed one, and never outgrows the root's deadline.
func TestAnEventThatFailsAtEveryBootLeavesTheNextBootOnlyItsOwnApply(t *testing.T) {
	t.Parallel()
	client := &awaitingDispatch{issue: dispatch.Issue{Key: "CAPTURE-100", LastSeq: 11},
		events: []json.RawMessage{askOpened(7, "ask-broken"), askOpened(9, "ask-q"), askClosed(11, "answered", "ask-q", "question", alice)}}
	pool, w := catchUpRig(t, client, 1)
	w.handlers = append([]intake.Handler{failingFact{seq: 7}}, w.handlers...)
	cursor := catchUpHandout
	slottedCapture(t, pool, nil, &cursor)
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
	w.pool, w.caughtUp, w.bootID = store.NewPool(counted), nil, "boot-2"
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
