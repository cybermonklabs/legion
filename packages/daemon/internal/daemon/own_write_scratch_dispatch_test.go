package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// loggedEvent is one event of an issue's Dispatch event log, as Dispatch serves it
// (dispatch.Client.EventsAfter): its sequence as the daemon's catch-up reads it (decodeEventLog),
// its type, and the fact the Dispatch consumer decodes it to (intake.DecodeDispatchEvent), nil for
// an event the consumer applies nothing of. An issue event's fact is the issue fact the catch-up
// reads. The catch-up keeps neither the type of an event nor the payload of any other event, so
// both are read here, for a test that names an event by its type or delivers it as the consumer
// does.
type loggedEvent struct {
	seq  int64
	kind string
	fact intake.Fact
}

// loggedEventsAfter is every event of key's Dispatch event log after seq, oldest first.
func loggedEventsAfter(t *testing.T, client *dispatch.HTTPClient, key string, after int64) []loggedEvent {
	t.Helper()
	raw, err := client.EventsAfter(context.Background(), key, after)
	if err != nil {
		t.Fatalf("read the events of %s after %d: %v", key, after, err)
	}
	project := claim.ProjectOfKey(key)
	entries, err := decodeEventLog(project, key, raw)
	if err != nil {
		t.Fatalf("decode the events of %s after %d: %v", key, after, err)
	}
	events := make([]loggedEvent, len(entries))
	for i, entry := range entries {
		var head struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw[i], &head); err != nil {
			t.Fatalf("read the type of the event %d of %s: %v", entry.seq, key, err)
		}
		events[i] = loggedEvent{seq: entry.seq, kind: head.Type}
		if entry.issue != nil {
			events[i].fact = *entry.issue
			continue
		}
		fact, _, err := intake.DecodeDispatchEvent(project, key, raw[i])
		if err != nil {
			t.Fatalf("decode the event %d of %s (%s) as the consumer does: %v", entry.seq, key, head.Type, err)
		}
		events[i].fact = fact
	}
	return events
}

// applyOwnWriteFact applies fact through intake.ApplyFact under id, to handlers.
func applyOwnWriteFact(t *testing.T, pool *store.Pool, id string, fact intake.Fact, handlers ...intake.Handler) {
	t.Helper()
	if _, err := intake.ApplyFact(context.Background(), pool, "dispatch", id, fact, handlers...); err != nil {
		t.Fatalf("apply %s (%T): %v", id, fact, err)
	}
}

// recordOwnWriteIn records write as its writer records it before its Dispatch write
// (record.Store.RecordOwnWriteAsker), and fails the test unless it was recorded.
func recordOwnWriteIn(t *testing.T, pool *store.Pool, write record.OwnWriteAsker) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		_, recorded, err := record.NewStore().RecordOwnWriteAsker(ctx, tx, write)
		if err == nil && !recorded {
			err = fmt.Errorf("a row stands at sequence %d of %s", write.ReadingSeq, write.Issue)
		}
		return err
	}); err != nil {
		t.Fatalf("record the write %+v: %v", write, err)
	}
}

// ownWriteRowsIn is each row of the daemon's fenced status writes of issue the store holds, by its
// reading, as its reading, status, requester and person.
func ownWriteRowsIn(t *testing.T, pool *store.Pool, issue string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select row(reading_seq, status, requester, person)::text from own_write_askers where issue = $1 order by reading_seq`, issue)
	if err != nil {
		t.Fatalf("read the rows of %s: %v", issue, err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the rows of %s: %v", issue, err)
	}
	return held
}

// appliedSeqIn is the sequence of the newest issue fact of issue the daemon applied
// (record.Store.DispatchIssueApplied).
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

// issueFactsOf is each issue fact among events, with its sequence.
func issueFactsOf(events []loggedEvent) []intake.DispatchIssue {
	var issues []intake.DispatchIssue
	for _, event := range events {
		if issue, ok := event.fact.(intake.DispatchIssue); ok {
			issues = append(issues, issue)
		}
	}
	return issues
}

// A route's status write, made against the real Dispatch as the daemon makes it, under the key it
// recorded with its asker before the write (dispatch.HTTPClient.SetStatusAtKeyed). The write reopens
// a closed issue whose close withdrew an open ask: Dispatch appends the write's events right after
// the reading, contiguous, the ask it restores first and the status event after it, the one issue
// event among them and the last of them, at the sequence its answer names. So the write's event is
// not the event after its reading, and the daemon's rule takes no such sequence: decoded as the
// consumer decodes it and applied through the fact path, that event takes the controller's asker
// and its move from the newest row below it, the route's own, and takes the row; no other event of
// the write takes anything. Dispatch's keyed layer answers the same request under the same key with
// the write's own answer and appends nothing, and a fresh key at the stale reading is refused
// ISSUE_CHANGED, naming the key back, not replayed: a verdict of that request alone.
func TestARouteWritesEventTakesItsAskerAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	baseURL, token := startScratchDispatch(t)
	pool := isolatedOutboxPool(t)
	issue := createScratchDispatchIssue(t, baseURL)
	dispatchCallAs(t, baseURL, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which export keeps its header?"}, nil, asPerson)
	dispatchCallAs(t, baseURL, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "done"}, nil, asPerson)
	client := dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil))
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
	// The route keeps the sequence Dispatch answered on its row (api's landOwnWrite): the bound of
	// the write's events, which the decoded status event must lie within.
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
	_, err = client.SetStatusAtKeyed(ctx, closed, "todo", key+"-fresh")
	var refusal *dispatch.Error
	if !errors.As(err, &refusal) || refusal.Code != "ISSUE_CHANGED" || !refusal.Echoed || refusal.Replayed || dispatch.VerdictOf(err) != dispatch.Refused {
		t.Fatalf("a fresh key at the stale reading = %#v; want ISSUE_CHANGED, naming its key back, not replayed, refused", err)
	}
}

// A controller's write that did not land leaves its row at the reading it read, which its asker
// keeps. A person then comments on the issue, which moves its sequence and no status, and the
// outbox hands the issue to Legion at the sequence after the comment, against the real Dispatch: the
// outbox records the hand-over's own row, naming no asker, before its write. The event log then
// holds the comment, which no issue fact is, and the hand-over's issue event. A plain view applies
// nothing to the rows. Applied through the fact path as the consumer decodes them, the comment takes
// no row and moves no applied sequence of the issue, so the daemon's applied sequence does not stand
// past the stale row: the guard on it is not what keeps the hand-over from the controller's asker.
// Nothing under the fact lock can tell that the controller's write never landed, so the hand-over's
// event first waits (intake.PendingOwnWrite) and changes nothing. The event log settles the row
// (intake.SettleOwnWrites, as the daemon's catch-up runs it): its first issue fact past the
// controller's reading is the hand-over's, past the hand-over's own reading, so the controller's
// write never landed and its row goes. The hand-over's own row is then the newest row below its
// event, it names no asker, so the event takes none, and it takes that row. The negative control is
// the release before, which recorded no row for the outbox's write: the same event, decoded from the
// same log, then takes the stale controller's asker.
func TestAHandOverAfterACommentTakesNoStaleAskerAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	baseURL, token := startScratchDispatch(t)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := createScratchDispatchIssue(t, baseURL)
	dispatchCallAs(t, baseURL, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "in_progress", "labels": []string{"repo:x"}}, nil, asPerson)
	client := dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil))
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

// waitsForAnEarlierWrite says whether err is the Waiting RetryLater of a fact that would pass over
// the event of an earlier status write a caller asked for (intake.OwnWritePending.Wait).
func waitsForAnEarlierWrite(err error) bool {
	var later *intake.RetryLater
	return errors.As(err, &later) && later.Waiting
}

// seedClosedTreeOf records issue's closed tree, as the record holds it once its root's linger ended
// with the root done, and the hand-over fence of issue, as handover_scratch_dispatch_test.go does.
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

// fencingDispatch is the outbox's stand-in Dispatch, whose message post is an event of the issue,
// so it moves the issue's sequence as Dispatch does.
type fencingDispatch struct{ *outboxDispatch }

func (d fencingDispatch) PostMessage(ctx context.Context, key, body, idempotencyKey string) error {
	d.issue.LastSeq++
	return d.outboxDispatch.PostMessage(ctx, key, body, idempotencyKey)
}

// An outbox hand-over due at a reading where another write's row stands — a controller's write
// that did not settle — sends nothing at that reading and never writes over that row: it posts the
// row's fence (record.OwnWriteAsker.Fence), after which that write has landed or never will, and
// the row runs again. Its next attempt reads the issue past the fence, records its own row there,
// naming no asker, before its write, and hands the issue over. The controller's row stands, for the
// issue's next event past its reading to take.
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

// The boot can read a committed write from a previous daemon before the event is published.
// It must recover the requester from the pending write, not invent a person.
func TestABootListingKeepsTheAskerOfAnUnpublishedCommittedWrite(t *testing.T) {
	t.Parallel()
	d := newMNWDispatch(t)
	dispatchCall(t, d.server.base, http.MethodPut, "/api/v1/projects/"+mnwProject+"/default-repository",
		map[string]string{"repo": liveRepo}, nil)
	closedSeq := d.patch(mnwRoot, map[string]any{"status": "done", "labels": []string{"legion"}})
	client := dispatch.New(d.server.base, api.DaemonAPIVersion(), dispatch.BearerTransport(d.server.token, nil))
	r := newMNWRig(t, client, "")
	r.transact(func(ctx context.Context, tx pgx.Tx) error {
		if _, err := recordtest.SeedAt(ctx, tx, r.records, mnwIssue(mnwRoot, mnwRoot, nil, phase.Done, "done", closedSeq), phase.Done); err != nil {
			return err
		}
		_, err := r.records.PutMergeSnapshot(ctx, tx, mnwRoot, record.Merge{Number: 42, Head: strings.Repeat("1", 40),
			SHA: strings.Repeat("2", 40), Base: "main", Repo: liveRepo, MergedAt: r.clock().Add(-time.Hour)})
		return err
	})
	r.gate(mnwRoot)
	write := record.OwnWriteAsker{Issue: mnwRoot, ReadingSeq: closedSeq, Status: "todo",
		Requester: claim.RoleController, Operation: "legion:set_status:" + mnwRoot + ":before-restart"}
	recordOwnWriteIn(t, r.pool, write)
	written, err := client.SetStatusAtKeyed(r.ctx, dispatch.Issue{Key: mnwRoot, LastSeq: closedSeq}, write.Status, write.Operation)
	if err == nil {
		err = store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return r.records.LandOwnWriteAsker(ctx, tx, write, written.LastSeq)
		})
	}
	if err != nil || written.Status != "todo" || written.LastSeq <= closedSeq {
		t.Fatalf("Dispatch after the controller's write = %+v, %v, want a committed todo past %d", written, err, closedSeq)
	}
	var requester string
	var landed int64
	if err := r.pool.QueryRow(r.ctx, `select requester, landed_seq from own_write_askers where issue = $1 and reading_seq = $2`,
		mnwRoot, closedSeq).Scan(&requester, &landed); err != nil || requester != string(claim.RoleController) || landed != written.LastSeq {
		t.Fatalf("the pending write = requester %q, landed %d, %v; want controller at %d", requester, landed, err, written.LastSeq)
	}
	if held := r.issue(mnwRoot); held.LastDispatchSeq != closedSeq || held.Phase != phase.Done {
		t.Fatalf("the record before the restart = %+v, want it still closed at %d", held, closedSeq)
	}
	events := issueFactsOf(loggedEventsAfter(t, client, mnwRoot, closedSeq))
	if len(events) != 1 || events[0].Seq != written.LastSeq || !events[0].DaemonActor || events[0].Requester != "" {
		t.Fatalf("the committed write's real event = %+v, want one daemon todo naming no asker", events)
	}

	// Rebuild the workflow with the same database and without the previous writer.
	engine := workflow.New(r.records, workflow.Config{Project: mnwProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Clock: r.clock}, quietLogger(), workflowtest.Core)
	admission := admit.New(r.records, engine, 4, mnwProject, quietLogger())
	admission.UseClock(r.clock)
	handlers := []intake.Handler{blockers.NewMirror(r.records, mnwProject), engine, admission}
	consumers, err := intake.OpenConsumers(r.ctx, workflowJetStream(t, workflowNATS(t)), r.pool, intake.ConsumerSpec{
		Project: mnwProject, Repositories: []ghrepo.Repository{ghrepo.MustParse(liveRepo)},
		AckWait: time.Second, NakDelay: time.Millisecond, Logger: quietLogger(),
		ReadDispatchEvent: client.IssueEvent, ReadDispatchProjectEvent: client.ProjectEvent,
	})
	if err != nil {
		t.Fatal(err)
	}
	target, err := consumers.DispatchTarget(r.ctx)
	if err != nil || target != 0 {
		t.Fatalf("the broker target before listing = %d, %v, want idle: the write's publication is held", target, err)
	}
	w := &workflowRuntime{pool: r.pool, records: r.records, engine: engine, admission: admission, handlers: handlers,
		dispatch: client, dispatchProject: mnwProject, consumers: consumers, repositories: newRepositories(mnwProject, ghrepo.Renames{}),
		gatedSteps: config.DesignGateRootIssues.Steps(), bootID: "own-write-restarted", log: quietLogger()}
	if err := w.reconcile(r.ctx); err != nil {
		t.Fatalf("boot reconcile over the committed todo: %v", err)
	}
	assertController := func(when string) []record.Defect {
		t.Helper()
		var requests []record.Defect
		r.read(func(ctx context.Context, tx pgx.Tx) error {
			var err error
			requests, err = r.records.OpenDefects(ctx, tx, mnwRoot)
			return err
		})
		if len(requests) != 1 || requests[0].Kind != record.DefectKindRequest || requests[0].Role != claim.RoleController || requests[0].Person != "" {
			t.Errorf("%s: requests = %+v, want exactly the controller's request and no fabricated person", when, requests)
		}
		return requests
	}
	assertController("after the boot listing, before publication")
	applyOwnWriteFact(t, r.pool, "unpublished-controller-echo", events[0], handlers...)
	requests := assertController("after the delayed real echo")
	if len(requests) != 1 {
		t.FailNow()
	}
	architect, err := claim.NewToken(mnwToken, mnwRoot, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	seedSessionClaim(t, r.pool, string(architect), mnwToken, mnwRoot, mnwRoot, "ses-own-write-owner")
	result, err := intake.ApplyFact(r.ctx, r.pool, "api", "withdraw-after-unpublished-write", intake.DefectWithdrawal{
		Issue: mnwRoot, Defect: requests[0].ID, By: architect, Reason: "pull request #42 already contains the requested work",
	}, handlers...)
	if err != nil || result.Refusal != nil || result.Defect == nil || result.Defect.State != intake.DefectWithdrawn {
		t.Fatalf("the owner's evidenced withdrawal = %+v, %v; want the controller's request withdrawn", result, err)
	}
}
