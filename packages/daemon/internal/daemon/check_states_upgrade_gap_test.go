package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// upgradeGapDispatch provides one project listing and one paginated event log. It deliberately
// puts another project's issue in the listing so the boot must not read that issue's log. The
// listing names ACME-2 at the sequence of its log's newest event, as Dispatch's listing names an
// issue's last_seq.
type upgradeGapDispatch struct {
	detailDispatch
	log   []json.RawMessage
	reads []string
	fail  bool
}

func (d *upgradeGapDispatch) ListIssues(_ context.Context, project string, _ []string) ([]dispatch.IssueSummary, error) {
	if project != "ACME" {
		return nil, fmt.Errorf("list project %s, want ACME", project)
	}
	listed := dispatch.IssueSummary{Key: "ACME-2"}
	for _, raw := range d.log {
		var event struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			return nil, err
		}
		listed.LastSeq = max(listed.LastSeq, event.Seq)
	}
	return []dispatch.IssueSummary{listed, {Key: "OTHER-1"}}, nil
}

func (d *upgradeGapDispatch) EventsPage(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
	d.reads = append(d.reads, fmt.Sprintf("%s>%d", key, after))
	if key != "ACME-2" {
		return dispatch.EventPage{}, fmt.Errorf("read another project's log: %s", key)
	}
	if after == 20 && d.fail {
		d.fail = false
		return dispatch.EventPage{}, &dispatch.TransientError{Err: fmt.Errorf("page temporarily unavailable")}
	}
	page := dispatch.EventPage{Last: after}
	for _, raw := range d.log {
		var event struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			return page, err
		}
		if event.Seq <= after {
			continue
		}
		if len(page.Events) == 1 {
			page.More = true
			break
		}
		page.Events = append(page.Events, raw)
		page.Last = event.Seq
	}
	return page, nil
}

// The older handler's nil-issue branch acknowledged a check event without holding it. This test
// models that branch, not an older daemon binary, through a real durable consumer. The new boot's
// probe reads nothing of that project's unrecorded issue; the read after the consumers start
// (catchUpListedCheckStates) reads it, including a second event-log page after a transient failure,
// holds serial 1 and keeps the issue's cursor in check_state_cursors. A second boot while the issue
// is still unrecorded reads nothing: its cursor reached the last sequence the listing names. Once
// the workflow records the issue, a third boot reads nothing either. The later live event and
// completion then decide from both serials. The other project's listed issue is never read.
// Controls: with the catch-up reading only recorded issues, serial 1 is never held; with the
// cursor of an issue with no row written nowhere, the second boot reads ACME-2>0.
func TestBootHoldsAnAcknowledgedStateOfAnUnrecordedIssue(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const key = "ACME-2"
	first := passedAt(t, key, 20, 1, statesHeadTwo, "k1", "k1", "k2")
	board := &upgradeGapDispatch{detailDispatch: detailDispatch{outboxDispatch: outboxDispatch{t: t}},
		log: []json.RawMessage{first, json.RawMessage(`{"seq":21,"type":"issue.updated"}`)}, fail: true}
	pool, runtime := checkStatesRig(t, board)
	conn := testnats.Connect(t, workflowNATS(t))
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	spec := intake.ConsumerSpec{Project: "ACME", Repositories: []ghrepo.Repository{ghrepo.MustParse("acme/widgets")},
		AckWait: hangGuardAckWait(t), Logger: quietLogger(), ReadDispatchEvent: board.IssueEvent,
		ReadDispatchProjectEvent: board.ProjectEvent}
	open := func(handlers ...intake.Handler) (*intake.Consumers, func()) {
		t.Helper()
		c, err := intake.OpenConsumers(ctx, js, pool, spec)
		if err != nil {
			t.Fatal(err)
		}
		run, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- c.Run(run, handlers...) }()
		return c, func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
	}
	publish := func(raw json.RawMessage) uint64 {
		t.Helper()
		var event struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatal(err)
		}
		id := fmt.Sprintf("dispatch-%d", event.ID)
		envelope, err := json.Marshal(map[string]any{"event_id": id, "source": "dispatch", "source_event_id": fmt.Sprint(event.ID),
			"topic": "issue", "dedupe_key": id, "issued_at": 1, "payload_summary": "state", "payload": string(raw), "trace_id": "gap"})
		if err != nil {
			t.Fatal(err)
		}
		ack, err := js.Publish(ctx, "notifications.dispatch.issue."+key+".check.state_changed", board.events.shelve(t, envelope))
		if err != nil {
			t.Fatal(err)
		}
		return ack.Sequence
	}
	waitAck := func(c *intake.Consumers, seq uint64) {
		t.Helper()
		testwait.Eventually(t, fmt.Sprintf("durable acknowledgment through %d", seq), func() bool {
			pos, err := c.DispatchPosition(ctx)
			return err == nil && pos.Idle && pos.AckFloorStream >= int64(seq)
		})
	}
	legacy := applyFunc(func(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) { return intake.Result{}, nil })
	old, stopOld := open(legacy)
	firstAck := publish(first)
	waitAck(old, firstAck)
	stopOld()
	if got := heldSerials(t, pool, key); len(got) != 0 {
		t.Fatalf("legacy handler held serials %v, want none", got)
	}
	if err := runtime.catchUpCheckStates(ctx); err != nil {
		t.Fatal(err)
	}
	if len(board.reads) != 0 {
		t.Fatalf("the first boot's probe read %v, want no read of an unrecorded issue before the consumers start", board.reads)
	}
	listed := make(chan struct{})
	go func() {
		defer close(listed)
		runtime.catchUpListedCheckStates(ctx)
	}()
	testwait.Eventually(t, "serial 1 held once the read after the consumers start has run", func() bool {
		return slices.Equal(heldSerials(t, pool, key), []string{"1"})
	})
	testwait.Receive(t, "the read of the listed issues to end", listed)
	firstReads := slices.Clone(board.reads)
	if want := []string{"ACME-2>0", "ACME-2>20", "ACME-2>20"}; !slices.Equal(firstReads, want) {
		t.Fatalf("first boot read %v, want %v: second page retried, foreign issue not read", firstReads, want)
	}
	// A second boot reads nothing: the issue's durable cursor reached its listed last sequence.
	runtime.bootID, runtime.checkStatesRead = "boot-2", nil
	board.reads = nil
	if err := runtime.catchUpCheckStates(ctx); err != nil {
		t.Fatal(err)
	}
	runtime.catchUpListedCheckStates(ctx)
	if len(board.reads) != 0 {
		t.Fatalf("second boot read %v, want nothing: the unrecorded issue's cursor holds its last sequence", board.reads)
	}
	if got, want := textRows(t, pool, `select seq::text from check_state_cursors where issue = $1`, key), []string{"21"}; !slices.Equal(got, want) {
		t.Fatalf("the cursor of the unrecorded issue = %v, want %v", got, want)
	}
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		issue := acmeIssue(key, phase.Testing, workflow.PhaseStatus(phase.Testing))
		if err := seedCheckStateIssue(ctx, tx, records, issue); err != nil {
			return err
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleTester, Claim: projectTokens(t, "acme")(key, claim.RoleTester)}); err != nil {
			return err
		}
		return openAt(ctx, tx, records, key, 71, statesHeadTwo)
	})
	// A third boot, the issue now recorded, reads nothing either: its cursor still holds.
	runtime.bootID, runtime.checkStatesRead = "boot-3", nil
	if err := runtime.catchUpCheckStates(ctx); err != nil {
		t.Fatal(err)
	}
	runtime.catchUpListedCheckStates(ctx)
	if len(board.reads) != 0 {
		t.Fatalf("third boot read %v, want nothing: the recorded issue keeps the cursor it reached unrecorded", board.reads)
	}
	current, stopCurrent := open(runtime.handlers...)
	defer stopCurrent()
	secondAck := publish(passedAt(t, key, 22, 2, statesHeadTwo, "k2", "k1", "k2"))
	waitAck(current, secondAck)
	testerCompletes(t, runtime, key, statesHeadTwo, 2)
	if got := heldSerials(t, pool, key); !slices.Equal(got, []string{"1", "2"}) {
		t.Fatalf("held serials = %v, want [1 2]", got)
	}
	if at := readIssue(t, pool, key).Phase; at != phase.Reviewing {
		t.Fatalf("issue stands in %s, want reviewing", at)
	}
	consumer, err := js.Consumer(ctx, "ENVOY_NOTIFICATIONS", "legion-go-ACME-dispatch")
	if err != nil {
		t.Fatal(err)
	}
	info, err := consumer.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.Delivered.Consumer != 2 {
		t.Fatalf("durable delivered %d messages, want exactly 2: serial 1 was ACKed before restart", info.Delivered.Consumer)
	}
	t.Logf("old serial 1 ACK=%d; first boot pages %v; second and third boots read nothing; new serial 2 ACK=%d; durable delivered=%d; held=[1 2]; phase=reviewing",
		firstAck, firstReads, secondAck, info.Delivered.Consumer)
}

// heldIssueLog is a Dispatch stand-in in front of board that holds the first read of key's event
// log until the test releases it (releaseRead) or the read's own context ends: arrived is closed
// when that read reaches the hold, and ended once it leaves it. Every other request is board's.
type heldIssueLog struct {
	board *liveDispatch
	key   string

	first, release           sync.Once
	arrived, ended, released chan struct{}
}

func (h *heldIssueLog) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	held := false
	if r.Method == http.MethodGet && r.URL.Path == "/api/v1/issues/"+h.key+"/events" && r.URL.Query().Has("after") {
		h.first.Do(func() { held = true })
	}
	if held {
		close(h.arrived)
		select {
		case <-h.released:
		case <-r.Context().Done():
		}
		close(h.ended)
		if r.Context().Err() != nil {
			return
		}
	}
	h.board.ServeHTTP(w, r)
}

// releaseRead lets the held read through.
func (h *heldIssueLog) releaseRead() {
	h.release.Do(func() { close(h.released) })
}

// ACME-9 is an issue of the project the workflow has not recorded and Dispatch's listing names, its
// log one state event, serial 1 at 5. The daemon boots against a stand-in that holds the first read
// of ACME-9's log until the test releases it (heldIssueLog). The boot ends and each durable consumer
// has a pull waiting while that read is still held, and once the test releases it, the daemon holds
// serial 1 and ACME-9's cursor in check_state_cursors. Control: with every listed issue read in the
// boot's probe, the boot's read of ACME-9 is held until its deadline before the consumers start,
// and the test fails at its check that the read was still held once they started.
func TestTheBootStartsItsConsumersBeforeAnUnrecordedIssuesLogIsRead(t *testing.T) {
	t.Parallel()
	const key = "ACME-9"
	board := newLiveDispatch(t, "ACME")
	board.lists = true
	// Not handed to Legion and not a todo, so the boot's listing admits nothing of it.
	board.place(key, "in_progress", "", false)
	board.sequence(key, "U", 5)
	board.logEvents(key, passedAt(t, key, 5, 1, statesHeadOne, "k1", "k1"))
	hold := &heldIssueLog{board: board, key: key, arrived: make(chan struct{}), ended: make(chan struct{}), released: make(chan struct{})}
	server := httptest.NewServer(hold)
	t.Cleanup(server.Close)
	t.Cleanup(hold.releaseRead)
	r := &stalledPagesRig{t: t, pool: isolatedOutboxPool(t)}
	natsURL := workflowNATS(t)
	r.js = workflowJetStream(t, natsURL)
	r.cfg = workflowConfigOn(t, natsURL, func(*testing.T, string) string { return server.URL })
	r.cfg.Project, r.cfg.Projects = "ACME", map[string]config.Project{"ACME": {}}
	r.cfg.PostgresDSN = r.pool.Config().ConnString()
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	startDaemon(t, r.cfg, o)

	testwait.Receive(t, "the read of ACME-9's log to reach the hold", hold.arrived)
	r.consumersStarted()
	select {
	case <-hold.ended:
		t.Fatal("the read of ACME-9's log ended before the durable consumers started: the boot read the unrecorded issue before it started them")
	default:
	}
	if got := heldSerials(t, r.pool, key); len(got) != 0 {
		t.Fatalf("ACME-9 holds serials %v while its read is held, want none", got)
	}
	hold.releaseRead()
	testwait.Eventually(t, "ACME-9's serial 1 held once its read is released", func() bool {
		return slices.Equal(heldSerials(t, r.pool, key), []string{"1"})
	})
	testwait.Eventually(t, "ACME-9's cursor kept once its read is released", func() bool {
		return slices.Equal(textRows(t, r.pool, `select seq::text from check_state_cursors where issue = $1`, key), []string{"5"})
	})
}
