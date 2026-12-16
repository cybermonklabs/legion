package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// heldApplication is a handler of the boot's catch-up of check states that lets the first per
// applications of each attempt through and holds the next one until that attempt's deadline
// passes, as a page whose applications take longer than its deadline: readWithRetries gives each
// attempt a deadline of its own, which tells the attempts apart. It holds in its read before the
// fact's transaction (intake.Reader), which ApplyFact makes for an event it applied before too,
// as it opens a transaction for it, so a retry that applied the page's events again from its start
// would be held at the same event. At each hold it reads the states issue holds at head and its
// durable cursor (seen).
type heldApplication struct {
	pool        *store.Pool
	issue, head string
	per         int

	deadline time.Time
	applied  int
	seen     []stallSeen
}

func (h *heldApplication) ReadFact(ctx context.Context, _ store.TxPool, _ intake.Fact) context.Context {
	if deadline, _ := ctx.Deadline(); !deadline.Equal(h.deadline) {
		h.deadline, h.applied = deadline, 0
	}
	if h.applied++; h.applied <= h.per {
		return ctx
	}
	var seen stallSeen
	seen.states, seen.cursor, seen.err = statesOf(context.Background(), h.pool, h.issue, h.head)
	h.seen = append(h.seen, seen)
	<-ctx.Done()
	return ctx
}

func (*heldApplication) Apply(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
	return intake.Result{}, nil
}

// A page whose applications take longer than its deadline is still read to its end. ACME-1's log
// is one page of four state events, k1 to k4 at 10 to 13, and each attempt of its read applies two
// of them and holds the third until the attempt's deadline passes (heldApplication). The boot runs
// the catch-up again after an attempt that ran out of time, as its readiness retry does, and the
// retry reads on after the last event the attempt applied: at the hold ACME-1 holds k1 and k2 with
// its durable cursor at 11, since each state event's transaction raises the cursor; the second
// attempt reads the log after 11, applies k3 and k4, and ends with the cursor at 13. Controls: with
// progress moved only after a whole page, each retry reads the page from 0 again, lets k1 and k2
// through again and is held at k3 again, and the test fails at its bound on attempts; with the
// cursor raised only after a page, the hold finds it at 0.
func TestTheCheckStatesCatchUpReadsOnFromTheLastEventAnAttemptApplied(t *testing.T) {
	t.Parallel()
	checks := []string{"k1", "k2", "k3", "k4"}
	log := make([]json.RawMessage, 0, len(checks))
	for i, check := range checks {
		log = append(log, passedAt(t, "ACME-1", int64(10+i), int64(1+i), statesHeadOne, check, checks...))
	}
	client := &stateLogs{logs: map[string][]json.RawMessage{"ACME-1": log}}
	pool, w := checkStatesRig(t, client)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return seedCheckStateIssue(ctx, tx, records, acmeIssue("ACME-1", phase.Implementing, "in_progress"))
	})
	held := &heldApplication{pool: pool, issue: "ACME-1", head: statesHeadOne, per: 2}
	w.handlers = append([]intake.Handler{held}, w.handlers...)
	// The deadline of each attempt is the hold's only wait: the two applications let through and
	// the page's read end well inside it, also under a loaded suite.
	w.catchUpRootTimeout = 3 * time.Second

	for attempt := 1; ; attempt++ {
		err := w.catchUpCheckStates(context.Background())
		if err == nil {
			break
		}
		var transient *dispatch.TransientError
		if !errors.As(err, &transient) {
			t.Fatalf("attempt %d of the catch-up = %v, want an error the boot's readiness runs the catch-up again after (dispatch.TransientError)", attempt, err)
		}
		if attempt == stallBound {
			t.Fatalf("the catch-up ran out of time on %d attempts, its bound on attempts: it read ACME-1's log %v, each retry from the start of the page",
				attempt, client.readsOf("ACME-1"))
		}
	}
	if len(held.seen) != 1 {
		t.Fatalf("the catch-up was held %d times, want once: %+v", len(held.seen), held.seen)
	}
	if seen := held.seen[0]; seen.err != nil || !slices.Equal(seen.states, []string{"k1=yes", "k2=yes"}) || seen.cursor != 11 {
		t.Fatalf("at the hold ACME-1 holds %v at cursor %d (%v), want [k1=yes k2=yes] at 11: each applied event raises the cursor", seen.states, seen.cursor, seen.err)
	}
	if got, want := heldStates(t, pool, "ACME-1", statesHeadOne), []string{"k1=yes", "k2=yes", "k3=yes", "k4=yes"}; !slices.Equal(got, want) || statesCursor(t, pool, "ACME-1") != 13 {
		t.Fatalf("after the catch-up ACME-1 holds %v at cursor %d, want %v at 13", got, statesCursor(t, pool, "ACME-1"), want)
	}
	if got, want := client.readsOf("ACME-1"), []string{"ACME-1>0", "ACME-1>11"}; !slices.Equal(got, want) {
		t.Fatalf("the reads of ACME-1's log = %v, want %v: the retry reads on after the last event it applied", got, want)
	}
}

// The page cursor an attempt lost is written by its retry. ACME-1's log is one page: k1 at 10, k2
// at 11 and a comment at 12. The first attempt applies k1 and k2, whose transactions raise the
// cursor to 11, passes over the comment, and its write of the page's last sequence, 12, is held
// once past the attempt's deadline (a trigger sleeps on it). The retry reads the log after 12, an
// empty page, and still writes 12, since the store holds 11. Control: with the page cursor written
// only above how far the boot read before the page, the retry writes nothing and the cursor stays
// at 11.
func TestTheCheckStatesCatchUpWritesThePageCursorAnAttemptLost(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	client := &stateLogs{logs: map[string][]json.RawMessage{"ACME-1": {
		passedAt(t, "ACME-1", 10, 1, statesHeadOne, "k1", "k1", "k2"),
		passedAt(t, "ACME-1", 11, 2, statesHeadOne, "k2", "k1", "k2"),
		issueEvent("ACME-1", 12, "comment.created", alice, map[string]any{"id": "comment-12"}),
	}}}
	pool, w := checkStatesRig(t, client)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return seedCheckStateIssue(ctx, tx, records, acmeIssue("ACME-1", phase.Implementing, "in_progress"))
	})
	for _, statement := range []string{
		`create sequence slow_cursor_once`,
		`create function slow_cursor() returns trigger language plpgsql as $$
			begin if nextval('slow_cursor_once') = 1 then perform pg_sleep(6); end if; return new; end $$`,
		`create trigger slow_cursor before update of check_states_seq on issues for each row
			when (new.check_states_seq = 12) execute function slow_cursor()`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("have the store hold the write of cursor 12 once: %s: %v", statement, err)
		}
	}
	// The deadline of each attempt is shorter than the held write and longer than the rest of the
	// page, also under a loaded suite.
	w.catchUpRootTimeout = 3 * time.Second

	var failed []string
	for attempt := 1; ; attempt++ {
		err := w.catchUpCheckStates(ctx)
		if err == nil {
			break
		}
		failed = append(failed, err.Error())
		var transient *dispatch.TransientError
		if !errors.As(err, &transient) || attempt == stallBound {
			t.Fatalf("attempt %d of the catch-up = %v; the attempts' errors %q", attempt, err, failed)
		}
	}
	if len(failed) != 1 {
		t.Fatalf("the catch-up met %d failed attempts, want 1, at the held write of cursor 12: %q; the reads %v", len(failed), failed, client.readsOf("ACME-1"))
	}
	if got, want := heldStates(t, pool, "ACME-1", statesHeadOne), []string{"k1=yes", "k2=yes"}; !slices.Equal(got, want) {
		t.Fatalf("ACME-1 holds %v, want %v", got, want)
	}
	if got := statesCursor(t, pool, "ACME-1"); got != 12 {
		t.Fatalf("ACME-1's durable cursor after the catch-up = %d, want 12, the page's last sequence; the reads %v", got, client.readsOf("ACME-1"))
	}
	if got, want := client.readsOf("ACME-1"), []string{"ACME-1>0", "ACME-1>12"}; !slices.Equal(got, want) {
		t.Fatalf("the reads of ACME-1's log = %v, want %v: the retry reads on after the comment", got, want)
	}
}

// The layout of the page rows' log of ACME-1 (pagedStatesLog): statesPage is how many events of an
// issue's log the daemon's Dispatch client asks for a page (dispatch's eventPageLimit), and it reads
// a page that many long as one the log may go on past (dispatch.EventPage's More); the log's first
// event is at statesLogFirst, so its first page ends at pageOneEnd. stallBound is how many times
// the rows' stand-in holds the read of the page after it (stallingLog): the rows' bound on the
// attempts of the boot's catch-up.
const (
	statesPage     = 200
	statesLogFirst = 10
	pageOneEnd     = statesLogFirst + statesPage - 1
	stallBound     = 3
)

// pagedStatesLog is ACME-1's event log of the page rows, two full pages of statesPage events from
// statesLogFirst and a third of one: a state event at statesHeadOne for each of k1 to k5 at
// serials 1 to 5, each naming the five as the head's set, k1 and k2 opening the first page, at 10
// and 11, k3 and k4 the second, at 210 and 211, and k5 alone on the third, at 410. The rest of
// each full page is comments, which the catch-up passes over before it decodes an event. k1 is
// the log's first event, so a read from the cursor just below it, 9, serves the same first page as
// a read from 0.
func pagedStatesLog(t *testing.T) []json.RawMessage {
	t.Helper()
	checks := []string{"k1", "k2", "k3", "k4", "k5"}
	log := make([]json.RawMessage, 0, 2*statesPage+1)
	for seq := int64(statesLogFirst); seq <= statesLogFirst+2*statesPage; seq++ {
		page, at := (seq-statesLogFirst)/statesPage, (seq-statesLogFirst)%statesPage
		if at < 2 {
			log = append(log, passedAt(t, "ACME-1", seq, 2*page+at+1, statesHeadOne, checks[2*page+at], checks...))
			continue
		}
		log = append(log, issueEvent("ACME-1", seq, "comment.created", alice, map[string]any{"id": fmt.Sprintf("comment-%d", seq)}))
	}
	return log
}

// stallSeen is what the daemon held at one hold of ACME-1's page two (stallingLog): the reads of
// ACME-1's log up to that one, the states ACME-1 held at statesHeadOne and its durable cursor, and
// how many pulls of each durable consumer of the notification stream waited at JetStream, which a
// consumer the daemon's intake runs keeps above none and one it opened and does not run yet keeps
// at none (intake.Consumers.Run). err is the read of them that failed.
type stallSeen struct {
	reads  []string
	states []string
	cursor int64
	pulls  map[string]int
	err    error
}

// stallingLog is the page rows' stand-in for Dispatch. board, the stand-in the boot tests read,
// answers every call, ACME-1's log among them (pagedStatesLog, a page of the asked limit at a time);
// in front of it, the read of ACME-1's log after pageOneEnd is held until the read's own deadline
// passes, as a page Dispatch does not serve in time, whenever the read just before it served the
// first page. So a retry that reads on after the page it kept is served at once, and one that
// reads the first page again is held again. It holds no more than stallBound reads, and none once
// disarmed, so a boot that would retry for ever still ends. At each hold it reads what the daemon
// holds (seen) before it waits, and it records every read of ACME-1's log as ACME-1>after.
type stallingLog struct {
	t     *testing.T
	board *liveDispatch
	seen  func(ctx context.Context, reads []string) stallSeen

	mu    sync.Mutex
	armed bool
	// pageOne is whether the read before served the first page.
	pageOne bool
	reads   []string
	stalls  []stallSeen
}

func (s *stallingLog) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	after, err := strconv.ParseInt(query.Get("after"), 10, 64)
	if r.Method != http.MethodGet || r.URL.Path != "/api/v1/issues/ACME-1/events" || err != nil {
		s.board.ServeHTTP(w, r)
		return
	}
	if limit := query.Get("limit"); limit != strconv.Itoa(statesPage) {
		s.t.Errorf("the daemon reads ACME-1's log with limit %q, and the page rows lay it out in pages of %d", limit, statesPage)
	}
	s.mu.Lock()
	s.reads = append(s.reads, fmt.Sprintf("ACME-1>%d", after))
	holds := s.armed && s.pageOne && after == pageOneEnd && len(s.stalls) < stallBound
	s.pageOne = !holds && after < statesLogFirst
	reads := slices.Clone(s.reads)
	s.mu.Unlock()
	if !holds {
		s.board.ServeHTTP(w, r)
		return
	}
	seen := s.seen(s.t.Context(), reads)
	s.mu.Lock()
	s.stalls = append(s.stalls, seen)
	s.mu.Unlock()
	select {
	case <-r.Context().Done():
	case <-s.t.Context().Done():
	}
}

// held is what the daemon held at each hold the stand-in made, and every read of ACME-1's log it
// was asked, in order.
func (s *stallingLog) held() ([]stallSeen, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.stalls), slices.Clone(s.reads)
}

// disarm has the stand-in serve every later read at once, as a Dispatch that answers in time.
func (s *stallingLog) disarm() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.armed = false
}

// pullsWaiting is how many pulls of each durable consumer of the notification stream wait at
// JetStream, by the consumer's name.
func pullsWaiting(ctx context.Context, js jetstream.JetStream) (map[string]int, error) {
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		return nil, err
	}
	pulls := map[string]int{}
	listed := stream.ListConsumers(ctx)
	for info := range listed.Info() {
		pulls[info.Name] = info.NumWaiting
	}
	return pulls, listed.Err()
}

// stalledPagesRig is a page row's daemon of project ACME, which the row boots (boot), over a store
// of its own, the NATS server js reads, and the stand-in log in front of the board the boot tests
// read (liveDispatch), whose log of ACME-1 is pagedStatesLog. ACME-1 stands in testing, on the
// record and on the board alike, with its admission slot and its tree's open lifecycle, as
// TestTheBootCatchUpTakesTheStateEventsTheDaemonMissed stands its issues, so the boot's listing
// moves it nowhere and releases nothing.
type stalledPagesRig struct {
	t    *testing.T
	pool *store.Pool
	cfg  config.Config
	js   jetstream.JetStream
	log  *stallingLog
}

// newStatesPagesRig is the rig of the page rows before ACME-1 is recorded: the board lists the
// issues it holds and serves ACME-1's log (pagedStatesLog) behind the stand-in log, armed.
func newStatesPagesRig(t *testing.T) *stalledPagesRig {
	t.Helper()
	board := newLiveDispatch(t, "ACME")
	// The board lists the issues it holds: the boot lingers closed every recorded issue Dispatch's
	// listing does not name.
	board.lists = true
	board.logEvents("ACME-1", pagedStatesLog(t)...)
	r := &stalledPagesRig{t: t, pool: isolatedOutboxPool(t)}
	natsURL := workflowNATS(t)
	r.js = workflowJetStream(t, natsURL)
	r.log = &stallingLog{t: t, board: board, seen: r.seenAt, armed: true}
	server := httptest.NewServer(r.log)
	t.Cleanup(server.Close)
	r.cfg = workflowConfigOn(t, natsURL, func(*testing.T, string) string { return server.URL })
	r.cfg.Project, r.cfg.Projects = "ACME", map[string]config.Project{"ACME": {}}
	r.cfg.PostgresDSN = r.pool.Config().ConnString()
	return r
}

// newStalledPagesRig is newStatesPagesRig with ACME-1 recorded as the type's comment says. The
// board lists ACME-1 at its log's newest sequence, as Dispatch's listing names an issue's
// last_seq, so a boot whose cursor is below it reads the log; the record holds the same sequence,
// so the boot's listing reads no status change of it from the log.
func newStalledPagesRig(t *testing.T) *stalledPagesRig {
	t.Helper()
	r := newStatesPagesRig(t)
	issue := acmeIssue("ACME-1", phase.Testing, workflow.PhaseStatus(phase.Testing))
	issue.DispatchStatus, issue.LastDispatchSeq = issue.Status, statesLogFirst+2*statesPage
	r.log.board.show(issue.Key, issue.Status)
	r.log.board.sequence(issue.Key, "U", issue.LastDispatchSeq)
	seedCatchUp(t, r.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := seedCheckStateIssue(ctx, tx, records, issue); err != nil {
			return err
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: issue.Key, AdmittedAt: time.Now().UTC()}); err != nil {
			return err
		}
		return openTreeTx(ctx, tx, "ACME", issue.Key)
	})
	return r
}

// boot boots the rig's daemon, as the boot test above boots its own, and returns once it serves,
// its boot ended. Each page the catch-up reads has a deadline of 3 s (catchUpRootTimeout): the held
// page's only wait, which each other page, two facts applied and comments passed over, ends well
// inside, also under a loaded suite.
func (r *stalledPagesRig) boot() *daemon {
	r.t.Helper()
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.catchUpRootTimeout = 3 * time.Second
	return startDaemon(r.t, r.cfg, o)
}

// seenAt is what the daemon holds now, read off the test's goroutine (stallSeen).
func (r *stalledPagesRig) seenAt(ctx context.Context, reads []string) stallSeen {
	seen := stallSeen{reads: reads}
	if seen.states, seen.cursor, seen.err = statesOf(ctx, r.pool, "ACME-1", statesHeadOne); seen.err == nil {
		seen.pulls, seen.err = pullsWaiting(ctx, r.js)
	}
	return seen
}

// failState has the store refuse every write of check's state, as a database that refuses a
// fact's transaction does, so each application of check's state event fails, until lift.
func (r *stalledPagesRig) failState(check string) (lift func()) {
	r.t.Helper()
	for _, statement := range []string{
		`create function refuse_check_state() returns trigger language plpgsql as $$
			begin raise exception 'the store refuses the state of %', new.check_id; end $$`,
		`create trigger refuse_check_state before insert or update on check_states for each row
			when (new.check_id = '` + check + `') execute function refuse_check_state()`,
	} {
		if _, err := r.pool.Exec(context.Background(), statement); err != nil {
			r.t.Fatalf("have the store refuse the state of %s: %v", check, err)
		}
	}
	return func() {
		r.t.Helper()
		if _, err := r.pool.Exec(context.Background(), `drop trigger refuse_check_state on check_states`); err != nil {
			r.t.Fatalf("have the store take the state of %s again: %v", check, err)
		}
	}
}

// stalledOnce is what the daemon held at the one hold of ACME-1's page two its boot met. It fails
// the test where the boot met no hold; where it met stallBound of them, the bound on attempts, each
// retry having read the log from the first page again, so that the boot would have run its catch-up
// again for ever; where it met more than one and fewer than that; and where a durable consumer had
// a pull waiting at the hold, since the daemon's consumers start only after its catch-up ends.
func (r *stalledPagesRig) stalledOnce() stallSeen {
	r.t.Helper()
	stalls, reads := r.log.held()
	for i, seen := range stalls {
		if seen.err != nil {
			r.t.Fatalf("read what the daemon held at hold %d of ACME-1's page two: %v", i+1, seen.err)
		}
	}
	switch last := len(stalls) - 1; {
	case len(stalls) == 0:
		r.t.Fatalf("the boot's catch-up never met the deadline of ACME-1's page two: it read ACME-1's log %v", reads)
	case len(stalls) >= stallBound:
		r.t.Fatalf("the boot's catch-up met the deadline of ACME-1's page two on %d attempts, its bound on attempts: each retry read the log from page one again, and at the last hold ACME-1 held %v at cursor %d, the events after page one never applied; the reads %v",
			len(stalls), stalls[last].states, stalls[last].cursor, stalls[last].reads)
	case len(stalls) > 1:
		r.t.Fatalf("the boot's catch-up met the deadline of ACME-1's page two on %d attempts, want 1: the reads %v", len(stalls), reads)
	}
	for consumer, pulls := range stalls[0].pulls {
		if pulls > 0 {
			r.t.Fatalf("at the hold of ACME-1's page two %d pulls of %s waited (pulls waiting %v): the daemon's consumers started before its catch-up of check states ended",
				pulls, consumer, stalls[0].pulls)
		}
	}
	return stalls[0]
}

// consumersStarted waits until a pull of each of ACME's three durable consumers waits at JetStream,
// as one does once the daemon's intake runs them, after its boot (intake.Consumers.Run).
func (r *stalledPagesRig) consumersStarted() {
	r.t.Helper()
	testwait.Eventually(r.t, "a pull of each of ACME's durable consumers waiting once the boot ended", func() bool {
		pulls, err := pullsWaiting(r.t.Context(), r.js)
		return err == nil && pulls["legion-go-ACME-dispatch"] > 0 && pulls["legion-go-ACME-github"] > 0 && pulls["legion-go-ACME-wake"] > 0
	})
}

// The boot's catch-up of check states resumes a log page by page. Each row boots the daemon
// (stalledPagesRig) against a Dispatch stand-in that serves ACME-1's log statesPage events a page
// and holds the read of its second page, after 209, until that read's deadline passes (the bound of
// each page's attempt, catchUpRootTimeout) whenever the read just before it served the first page
// (stallingLog): the attempt fails as one the boot's readiness retry runs again, and the retry, the
// same boot's catch-up run again, reads on after 209, past the first page, is served, and the boot
// ends after its second attempt. A retry that read the first page again would be held again, and
// the boot would retry for ever: the stand-in holds the page at most stallBound times, the rows'
// bound on attempts, and the row fails there. At the hold no durable consumer of the daemon has a
// pull waiting, and once the boot has ended each has: the consumers start only after the catch-up
// ends.
func TestTheCheckStatesCatchUpResumesPageByPage(t *testing.T) {
	t.Parallel()

	// A page that does not answer within its deadline fails the boot's attempt, but keeps what the
	// pages before it applied: at the hold ACME-1 holds the first page's states with its cursor at
	// 209, that page's last sequence. The retry reads on after 209, not from the start, applies
	// every later event, and the boot ends. Control: with the whole log read under one deadline and
	// the cursor raised only once all of it is read, each retry starts again
	// from the same cursor, is held at page two again and applies no later event, and the row fails
	// at its bound on attempts.
	t.Run("page-two-deadline", func(t *testing.T) {
		t.Parallel()
		r := newStalledPagesRig(t)
		r.boot()

		stall := r.stalledOnce()
		if want := []string{"k1=yes", "k2=yes"}; !slices.Equal(stall.states, want) || stall.cursor != pageOneEnd {
			t.Fatalf("at the hold of page two ACME-1 holds %v at cursor %d, want %v at %d: the first page kept", stall.states, stall.cursor, want, pageOneEnd)
		}
		if got, want := heldStates(t, r.pool, "ACME-1", statesHeadOne), []string{"k1=yes", "k2=yes", "k3=yes", "k4=yes", "k5=yes"}; !slices.Equal(got, want) || statesCursor(t, r.pool, "ACME-1") != 410 {
			t.Fatalf("after the boot ACME-1 holds %v at cursor %d, want %v at 410", got, statesCursor(t, r.pool, "ACME-1"), want)
		}
		if _, got := r.log.held(); !slices.Equal(got, []string{"ACME-1>0", "ACME-1>209", "ACME-1>209", "ACME-1>409"}) {
			t.Fatalf("the boot read ACME-1's log %v, want [ACME-1>0 ACME-1>209 ACME-1>209 ACME-1>409]: the retry reads on after the page it kept", got)
		}
		r.consumersStarted()
	})

	// A failed event and a missed deadline in one log. The store refuses the state of k1, the log's
	// first event, at 10 (failState), and the read of the second page is held once until its deadline
	// passes. At the hold the durable cursor is 9, just below the failed event, though the first page
	// applied through 209. The retry reads on after 209, from how far the boot read the log, not from
	// the cursor, applies every later event, and leaves the cursor at 9, so the next boot, with the
	// store taking k1's state again, reads the failed event again and holds its state. Controls: with
	// the durable cursor let past a failed application, the hold finds it above the failed event, and
	// the row fails there; with how far the boot read reset on each retry, each retry reads the first
	// page again from the cursor and is held again, the events after page one are never applied, and
	// the row fails at its bound on attempts.
	t.Run("floor", func(t *testing.T) {
		t.Parallel()
		r := newStalledPagesRig(t)
		lift := r.failState("k1")
		d := r.boot()

		stall := r.stalledOnce()
		if want := []string{"k2=yes"}; !slices.Equal(stall.states, want) {
			t.Fatalf("at the hold of page two ACME-1 holds %v, want %v: the first page applied around its failed event", stall.states, want)
		}
		if stall.cursor != 9 {
			t.Fatalf("ACME-1's durable cursor at the hold of page two = %d, want 9, just below the failed event at 10, never above it", stall.cursor)
		}
		if got, want := heldStates(t, r.pool, "ACME-1", statesHeadOne), []string{"k2=yes", "k3=yes", "k4=yes", "k5=yes"}; !slices.Equal(got, want) || statesCursor(t, r.pool, "ACME-1") != 9 {
			t.Fatalf("after the boot ACME-1 holds %v at cursor %d, want %v at 9: the cursor stays below the failed event", got, statesCursor(t, r.pool, "ACME-1"), want)
		}
		_, reads := r.log.held()
		if want := []string{"ACME-1>0", "ACME-1>209", "ACME-1>209", "ACME-1>409"}; !slices.Equal(reads, want) {
			t.Fatalf("the boot read ACME-1's log %v, want %v: the retry reads on after the page it applied, not after the cursor", reads, want)
		}
		r.consumersStarted()

		d.stop()
		lift()
		r.log.disarm()
		rebindHeldPorts(t, &r.cfg)
		r.boot()
		if got, want := heldStates(t, r.pool, "ACME-1", statesHeadOne), []string{"k1=yes", "k2=yes", "k3=yes", "k4=yes", "k5=yes"}; !slices.Equal(got, want) || statesCursor(t, r.pool, "ACME-1") != 410 {
			t.Fatalf("after the next boot ACME-1 holds %v at cursor %d, want %v at 410", got, statesCursor(t, r.pool, "ACME-1"), want)
		}
		if _, got := r.log.held(); !slices.Equal(got[len(reads):], []string{"ACME-1>9", "ACME-1>209", "ACME-1>409"}) {
			t.Fatalf("the next boot read ACME-1's log %v, want [ACME-1>9 ACME-1>209 ACME-1>409]: it reads the failed event again", got[len(reads):])
		}
	})

	// A state word this release does not know on the first page, and a missed deadline on the second.
	// ACME-1's state event at 11, the second of the first page, names k2 at serial 2 in a state word
	// this release does not know (intake.ErrUnknownCheckStateWord); the read of the second page,
	// after 209, is held once until its deadline passes. At the hold ACME-1 holds k1's state and its
	// durable cursor is 10, just below the unknown word, though the first page was read through 209.
	// The retry reads on after 209, from how far the boot read the log, not from the cursor, and
	// applies every later event, k3 to k5; the cursor stays at 10 and serial 2 is held nowhere, so
	// the next boot reads the log again from just below the unknown word. Controls: with the unknown
	// word passed over for good, the hold finds the cursor at 209; with its hold kept for its own page
	// alone, the retry's pages raise the cursor to 410; with how far the boot read each issue not kept
	// across the retry, the retry reads the log after 10, the cursor.
	t.Run("unknown-word", func(t *testing.T) {
		t.Parallel()
		r := newStalledPagesRig(t)
		unknown := stateEventAt(t, "ACME-1", 11, statesHeadOne, intake.DispatchCheckState{Check: "k2", State: "pending",
			Checks: []string{"k1", "k2", "k3", "k4", "k5"}, Serial: 2})
		if _, _, err := intake.DecodeDispatchEvent("ACME", "ACME-1", unknown); !errors.Is(err, intake.ErrUnknownCheckStateWord) {
			t.Fatalf("the event of an unknown state word decoded with %v, want intake.ErrUnknownCheckStateWord: the case's own premise", err)
		}
		r.log.board.mu.Lock()
		r.log.board.logs["ACME-1"][1] = unknown
		r.log.board.mu.Unlock()
		r.boot()

		stall := r.stalledOnce()
		if want := []string{"k1=yes"}; !slices.Equal(stall.states, want) || stall.cursor != 10 {
			t.Fatalf("at the hold of page two ACME-1 holds %v at cursor %d, want %v at 10, just below the unknown state word", stall.states, stall.cursor, want)
		}
		if got, want := heldStates(t, r.pool, "ACME-1", statesHeadOne), []string{"k1=yes", "k3=yes", "k4=yes", "k5=yes"}; !slices.Equal(got, want) {
			t.Fatalf("the states after the boot = %v, want %v: every event after the unknown state word applied", got, want)
		}
		if got := statesCursor(t, r.pool, "ACME-1"); got != 10 {
			t.Fatalf("the cursor after the boot = %d, want 10, just below the unknown state word at 11", got)
		}
		if got, want := heldSerials(t, r.pool, "ACME-1"), []string{"1", "3", "4", "5"}; !slices.Equal(got, want) {
			t.Fatalf("the serials after the boot = %v, want %v: the unknown state word's serial held nowhere", got, want)
		}
		if _, got := r.log.held(); !slices.Equal(got, []string{"ACME-1>0", "ACME-1>209", "ACME-1>209", "ACME-1>409"}) {
			t.Fatalf("the boot read ACME-1's log %v, want [ACME-1>0 ACME-1>209 ACME-1>209 ACME-1>409]: the retry reads on after the first page, not from the cursor below the unknown state word", got)
		}
		r.consumersStarted()
	})
}
