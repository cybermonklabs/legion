package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// readingRecords is the workflow's records of project ACME as openWorkflow builds them for the
// read of check states: a write that brings an issue into the set the boot's catch-up reads queues
// that read (projectRecords.readsCheckStates). Nothing is woken: a test runs the rows itself.
func readingRecords() projectRecords {
	return projectRecords{Store: record.NewStore(), project: "ACME", readsCheckStates: true}
}

// putThrough writes issue standing at at through records, in a transaction of its own.
func putThrough(t *testing.T, pool *store.Pool, records record.Store, issue record.Issue, at phase.Phase) {
	t.Helper()
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, _ *record.Postgres) error {
		_, err := seedIssueAt(ctx, tx, records, issue, at)
		return err
	})
}

// restand writes issue standing at at through records, in a transaction of its own, with no seed
// of its run: a later write of a recorded issue, or the record of another project's issue, which
// the daemon's records read back as none (projectRecords.Issue).
func restand(t *testing.T, pool *store.Pool, records record.Store, issue record.Issue, at phase.Phase) {
	t.Helper()
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, _ *record.Postgres) error {
		return records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: at})
	})
}

// standingAcme is key, a root of project ACME at generation, standing at at with the status at
// shows, on the record and on the board alike.
func standingAcme(key string, at phase.Phase, generation uint64) record.Issue {
	issue := acmeIssue(key, at, workflow.PhaseStatus(at))
	issue.DispatchStatus, issue.Generation, issue.TreeGeneration = issue.Status, generation, generation
	return issue
}

// statesReadRows is how many check_states_read rows of key the outbox holds.
func statesReadRows(t *testing.T, pool *store.Pool, key string) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = $2`,
		key, string(record.OutboxKindCheckStatesRead)).Scan(&rows); err != nil {
		t.Fatalf("count the check_states_read rows of %s: %v", key, err)
	}
	return rows
}

// drainStatesReads runs every due row of key's documents lane through w's outbox, the lane a
// check_states_read row runs on.
func drainStatesReads(t *testing.T, w *workflowRuntime, key string) {
	t.Helper()
	if drained, _ := w.newOutbox(nil, nil, nil, nil, false).drain(context.Background(), key, record.LaneKinds(record.LaneDocuments)); !drained {
		t.Fatalf("the documents lane of %s did not drain", key)
	}
}

// The workflow's write of an issue queues the read of its check states exactly where the write
// brings the issue into the set the boot's catch-up reads, which is neither done nor lingering:
// ACME-1's first record, in implementing, queues one row, and its next write, in testing, none, as
// it is in the set already; ACME-2's first record, at done, and ACME-3's, done and lingering,
// queue none, and ACME-2's re-admission at generation 2 queues one, since no boot read its log while
// it was done; a record of another project's issue queues none. Controls: with the record the write
// found left out of the rule, ACME-1's second write queues a second row; with only a first record
// counted, ACME-2's re-admission queues none.
func TestTheWriteThatBringsAnIssueIntoTheCatchUpQueuesTheReadOfItsCheckStates(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := readingRecords()

	putThrough(t, pool, records, standingAcme("ACME-1", phase.Implementing, 1), phase.Implementing)
	if got := statesReadRows(t, pool, "ACME-1"); got != 1 {
		t.Fatalf("check_states_read rows of ACME-1 after its first record = %d, want 1", got)
	}
	restand(t, pool, records, standingAcme("ACME-1", phase.Testing, 1), phase.Testing)
	if got := statesReadRows(t, pool, "ACME-1"); got != 1 {
		t.Fatalf("check_states_read rows of ACME-1 after a write of it already in the set = %d, want still 1", got)
	}

	putThrough(t, pool, records, standingAcme("ACME-2", phase.Done, 1), phase.Done)
	lingering := standingAcme("ACME-3", phase.Done, 1)
	until := time.Now().Add(time.Hour).UTC()
	lingering.LingerUntil = &until
	putThrough(t, pool, records, lingering, phase.Done)
	for _, key := range []string{"ACME-2", "ACME-3"} {
		if got := statesReadRows(t, pool, key); got != 0 {
			t.Fatalf("check_states_read rows of %s, first recorded done = %d, want none: no boot reads a done or lingering issue's log", key, got)
		}
	}
	restand(t, pool, records, standingAcme("ACME-2", phase.Implementing, 2), phase.Implementing)
	if got := statesReadRows(t, pool, "ACME-2"); got != 1 {
		t.Fatalf("check_states_read rows of ACME-2 after its re-admission from done = %d, want 1", got)
	}

	other := standingAcme("OTHR-1", phase.Implementing, 1)
	other.Project = "OTHR"
	restand(t, pool, records, other, phase.Implementing)
	if got := statesReadRows(t, pool, "OTHR-1"); got != 0 {
		t.Fatalf("check_states_read rows of OTHR-1, another project's issue = %d, want none", got)
	}
}

// The read of an issue the workflow first records after the boot fills the fence of the move that
// waits on it. ACME-1's log holds k1 and k2 at its head, serials 1 and 2, which no consumer
// delivered; the boot's catch-up reads nothing of ACME-1, which the workflow does not record yet.
// The workflow then records ACME-1 in testing, its tester completes with a test record naming
// serial 2, and the move waits for the fence. The row the first record queued runs on ACME-1's
// documents lane: it reads the log once, from 0, holds both states and both serials, raises the
// cursor to 11, the move is decided, and ACME-1 goes to reviewing. Control: with the row reading
// nothing, ACME-1 stays in testing with no state held.
func TestTheReadOfAnIssueFirstRecordedAfterTheBootDecidesTheMoveThatWaitsOnIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	client := &stateLogs{logs: map[string][]json.RawMessage{"ACME-1": {
		payloadWith(t, passedAt(t, "ACME-1", 10, statesHeadOne, "k1", "k1", "k2"), map[string]any{"serial": 1}),
		payloadWith(t, passedAt(t, "ACME-1", 11, statesHeadOne, "k2", "k1", "k2"), map[string]any{"serial": 2}),
	}}}
	pool, w := checkStatesRig(t, client)
	w.records = readingRecords()
	if err := w.catchUpCheckStates(ctx); err != nil {
		t.Fatalf("the boot's catch-up: %v", err)
	}
	if got := client.readsOf("ACME-1"); len(got) != 0 {
		t.Fatalf("the boot read ACME-1's log %v, want no read of an issue the workflow does not record", got)
	}

	putThrough(t, pool, w.records, standingAcme("ACME-1", phase.Testing, 1), phase.Testing)
	testerCompletes(t, w, "ACME-1", statesHeadOne, 2)
	if got := readIssue(t, pool, "ACME-1").Phase; got != phase.Testing {
		t.Fatalf("ACME-1 stands in %s after its tester's report, before the read, want testing: the move waits for the fence, the case's own premise", got)
	}

	drainStatesReads(t, w, "ACME-1")
	if got, want := heldStates(t, pool, "ACME-1", statesHeadOne), []string{"k1=yes", "k2=yes"}; !slices.Equal(got, want) {
		t.Fatalf("the states ACME-1 holds at its head after the read = %v, want %v", got, want)
	}
	if got := statesCursor(t, pool, "ACME-1"); got != 11 {
		t.Fatalf("ACME-1's cursor after the read = %d, want 11", got)
	}
	if got := readIssue(t, pool, "ACME-1").Phase; got != phase.Reviewing {
		t.Fatalf("ACME-1 stands in %s after the read, want reviewing: the read holds serials 1 and 2, the tester's fence", got)
	}
	if got, want := client.readsOf("ACME-1"), []string{"ACME-1>0"}; !slices.Equal(got, want) {
		t.Fatalf("the reads of ACME-1's log = %v, want %v", got, want)
	}
	if got := statesReadRows(t, pool, "ACME-1"); got != 0 {
		t.Fatalf("check_states_read rows of ACME-1 after the read = %d, want none: the read finished its row", got)
	}
}

// refusingPages is a Dispatch stand-in serving one issue's log statesPage events a page, as
// Dispatch's events route pages it, that refuses the read after refuseAfter once with a 502, as a
// read that fails partway through its log; reads is each read it answered or refused, as key>after.
type refusingPages struct {
	awaitingDispatch
	log         []json.RawMessage
	refuseAfter int64

	mu      sync.Mutex
	refused bool
	reads   []string
}

func (d *refusingPages) EventsPage(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
	d.mu.Lock()
	d.reads = append(d.reads, fmt.Sprintf("%s>%d", key, after))
	refuse := after == d.refuseAfter && !d.refused
	d.refused = d.refused || refuse
	d.mu.Unlock()
	if refuse {
		return dispatch.EventPage{}, &dispatch.Error{Status: http.StatusBadGateway, Message: http.StatusText(http.StatusBadGateway)}
	}
	page := dispatch.EventPage{Last: after}
	for _, raw := range d.log {
		var event struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			return dispatch.EventPage{}, err
		}
		if event.Seq <= after {
			continue
		}
		if len(page.Events) == statesPage {
			page.More = true
			break
		}
		page.Events, page.Last = append(page.Events, raw), event.Seq
	}
	return page, nil
}

// answered is every read the stand-in answered or refused, in order.
func (d *refusingPages) answered() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.reads)
}

// A run of the read that fails partway through the log, as one a daemon that dies inside it ends,
// keeps what it applied, and the row's next run reads on from the cursor, not from the start.
// ACME-1's log is three pages (pagedStatesLog); the first run applies page one, k1 and k2, raises
// the cursor to its last sequence, 209, and fails at Dispatch's refusal of page two, leaving its
// row in the outbox. The row's next run reads after 209 and applies k3 to k5, and the cursor ends
// at 410. Control: with each run reading from the start, the second run reads ACME-1>0 again.
func TestTheReadOfCheckStatesReadsOnFromTheCursorAfterARunThatFailed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	client := &refusingPages{log: pagedStatesLog(t), refuseAfter: pageOneEnd}
	pool, w := checkStatesRig(t, client)
	w.records = readingRecords()
	putThrough(t, pool, w.records, standingAcme("ACME-1", phase.Implementing, 1), phase.Implementing)

	drainStatesReads(t, w, "ACME-1")
	if got, want := heldStates(t, pool, "ACME-1", statesHeadOne), []string{"k1=yes", "k2=yes"}; !slices.Equal(got, want) || statesCursor(t, pool, "ACME-1") != pageOneEnd {
		t.Fatalf("after the run that failed ACME-1 holds %v at cursor %d, want %v at %d", got, statesCursor(t, pool, "ACME-1"), want, pageOneEnd)
	}
	if got := statesReadRows(t, pool, "ACME-1"); got != 1 {
		t.Fatalf("check_states_read rows of ACME-1 after the run that failed = %d, want its row kept", got)
	}

	// Due a minute back, whatever the database's clock reads against the outbox's.
	if _, err := pool.Exec(ctx, `update outbox set next_at = now() - interval '1 minute' where issue = 'ACME-1' and kind = $1`,
		string(record.OutboxKindCheckStatesRead)); err != nil {
		t.Fatalf("make the row due again: %v", err)
	}
	drainStatesReads(t, w, "ACME-1")
	if got, want := heldStates(t, pool, "ACME-1", statesHeadOne), []string{"k1=yes", "k2=yes", "k3=yes", "k4=yes", "k5=yes"}; !slices.Equal(got, want) || statesCursor(t, pool, "ACME-1") != 410 {
		t.Fatalf("after the row's next run ACME-1 holds %v at cursor %d, want %v at 410", got, statesCursor(t, pool, "ACME-1"), want)
	}
	if got, want := client.answered(), []string{"ACME-1>0", "ACME-1>209", "ACME-1>209", "ACME-1>409"}; !slices.Equal(got, want) {
		t.Fatalf("the reads of ACME-1's log = %v, want %v: the next run reads on from the cursor", got, want)
	}
	if got := statesReadRows(t, pool, "ACME-1"); got != 0 {
		t.Fatalf("check_states_read rows of ACME-1 after its next run = %d, want none", got)
	}
}

// A row whose issue is done by the time it runs reads nothing, as the boot reads no done issue's
// log, and finishes. ACME-4's first record, in implementing, queues the read; ACME-4 is done before
// the row runs. Control: with the row reading whatever its issue stands at, it reads ACME-4>0.
func TestTheReadOfCheckStatesReadsNothingOfAnIssueDoneWhenItRuns(t *testing.T) {
	t.Parallel()
	client := &stateLogs{logs: map[string][]json.RawMessage{"ACME-4": {passedAt(t, "ACME-4", 40, statesHeadOne, "k1", "k1")}}}
	pool, w := checkStatesRig(t, client)
	w.records = readingRecords()
	putThrough(t, pool, w.records, standingAcme("ACME-4", phase.Implementing, 1), phase.Implementing)
	restand(t, pool, w.records, standingAcme("ACME-4", phase.Done, 1), phase.Done)
	if got := statesReadRows(t, pool, "ACME-4"); got != 1 {
		t.Fatalf("check_states_read rows of ACME-4 before the run = %d, want the one its first record queued", got)
	}

	drainStatesReads(t, w, "ACME-4")
	if got := client.readsOf("ACME-4"); len(got) != 0 {
		t.Fatalf("the run read ACME-4's log %v, want no read of a done issue", got)
	}
	if got := statesReadRows(t, pool, "ACME-4"); got != 0 {
		t.Fatalf("check_states_read rows of ACME-4 after the run = %d, want none: the run finished its row", got)
	}
}
