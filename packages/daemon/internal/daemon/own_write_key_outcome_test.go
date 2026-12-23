package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// The tests of what Dispatch's keyed layer answers a status write the daemon made under a key and
// sent again: a key past its window, whose repeat Dispatch runs afresh; KEY_COMMITTED, which says
// that some transaction of the key's request committed and not which one, so the issue's Dispatch
// event log decides; and a close whose settlement of its documents commits aside from the request
// and marks no key, so the repeat is answered the close's own kept answer. Every answer is the real
// scratch Dispatch's. A test changes only what a day's wait or a lost answer leaves in the key's own
// row of Dispatch's request_keys, with the statements Dispatch's own keyed-layer tests use
// (request_keys_test.go: TestAKeyPastItsWindowIsUnusedAgain's age and loseAnswer), each scoped to
// the one key's row. No test writes committed_at, which only the key's own request's transactions
// set, and none builds a Dispatch answer.

// scratchAgentKeyLogin is the login a scratch Dispatch keeps the keys of the shared agent bearer
// under (Dispatch's requestKeyAgentToken): the bearer the daemon's client sends.
const scratchAgentKeyLogin = "agent-token"

// expireScratchKey ages a key's row past the key's window (IdempotencyKeyTTL, a day), as
// TestAKeyPastItsWindowIsUnusedAgain ages one: a repeat that finds the row before the sweep does
// takes the key as unused, deletes the row and runs the request again.
const expireScratchKey = `update request_keys set created_at = now() - interval '25 hours'
	where login = $1 and idempotency_key = $2`

// loseScratchAnswer leaves a key's row as a Dispatch process that died after its request committed,
// and before the answer was kept, leaves it (loseAnswer of Dispatch's request_keys_test.go): the
// stored answer cleared and the lease long lapsed. It touches only a row beside a commit its
// request's own transaction marked, and it writes no committed_at.
const loseScratchAnswer = `update request_keys set status = null, headers = null, response = null,
	leased_at = now() - interval '2 minutes'
	where login = $1 and idempotency_key = $2 and committed_at is not null`

// scratchKeyRow is a scratch Dispatch's request_keys row of one key of the shared agent bearer: the
// status of the answer it keeps (0 for none), whether its request committed a write (committed_at),
// and whether the row stands past the key's window.
type scratchKeyRow struct {
	status    int
	committed bool
	expired   bool
}

// readScratchKey reads key's row from the scratch Dispatch database at database.
func readScratchKey(ctx context.Context, database, key string) (scratchKeyRow, error) {
	conn, err := pgx.Connect(ctx, database)
	if err != nil {
		return scratchKeyRow{}, fmt.Errorf("connect to Dispatch's database: %w", err)
	}
	defer conn.Close(ctx)
	var row scratchKeyRow
	var status *int
	if err := conn.QueryRow(ctx, `select status, committed_at is not null, created_at < now() - interval '24 hours'
		from request_keys where login = $1 and idempotency_key = $2`, scratchAgentKeyLogin, key).Scan(&status, &row.committed, &row.expired); err != nil {
		return scratchKeyRow{}, fmt.Errorf("read the row of the key %s: %w", key, err)
	}
	if status != nil {
		row.status = *status
	}
	return row, nil
}

// updateScratchKey runs statement, expireScratchKey or loseScratchAnswer, on key's row of the
// scratch Dispatch database at database, and answers how many rows it changed.
func updateScratchKey(ctx context.Context, database, statement, key string) (int64, error) {
	conn, err := pgx.Connect(ctx, database)
	if err != nil {
		return 0, fmt.Errorf("connect to Dispatch's database: %w", err)
	}
	defer conn.Close(ctx)
	tag, err := conn.Exec(ctx, statement, scratchAgentKeyLogin, key)
	if err != nil {
		return 0, fmt.Errorf("update the row of the key %s: %w", key, err)
	}
	return tag.RowsAffected(), nil
}

// scratchKeyOf is readScratchKey on the test's own goroutine.
func scratchKeyOf(t *testing.T, database, key string) scratchKeyRow {
	t.Helper()
	row, err := readScratchKey(context.Background(), database, key)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// ownWriteRowText is one row of the daemon's fenced status writes as ownWriteRowsIn reads it.
func ownWriteRowText(reading int64, status string, requester claim.Role, person string) string {
	quoted := func(value string) string {
		if value == "" {
			return `""`
		}
		return value
	}
	return fmt.Sprintf("(%d,%s,%s,%s)", reading, status, quoted(string(requester)), quoted(person))
}

// ownWriteOperationAt is the key and the landed sequence of issue's row at reading.
func ownWriteOperationAt(t *testing.T, pool *store.Pool, issue string, reading int64) (string, int64) {
	t.Helper()
	var operation string
	var landed int64
	if err := pool.QueryRow(context.Background(), `select operation, landed_seq from own_write_askers where issue = $1 and reading_seq = $2`,
		issue, reading).Scan(&operation, &landed); err != nil {
		t.Fatalf("read the row of %s at %d: %v", issue, reading, err)
	}
	return operation, landed
}

// failureOf is a route's refusal as it answered it.
func failureOf(t *testing.T, answer *httptest.ResponseRecorder) api.Failure {
	t.Helper()
	var failure api.Failure
	if err := json.Unmarshal(answer.Body.Bytes(), &failure); err != nil {
		t.Fatalf("decode the refusal %d %s: %v", answer.Code, answer.Body, err)
	}
	return failure
}

// keyedStatusSend is one status request a route sent through a test's client, and Dispatch's
// real answer to it.
type keyedStatusSend struct {
	reading dispatch.Issue
	status  string
	key     string
	err     error
}

// expiredKeyRetry is the real Dispatch client of a second set_status request of an original
// write, the same status asked by the same asker at the same reading
// (record.OwnWriteAsker.SameWrite), which the route sends again under the original's key. Its
// route's read of the child is a real read, taken before the original write goes and held until
// the test releases it, so the route's own check of the caller's reading passes and the request
// reaches Dispatch's keyed layer at that reading. It keeps each status request it sends with
// Dispatch's answer, which the route gets unchanged.
type expiredKeyRetry struct {
	dispatch.Client
	reading  *fenceOrderGate
	readOnce sync.Once
	mu       sync.Mutex
	sent     []keyedStatusSend
}

func (d *expiredKeyRetry) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	read, err := d.Client.IssueRow(ctx, key)
	if err == nil && key == mnwChild {
		d.readOnce.Do(func() { err = d.reading.hold(ctx) })
	}
	return read, err
}

func (d *expiredKeyRetry) SetStatusAtKeyed(ctx context.Context, reading dispatch.Issue, status, key string) (dispatch.Issue, error) {
	written, err := d.Client.SetStatusAtKeyed(ctx, reading, status, key)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sent = append(d.sent, keyedStatusSend{reading: reading, status: status, key: key, err: err})
	return written, err
}

func (d *expiredKeyRetry) sends() []keyedStatusSend {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.sent)
}

// lostRefusalDispatch is the real Dispatch client of an original set_status request that Dispatch
// refuses, and whose refusal its route never gets: a real message overtakes the request's reading
// first, as causalRefused's does, Dispatch refuses the request ISSUE_CHANGED and keeps that answer
// under its key, and the connection then ends, so the route cannot tell whether its write landed.
type lostRefusalDispatch struct {
	dispatch.Client
	mu   sync.Mutex
	sent []keyedStatusSend
}

var errLostRefusal = errors.New("the connection ended before Dispatch's answer to the status request arrived")

func (d *lostRefusalDispatch) SetStatusAtKeyed(ctx context.Context, reading dispatch.Issue, status, key string) (dispatch.Issue, error) {
	if err := d.Client.PostMessage(ctx, reading.Key, "A message committed after the status writer's reading.", ""); err != nil {
		return dispatch.Issue{}, err
	}
	_, err := d.Client.SetStatusAtKeyed(ctx, reading, status, key)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sent = append(d.sent, keyedStatusSend{reading: reading, status: status, key: key, err: err})
	return dispatch.Issue{}, errLostRefusal
}

func (d *lostRefusalDispatch) sends() []keyedStatusSend {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.sent)
}

// startKeyedStatusRoute starts the real set_status route over client for asker, who decided todo
// on the child at sequence: the operator's grant for a person, a session's controller grant for
// the controller, as beginCausalRoute mints them.
func startKeyedStatusRoute(t *testing.T, r *causalRig, client dispatch.Client, asker claim.Role, session string, sequence int64) *fenceOrderHTTP {
	t.Helper()
	var grant credential.Grant
	var err error
	switch asker {
	case record.RequesterPerson:
		grant, err = r.grants.MintOperatorController(1)
	case claim.RoleController:
		grant, err = r.grants.MintController(session, 1)
	default:
		t.Fatalf("set_status takes no asker %s", asker)
	}
	if err != nil {
		t.Fatal(err)
	}
	return startFenceOrderHTTP(t, fenceOrderAPI(r, client), "/legion/v1/issues/status", map[string]any{
		"grantId": grant.ID, "issue": mnwChild, "status": "todo", "expectedSequence": sequence,
	})
}

// runExpiredKeyRetry is one row of TestAnExpiredKeysFreshRefusalKeepsTheOriginalRequestAgainstScratchDispatch:
// asker's original todo on the closed child, committed with its answer lost or refused with its
// refusal lost, and asker's second request of that same write after the original's key expired.
func runExpiredKeyRetry(t *testing.T, asker claim.Role, committed bool) {
	t.Helper()
	d, client, rootSeq := causalDispatch(t)
	r := newCausalRig(t, d, client, rootSeq, isolatedOutboxPool(t))
	database := d.server.database
	reading, err := client.IssueRow(r.ctx, mnwChild)
	if err != nil {
		t.Fatal(err)
	}
	person := ""
	if asker == record.RequesterPerson {
		person = operatorPersonOfRoute
	}

	retry := &expiredKeyRetry{Client: client, reading: newFenceOrderGate()}
	defer retry.reading.open()
	again := startKeyedStatusRoute(t, r, retry, asker, "ses-expired-key-retry", reading.LastSeq)
	receiveBeforeAnswer[struct{}](t, "the second request of the write to hold its real reading of the child", retry.reading.reached, again)

	var original *causalRouteCall
	var key string
	if committed {
		original = r.beginCausalRoute(t, asker, causalLostCommitted)
		if !original.finished || len(original.remote.keys) != 1 || original.readingSeq != reading.LastSeq || original.own != nil ||
			original.echo == nil || original.request == nil {
			t.Fatalf("the original write = %+v, want one keyed request at %d that committed its todo and lost its answer", original, reading.LastSeq)
		}
		key = original.remote.keys[0]
	} else {
		lost := &lostRefusalDispatch{Client: client}
		answer := startKeyedStatusRoute(t, r, lost, asker, "ses-expired-key-original", reading.LastSeq).finish(t)
		sent := lost.sends()
		var refusal *dispatch.Error
		if answer.Code != http.StatusBadGateway || len(sent) != 1 || sent[0].reading.LastSeq != reading.LastSeq ||
			!errors.As(sent[0].err, &refusal) || refusal.Code != "ISSUE_CHANGED" || !refusal.Echoed || refusal.Replayed {
			t.Fatalf("the original write = %d %s, sends %+v; want 502 over Dispatch's fresh ISSUE_CHANGED at %d that the route never got",
				answer.Code, answer.Body, sent, reading.LastSeq)
		}
		key = sent[0].key
	}
	rows := []string{ownWriteRowText(reading.LastSeq, "todo", asker, person)}
	if got := ownWriteRowsIn(t, r.pool, mnwChild); !slices.Equal(got, rows) {
		t.Fatalf("the rows after the original write = %q, want its own, %q", got, rows)
	}

	// The original key's row as Dispatch kept it, then past its window.
	kept := scratchKeyOf(t, database, key)
	wantKept := http.StatusOK
	if !committed {
		wantKept = http.StatusConflict
	}
	if kept.status != wantKept || kept.committed != committed || kept.expired {
		t.Fatalf("Dispatch's row of the original key = %+v, want its answer %d kept, committed %t, inside its window", kept, wantKept, committed)
	}
	if aged, err := updateScratchKey(context.Background(), database, expireScratchKey, key); err != nil || aged != 1 {
		t.Fatalf("age the original key's row past its window: %d rows, %v; want exactly its one row", aged, err)
	}
	if aged := scratchKeyOf(t, database, key); !aged.expired || aged.status != kept.status || aged.committed != kept.committed {
		t.Fatalf("Dispatch's row of the original key after the aging = %+v, want %+v past its window", aged, kept)
	}
	before, err := client.IssueRow(r.ctx, mnwChild)
	if err != nil {
		t.Fatal(err)
	}

	retry.reading.open()
	answer := again.finish(t)
	if answer.Code != http.StatusConflict || failureOf(t, answer).Code != "ISSUE_CHANGED" {
		t.Fatalf("the second request of the write = %d %s, want 409 ISSUE_CHANGED", answer.Code, answer.Body)
	}
	sent := retry.sends()
	var refusal *dispatch.Error
	if len(sent) != 1 || sent[0].key != key || sent[0].reading.LastSeq != reading.LastSeq || sent[0].status != "todo" ||
		!errors.As(sent[0].err, &refusal) || refusal.Code != "ISSUE_CHANGED" || !refusal.Echoed || refusal.Replayed ||
		dispatch.VerdictOf(sent[0].err) != dispatch.Refused {
		t.Fatalf("the second request sent %+v, want one todo at %d under the original key %s, refused ISSUE_CHANGED afresh: named back, not replayed",
			sent, reading.LastSeq, key)
	}
	if fresh := scratchKeyOf(t, database, key); fresh.expired || fresh.status != http.StatusConflict || fresh.committed {
		t.Fatalf("Dispatch's row of the key after the second request = %+v, want the fresh run's own: 409 kept, nothing committed, inside its window", fresh)
	}
	if after, err := client.IssueRow(r.ctx, mnwChild); err != nil || after.LastSeq != before.LastSeq || after.Status != before.Status {
		t.Fatalf("Dispatch after the second request = %+v, %v; want it as it stood, %+v", after, err, before)
	}
	if got := ownWriteRowsIn(t, r.pool, mnwChild); !slices.Equal(got, rows) {
		t.Fatalf("the rows after the fresh refusal = %q, want the original's kept with its asker, %q", got, rows)
	}
	if operation, landed := ownWriteOperationAt(t, r.pool, mnwChild, reading.LastSeq); operation != key || landed != 0 {
		t.Fatalf("the original row = operation %q landed %d, want %q unsettled", operation, landed, key)
	}
	if requests := r.requests(mnwChild); len(requests) != 0 {
		t.Fatalf("the requests before the event log settled the original = %+v, want none", requests)
	}
	events := loggedEventsAfter(t, client, mnwChild, reading.LastSeq)
	statusEvents := issueFactsOf(events)

	if !committed {
		if len(events) != 1 || events[0].kind != "message.created" || len(statusEvents) != 0 {
			t.Fatalf("the events after the original reading = %+v, want only the message that overtook it, no status event", events)
		}
		// The next write past the message: its own fact would pass over the original's reading, so
		// its preparation reads the event log, which holds no status event of the original's, and
		// drops the original's row before the fact applies (intake.SettleOwnWrites).
		fresh := r.beginCausalRoute(t, record.RequesterPerson, causalLanded)
		if fresh.readingSeq != reading.LastSeq+1 || fresh.own == nil || fresh.echo == nil || fresh.request == nil {
			t.Fatalf("the next write = %+v, want its committed request past the message at %d", fresh, reading.LastSeq+1)
		}
		fresh.releaseOnce.Do(func() { close(fresh.release) })
		answer := testwait.Receive(t, "the next write to apply its own fact", fresh.done)
		fresh.finished, fresh.ownApplied = true, true
		if answer.Code != http.StatusOK {
			t.Fatalf("the next write = %d %s, want 200", answer.Code, answer.Body)
		}
		r.consumerApply(t, *fresh.echo)
		fresh.echoApplied = true
		if left := ownWriteRowsIn(t, r.pool, mnwChild); len(left) != 0 {
			t.Fatalf("the rows after the next write's fact and event = %q, want none", left)
		}
		r.started(mnwChild, 2, record.RequesterPerson)
		r.assertCausalRequests(t, [2]*causalRouteCall{nil, fresh}, []causalRouteAction{{write: 1, kind: "own"}, {write: 1, kind: "echo"}})
		return
	}

	if len(statusEvents) != 1 || statusEvents[0].Seq != original.echo.Seq || before.LastSeq != original.echo.Seq {
		t.Fatalf("the status events after the original reading = %+v, Dispatch at %d; want only the original's todo at %d",
			statusEvents, before.LastSeq, original.echo.Seq)
	}
	// A later todo of another asker on the child the original reopened: its own fact would pass over
	// the original's event, so its preparation applies that event first, from the event log, with
	// the original's asker, and the later todo only reasserts the status of the change it opened.
	laterAsker := claim.RoleController
	if asker == claim.RoleController {
		laterAsker = record.RequesterPerson
	}
	later := r.beginCausalRoute(t, laterAsker, causalLanded)
	if later.readingSeq != original.echo.Seq || later.own == nil || later.echo == nil {
		t.Fatalf("the later write = %+v, want its committed todo past the original's at %d", later, original.echo.Seq)
	}
	later.releaseOnce.Do(func() { close(later.release) })
	answer = testwait.Receive(t, "the later write to apply its own fact after the original's event", later.done)
	later.finished, later.ownApplied = true, true
	if answer.Code != http.StatusOK {
		t.Fatalf("the later write = %d %s, want 200", answer.Code, answer.Body)
	}
	if left := ownWriteRowsIn(t, r.pool, mnwChild); len(left) != 0 {
		t.Fatalf("the rows after the event log applied the original = %q, want none", left)
	}
	r.started(mnwChild, 2, asker)
	// The consumer's own deliveries of both events come after and change nothing.
	r.consumerApply(t, *original.echo)
	original.echoApplied = true
	r.consumerApply(t, *later.echo)
	later.echoApplied = true
	r.started(mnwChild, 2, asker)
	r.assertCausalRequests(t, [2]*causalRouteCall{original, later},
		[]causalRouteAction{{write: 0, kind: "write"}, {write: 1, kind: "write"}, {write: 1, kind: "own"}, {write: 0, kind: "echo"}, {write: 1, kind: "echo"}})
}

// A status write a caller asked for whose answer never reached its route, and a second request of
// that same write, the same status asked by the same asker at the same reading, which the route
// sends again under the original's key (record.OwnWriteAsker.SameWrite). The second request's real
// read of the child is taken before the original write goes and held, so the route's own check of
// the caller's reading passes and the request reaches Dispatch at that stale reading. Before it is
// released, the original key's row in Dispatch's own request_keys is aged past the key's window: a
// day's wait. Dispatch then takes the key as unused, runs the request afresh and refuses it
// ISSUE_CHANGED, naming the key back and not replayed, and keeps that run's own row. The refusal is
// a verdict on the repeat alone and says nothing of the original request, so the route answers 409
// and keeps the original's row with its asker, and no request is recorded. The issue's event log
// settles the row once a later write's own fact would pass over it (catchUpOwnWrites, from the
// route's prepareObserved). An original that committed is applied as its own event with its
// asker: its request stands exactly once, carried by the change it opened, the later todo only
// reasserts that change's status, and the consumer's late delivery of either event changes
// nothing. An original Dispatch refused left a message and no status event past its reading, so
// the log drops its row and the later write's request stands alone. Each request then meets its
// asker's withdrawal and close rules (assertCausalRequests).
func TestAnExpiredKeysFreshRefusalKeepsTheOriginalRequestAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		asker     claim.Role
		committed bool
	}{
		{name: "committed-with-its-answer-lost/person", asker: record.RequesterPerson, committed: true},
		{name: "committed-with-its-answer-lost/controller", asker: claim.RoleController, committed: true},
		{name: "refused-with-its-refusal-lost/controller", asker: claim.RoleController, committed: false},
	} {
		t.Run(row.name, func(t *testing.T) { runExpiredKeyRetry(t, row.asker, row.committed) })
	}
}

// closeSend is one request of close_root's status write, and Dispatch's real answer to it.
type closeSend struct {
	write   dispatch.AcceptanceWrite
	written dispatch.Issue
	err     error
}

// eventsRead is one read of an issue's event log the route made through a test's client: the
// issue, the sequence it read after, and how many close requests the client had sent by then.
type eventsRead struct {
	issue string
	after int64
	sent  int
}

// lostCloseAnswer is the real Dispatch client of close_root, but for the answer to the close's
// first request. Once Dispatch has answered that request, landed or refused ISSUE_CHANGED, and has
// kept that answer under its key, the route gets a broken connection in place of the answer, and
// the client leaves the key's row as a Dispatch process that died between the request's commit and
// the keeping of its answer leaves it (loseScratchAnswer). That statement clears only an answer kept
// beside a commit the key's request marked, so the row of a request that committed nothing keeps
// its answer, as when the connection ends after Dispatch kept it. Every request is the route's own,
// sent by the route through the real client, and every other answer is Dispatch's, unchanged: the
// route's own retry under the same key meets what Dispatch makes of the row. A first answer of any
// other kind, or a row the client cannot read or change, goes to the route as it came. It records
// each read of an event log the route makes, and passes the read to Dispatch unchanged.
type lostCloseAnswer struct {
	dispatch.Client
	database string
	mu       sync.Mutex
	sent     []closeSend
	reads    []eventsRead
	// kept is the first request's key row as Dispatch kept it, lost the rows loseScratchAnswer
	// changed, and lostErr why it could not read or change them.
	kept    scratchKeyRow
	lost    int64
	lostErr error
}

var errCloseAnswerLost = errors.New("the connection ended before Dispatch's answer to the close arrived")

func (d *lostCloseAnswer) SetAcceptanceStatus(ctx context.Context, write dispatch.AcceptanceWrite) (dispatch.Issue, error) {
	written, err := d.Client.SetAcceptanceStatus(ctx, write)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sent = append(d.sent, closeSend{write: write, written: written, err: err})
	var refusal *dispatch.Error
	if len(d.sent) != 1 || err != nil && (!errors.As(err, &refusal) || refusal.Code != "ISSUE_CHANGED") {
		return written, err
	}
	if d.kept, d.lostErr = readScratchKey(ctx, d.database, write.Key); d.lostErr != nil {
		return written, err
	}
	if d.lost, d.lostErr = updateScratchKey(ctx, d.database, loseScratchAnswer, write.Key); d.lostErr != nil {
		return written, err
	}
	return dispatch.Issue{}, errCloseAnswerLost
}

func (d *lostCloseAnswer) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	d.mu.Lock()
	d.reads = append(d.reads, eventsRead{issue: key, after: after, sent: len(d.sent)})
	d.mu.Unlock()
	return d.Client.EventsAfter(ctx, key, after)
}

// outcome is every request the client sent, and what it found and changed of the first one's row.
func (d *lostCloseAnswer) outcome() ([]closeSend, scratchKeyRow, int64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.sent), d.kept, d.lost, d.lostErr
}

// logReads is every read of an event log the route made through the client.
func (d *lostCloseAnswer) logReads() []eventsRead {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.reads)
}

// closeDecisionAsk is a document that holds one ask block, which becomes an ask only once Dispatch
// settles the document.
const closeDecisionAsk = "# Close decision\n\n:::ask{#close-unchanged urgency=\"med\" multiple=\"false\"}\nDoes the tree close with no change?\n:::\n"

// closeRootReason is the reason of every close_root the tests make.
const closeRootReason = "The human decided no change is needed."

// scratchSettlementOf reads, from the scratch Dispatch database at database, how many settlements
// the document artifact still owes (doc_settlements_pending), and how many asks issue holds and how
// many of them are open.
func scratchSettlementOf(t *testing.T, database, artifact, issue string) (pending, asks, open int) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, database)
	if err != nil {
		t.Fatalf("connect to Dispatch's database: %v", err)
	}
	defer conn.Close(ctx)
	if err := conn.QueryRow(ctx, `select (select count(*) from doc_settlements_pending where artifact_id = $1::uuid),
		(select count(*) from asks where issue_key = $2), (select count(*) from asks where issue_key = $2 and state = 'open')`,
		artifact, issue).Scan(&pending, &asks, &open); err != nil {
		t.Fatalf("read the settlement of %s and the asks of %s: %v", artifact, issue, err)
	}
	return pending, asks, open
}

// statusWritesOf is every status write the outbox holds for issue, oldest first.
func statusWritesOf(t *testing.T, r *mnwRig, issue string) []record.StatusWrite {
	t.Helper()
	rows, err := r.pool.Query(r.ctx, `select payload from outbox where issue = $1 and kind = $2 order by id`, issue, string(record.OutboxKindDispatchStatus))
	if err != nil {
		t.Fatalf("read the status writes of %s: %v", issue, err)
	}
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatalf("read the status writes of %s: %v", issue, err)
	}
	writes := make([]record.StatusWrite, 0, len(payloads))
	for _, payload := range payloads {
		var write record.StatusWrite
		if err := json.Unmarshal(payload, &write); err != nil {
			t.Fatalf("decode a status write of %s from %s: %v", issue, payload, err)
		}
		writes = append(writes, write)
	}
	return writes
}

// deliverLogged delivers events, oldest first, as the Dispatch consumer delivers them: an issue
// fact through the daemon's preparation (consumerApply), any other fact through the handlers, and
// an event the consumer applies nothing of not at all.
func deliverLogged(t *testing.T, r *causalRig, events []loggedEvent) {
	t.Helper()
	for _, event := range events {
		switch fact := event.fact.(type) {
		case nil:
		case intake.DispatchIssue:
			r.consumerApply(t, fact)
		default:
			r.apply("dispatch", fact)
		}
	}
}

// newCloseRootRig is the smallest close_root the real workflow takes, over a real Dispatch whose
// documents settle an hour after a change (DISPATCH_TEST_SETTLE_DELAY) and so wait for a close to
// settle them first. The person makes project ACME on acme/widgets and its one issue, ACME-1. With
// a document, the person uploads it while the issue is open and carries no label, which leaves the
// document owing its settlement and no ask indexed. Then the person moves ACME-1 to in_progress
// under the legion label. The daemon records it as admission leaves a root, at that sequence:
// admitted, holding its slot, its tree's lifecycle open, with no child, gate, pull request or
// resting root anywhere. The root's architect is supervised so that its grant redeems, as
// newCausalRig's is. It answers the rig and the document's id, "" where document is "" and nothing
// was uploaded.
func newCloseRootRig(t *testing.T, document string) (*causalRig, string) {
	t.Helper()
	server := startScratchDispatchOn(t, scratchDispatchOptions{env: []string{"DISPATCH_TEST_HOOKS=1", "DISPATCH_TEST_SETTLE_DELAY=1h"}})
	d := &mnwDispatch{t: t, server: server}
	dispatchCall(t, server.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": mnwProject, "name": "Close root"}, nil)
	dispatchCall(t, server.base, http.MethodPut, "/api/v1/projects/"+mnwProject+"/default-repository", map[string]string{"repo": liveRepo}, nil)
	dispatchCall(t, server.base, http.MethodPost, "/api/v1/issues", map[string]any{"project": mnwProject, "title": mnwRoot}, &d.root)
	if d.root.Key != mnwRoot {
		t.Fatalf("Dispatch made the project's issue %q, want %s", d.root.Key, mnwRoot)
	}
	var artifact string
	if document != "" {
		var uploaded struct {
			Artifact struct {
				ID string `json:"id"`
			} `json:"artifact"`
		}
		dispatchCall(t, server.base, http.MethodPost, "/api/v1/issues/"+mnwRoot+"/artifacts",
			map[string]string{"name": "close-decision.md", "content": document}, &uploaded)
		if artifact = uploaded.Artifact.ID; artifact == "" {
			t.Fatal("Dispatch's answer to the upload names no document")
		}
		if pending, asks, _ := scratchSettlementOf(t, server.database, artifact, mnwRoot); pending != 1 || asks != 0 {
			t.Fatalf("after the upload the document owes %d settlements and %s holds %d asks, want its one settlement owed and no ask yet",
				pending, mnwRoot, asks)
		}
	}
	seq := d.patch(mnwRoot, map[string]any{"status": "in_progress", "labels": []string{"legion"}})
	client := dispatch.New(server.base, api.DaemonAPIVersion(), dispatch.BearerTransport(server.token, nil))
	shown, err := client.IssueRow(context.Background(), mnwRoot)
	if err != nil || shown.LastSeq != seq || shown.Status != "in_progress" {
		t.Fatalf("Dispatch's %s after the person's move = %+v, %v; want in_progress at %d", mnwRoot, shown, err, seq)
	}
	if artifact != "" {
		if pending, asks, _ := scratchSettlementOf(t, server.database, artifact, mnwRoot); pending != 1 || asks != 0 {
			t.Fatalf("after the person's move the document owes %d settlements and %s holds %d asks, want its one settlement still owed and no ask",
				pending, mnwRoot, asks)
		}
	}

	return newAdmittedCloseRootRig(t, d, client, seq), artifact
}

func newAdmittedCloseRootRig(t *testing.T, d *mnwDispatch, client *dispatch.HTTPClient, seq int64) *causalRig {
	t.Helper()
	root := d.root.Key
	r := newMNWRigOn(t, isolatedOutboxPool(t), client, "")
	r.transact(func(ctx context.Context, tx pgx.Tx) error {
		if _, err := recordtest.SeedAt(ctx, tx, r.records, mnwIssue(root, root, nil, phase.Admitted, "in_progress", seq), phase.Admitted); err != nil {
			return err
		}
		if err := r.records.PutSlot(ctx, tx, record.Slot{Issue: root, Index: 0, AdmittedAt: r.clock()}); err != nil {
			return err
		}
		_, err := r.records.OpenTreeLifecycle(ctx, tx, mnwToken, root, treelifecycle.AuthorityWorkflow)
		return err
	})
	owner, err := claim.NewToken(mnwToken, root, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	seedSessionClaim(t, r.pool, string(owner), mnwToken, root, root, "ses-key-committed-owner")
	sup, _ := newOutboxSupervisor(t, mnwToken, t.TempDir())
	machine, _, err := createPinnedForTest(t, sup, r.ctx, supervise.Claim{Token: owner, Project: mnwToken, Tree: root, Issue: root,
		Role: claim.RoleArchitect, State: supervise.StateReady, Session: "ses-key-committed-owner",
		CapabilityHash: []byte("key-committed-owner-capability"), PluginContract: api.DaemonAPIVersion()}, "")
	if err != nil {
		t.Fatal(err)
	}
	return &causalRig{mnwRig: r, d: d, client: client, sup: sup, grants: credential.New(nil), owner: owner, architect: machine.Claim()}
}

// keyCommittedAPI is the daemon's API over client with the real workflow as the acceptance judge,
// sending a keyed request again a millisecond after an answer that settles nothing.
func keyCommittedAPI(r *causalRig, client dispatch.Client) http.Handler {
	return api.NewServer("127.0.0.1", 0, api.Options{Project: mnwToken, DispatchProject: mnwProject,
		Steps: config.DesignGateRootIssues.Steps(), Supervisor: r.sup, Grants: r.grants, Pool: r.pool, Record: r.records,
		Handlers: r.handlers, Dispatch: client, Acceptance: r.engine, AcceptanceRetryWait: time.Millisecond,
		PrepareRepository: r.w.prepareObserved, Log: quietLogger(),
	}).Handler
}

type lateCloseRefusal struct {
	dispatch.Client
	after     func(context.Context) error
	deferUndo bool
	closed    bool
}

func (d *lateCloseRefusal) SetAcceptanceStatus(ctx context.Context, write dispatch.AcceptanceWrite) (dispatch.Issue, error) {
	issue, err := d.Client.SetAcceptanceStatus(ctx, write)
	if err != nil {
		return issue, err
	}
	d.closed = issue.Status == record.DoneStatus
	return issue, d.after(ctx)
}

func (d *lateCloseRefusal) SetStatusAtKeyed(ctx context.Context, read dispatch.Issue, status, key string) (dispatch.Issue, error) {
	if d.deferUndo {
		return dispatch.Issue{}, errors.New("the direct undo did not reach Dispatch")
	}
	return d.Client.SetStatusAtKeyed(ctx, read, status, key)
}

// A refused close_root undoes its own Dispatch close: directly where the write back reaches
// Dispatch, else through the queued set-back. Where a person closes the parent after the daemon's
// close and before its undo, Dispatch keeps both closed and answers the undo with the child as it
// stands (dispatch.StatusKept): the daemon writes nothing back, leaves no set-back queued, and
// keeps no row of its own status write that the child's next event would take as the daemon's.
func TestARefusedCloseRootReopensItsDispatchChild(t *testing.T) {
	t.Parallel()
	// The rule is read at boot, after its project exists. All four rows use that same
	// server and rule, but each has its own pair of Dispatch issues and daemon database.
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": mnwProject, "name": "Refused close"}, nil)
	dispatchCall(t, board.base, http.MethodPut, "/api/v1/projects/"+mnwProject+"/default-repository", map[string]string{"repo": liveRepo}, nil)
	if !board.stop() {
		t.Fatal("stop the scratch Dispatch before enabling the parent status rule")
	}
	board.env = append(board.env, "DISPATCH_PARENT_STATUS_RULE_PROJECTS="+mnwProject)
	board.start()
	for _, c := range []struct {
		name                    string
		childTitle, parentTitle string
		// direct has the route's write back reach Dispatch. Without it the stand-in fails that write
		// in transport, and the outbox's queued set-back makes the undo.
		direct bool
		// personClosesParent has a person close the parent after the daemon's close and before its
		// undo: Dispatch keeps both closes, and the undo writes nothing.
		personClosesParent bool
	}{
		{name: "direct undo", direct: true, childTitle: "Export invoice receipts", parentTitle: "Improve monthly billing"},
		{name: "queued set-back", childTitle: "Move expired logs", parentTitle: "Reduce storage use"},
		{name: "person closes parent before direct undo", direct: true, personClosesParent: true, childTitle: "Show payment dates", parentTitle: "Revise account history"},
		{name: "person closes parent before set-back", personClosesParent: true, childTitle: "Check requests for gaps", parentTitle: "Inspect daily orders"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var parent, child scratchIssue
			dispatchCall(t, board.base, http.MethodPost, "/api/v1/issues", map[string]string{"project": mnwProject, "title": c.childTitle}, &child)
			dispatchCall(t, board.base, http.MethodPost, "/api/v1/issues", map[string]string{"project": mnwProject, "title": c.parentTitle}, &parent)
			dispatchCallAs(t, board.base, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"parent": parent.Key}, nil, asPerson)
			opened := movedByPerson(t, board.base, child.Key, "in_progress")

			cfg := config.Config{Project: mnwProject, DispatchURL: board.base, DispatchTokenBroker: true}
			environ := sharedScratchBroker().withDaemonIdentity(nil)
			transport, err := settledDispatch(t.Context(), cfg, func(name string) string {
				value, _ := envValue(environ, name)
				return value
			}, quietLogger())
			if err != nil {
				t.Fatalf("authenticate the daemon to scratch Dispatch: %v", err)
			}
			client := daemonDispatchClient(cfg, transport, "", quietLogger())
			r := newAdmittedCloseRootRig(t, &mnwDispatch{t: t, server: board, root: createdIssue{Key: child.Key, LastSeq: opened.LastSeq}}, client, opened.LastSeq)
			running := r.issue(child.Key)
			direct, closesParent := c.direct, c.personClosesParent
			remote := &lateCloseRefusal{Client: client, deferUndo: !direct}
			// The person's close before the direct undo is made in the close's own answer, before the
			// route judges the close and writes it back; its status is checked once the route answers.
			var parentClosed atomic.Int64
			remote.after = func(ctx context.Context) error {
				if closesParent && direct {
					status, _ := dispatchAnswerAs(t, board.base, http.MethodPatch, "/api/v1/issues/"+parent.Key, map[string]any{"status": "done"}, asPerson)
					parentClosed.Store(int64(status))
				}
				return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := recordtest.SeedAt(ctx, tx, r.records, running, phase.Planning)
					return err
				})
			}
			grant, err := r.grants.Mint(r.architect)
			if err != nil {
				t.Fatal(err)
			}
			answer := startFenceOrderHTTP(t, keyCommittedAPI(r, remote), "/legion/v1/roots/close", map[string]any{
				"grantId": grant.ID, "issue": child.Key, "reason": closeRootReason,
			}).finish(t)
			if answer.Code != http.StatusConflict || failureOf(t, answer).Code != "CLOSE_AFTER_PHASE_STARTED" || !remote.closed {
				t.Fatalf("close_root returned %d %s, Dispatch close committed=%t; want a late refusal after the close", answer.Code, answer.Body, remote.closed)
			}
			if closesParent && direct && parentClosed.Load() != http.StatusOK {
				t.Fatalf("the person's close of the parent before the direct undo answered %d, want 200", parentClosed.Load())
			}
			// A deferred undo's direct write back failed in transport (lateCloseRefusal), which
			// settles nothing: its row stands, as for any write that may have landed, until the
			// issue's next event takes it. Only a row the outbox's set-back leaves is the set-back's.
			var unsettled []string
			if remote.deferUndo {
				if shown := scratchIssueOf(t, board.base, child.Key); shown.Status != "done" {
					t.Fatalf("before the outbox runs Dispatch shows %s, want done", shown.Status)
				}
				if rows := statusWritesOf(t, r.mnwRig, child.Key); len(rows) != 1 || rows[0].Kind != record.ReassertStatusRow {
					t.Fatalf("pending status writes are %+v, want one set-back", rows)
				}
				unsettled = ownWriteRowsIn(t, r.pool, child.Key)
				if closesParent {
					movedByPerson(t, board.base, parent.Key, "done")
				}
			}
			if remote.deferUndo || closesParent {
				r.at(time.Now().UTC().Add(time.Minute))
				r.runAll()
			}
			shown := scratchIssueOf(t, board.base, child.Key)
			if closesParent {
				if ancestor := scratchIssueOf(t, board.base, parent.Key); shown.Status != "done" || ancestor.Status != "done" {
					t.Errorf("the undo left child %s and parent %s, want the person's close kept", shown.Status, ancestor.Status)
				}
				if rows := statusWritesOf(t, r.mnwRig, child.Key); len(rows) != 0 {
					t.Errorf("the kept undo left %d status writes queued, want none", len(rows))
				}
				for _, row := range ownWriteRowsIn(t, r.pool, child.Key) {
					if strings.Contains(row, ",in_progress,") && !slices.Contains(unsettled, row) {
						t.Errorf("the kept undo left the daemon's row %s of its status write, which the next event of %s would take as the daemon's own", row, child.Key)
					}
				}
				return
			}
			held := r.issue(child.Key)
			if shown.Status != "in_progress" || shown.Parent == nil || *shown.Parent != parent.Key || held.Phase != phase.Planning || held.Status != shown.Status {
				t.Errorf("after refused close: Dispatch %+v, daemon phase %s status %s; want both in_progress and Dispatch parent %s",
					shown, held.Phase, held.Status, parent.Key)
			}
		})
	}
}

// closeRootThrough makes the root architect's close_root of mnwRoot through handler, under a grant
// of its own, and answers the route's answer.
func closeRootThrough(t *testing.T, r *causalRig, handler http.Handler) *httptest.ResponseRecorder {
	t.Helper()
	grant, err := r.grants.Mint(r.architect)
	if err != nil {
		t.Fatal(err)
	}
	return startFenceOrderHTTP(t, handler, "/legion/v1/roots/close", map[string]any{
		"grantId": grant.ID, "issue": mnwRoot, "reason": closeRootReason,
	}).finish(t)
}

// assertCloseTaken checks that the close_root of mnwRoot the route answered 200 was taken, the
// close's status landed at landed by its request under key at landedReading, and the root first
// read at reading. The workflow took the close: the root is done, lingering and out of its slot,
// with the close's own status row queued and every set-back dropped. The request's row stands for
// the done's own event, the one status change Dispatch's log holds after reading, the daemon's.
// Delivered as the consumer delivers them, the events after reading take that row and leave the
// root as the close left it, with no request.
func assertCloseTaken(t *testing.T, r *causalRig, reading, landedReading, landed int64, key string) {
	t.Helper()
	// This synchronous rig has no timer to pay the close's admission pass.
	settleOwedPasses(t, r.pool, r.handlers...)
	closed := r.issue(mnwRoot)
	if closed.Phase != phase.Done || closed.Status != record.DoneStatus || !closed.Lingers() || r.slotted(mnwRoot) {
		t.Fatalf("%s after the close stands in %s with %s, lingering %t, slotted %t; want the close taken: done, lingering, its slot freed",
			mnwRoot, closed.Phase, closed.Status, closed.Lingers(), r.slotted(mnwRoot))
	}
	if writes := statusWritesOf(t, r.mnwRig, mnwRoot); len(writes) != 1 || writes[0].Kind != record.CloseStatusRow || writes[0].Status != record.DoneStatus {
		t.Fatalf("the status writes of %s after the close = %+v, want the set-back dropped and the close's own row alone", mnwRoot, writes)
	}
	rows := []string{ownWriteRowText(landedReading, record.DoneStatus, "", "")}
	if got := ownWriteRowsIn(t, r.pool, mnwRoot); !slices.Equal(got, rows) {
		t.Fatalf("the rows of %s before the done's event = %q, want the landed request's own, %q", mnwRoot, got, rows)
	}
	if operation, _ := ownWriteOperationAt(t, r.pool, mnwRoot, landedReading); operation != key {
		t.Fatalf("the row of %s at %d is the operation %q, want the landed request's key %q", mnwRoot, landedReading, operation, key)
	}
	logged := loggedEventsAfter(t, r.client, mnwRoot, reading)
	done := issueFactsOf(logged)
	if len(done) != 1 || !done[0].DaemonActor || done[0].Requester != "" || done[0].Status != record.DoneStatus ||
		done[0].Seq <= landedReading || done[0].Seq > landed {
		t.Fatalf("the status events after the first reading %d = %+v, want the daemon's one done after %d, through %d",
			reading, done, landedReading, landed)
	}
	deliverLogged(t, r, logged)
	if left := ownWriteRowsIn(t, r.pool, mnwRoot); len(left) != 0 {
		t.Fatalf("the rows of %s after the done's event = %q, want none", mnwRoot, left)
	}
	if got := r.issue(mnwRoot); got.Phase != phase.Done || got.Status != record.DoneStatus || !got.Lingers() {
		t.Fatalf("%s after the done's event stands in %s with %s, want it closed as the close left it", mnwRoot, got.Phase, got.Status)
	}
	if requests := r.requests(mnwRoot); len(requests) != 0 {
		t.Fatalf("the requests of %s after the close = %+v, want none", mnwRoot, requests)
	}
}

// The root architect's close_root of an admitted root, judged by the real workflow, over a real
// Dispatch where the root's document owes its settlement of an ask block. Dispatch settles the
// document before the close's status transaction (settleIssueBeforeClose), aside from the request's
// attempt, since the settlement is not the request's write: its commit opens the ask and appends
// ask.opened, and marks no Idempotency-Key. The status transaction then finds the issue past the
// close's reading and refuses it ISSUE_CHANGED, writing no status, and the key keeps that answer
// beside no commit. The first answer is lost on its way to the route (lostCloseAnswer), and the
// route's own retry of the same request under the same key is answered that kept refusal,
// replayed: Dispatch's verdict on the request, not KEY_COMMITTED. So the route drops the request's
// row and retires its set-back, reads the issue again, and makes the close under a new key at that
// reading. The ask is open already, so that request opens no second one, its status lands, and the
// workflow takes the close (assertCloseTaken). Dispatch's log after the first reading holds the one
// ask.opened, before the second reading, and one status change, the daemon's done.
func TestACloseRootsSettlementMarksNoKeySoItsRefusalReplaysAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	r, artifact := newCloseRootRig(t, closeDecisionAsk)
	database := r.d.server.database
	reading, err := r.client.IssueRow(r.ctx, mnwRoot)
	if err != nil {
		t.Fatal(err)
	}
	remote := &lostCloseAnswer{Client: r.client, database: database}

	answer := closeRootThrough(t, r, keyCommittedAPI(r, remote))
	sent, kept, lost, lostErr := remote.outcome()
	if answer.Code != http.StatusOK {
		t.Fatalf("the close whose settlement committed aside from its request = %d %s after the requests %+v; want 200, the close landed at a fresh reading",
			answer.Code, answer.Body, sent)
	}
	if len(sent) != 3 {
		t.Fatalf("the close sent %+v, want its first request, the route's own retry of it, and one request at a fresh reading", sent)
	}
	first, retried, again := sent[0], sent[1], sent[2]
	if first.write.Issue != mnwRoot || first.write.Status != record.DoneStatus || first.write.Sequence != reading.LastSeq || first.write.Key == "" ||
		retried.write != first.write {
		t.Fatalf("the close's first requests = %+v and %+v, want done at %d and the same request again under the same key", first.write, retried.write, reading.LastSeq)
	}
	var refusal *dispatch.Error
	if !errors.As(first.err, &refusal) || refusal.Code != "ISSUE_CHANGED" || !refusal.Echoed || refusal.Replayed {
		t.Fatalf("Dispatch's first answer to the close = %v, want its fresh ISSUE_CHANGED", first.err)
	}
	if lostErr != nil || lost != 0 || kept.status != http.StatusConflict || kept.committed || kept.expired {
		t.Fatalf("the first request's key row = %+v, loseScratchAnswer changed %d rows, %v; want the 409 kept beside no commit, so left as it was",
			kept, lost, lostErr)
	}
	var replayed *dispatch.Error
	if !errors.As(retried.err, &replayed) || replayed.Code != "ISSUE_CHANGED" || !replayed.Echoed || !replayed.Replayed ||
		dispatch.VerdictOf(retried.err) != dispatch.Refused {
		t.Fatalf("Dispatch's answer to the route's retry = %v, want the kept ISSUE_CHANGED replayed, naming the key, not KEY_COMMITTED", retried.err)
	}
	if row := scratchKeyOf(t, database, first.write.Key); row.status != http.StatusConflict || row.committed {
		t.Fatalf("the first key's row after the retry = %+v, want its 409 still kept beside no commit", row)
	}
	if again.err != nil || again.write.Key == first.write.Key || again.write.Issue != mnwRoot || again.write.Status != record.DoneStatus ||
		again.write.Sequence <= reading.LastSeq || again.written.Status != record.DoneStatus || again.written.LastSeq <= again.write.Sequence {
		t.Fatalf("the close at a fresh reading sent %+v, answered %+v, %v; want done past %d under a new key, landed",
			again.write, again.written, again.err, reading.LastSeq)
	}
	if row := scratchKeyOf(t, database, again.write.Key); row.status != http.StatusOK || !row.committed {
		t.Fatalf("the second key's row = %+v, want its 200 kept beside the commit its status transaction marked", row)
	}
	if shown, err := r.client.IssueRow(r.ctx, mnwRoot); err != nil || shown.Status != record.DoneStatus || shown.LastSeq < again.written.LastSeq {
		t.Fatalf("Dispatch's %s after the close = %+v, %v; want it done, at or past %d", mnwRoot, shown, err, again.written.LastSeq)
	}

	// The close's withdrawal writes the ask's block into the document, which owes a settlement of
	// that write afresh, so the count owed says nothing of the first settlement here.
	if _, asks, open := scratchSettlementOf(t, database, artifact, mnwRoot); asks != 1 || open != 0 {
		t.Fatalf("after the close %s holds %d asks, %d open; want the settlement's one ask, withdrawn by the close", mnwRoot, asks, open)
	}
	var opened []loggedEvent
	for _, event := range loggedEventsAfter(t, r.client, mnwRoot, reading.LastSeq) {
		if event.kind == "ask.opened" {
			opened = append(opened, event)
		}
	}
	if len(opened) != 1 || opened[0].seq > again.write.Sequence {
		t.Fatalf("the ask.opened events after the first reading = %+v, want the one settlement's, at or before the second reading %d", opened, again.write.Sequence)
	}
	assertCloseTaken(t, r, reading.LastSeq, again.write.Sequence, again.written.LastSeq, again.write.Key)
}

// The root architect's close_root of an admitted root that holds no ask block, judged by the real
// workflow, over a real Dispatch. Settling its documents before the close opens no ask and appends
// no event, so the close's own status transaction commits the done at the close's reading and marks
// the request's key committed. The answer is then lost as a crash after that commit loses it
// (loseScratchAnswer). The route's own retry of the same request under the same key meets
// Dispatch's KEY_COMMITTED, which does not say which of the request's transactions committed, so
// the route reads the issue's event log after the request's sequence (committedStatus): the
// daemon's done there is the write landing. The route answers 200 and the workflow takes the close
// (assertCloseTaken); Dispatch's log after the reading holds one status change, the daemon's done.
func TestAKeyCommittedCloseRootFoundInTheLogLandsAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	r, _ := newCloseRootRig(t, "")
	database := r.d.server.database
	reading, err := r.client.IssueRow(r.ctx, mnwRoot)
	if err != nil {
		t.Fatal(err)
	}
	remote := &lostCloseAnswer{Client: r.client, database: database}

	answer := closeRootThrough(t, r, keyCommittedAPI(r, remote))
	sent, kept, lost, lostErr := remote.outcome()
	if answer.Code != http.StatusOK {
		t.Fatalf("the close whose key Dispatch answered KEY_COMMITTED = %d %s after the requests %+v; want 200, its done found in the log",
			answer.Code, answer.Body, sent)
	}
	if len(sent) != 2 {
		t.Fatalf("the close sent %+v, want its first request and the route's own retry of it", sent)
	}
	first, retried := sent[0], sent[1]
	if first.write.Issue != mnwRoot || first.write.Status != record.DoneStatus || first.write.Sequence != reading.LastSeq || first.write.Key == "" ||
		retried.write != first.write {
		t.Fatalf("the close's requests = %+v and %+v, want done at %d and the same request again under the same key", first.write, retried.write, reading.LastSeq)
	}
	if first.err != nil || first.written.Status != record.DoneStatus || first.written.LastSeq <= reading.LastSeq {
		t.Fatalf("Dispatch's first answer to the close = %+v, %v; want done landed past %d", first.written, first.err, reading.LastSeq)
	}
	if lostErr != nil || lost != 1 || kept.status != http.StatusOK || !kept.committed || kept.expired {
		t.Fatalf("the first request's key row = %+v, loseScratchAnswer changed %d rows, %v; want the 200 kept beside the commit its status transaction marked, then its answer lost",
			kept, lost, lostErr)
	}
	var committed *dispatch.Error
	if !errors.As(retried.err, &committed) || committed.Code != dispatch.IdempotencyKeyCommitted || !committed.Echoed ||
		dispatch.VerdictOf(retried.err) != dispatch.Committed {
		t.Fatalf("Dispatch's answer to the route's retry = %v, want its own KEY_COMMITTED naming the key", retried.err)
	}
	if reads := remote.logReads(); !slices.Contains(reads, eventsRead{issue: mnwRoot, after: first.write.Sequence, sent: 2}) {
		t.Fatalf("the route's reads of event logs = %+v, want its read of %s's log after the close's sequence %d once Dispatch answered the retry KEY_COMMITTED",
			reads, mnwRoot, first.write.Sequence)
	}
	if row := scratchKeyOf(t, database, first.write.Key); row.status != 0 || !row.committed {
		t.Fatalf("the key's row after KEY_COMMITTED = %+v, want it left committed with no answer", row)
	}
	raw, err := r.client.EventsAfter(r.ctx, mnwRoot, reading.LastSeq)
	if err != nil {
		t.Fatal(err)
	}
	if change, err := intake.FirstStatusChange(raw, true); err != nil || change == nil || change.Seq > first.written.LastSeq {
		t.Fatalf("the daemon's status change after the close's reading = %+v, %v; want the close's done, through %d", change, err, first.written.LastSeq)
	}
	if shown, err := r.client.IssueRow(r.ctx, mnwRoot); err != nil || shown.Status != record.DoneStatus || shown.LastSeq < first.written.LastSeq {
		t.Fatalf("Dispatch's %s after the close = %+v, %v; want it done, at or past %d", mnwRoot, shown, err, first.written.LastSeq)
	}
	assertCloseTaken(t, r, reading.LastSeq, reading.LastSeq, first.written.LastSeq, first.write.Key)
}
