package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// routeAnswer is the daemon's answer to a request sendHeld sent.
type routeAnswer struct {
	status int
	body   []byte
	err    error
}

// refused requires the answer to be the daemon's refusal of what with status and code, and answers
// its text.
func (a routeAnswer) refused(t *testing.T, what string, status int, code string) string {
	t.Helper()
	if a.err != nil {
		t.Fatalf("%s: %v", what, a.err)
	}
	return refusedAs(t, what, a.status, a.body, status, code)
}

// sendHeld posts body to the daemon's path, as a plugin does, from a goroutine of its own and
// answers on the channel it returns once the daemon answers, so the test acts on Dispatch while
// the route waits at a held call (callHold). The request ends with testwait.Context, and a stop
// of the Dispatch process can happen inside it.
func sendHeld(t *testing.T, d *daemon, path string, body any) <-chan routeAnswer {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the request to %s: %v", path, err)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, d.base+path, bytes.NewReader(encoded))
	if err != nil {
		t.Fatalf("build the request to %s: %v", path, err)
	}
	request.Header.Set("Content-Type", "application/json")
	answered := make(chan routeAnswer, 1)
	go func() {
		response, err := (&http.Client{Transport: d.transport}).Do(request)
		if err != nil {
			answered <- routeAnswer{err: err}
			return
		}
		defer response.Body.Close()
		read, err := io.ReadAll(response.Body)
		answered <- routeAnswer{status: response.StatusCode, body: read, err: err}
	}()
	return answered
}

// heldAfterReads waits until the registration sendHeld sent is held after its Dispatch reads
// (reached), and fails t if it answered first. Its one bound is the request's own
// (testwait.Context, 30 s before the test binary's deadline): a registration never held answers
// that context's end, so the wait never races a second bound that ends at the same moment.
func heldAfterReads(t *testing.T, reached <-chan struct{}, answered <-chan routeAnswer) {
	t.Helper()
	select {
	case <-reached:
	case answer := <-answered:
		if errors.Is(answer.err, context.DeadlineExceeded) {
			t.Fatalf("the route did not reach its Dispatch read seam before the request deadline: %v", answer.err)
		}
		t.Fatalf("the route answered %d %s before it was held: %v", answer.status, answer.body, answer.err)
	}
}

// releasedAnswer waits for the answer of the registration sendHeld sent once the test released
// it, and returns it. Its one bound is the request's own (testwait.Context, 30 s before the test
// binary's deadline), so the wait never races a second bound that ends at the same moment.
func releasedAnswer(t *testing.T, answered <-chan routeAnswer) routeAnswer {
	t.Helper()
	answer := <-answered
	if errors.Is(answer.err, context.DeadlineExceeded) {
		t.Fatalf("the released route did not answer before the request deadline: %v", answer.err)
	}
	return answer
}

// outboxCount counts the rows of kind on key still in the daemon's outbox.
func (r *personHandoverRig) outboxCount(key string, kind record.OutboxKind) int {
	r.t.Helper()
	var count int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from outbox where kind = $1 and issue = $2`, string(kind), key).Scan(&count); err != nil {
		r.t.Fatalf("count the %s rows of %s: %v", kind, key, err)
	}
	return count
}

// callHold holds a status route between its read and write at overrides.statusWriteRead.
type callHold struct {
	mu      sync.Mutex
	key     string
	reached chan struct{}
	release chan struct{}
}

// arm holds the next call of key: reached closes once the call is held, and release lets it go.
// The test's end releases it too, before the daemon stops, so a test that fails while it holds a
// call leaves no route waiting.
func (h *callHold) arm(t *testing.T, key string) (<-chan struct{}, func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.key, h.reached, h.release = key, make(chan struct{}), make(chan struct{})
	release := h.release
	var once sync.Once
	let := func() { once.Do(func() { close(release) }) }
	t.Cleanup(let)
	return h.reached, let
}

// hook holds the call of key when key is armed, until the test releases it or ctx ends.
func (h *callHold) hook(ctx context.Context, key string) {
	h.mu.Lock()
	if h.key == "" || h.key != key {
		h.mu.Unlock()
		return
	}
	reached, release := h.reached, h.release
	h.key = ""
	h.mu.Unlock()
	close(reached)
	select {
	case <-release:
	case <-ctx.Done():
	}
}

// statusWriteHook is hook for the status write of route on issue, keyed by statusWriteKey.
func (h *callHold) statusWriteHook(ctx context.Context, route, issue string) {
	h.hook(ctx, statusWriteKey(route, issue))
}

// statusWriteKey is the key callHold holds the status write of route on issue by.
func statusWriteKey(route, issue string) string { return route + " " + issue }

// outboxHold defers selected kinds of an issue's outbox rows without keeping a lease.
// release clears an issue's holds; releaseKind clears only one kind.
type outboxHold struct {
	mu       sync.Mutex
	held     map[string]map[record.OutboxKind]bool
	released map[int64]bool
}

func (h *outboxHold) hold(issue string, kind record.OutboxKind) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.held == nil {
		h.held = map[string]map[record.OutboxKind]bool{}
	}
	if h.held[issue] == nil {
		h.held[issue] = map[record.OutboxKind]bool{}
	}
	h.held[issue][kind] = true
}

func (h *outboxHold) release(issue string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.held, issue)
}

func (h *outboxHold) releaseKind(issue string, kind record.OutboxKind) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.held[issue], kind)
}

// releaseRow lets one row run, while later rows of its kind remain held.
func (h *outboxHold) releaseRow(id int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.released == nil {
		h.released = map[int64]bool{}
	}
	h.released[id] = true
}

func (h *outboxHold) holds(row record.OutboxRow) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.held[row.Issue][row.Kind] && !h.released[row.ID]
}

// consumerDrop drops the one fact the Dispatch consumer delivers that the proof armed it for
// (overrides.dropConsumedEvent), and counts what it dropped.
type consumerDrop struct {
	mu      sync.Mutex
	want    func(intake.Fact) bool
	dropped int
}

func (d *consumerDrop) arm(want func(intake.Fact) bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.want = want
}

func (d *consumerDrop) drops(fact intake.Fact) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.want == nil || !d.want(fact) {
		return false
	}
	d.want = nil
	d.dropped++
	return true
}

func (d *consumerDrop) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.dropped
}

// insertParagraph is the edit that appends one paragraph to a document: a new version that changes
// no block.
func insertParagraph(text string) map[string]string {
	return insertAtEnd(text + "\n")
}

// insertAtEnd is the edit that appends markdown, as written, to the end of a document.
func insertAtEnd(markdown string) map[string]string {
	return map[string]string{"op": "insert", "after": "end", "markdown": markdown}
}

// dispatchRowsDone waits for the issue's Dispatch status, message and publication rows to settle.
// Role notices stay queued because this rig's Envoy does not answer them.
func (r *personHandoverRig) dispatchRowsDone(key string) {
	t := r.t
	t.Helper()
	testwait.Eventually(t, "the outbox to finish its Dispatch rows of "+key, func() bool {
		var rows int
		if err := r.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = any($2)`, key,
			[]string{string(record.OutboxKindDispatchStatus), string(record.OutboxKindDispatchMessage),
				string(record.OutboxKindDesignGatesPublish), string(record.OutboxKindReparentSeed)}).Scan(&rows); err != nil {
			t.Fatalf("count the Dispatch rows of %s: %v", key, err)
		}
		return rows == 0
	})
}

// crossProjectRigs are two projects' daemons on one scratch Dispatch and one NATS server, each
// with a database of its own on the test server, as a deployment runs one daemon for each of its
// projects: legion of LEGION, the root's own project, and other of OTHR, another project. Neither
// is booted.
func crossProjectRigs(t *testing.T, admissionCap int) (legion, other *personHandoverRig) {
	t.Helper()
	natsURL := testnats.URL(t)
	scratch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL})
	return newProjectRigOn(t, scratch, natsURL, "LEGION", "acme/widgets", admissionCap),
		newProjectRigOn(t, scratch, natsURL, "OTHR", "acme/gadgets", admissionCap)
}

// linkAcross writes child's Dispatch parent as parent, "" for none, straight into the scratch
// Dispatch's database, as a link across projects stands in a Dispatch that refuses one on every
// route: so the proof holds the daemon's part on such a Dispatch too. It makes no event, so the
// daemon of neither project hears of the link. It
// answers an error rather than failing the test, so a seam the daemon runs on a goroutine of its
// own can call it.
func (r *personHandoverRig) linkAcross(ctx context.Context, child, parent string) error {
	conn, err := pgx.Connect(ctx, r.scratch.database)
	if err != nil {
		return fmt.Errorf("open the scratch Dispatch's database: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var link *string
	if parent != "" {
		link = &parent
	}
	tag, err := conn.Exec(ctx, `update issues set parent_key = $2 where key = $1`, child, link)
	if err != nil {
		return fmt.Errorf("set the parent of %s to %q: %w", child, parent, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("set the parent of %s to %q: %d rows changed, want 1", child, parent, tag.RowsAffected())
	}
	return nil
}

// mustLinkAcross is linkAcross on the test's own goroutine, failing the test on an error.
func (r *personHandoverRig) mustLinkAcross(child, parent string) {
	r.t.Helper()
	if err := r.linkAcross(r.t.Context(), child, parent); err != nil {
		r.t.Fatal(err)
	}
}

// controllerTick has the daemon apply one controller tick now, through the moments the rig hands
// its runtime (overrides.controllerTicks), and waits until the daemon has applied it.
func (r *personHandoverRig) controllerTick(ticks chan<- time.Time) {
	r.t.Helper()
	before := controllerTicks(r.t, r.pool)
	ticks <- time.Now()
	testwait.Eventually(r.t, "the daemon to apply the controller tick", func() bool {
		return controllerTicks(r.t, r.pool) > before
	})
}

// architectCall sends body to path as an architect's plugin does and answers its status and, for
// a refusal, the code and the message it names.
func (r *personHandoverRig) architectCall(path string, body map[string]any) (int, api.Failure) {
	r.t.Helper()
	status, answer := r.d.request(http.MethodPost, path, body, false)
	var failure api.Failure
	if status != http.StatusOK {
		if err := json.Unmarshal(answer, &failure); err != nil {
			r.t.Fatalf("decode the refusal %d %s: %v", status, answer, err)
		}
	}
	return status, failure
}

type seamAnswer struct {
	err error
}

// seamAct is a proof's act that a seam of the daemon runs once, for the issue it is armed for,
// on whatever goroutine the seam runs on: a route's or an outbox lane's.
type seamAct struct {
	mu     sync.Mutex
	issue  string
	act    func() seamAnswer
	ran    bool
	answer seamAnswer
}

// arm sets act to run at the next seam that names issue.
func (s *seamAct) arm(issue string, act func() seamAnswer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.issue, s.act = issue, act
}

// run is the seam's call: it runs the armed act once, for its issue, and holds the seam until the
// act is done.
func (s *seamAct) run(issue string) {
	s.mu.Lock()
	if s.act == nil || s.issue != issue {
		s.mu.Unlock()
		return
	}
	act := s.act
	s.act = nil
	s.mu.Unlock()
	answer := act()
	s.mu.Lock()
	s.ran, s.answer = true, answer
	s.mu.Unlock()
}

// result is whether the act has run, and what it came to.
func (s *seamAct) result() (bool, seamAnswer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ran, s.answer
}

// statusWriteOf is the Dispatch status write row carries, and false for a row of another kind.
func statusWriteOf(row record.OutboxRow) (record.StatusWrite, bool) {
	if row.Kind != record.OutboxKindDispatchStatus {
		return record.StatusWrite{}, false
	}
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		return record.StatusWrite{}, false
	}
	write, ok := payload.(record.StatusWrite)
	return write, ok
}

// Run a controller tick between the sign-off's Dispatch write and the daemon's fact.
// The repair must not write the issue's previous status over that acceptance.
func TestARepairTickDuringASignOffWritesNothingOverItsAcceptance(t *testing.T) {
	t.Parallel()
	legion, other := crossProjectRigs(t, 2)
	ticks := make(chan time.Time)
	written := &seamAct{}
	retroRows := make(chan struct{})
	defer close(retroRows)
	other.tune = func(o *overrides) {
		o.controllerTicks = ticks
		o.afterSignOffStatusWrite = func(_ context.Context, issue string) { written.run(issue) }
		o.beforeOutboxStatusWrite = func(row record.OutboxRow) {
			if write, ok := statusWriteOf(row); ok && write.Status == "retro" {
				<-retroRows
			}
		}
	}
	legion.boot()
	other.boot()

	parent := other.create(asSession, "Quarterly billing overhaul",
		map[string]any{"labels": []string{"legion"}, "spec": requirementsMarkdown("Billing", "o1", "o2")})
	parentGrant := other.admit(parent.Key)
	other.moveRecord(parent.Key, phase.Accepting)

	// The act's waits give up where a wait of the test's own does; it reads that moment here, since
	// testwait.Remaining fails t and so runs on the test's goroutine.
	giveUp := time.Now().Add(testwait.Remaining(t))
	// The act runs on the sign-off route's goroutine (afterSignOffStatusWrite), where t.Fatalf
	// would end that goroutine and not the test (the file's linkAcross rule), so it fails nothing
	// itself: it answers what went wrong, which the test reports on its own goroutine.
	written.arm(parent.Key, func() seamAnswer {
		return seamAnswer{err: repairTickInsideSignOff(other, ticks, parent.Key, giveUp)}
	})
	if status, refusal := other.architectCall("/legion/v1/signoff", map[string]any{"grantId": parentGrant(), "issue": parent.Key}); status != http.StatusOK {
		t.Fatalf("the sign-off of %s = %d %+v, want 200", parent.Key, status, refusal)
	}
	ran, inside := written.result()
	if !ran {
		t.Fatalf("the seam after %s's retro write never ran", parent.Key)
	}
	if inside.err != nil {
		t.Fatal(inside.err)
	}
	testwait.Eventually(t, "OTHR's daemon to record "+parent.Key+" in retro", func() bool {
		return other.record(parent.Key).Phase == phase.Retro
	})
	// Each status row OTHR's outbox runs without a hold has settled: the issue's rows are run in
	// order on its lane, and the held retro row, if any, is the newest of them.
	testwait.Eventually(t, "OTHR's outbox to settle every status row of "+parent.Key+" ahead of a held retro row", func() bool {
		var ahead int
		if err := other.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = $2 and payload->>'status' <> 'retro'`,
			parent.Key, string(record.OutboxKindDispatchStatus)).Scan(&ahead); err != nil {
			t.Fatalf("count the status rows of %s: %v", parent.Key, err)
		}
		return ahead == 0
	})
	if shown := other.issue(parent.Key).Status; shown != "retro" {
		t.Errorf("Dispatch shows %s %s while OTHR's daemon records it accepted, in retro", parent.Key, shown)
	}
}

// repairTickInsideSignOff is TestARepairTickDuringASignOffWritesNothingOverItsAcceptance's act at
// the seam after key's sign-off wrote retro and before its fact: it waits for r's record of key to
// hold that write's event while key stands in accepting, runs one controller tick through ticks
// and waits until the daemon applied it, and answers an error naming what failed where the tick
// queued a status write of key off retro or Dispatch no longer shows retro. It runs on the route's
// goroutine, so it fails nothing itself: each of its two waits gives up at giveUp, the moment a
// wait of the test's own gives up, which the test read on its own goroutine. Its reads run under
// replyContext, which ends after giveUp, so the question each wait asks once more as it gives up
// is still answered, and the wait answers its own error.
func repairTickInsideSignOff(r *personHandoverRig, ticks chan<- time.Time, key string, giveUp time.Time) error {
	ctx, cancel := replyContext(r.t)
	defer cancel()
	var readErr error
	held := testwait.Holds(time.Until(giveUp), testwait.Poll, func() bool {
		var shown *record.Issue
		readErr = store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			shown, err = record.NewStore().Issue(ctx, tx, key)
			return err
		})
		return readErr == nil && shown != nil && shown.Phase == phase.Accepting && shown.DispatchStatus == "retro"
	})
	if !held {
		return fmt.Errorf("OTHR's record of %s never held its sign-off's retro write while it stood in accepting (last read error: %v)", key, readErr)
	}
	var before int64
	if err := r.pool.QueryRow(ctx, `select coalesce(max(id), 0) from outbox`).Scan(&before); err != nil {
		return fmt.Errorf("read OTHR's last outbox row before the tick: %w", err)
	}
	ticked := func() (int, error) {
		var n int
		err := r.pool.QueryRow(ctx, `select count(*) from processed_events where source = 'controller'`).Scan(&n)
		return n, err
	}
	applied, err := ticked()
	if err != nil {
		return fmt.Errorf("count the controller ticks before the tick: %w", err)
	}
	select {
	case ticks <- time.Now():
	case <-ctx.Done():
		return fmt.Errorf("hand OTHR's daemon the controller tick: %w", ctx.Err())
	}
	if !testwait.Holds(time.Until(giveUp), testwait.Poll, func() bool {
		now, err := ticked()
		readErr = err
		return err == nil && now > applied
	}) {
		return fmt.Errorf("OTHR's daemon never applied the controller tick (last read error: %v)", readErr)
	}
	var over int
	if err := r.pool.QueryRow(ctx, `select count(*) from outbox where id > $1 and issue = $2 and kind = $3 and payload->>'status' <> 'retro'`,
		before, key, string(record.OutboxKindDispatchStatus)).Scan(&over); err != nil {
		return fmt.Errorf("count the status rows of %s the tick queued: %w", key, err)
	}
	if over != 0 {
		return fmt.Errorf("the controller tick queued %d status writes of %s off its sign-off's retro before the sign-off's fact", over, key)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, r.baseURL+"/api/v1/issues/"+key, nil)
	if err != nil {
		return err
	}
	request.Header.Set("X-Dispatch-User", "smoke")
	response, err := scratchDispatchClient.Do(request)
	if err != nil {
		return fmt.Errorf("read %s from Dispatch after the tick: %w", key, err)
	}
	defer response.Body.Close()
	var shown scratchIssue
	if err := json.NewDecoder(response.Body).Decode(&shown); err != nil || response.StatusCode != http.StatusOK {
		return fmt.Errorf("read %s from Dispatch after the tick = %s: %v", key, response.Status, err)
	}
	if shown.Status != "retro" {
		return fmt.Errorf("Dispatch shows %s %s after the controller tick and before the sign-off's fact, want its sign-off's retro", key, shown.Status)
	}
	return nil
}

// c5's second half (R1 across projects): sign_off and close_root refuse an open child of another
// project filed after the last controller tick, naming it, and each takes the issue once that
// child is in icebox: the sign-off moves it to retro, and the close writes it done and lingers
// its tree. LEGION-1 stands in accepting after a tick, Dispatch showing needs_review; OTHR-1, in
// triage, is then put under it and no tick runs. LEGION-2 stands at admitted, and OTHR-2, in
// triage, is put under it after the tick. Only LEGION's daemon runs: OTHR is a project of the same
// Dispatch whose daemon this proof needs no part of. The close is taken over the iceboxed child
// with Dispatch's parent status rule off (DISPATCH_PARENT_STATUS_RULE), as the scratch Dispatch
// runs it. With that rule on, Dispatch refuses a done over any child that is not done, an
// iceboxed one included (PARENT_STATUS_CONFLICT), and close_root answers SIGNOFF_CHILD_OPEN
// naming that child, which TestACloseRootRefusedByTheParentStatusRuleNamesTheChildrenThatHoldIt
// (internal/api) holds.
func TestSignOffAndCloseRootRefuseAChildOfAnotherProjectFiledAfterTheTick(t *testing.T) {
	t.Parallel()
	ticks := make(chan time.Time)
	natsURL := testnats.URL(t)
	r := newProjectRigOn(t, startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL}), natsURL, "LEGION", "acme/widgets", 2)
	r.tune = func(o *overrides) { o.controllerTicks = ticks }
	r.boot()
	scratchProject(t, r.baseURL, "OTHR", "acme/gadgets")
	labelled := map[string]any{"labels": []string{"legion"}}
	inOther := func(title string) scratchIssue {
		return r.create(asSession, title, map[string]any{"project": "OTHR"})
	}

	accepting := r.create(asSession, "Ledger export rewrite", labelled)
	acceptingGrant := r.admit(accepting.Key)
	r.setStatus(accepting.Key, "needs_review")
	r.moveRecord(accepting.Key, phase.Accepting)
	admitted := r.create(asSession, "Harbor crane scheduler", labelled)
	admittedGrant := r.admit(admitted.Key)
	r.controllerTick(ticks)
	if standing := r.record(accepting.Key).Phase; standing != phase.Accepting {
		t.Fatalf("%s stands at %s after the tick, want accepting", accepting.Key, standing)
	}

	// OTHR-1 filed under the issue in accepting after the tick; no tick runs.
	filed := inOther("Tidal gauge calibration")
	r.mustLinkAcross(filed.Key, accepting.Key)
	status, refusal := r.architectCall("/legion/v1/signoff", map[string]any{"grantId": acceptingGrant(), "issue": accepting.Key})
	if status != http.StatusConflict || refusal.Code != "SIGNOFF_CHILD_OPEN" || !strings.Contains(refusal.Error, filed.Key) {
		t.Fatalf("the sign-off of %s with %s open under it = %d %+v, want 409 SIGNOFF_CHILD_OPEN naming %s", accepting.Key, filed.Key, status, refusal, filed.Key)
	}
	if standing := r.record(accepting.Key).Phase; standing != phase.Accepting {
		t.Fatalf("%s stands at %s after its refused sign-off, want accepting", accepting.Key, standing)
	}
	if shown := r.issue(accepting.Key).Status; shown != "needs_review" {
		t.Fatalf("Dispatch shows %s %s after its refused sign-off, want needs_review", accepting.Key, shown)
	}
	t.Logf("the sign-off of %s was refused: %s", accepting.Key, refusal.Error)

	// OTHR-1 in icebox: the sign-off takes the issue.
	r.setStatus(filed.Key, "icebox")
	if status, refusal := r.architectCall("/legion/v1/signoff", map[string]any{"grantId": acceptingGrant(), "issue": accepting.Key}); status != http.StatusOK {
		t.Fatalf("the sign-off of %s with %s in icebox = %d %+v, want 200", accepting.Key, filed.Key, status, refusal)
	}
	testwait.Eventually(t, "the daemon to record "+accepting.Key+" in retro", func() bool {
		return r.record(accepting.Key).Phase == phase.Retro
	})
	if shown := r.issue(accepting.Key).Status; shown != "retro" {
		t.Fatalf("Dispatch shows %s %s after its sign-off, want retro", accepting.Key, shown)
	}

	// OTHR-2 filed under the admitted root after the tick.
	under := inOther("Buoy maintenance roster")
	r.mustLinkAcross(under.Key, admitted.Key)
	status, refusal = r.architectCall("/legion/v1/roots/close", map[string]any{"grantId": admittedGrant(), "issue": admitted.Key,
		"reason": "The human decided no change is needed."})
	if status != http.StatusConflict || refusal.Code != "SIGNOFF_CHILD_OPEN" || !strings.Contains(refusal.Error, under.Key) {
		t.Fatalf("the close of %s with %s open under it = %d %+v, want 409 SIGNOFF_CHILD_OPEN naming %s", admitted.Key, under.Key, status, refusal, under.Key)
	}
	if standing := r.record(admitted.Key).Phase; standing != phase.Admitted {
		t.Fatalf("%s stands at %s after its refused close, want admitted", admitted.Key, standing)
	}
	if shown := r.issue(admitted.Key).Status; shown != "in_progress" {
		t.Fatalf("Dispatch shows %s %s after its refused close, want in_progress", admitted.Key, shown)
	}
	t.Logf("the close of %s was refused: %s", admitted.Key, refusal.Error)

	// OTHR-2 in icebox: the close takes the issue, and the daemon parks it in done and lingers its
	// tree.
	r.setStatus(under.Key, "icebox")
	if status, refusal := r.architectCall("/legion/v1/roots/close", map[string]any{"grantId": admittedGrant(), "issue": admitted.Key,
		"reason": "The human decided no change is needed."}); status != http.StatusOK {
		t.Fatalf("the close of %s with %s in icebox = %d %+v, want 200", admitted.Key, under.Key, status, refusal)
	}
	testwait.Eventually(t, "the daemon to record "+admitted.Key+" done, parked in done and lingering", func() bool {
		closed := r.record(admitted.Key)
		return closed.Status == record.DoneStatus && closed.Phase == phase.Done && closed.Lingers()
	})
	if shown := r.issue(admitted.Key).Status; shown != "done" {
		t.Fatalf("Dispatch shows %s %s after its close, want done", admitted.Key, shown)
	}
	t.Logf("the close of %s was taken with %s in icebox", admitted.Key, under.Key)
}

// The real daemon over a real Dispatch: a person closes an issue in accepting, and parks an
// admitted root in icebox, and the daemon's consumer has not applied either event (it drops each,
// so the record still holds what it held). The architect's sign_off and close_root then find, in
// Dispatch, a status past the newest event the record took, which is no status the daemon holds
// or last saw: each answers 409 ISSUE_CHANGED naming it and writes nothing. Written over, the
// person's done would be reopened as retro, and the close's event, once applied, would take the
// record out of the workflow while Dispatch kept the retro.
func TestAnAcceptanceWritesNothingOverAPersonsMoveTheConsumerHasNotApplied(t *testing.T) {
	t.Parallel()
	drop := &consumerDrop{}
	natsURL := testnats.URL(t)
	r := newProjectRigOn(t, startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL}), natsURL, "LEGION", "acme/widgets", 2)
	r.tune = func(o *overrides) { o.dropConsumedEvent = drop.drops }
	r.boot()
	labelled := map[string]any{"labels": []string{"legion"}}
	moved := func(key, status string) {
		t.Helper()
		before := drop.count()
		drop.arm(func(fact intake.Fact) bool {
			issue, ok := fact.(intake.DispatchIssue)
			return ok && issue.Key == key && issue.Status == status
		})
		r.setStatus(key, status)
		testwait.Eventually(t, "the consumer to drop the person's "+status+" of "+key, func() bool { return drop.count() > before })
	}

	accepting := r.create(asSession, "Ledger export rewrite", labelled)
	acceptingGrant := r.admit(accepting.Key)
	r.setStatus(accepting.Key, "needs_review")
	r.moveRecord(accepting.Key, phase.Accepting)
	moved(accepting.Key, "done")
	status, refusal := r.architectCall("/legion/v1/signoff", map[string]any{"grantId": acceptingGrant(), "issue": accepting.Key})
	if status != http.StatusConflict || refusal.Code != "ISSUE_CHANGED" || !strings.Contains(refusal.Error, accepting.Key+" done") {
		t.Fatalf("the sign-off of %s over the person's close = %d %+v, want 409 ISSUE_CHANGED naming the done", accepting.Key, status, refusal)
	}
	if shown := r.issue(accepting.Key).Status; shown != "done" {
		t.Fatalf("Dispatch shows %s %s after the sign-off, want the person's done", accepting.Key, shown)
	}
	if standing := r.record(accepting.Key).Phase; standing != phase.Accepting {
		t.Fatalf("%s stands at %s after its refused sign-off, want accepting", accepting.Key, standing)
	}
	t.Logf("the sign-off of %s was refused: %s", accepting.Key, refusal.Error)

	admitted := r.create(asSession, "Harbor crane scheduler", labelled)
	admittedGrant := r.admit(admitted.Key)
	r.dispatchRowsDone(admitted.Key)
	r.quiet(admitted.Key)
	moved(admitted.Key, "icebox")
	status, refusal = r.architectCall("/legion/v1/roots/close", map[string]any{"grantId": admittedGrant(), "issue": admitted.Key,
		"reason": "The human decided no change is needed."})
	if status != http.StatusConflict || refusal.Code != "ISSUE_CHANGED" || !strings.Contains(refusal.Error, admitted.Key+" icebox") {
		t.Fatalf("the close of %s over the person's icebox = %d %+v, want 409 ISSUE_CHANGED naming the icebox", admitted.Key, status, refusal)
	}
	if shown := r.issue(admitted.Key).Status; shown != "icebox" {
		t.Fatalf("Dispatch shows %s %s after the close, want the person's icebox", admitted.Key, shown)
	}
	t.Logf("the close of %s was refused: %s", admitted.Key, refusal.Error)
}
