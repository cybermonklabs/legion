package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func applyOwnWriteFact(t *testing.T, pool *store.Pool, id string, fact intake.Fact, handlers ...intake.Handler) {
	t.Helper()
	if _, err := intake.ApplyFact(context.Background(), pool, "dispatch", id, fact, handlers...); err != nil {
		t.Fatalf("apply %s (%T): %v", id, fact, err)
	}
}

func appliedSeqIn(t *testing.T, pool *store.Pool, issue string) int64 {
	t.Helper()
	var applied int64
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		applied, err = record.NewStore().DispatchIssueApplied(ctx, tx, issue)
		return err
	}); err != nil {
		t.Fatalf("read the applied sequence of %s: %v", issue, err)
	}
	return applied
}

func TestARouteWritesEventTakesItsAskerAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	baseURL := board.base
	pool := isolatedOutboxPool(t)
	issue := createScratchDispatchIssue(t, baseURL)
	dispatchCallAs(t, baseURL, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which export keeps its header?"}, nil, asPerson)
	dispatchCallAs(t, baseURL, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "done"}, nil, asPerson)
	client := dispatch.New(baseURL, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil))
	ctx := context.Background()
	closed, err := client.IssueRow(ctx, issue)
	if err != nil || closed.Status != "done" {
		t.Fatalf("read the closed issue = %+v, %v; want it done", closed, err)
	}
	key := "legion:set_status:" + issue + ":scratch"
	recordOwnWriteIn(t, pool, record.OwnWriteAsker{Issue: issue, ReadingSeq: closed.LastSeq, Status: "todo", Requester: claim.RoleController, Operation: key})

	written, err := client.SetStatusAtKeyed(ctx, closed, "todo", key)
	if dispatch.VerdictOf(err) != dispatch.Landed || written.Status != "todo" {
		t.Fatalf("the route's keyed write = %+v, %v; want it landed at todo", written, err)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().LandOwnWriteAsker(ctx, tx, record.OwnWriteAsker{Issue: issue, ReadingSeq: closed.LastSeq, Operation: key}, written.LastSeq)
	}); err != nil {
		t.Fatalf("keep the sequence the write landed at: %v", err)
	}
	events := loggedEventsAfter(t, client, issue, closed.LastSeq)
	for i, event := range events {
		if event.seq != closed.LastSeq+int64(i)+1 {
			t.Fatalf("the events after the reading %d = %+v, want them contiguous from %d", closed.LastSeq, events, closed.LastSeq+1)
		}
	}
	if len(events) < 2 {
		t.Fatalf("the write's events = %+v, want the restored ask and the status event", events)
	}
	issues := issueFactsOf(events)
	_, firstIsIssue := events[0].fact.(intake.DispatchIssue)
	if len(events) < 2 || len(issues) != 1 || firstIsIssue || events[len(events)-1].seq != written.LastSeq {
		t.Fatalf("the write's events = %+v, want the restored ask first, then the one issue event, the last, at the answer's sequence %d", events, written.LastSeq)
	}
	status := issues[0]
	if status.Seq <= closed.LastSeq+1 || status.Seq != written.LastSeq || !status.DaemonActor || status.Status != "todo" || status.Requester != "" {
		t.Fatalf("the write's status event = %+v, want the daemon's todo at %d, past the event after the reading %d, naming no asker", status, written.LastSeq, closed.LastSeq)
	}
	seen := &factCollector{}
	for i, event := range events {
		if event.fact != nil {
			applyOwnWriteFact(t, pool, fmt.Sprintf("reopen-%d", i), event.fact, seen)
		}
	}
	var took []intake.DispatchIssue
	for _, fact := range seen.facts {
		if issue, ok := fact.(intake.DispatchIssue); ok {
			took = append(took, issue)
		}
	}
	if len(took) != 1 || took[0].Requester != claim.RoleController || took[0].StatusMoveSeq != took[0].Seq || took[0].Seq != written.LastSeq {
		t.Fatalf("the issue facts the handlers were given = %+v, want the write's event with the controller's asker and its move", took)
	}
	if left := ownWriteRowsIn(t, pool, issue); len(left) != 0 {
		t.Fatalf("the rows of %s after the write's event = %q, want none", issue, left)
	}

	again, err := client.SetStatusAtKeyed(ctx, closed, "todo", key)
	if err != nil || again.LastSeq != written.LastSeq {
		t.Fatalf("the same request again under its key = %+v, %v; want the first answer, at %d", again, err, written.LastSeq)
	}
	if after := loggedEventsAfter(t, client, issue, written.LastSeq); len(after) != 0 {
		t.Fatalf("the events after the request under its key again = %+v, want none", after)
	}
	conn, err := pgx.Connect(ctx, board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	aged, err := conn.Exec(ctx, `update request_keys set created_at = now() - interval '25 hours'
		where login = $1 and idempotency_key = $2 and committed_at is not null`, scratchBrokerOperator, key)
	if err != nil || aged.RowsAffected() != 1 {
		t.Fatalf("age the signed daemon's committed status key = %v, %v, want one row", aged, err)
	}
	_, err = client.SetStatusAtKeyed(ctx, closed, "todo", key)
	var expired *dispatch.Error
	if !errors.As(err, &expired) || expired.Code != "ISSUE_CHANGED" || !expired.Echoed || expired.Replayed || dispatch.VerdictOf(err) != dispatch.Refused {
		t.Fatalf("the expired key at the stale reading = %#v; want a fresh ISSUE_CHANGED that names its key back", err)
	}
	if after := loggedEventsAfter(t, client, issue, written.LastSeq); len(after) != 0 {
		t.Fatalf("the expired request added events after the original write: %+v", after)
	}

	_, err = client.SetStatusAtKeyed(ctx, closed, "todo", key+"-fresh")
	var refusal *dispatch.Error
	if !errors.As(err, &refusal) || refusal.Code != "ISSUE_CHANGED" || !refusal.Echoed || refusal.Replayed || dispatch.VerdictOf(err) != dispatch.Refused {
		t.Fatalf("a fresh key at the stale reading = %#v; want ISSUE_CHANGED, naming its key back, not replayed, refused", err)
	}
}

func TestAHandOverAfterACommentTakesNoStaleAskerAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	baseURL, _ := startScratchDispatch(t)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := createScratchDispatchIssue(t, baseURL)
	dispatchCallAs(t, baseURL, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "in_progress", "labels": []string{"repo:x"}}, nil, asPerson)
	client := dispatch.New(baseURL, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil))
	ctx := context.Background()
	seedClosedTreeOf(t, pool, records, issue)

	stale, err := client.IssueRow(ctx, issue)
	if err != nil {
		t.Fatalf("read %s: %v", issue, err)
	}
	recordOwnWriteIn(t, pool, record.OwnWriteAsker{Issue: issue, ReadingSeq: stale.LastSeq, Status: "todo", Requester: claim.RoleController,
		Operation: "legion:set_status:" + issue + ":did-not-land"})
	dispatchCallAs(t, baseURL, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "Hand it to Legion."}, nil, asPerson)

	now := time.Now().UTC()
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, record.HandOverStatusWrite("todo", "in_progress", "LEGION-900", 2), now))
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: client, now: func() time.Time { return now }, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the hand-over: %v", err)
	}
	handed, err := client.IssueRow(ctx, issue)
	if err != nil || handed.Status != "todo" || !handed.HandedOver || handed.LastSeq != stale.LastSeq+2 {
		t.Fatalf("the handed-over issue = %+v, %v; want todo, handed over, at %d", handed, err, stale.LastSeq+2)
	}
	wantRows := []string{fmt.Sprintf(`(%d,todo,controller,"")`, stale.LastSeq), fmt.Sprintf(`(%d,todo,"","")`, stale.LastSeq+1)}
	if got := ownWriteRowsIn(t, pool, issue); !slices.Equal(got, wantRows) {
		t.Fatalf("the rows of %s after the hand-over = %q, want the stale controller's and the hand-over's own, %q", issue, got, wantRows)
	}
	events := loggedEventsAfter(t, client, issue, stale.LastSeq)
	if len(events) != 2 || events[0].seq != stale.LastSeq+1 || events[0].kind != "comment.created" || events[1].seq != stale.LastSeq+2 {
		t.Fatalf("the events after the stale reading = %+v, want the person's comment and then the hand-over's event", events)
	}
	if _, isIssue := events[0].fact.(intake.DispatchIssue); isIssue {
		t.Fatalf("the comment decoded to an issue fact %+v, want none", events[0].fact)
	}
	handOver, ok := events[1].fact.(intake.DispatchIssue)
	if !ok || !handOver.DaemonActor || handOver.Status != "todo" || handOver.Requester != "" {
		t.Fatalf("the hand-over's event decoded to %+v, want the daemon's todo naming no asker", events[1].fact)
	}

	view := &factCollector{}
	applyOwnWriteFact(t, pool, "plain-view", intake.ObservedIssue(handed), view)
	if got := ownWriteRowsIn(t, pool, issue); !slices.Equal(got, wantRows) {
		t.Fatalf("the rows after a plain view = %q, want them as they stood, %q", got, wantRows)
	}
	mirror, seen := blockers.NewMirror(records, "LEGION"), &factCollector{}
	before := appliedSeqIn(t, pool, issue)
	if events[0].fact != nil {
		applyOwnWriteFact(t, pool, "comment", events[0].fact, mirror, seen)
	}
	if applied := appliedSeqIn(t, pool, issue); applied != before || applied >= stale.LastSeq {
		t.Fatalf("the applied sequence of %s after the comment = %d (it was %d), want it unmoved and below the stale row at %d", issue, applied, before, stale.LastSeq)
	}
	if got := ownWriteRowsIn(t, pool, issue); !slices.Equal(got, wantRows) {
		t.Fatalf("the rows after the comment = %q, want them as they stood, %q", got, wantRows)
	}
	if _, err := intake.ApplyFact(ctx, pool, "dispatch", "hand-over-before-the-log", handOver, mirror, seen); !waitsForAnEarlierWrite(err) {
		t.Fatalf("the hand-over's event before the log settled the controller's row = %v, want a Waiting RetryLater", err)
	}
	if got := ownWriteRowsIn(t, pool, issue); !slices.Equal(got, wantRows) {
		t.Fatalf("the rows after the hand-over's event waited = %q, want them as they stood, %q", got, wantRows)
	}
	if err := intake.SettleOwnWrites(ctx, pool, issue, stale.LastSeq, issueFactsOf(events), events[len(events)-1].seq); err != nil {
		t.Fatalf("settle the rows of %s from its event log: %v", issue, err)
	}
	if got, want := ownWriteRowsIn(t, pool, issue), wantRows[1:]; !slices.Equal(got, want) {
		t.Fatalf("the rows after the log settled them = %q, want only the hand-over's own, %q", got, want)
	}
	applyOwnWriteFact(t, pool, "hand-over", handOver, mirror, seen)
	got := seen.facts[len(seen.facts)-1].(intake.DispatchIssue)
	if got.Requester != "" || got.PersonActor != "" || got.StatusMoveSeq != 0 {
		t.Fatalf("the hand-over's event reached the handlers as %+v, want no asker of the stale controller's write", got)
	}
	if left := ownWriteRowsIn(t, pool, issue); len(left) != 0 {
		t.Fatalf("the rows after the hand-over's event = %q, want none", left)
	}

	release := isolatedOutboxPool(t)
	recordOwnWriteIn(t, release, record.OwnWriteAsker{Issue: issue, ReadingSeq: stale.LastSeq, Status: "todo", Requester: claim.RoleController,
		Operation: "legion:set_status:" + issue + ":did-not-land"})
	control := &factCollector{}
	applyOwnWriteFact(t, release, "hand-over-with-no-row", handOver, control)
	if took := control.facts[0].(intake.DispatchIssue); took.Requester != claim.RoleController {
		t.Fatalf("with no row of the hand-over's own, its event reached the handlers as %+v; the negative control wants the stale controller's asker", took)
	}
}

func waitsForAnEarlierWrite(err error) bool {
	var later *intake.RetryLater
	return errors.As(err, &later) && later.Waiting
}

func seedClosedTreeOf(t *testing.T, pool *store.Pool, records record.Store, issue string) {
	t.Helper()
	const root = "LEGION-900"
	until := time.Now().UTC()
	parent := root
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := recordtest.SeedAt(ctx, tx, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
			Project: "LEGION", Title: root, Phase: phase.Done, Generation: 2, Status: "done", LingerUntil: &until}, phase.Done); err != nil {
			return err
		}
		if _, err := recordtest.SeedAt(ctx, tx, records, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
			Project: "LEGION", Title: issue, Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress"}, phase.Implementing); err != nil {
			return err
		}
		return records.PutHandover(ctx, tx, record.Handover{Issue: issue, Tree: root, Generation: 2})
	}); err != nil {
		t.Fatalf("seed the closed tree of %s: %v", issue, err)
	}
}

type fencingDispatch struct{ *outboxDispatch }

func (d fencingDispatch) PostComment(ctx context.Context, key, body, idempotencyKey string) error {
	d.issue.LastSeq++
	return d.outboxDispatch.PostComment(ctx, key, body, idempotencyKey)
}

func TestAnOutboxWriteFencesAnUnsettledWriteAtItsReading(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const issue = "LEGION-910"
	seedClosedTreeOf(t, pool, records, issue)
	fake := &outboxDispatch{issue: dispatch.Issue{Key: issue, Status: "in_progress", LastSeq: 7}}
	controller := record.OwnWriteAsker{Issue: issue, ReadingSeq: 7, Status: "todo", Requester: claim.RoleController, Operation: "legion:set_status:" + issue + ":unsettled"}
	recordOwnWriteIn(t, pool, controller)
	var during []string
	fake.handOverHook = func() error {
		during = ownWriteRowsIn(t, pool, issue)
		return nil
	}
	now := time.Now().UTC()
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, record.HandOverStatusWrite("todo", "in_progress", "LEGION-900", 2), now))
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: fencingDispatch{fake}, now: func() time.Time { return now }, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the hand-over: %v", err)
	}
	if len(fake.handOvers) != 0 || len(fake.messages) != 1 || fake.messages[0] != controller.Fence() {
		t.Fatalf("the first attempt handed over %v and posted %q, want nothing handed over and the controller's write's fence, %q", fake.handOvers, fake.messages, controller.Fence())
	}
	if got := ownWriteRowsIn(t, pool, issue); !slices.Equal(got, []string{`(7,todo,controller,"")`}) {
		t.Fatalf("the rows after the fence = %q, want the controller's as it stood", got)
	}
	if _, err := pool.Exec(context.Background(), `update outbox set next_at = $2 where issue = $1`, issue, now); err != nil {
		t.Fatalf("make the hand-over due again: %v", err)
	}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the hand-over again: %v", err)
	}
	if len(fake.handOvers) != 1 {
		t.Fatalf("the hand-overs after the second attempt = %v, want one", fake.handOvers)
	}
	if want := []string{`(7,todo,controller,"")`, `(8,todo,"","")`}; !slices.Equal(during, want) {
		t.Fatalf("the rows while the hand-over went = %q, want the controller's and the hand-over's own past the fence, %q", during, want)
	}
}

func TestTheOutboxFenceRejectsAStaleStatusWriteAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	base, token := startScratchDispatch(t)
	issue := createScratchDispatchIssue(t, base)
	setDispatchStatus(t, base, issue, "in_progress")
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	seedClosedTreeOf(t, pool, records, issue)
	requests := &requestLog{base: signedScratchDaemonTransport(t, "LEGION", nil)}
	client := dispatch.New(base, api.DaemonAPIVersion(), requests)
	reading, err := client.IssueRow(t.Context(), issue)
	if err != nil {
		t.Fatal(err)
	}
	held := record.OwnWriteAsker{Issue: issue, ReadingSeq: reading.LastSeq, Status: "todo", Requester: claim.RoleController,
		Operation: "legion:set_status:" + issue + ":unsettled"}
	recordOwnWriteIn(t, pool, held)
	now := time.Now().UTC()
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, record.HandOverStatusWrite("todo", "in_progress", "LEGION-900", 2), now))
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: client, now: func() time.Time { return now }, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	fenced, err := client.IssueRow(t.Context(), issue)
	if err != nil || fenced.Status != reading.Status || fenced.LastSeq != reading.LastSeq+1 {
		t.Fatalf("the issue after the outbox fence = %+v, %v, want %s at %d", fenced, err, reading.Status, reading.LastSeq+1)
	}
	if _, err := client.SetStatusAtKeyed(t.Context(), reading, "todo", "stale-after-row-fence"); err == nil {
		t.Fatal("the status read before the row fence still wrote after it")
	} else {
		var refusal *dispatch.Error
		if !errors.As(err, &refusal) || refusal.Code != "ISSUE_CHANGED" {
			t.Fatalf("stale row-fence write = %v, want ISSUE_CHANGED", err)
		}
	}
	var markers []postEvent
	for _, event := range postEvents(t, base, token, issue) {
		if event.Type == "comment.created" && event.Payload.Body == held.Fence() {
			markers = append(markers, event)
		}
	}
	if len(markers) != 1 || markers[0].Actor.Kind != "session" || markers[0].Actor.ID != dispatch.DaemonSession(issue) {
		t.Fatalf("the outbox fence events = %+v, want one comment by the daemon", markers)
	}
	comment := http.MethodPost + " /api/v1/issues/" + issue + "/comments"
	if posts := sentPosts(t, requests); !slices.Equal(posts, []string{comment}) {
		t.Fatalf("the outbox fence posted %q, want only the ordinary comment", posts)
	}
	if keys := requests.commentKeys(); !slices.Equal(keys, []string{""}) {
		t.Fatalf("the outbox fence's keys = %q, want one request with no Idempotency-Key", keys)
	}
}

const ownWriteWaitLine = "waits for the daemon's status write of it at sequence"

func TestAPersonsStopMadeWhileTheDaemonWasDownAppliesAfterTheBootOverAnOwnWriteThatNeverLanded(t *testing.T) {
	t.Parallel()
	for _, unlanded := range []bool{false, true} {
		name := "with no status write of the daemon's own"
		if unlanded {
			name = "after a status write of the daemon's own never landed"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPersonHandoverRig(t, 1)
			r.boot()
			root := r.create(asSession, "Ledger export retries", map[string]any{"labels": []string{"legion"}})
			r.admit(root.Key)
			r.d.stop()
			rebindHeldPorts(t, &r.cfg)
			reading := r.issue(root.Key).LastSeq
			if unlanded {
				recordOwnWriteIn(t, r.pool, record.OwnWriteAsker{Issue: root.Key, ReadingSeq: reading, Status: "backlog", Requester: claim.RoleController,
					Operation: "legion:set_status:" + root.Key + ":never-landed"})
			}
			r.comment(root.Key, "Hold this until the ledger freeze ends.")
			moved := r.setStatus(root.Key, "backlog")
			if moved.LastSeq != reading+2 {
				t.Fatalf("the person's backlog of %s is at sequence %d, want %d: the comment and then the move after the reading at %d", root.Key, moved.LastSeq, reading+2, reading)
			}
			r.boot()
			stopped := testwait.Holds(testwait.Bounded(t, 60*time.Second, 30*time.Second), 50*time.Millisecond, func() bool {
				return r.record(root.Key).StoppedBy == root.Key
			})
			if !stopped {
				t.Fatalf("the record of %s after the boot is stopped by %q, want %s: the person's backlog at sequence %d did not apply; the own writes %q; %d log lines wait for the daemon's status write",
					root.Key, r.record(root.Key).StoppedBy, root.Key, moved.LastSeq, ownWriteRowsIn(t, r.pool, root.Key), strings.Count(r.logs.String(), ownWriteWaitLine))
			}
			if left := ownWriteRowsIn(t, r.pool, root.Key); len(left) != 0 {
				t.Fatalf("the own writes of %s after its stop applied = %q, want none", root.Key, left)
			}
		})
	}
}

func TestAPersonsStopMadeWhileTheDaemonRunsAppliesOverAnOwnWriteThatNeverLanded(t *testing.T) {
	t.Parallel()
	personsMoveWhileTheDaemonRunsOverAnOwnWriteThatNeverLanded(t, "backlog", func(issue record.Issue) bool {
		return issue.StoppedBy == issue.Key
	})
}

func TestAPersonsDoneMadeWhileTheDaemonRunsAppliesOverAnOwnWriteThatNeverLanded(t *testing.T) {
	t.Parallel()
	personsMoveWhileTheDaemonRunsOverAnOwnWriteThatNeverLanded(t, record.DoneStatus, func(issue record.Issue) bool {
		return issue.Status == record.DoneStatus
	})
}

func personsMoveWhileTheDaemonRunsOverAnOwnWriteThatNeverLanded(t *testing.T, status string, applied func(record.Issue) bool) {
	for _, unlanded := range []bool{false, true} {
		name := "with no status write of the daemon's own"
		if unlanded {
			name = "after a status write of the daemon's own never landed"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPersonHandoverRig(t, 1)
			r.boot()
			root := r.create(asSession, "Ledger export retries", map[string]any{"labels": []string{"legion"}})
			r.admit(root.Key)
			testwait.Eventually(t, "Dispatch to log the launch and the registration of the architect of "+root.Key, func() bool {
				logged := map[string]bool{}
				for _, event := range r.issueEvents(root.Key) {
					logged[event.Type] = true
				}
				return logged["workflow.task.changed"] && logged["issue.role_holders_changed"]
			})
			reading := r.issue(root.Key).LastSeq
			if unlanded {
				recordOwnWriteIn(t, r.pool, record.OwnWriteAsker{Issue: root.Key, ReadingSeq: reading, Status: "backlog", Requester: claim.RoleController,
					Operation: "legion:set_status:" + root.Key + ":never-landed"})
			}
			r.comment(root.Key, "Hold this until the ledger freeze ends.")
			moved := r.setStatus(root.Key, status)
			if moved.LastSeq < reading+2 {
				t.Fatalf("the person's %s of %s is at sequence %d, want %d or later: the comment and then the move after the reading at %d", status, root.Key, moved.LastSeq, reading+2, reading)
			}
			done := testwait.Holds(testwait.Bounded(t, 60*time.Second, 30*time.Second), 50*time.Millisecond, func() bool {
				return applied(r.record(root.Key))
			})
			if !done {
				held := r.record(root.Key)
				t.Fatalf("the record of %s while the daemon runs is at %s, stopped by %q: the person's %s at sequence %d did not apply; the own writes %q; %d log lines wait for the daemon's status write",
					root.Key, held.Status, held.StoppedBy, status, moved.LastSeq, ownWriteRowsIn(t, r.pool, root.Key), strings.Count(r.logs.String(), ownWriteWaitLine))
			}
		})
	}
}

func TestExpiredStatusKeyKeepsAnUnsettledRequestersIdentity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		committed bool
	}{
		{name: "lost_success", committed: true},
		{name: "lost_refusal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			board := startScratchDispatchOn(t, scratchDispatchOptions{})
			pool := isolatedOutboxPool(t)
			issue := createScratchDispatchIssue(t, board.base)
			setDispatchStatus(t, board.base, issue, "done")
			client := dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil))
			reading, err := client.IssueRow(ctx, issue)
			if err != nil || reading.Status != "done" || reading.LastSeq == 0 {
				t.Fatalf("read closed issue: %+v, %v", reading, err)
			}
			if !tc.committed {
				dispatchCall(t, board.base, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
					map[string]string{"body": "This write overtakes the earlier status reading."}, nil)
			}

			const person = "smoke"
			row := record.OutboxRow{Issue: issue, ID: 816}
			const operation = "legion:outbox:816"
			runner := &outbox{pool: pool, records: record.NewStore(), log: quietLogger()}
			lost := errors.New("the caller lost the first Dispatch response")
			var original dispatch.Issue
			var originalErr error
			err = runner.ownWrite(ctx, row, reading, "todo", person, dispatch.Unlanded, func(asker record.OwnWriteAsker) error {
				if asker.Operation != operation || asker.Person != person || asker.Requester != record.RequesterPerson || asker.ReadingSeq != reading.LastSeq {
					t.Fatalf("original request = %+v", asker)
				}
				original, originalErr = client.SetStatusAtKeyed(ctx, reading, "todo", asker.Operation)
				return lost
			})
			if !errors.Is(err, lost) {
				t.Fatalf("first write returned %v, want the lost response", err)
			}
			status := http.StatusConflict
			if tc.committed {
				status = http.StatusOK
				if originalErr != nil || original.Status != "todo" || original.LastSeq <= reading.LastSeq {
					t.Fatalf("lost success was not a real committed todo: %+v, %v", original, originalErr)
				}
			} else {
				assertRequestReplayFreshConflict(t, originalErr)
			}
			assertRequestReplayAsker(t, pool, issue, reading.LastSeq, operation, person)

			conn, err := pgx.Connect(ctx, board.database)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(ctx)
			aged, err := conn.Exec(ctx, `update request_keys set created_at = now() - interval '25 hours'
				where login = $1 and idempotency_key = $2 and status = $3 and (committed_at is not null) = $4`,
				scratchBrokerOperator, operation, status, tc.committed)
			if err != nil || aged.RowsAffected() != 1 {
				t.Fatalf("age the first HTTP answer: %v (%v), want exactly one row for status %d", aged, err, status)
			}
			err = runner.ownWrite(ctx, row, reading, "todo", person, dispatch.Unlanded, func(asker record.OwnWriteAsker) error {
				if asker.Operation != operation || asker.Person != person || asker.Requester != record.RequesterPerson || asker.ReadingSeq != reading.LastSeq {
					t.Fatalf("retry changed the unsettled request: %+v", asker)
				}
				_, err := client.SetStatusAtKeyed(ctx, reading, "todo", asker.Operation)
				return err
			})
			assertRequestReplayFreshConflict(t, err)
			assertRequestReplayAsker(t, pool, issue, reading.LastSeq, operation, person)

			standing, err := client.IssueRow(ctx, issue)
			if err != nil {
				t.Fatal(err)
			}
			events := issueFactsOf(loggedEventsAfter(t, client, issue, reading.LastSeq))
			if tc.committed {
				if len(events) != 1 || events[0].Seq != original.LastSeq || !events[0].DaemonActor || events[0].Requester != "" ||
					standing.LastSeq != original.LastSeq || standing.Status != "todo" {
					t.Fatalf("retry changed the original status event: %+v, issue %+v", events, standing)
				}
				seen := &factCollector{}
				applyOwnWriteFact(t, pool, "request-replay-original-todo", events[0], seen)
				if len(seen.facts) != 1 {
					t.Fatalf("applied original event %d times, want once", len(seen.facts))
				}
				moved := seen.facts[0].(intake.DispatchIssue)
				if moved.Requester != record.RequesterPerson || moved.PersonActor != person || moved.StatusMoveSeq != original.LastSeq {
					t.Fatalf("committed todo lost its original requester: %+v", moved)
				}
			} else {
				if len(events) != 0 || standing.Status != "done" || standing.LastSeq != reading.LastSeq+1 {
					t.Fatalf("refused status write left a move: %+v, issue %+v", events, standing)
				}
				if err := intake.SettleOwnWrites(ctx, pool, issue, reading.LastSeq, events, standing.LastSeq); err != nil {
					t.Fatal(err)
				}
			}
			if left := ownWriteRowsIn(t, pool, issue); len(left) != 0 {
				t.Fatalf("examining the original event log left status writers %v", left)
			}
			const freshOperation = "request-replay-fresh-status"
			freshStatus := "todo"
			if tc.committed {
				freshStatus = "backlog"
			}
			code, body := dispatchAnswerWith(t, board.base, http.MethodPatch, "/api/v1/issues/"+issue,
				map[string]any{"status": freshStatus, "expected_sequence": standing.LastSeq}, func(req *http.Request) {
					signedInAsThePerson(req)
					req.Header.Set("Idempotency-Key", freshOperation)
				})
			if code != http.StatusOK {
				t.Fatalf("fresh request at sequence %d: HTTP %d %s", standing.LastSeq, code, body)
			}
			fresh := issueFactsOf(loggedEventsAfter(t, client, issue, standing.LastSeq))
			if len(fresh) != 1 || fresh[0].Status != freshStatus || fresh[0].PersonActor != person || fresh[0].DaemonActor {
				t.Fatalf("fresh person's move was not independently attributed: %+v", fresh)
			}
		})
	}
}

func assertRequestReplayFreshConflict(t *testing.T, err error) {
	t.Helper()
	var refusal *dispatch.Error
	if !errors.As(err, &refusal) || refusal.Status != http.StatusConflict || refusal.Code != "ISSUE_CHANGED" ||
		!refusal.Echoed || refusal.Replayed || dispatch.VerdictOf(err) != dispatch.Refused {
		t.Fatalf("status request returned %v, want a fresh keyed 409 ISSUE_CHANGED", err)
	}
}

func assertRequestReplayAsker(t *testing.T, pool *store.Pool, issue string, seq int64, operation, person string) {
	t.Helper()
	var gotOperation, gotPerson, requester string
	var landed int64
	err := pool.QueryRow(t.Context(), `select operation, requester, person, landed_seq from own_write_askers
		where issue = $1 and reading_seq = $2`, issue, seq).Scan(&gotOperation, &requester, &gotPerson, &landed)
	if err != nil || gotOperation != operation || requester != string(record.RequesterPerson) || gotPerson != person || landed != 0 {
		t.Fatalf("original pending request at %d = %q / %q / %q, landed at %d (%v), want %q / %q / %q still pending",
			seq, gotOperation, requester, gotPerson, landed, err, operation, record.RequesterPerson, person)
	}
}
