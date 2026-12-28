package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const scratchAgentKeyLogin = "agent-token"

const expireScratchKey = `update request_keys set created_at = now() - interval '25 hours'
	where login = $1 and idempotency_key = $2`

type scratchKeyRow struct {
	status    int
	committed bool
	expired   bool
}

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

func scratchKeyOf(t *testing.T, database, key string) scratchKeyRow {
	t.Helper()
	row, err := readScratchKey(context.Background(), database, key)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func ownWriteRowText(reading int64, status string, requester claim.Role, person string) string {
	quoted := func(value string) string {
		if value == "" {
			return `""`
		}
		return value
	}
	return fmt.Sprintf("(%d,%s,%s,%s)", reading, status, quoted(string(requester)), quoted(person))
}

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

func failureOf(t *testing.T, answer *httptest.ResponseRecorder) api.Failure {
	t.Helper()
	var failure api.Failure
	if err := json.Unmarshal(answer.Body.Bytes(), &failure); err != nil {
		t.Fatalf("decode the refusal %d %s: %v", answer.Code, answer.Body, err)
	}
	return failure
}

type keyedStatusSend struct {
	reading dispatch.Issue
	status  string
	key     string
	err     error
}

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

type lostRefusalDispatch struct {
	dispatch.Client
	mu   sync.Mutex
	sent []keyedStatusSend
}

var errLostRefusal = errors.New("the connection ended before Dispatch's answer to the status request arrived")

func (d *lostRefusalDispatch) SetStatusAtKeyed(ctx context.Context, reading dispatch.Issue, status, key string) (dispatch.Issue, error) {
	if err := d.Client.PostComment(ctx, reading.Key, "A message committed after the status writer's reading.", ""); err != nil {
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
		if len(events) != 1 || events[0].kind != "comment.created" || len(statusEvents) != 0 {
			t.Fatalf("the events after the original reading = %+v, want only the comment that overtook it, no status event", events)
		}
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
	r.consumerApply(t, *original.echo)
	original.echoApplied = true
	r.consumerApply(t, *later.echo)
	later.echoApplied = true
	r.started(mnwChild, 2, asker)
	r.assertCausalRequests(t, [2]*causalRouteCall{original, later},
		[]causalRouteAction{{write: 0, kind: "write"}, {write: 1, kind: "write"}, {write: 1, kind: "own"}, {write: 0, kind: "echo"}, {write: 1, kind: "echo"}})
}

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
