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

const scratchAgentKeyLogin = "agent-token"

const expireScratchKey = `update request_keys set created_at = now() - interval '25 hours'
	where login = $1 and idempotency_key = $2`

const plantLegacyCommittedKey = `update request_keys set status = null, headers = null, response = null,
	committed_at = now(), leased_at = now() - interval '2 minutes'
	where login = $1 and idempotency_key = $2 and status = 409 and committed_at is null and recovery is null`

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

type keyCommittedSend struct {
	write   dispatch.AcceptanceWrite
	written dispatch.Issue
	err     error
}

type keyCommittedClose struct {
	dispatch.Client
	database string
	mu       sync.Mutex
	sent     []keyCommittedSend
	kept     scratchKeyRow
	lost     int64
	lostErr  error
}

var errCloseAnswerLost = errors.New("the connection ended before Dispatch's answer to the close arrived")

func (d *keyCommittedClose) SetAcceptanceStatus(ctx context.Context, write dispatch.AcceptanceWrite) (dispatch.Issue, error) {
	written, err := d.Client.SetAcceptanceStatus(ctx, write)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sent = append(d.sent, keyCommittedSend{write: write, written: written, err: err})
	var refusal *dispatch.Error
	if len(d.sent) != 1 || !errors.As(err, &refusal) || refusal.Code != "ISSUE_CHANGED" {
		return written, err
	}
	if d.kept, d.lostErr = readScratchKey(ctx, d.database, write.Key); d.lostErr != nil {
		return written, err
	}
	if d.lost, d.lostErr = updateScratchKey(ctx, d.database, plantLegacyCommittedKey, write.Key); d.lostErr != nil || d.lost != 1 {
		return written, err
	}
	return dispatch.Issue{}, errCloseAnswerLost
}

func (d *keyCommittedClose) outcome() ([]keyCommittedSend, scratchKeyRow, int64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.sent), d.kept, d.lost, d.lostErr
}

const keyCommittedAsk = "# Close decision\n\n:::ask{#close-unchanged urgency=\"med\" multiple=\"false\"}\nDoes the tree close with no change?\n:::\n"

const closeRootReason = "The human decided no change is needed."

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

func newKeyCommittedRig(t *testing.T) (*causalRig, string) {
	t.Helper()
	server := startScratchDispatchOn(t, scratchDispatchOptions{env: []string{"DISPATCH_TEST_HOOKS=1", "DISPATCH_TEST_SETTLE_DELAY=1h"}})
	d := &mnwDispatch{t: t, server: server}
	dispatchCall(t, server.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": mnwProject, "name": "Key committed close"}, nil)
	dispatchCall(t, server.base, http.MethodPut, "/api/v1/projects/"+mnwProject+"/default-repository", map[string]string{"repo": liveRepo}, nil)
	dispatchCall(t, server.base, http.MethodPost, "/api/v1/issues", map[string]any{"project": mnwProject, "title": mnwRoot}, &d.root)
	if d.root.Key != mnwRoot {
		t.Fatalf("Dispatch made the project's issue %q, want %s", d.root.Key, mnwRoot)
	}
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	dispatchCall(t, server.base, http.MethodPost, "/api/v1/issues/"+mnwRoot+"/artifacts",
		map[string]string{"name": "close-decision.md", "content": keyCommittedAsk}, &uploaded)
	artifact := uploaded.Artifact.ID
	if artifact == "" {
		t.Fatal("Dispatch's answer to the upload names no document")
	}
	if pending, asks, _ := scratchSettlementOf(t, server.database, artifact, mnwRoot); pending != 1 || asks != 0 {
		t.Fatalf("after the upload the document owes %d settlements and %s holds %d asks, want its one settlement owed and no ask yet",
			pending, mnwRoot, asks)
	}
	seq := d.patch(mnwRoot, map[string]any{"status": "in_progress", "labels": []string{"legion"}})
	client := dispatch.New(server.base, api.DaemonAPIVersion(), dispatch.BearerTransport(server.token, nil))
	shown, err := client.IssueRow(context.Background(), mnwRoot)
	if err != nil || shown.LastSeq != seq || shown.Status != "in_progress" {
		t.Fatalf("Dispatch's %s after the person's move = %+v, %v; want in_progress at %d", mnwRoot, shown, err, seq)
	}
	if pending, asks, _ := scratchSettlementOf(t, server.database, artifact, mnwRoot); pending != 1 || asks != 0 {
		t.Fatalf("after the person's move the document owes %d settlements and %s holds %d asks, want its one settlement still owed and no ask",
			pending, mnwRoot, asks)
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

func TestARefusedCloseRootReopensItsDispatchChild(t *testing.T) {
	t.Parallel()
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
		direct                  bool
		personClosesParent      bool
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

type exactCloseRecorder struct {
	dispatch.Client
	writes []keyCommittedSend
}

func (d *exactCloseRecorder) SetAcceptanceStatus(ctx context.Context, write dispatch.AcceptanceWrite) (dispatch.Issue, error) {
	written, err := d.Client.SetAcceptanceStatus(ctx, write)
	d.writes = append(d.writes, keyCommittedSend{write: write, written: written, err: err})
	return written, err
}

func TestCloseRootAfterAnExactChoiceRequiresAFreshAction(t *testing.T) {
	t.Parallel()
	board := startScratchDispatchOn(t, scratchDispatchOptions{env: []string{"DISPATCH_EXACT_EDIT_OFFERS=on"}})
	issue := scratchExactIssue(t, board, mnwProject, []string{"legion"})
	ask := scratchExactOffer(t, board.base, issue.Key)
	client := dispatch.New(board.base, api.DaemonAPIVersion(), dispatch.BearerTransport(board.token, nil))
	dispatchCall(t, board.base, http.MethodPut, "/api/v1/projects/"+mnwProject+"/default-repository", map[string]string{"repo": liveRepo}, nil)
	reading, err := client.IssueRow(t.Context(), issue.Key)
	if err != nil || reading.LastSeq <= issue.LastSeq || reading.Status != "in_progress" {
		t.Fatalf("read the open root with its exact choice: %+v (%v)", reading, err)
	}
	r := newAdmittedCloseRootRig(t, &mnwDispatch{t: t, server: board, root: createdIssue{Key: issue.Key}}, client, reading.LastSeq)
	remote := &exactCloseRecorder{Client: client}
	handler := keyCommittedAPI(r, remote)
	closeRoot := func() *httptest.ResponseRecorder {
		t.Helper()
		grant, err := r.grants.Mint(r.architect)
		if err != nil {
			t.Fatal(err)
		}
		return startFenceOrderHTTP(t, handler, "/legion/v1/roots/close", map[string]any{
			"grantId": grant.ID, "issue": issue.Key, "reason": closeRootReason,
		}).finish(t)
	}
	first := closeRoot()
	if failure := failureOf(t, first); first.Code != http.StatusBadGateway ||
		failure.Code != dispatch.ExactOfferOpen || !strings.Contains(failure.Error, ask) {
		t.Fatalf("the architect's first close must identify the held choice: %d %s", first.Code, first.Body)
	}
	if len(remote.writes) != 1 {
		t.Fatalf("first close sent %d status writes, want one refused attempt", len(remote.writes))
	}
	sent := remote.writes[0]
	if guard, ok := dispatch.BlockedExactClose(sent.err); !ok || guard.AskID != ask || sent.write.Key == "" || !dispatch.Unlanded(sent.err) {
		t.Fatalf("Dispatch did not return a settled refusal under the attempted key: %+v %v", sent.write, sent.err)
	}
	if kept := scratchKeyOf(t, board.database, sent.write.Key); kept.status != http.StatusConflict || kept.committed {
		t.Fatalf("the attempted close's key must store its exact refusal without a close commit: %+v", kept)
	}
	if got := r.issue(issue.Key); got.Phase != phase.Admitted || got.Status != "in_progress" ||
		len(ownWriteRowsIn(t, r.pool, issue.Key)) != 0 || len(statusWritesOf(t, r.mnwRig, issue.Key)) != 0 {
		t.Fatalf("a known refusal must leave the root admitted and retire the speculative write: %+v", got)
	}
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/asks/"+ask+"/resolve",
		map[string]string{"kind": "retracted", "reason": "The release choice is no longer needed."}, nil)
	if _, err := client.SetAcceptanceStatus(t.Context(), sent.write); !dispatch.Unlanded(err) {
		t.Fatalf("the old key must replay a known refusal after retraction: %v", err)
	} else if refusal, ok := errors.AsType[*dispatch.Error](err); !ok || !refusal.Replayed || refusal.Code != dispatch.ExactOfferOpen {
		t.Fatalf("the old key did not replay the exact refusal: %v", err)
	}
	if shown := scratchIssueOf(t, board.base, issue.Key); shown.Status != "in_progress" {
		t.Fatalf("the old attempt closed %s: %+v", issue.Key, shown)
	}
	again := closeRoot()
	if again.Code != http.StatusOK || len(remote.writes) != 2 || remote.writes[1].write.Key == sent.write.Key ||
		remote.writes[1].write.Sequence <= sent.write.Sequence || remote.writes[1].err != nil {
		t.Fatalf("a fresh architect action must close at a fresh reading under a new key: %d %s, writes=%+v", again.Code, again.Body, remote.writes)
	}
	events := loggedEventsAfter(t, client, issue.Key, reading.LastSeq)
	if facts := issueFactsOf(events); len(facts) != 1 || !facts[0].DaemonActor || facts[0].Status != record.DoneStatus {
		t.Fatalf("the root did not close exactly once as the architect asked: %+v", facts)
	}
}

func TestKeyCommittedLeavesACloseRootsStatusUncertainAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	r, artifact := newKeyCommittedRig(t)
	database := r.d.server.database
	reading, err := r.client.IssueRow(r.ctx, mnwRoot)
	if err != nil {
		t.Fatal(err)
	}
	remote := &keyCommittedClose{Client: r.client, database: database}
	handler := keyCommittedAPI(r, remote)
	closeRoot := func() *httptest.ResponseRecorder {
		t.Helper()
		grant, err := r.grants.Mint(r.architect)
		if err != nil {
			t.Fatal(err)
		}
		return startFenceOrderHTTP(t, handler, "/legion/v1/roots/close", map[string]any{
			"grantId": grant.ID, "issue": mnwRoot, "reason": closeRootReason,
		}).finish(t)
	}
	admitted := func(when string) {
		t.Helper()
		got := r.issue(mnwRoot)
		if got.Phase != phase.Admitted || got.Status != "in_progress" || got.LastDispatchSeq != reading.LastSeq || got.Lingers() || !r.slotted(mnwRoot) {
			t.Fatalf("%s: %s stands in %s with %s at %d, lingering %t, slotted %t; want admitted, in_progress at %d, in its slot, no close recorded",
				when, mnwRoot, got.Phase, got.Status, got.LastDispatchSeq, got.Lingers(), r.slotted(mnwRoot), reading.LastSeq)
		}
		if requests := r.requests(mnwRoot); len(requests) != 0 {
			t.Fatalf("%s: the requests of %s = %+v, want none", when, mnwRoot, requests)
		}
	}

	answer := closeRoot()
	sent, kept, lost, lostErr := remote.outcome()
	if answer.Code != http.StatusBadGateway || failureOf(t, answer).Code != "DISPATCH_FAILED" {
		t.Fatalf("the close whose key Dispatch answered KEY_COMMITTED = %d %s after the requests %+v; want 502 DISPATCH_FAILED: its status uncertain",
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
	var refusal *dispatch.Error
	if !errors.As(first.err, &refusal) || refusal.Code != "ISSUE_CHANGED" || !refusal.Echoed || refusal.Replayed {
		t.Fatalf("Dispatch's first answer to the close = %v, want its fresh ISSUE_CHANGED", first.err)
	}
	if lostErr != nil || lost != 1 || kept.status != http.StatusConflict || kept.committed || kept.expired {
		t.Fatalf("the first request's key row = %+v, planted %d legacy keys, %v; want a stored 409 without a commit before simulating a stranded key",
			kept, lost, lostErr)
	}
	var committed *dispatch.Error
	if !errors.As(retried.err, &committed) || committed.Code != dispatch.IdempotencyKeyCommitted || !committed.Echoed ||
		dispatch.VerdictOf(retried.err) != dispatch.Committed {
		t.Fatalf("Dispatch's answer to the route's retry = %v, want its own KEY_COMMITTED naming the key", retried.err)
	}
	if row := scratchKeyOf(t, database, first.write.Key); row.status != 0 || !row.committed {
		t.Fatalf("the key's row after KEY_COMMITTED = %+v, want it left committed with no answer", row)
	}

	shown, err := r.client.IssueRow(r.ctx, mnwRoot)
	if err != nil || shown.Status != "in_progress" || shown.LastSeq <= reading.LastSeq {
		t.Fatalf("Dispatch's %s after the close = %+v, %v; want it open, past %d by the settlement alone", mnwRoot, shown, err, reading.LastSeq)
	}
	settled := loggedEventsAfter(t, r.client, mnwRoot, reading.LastSeq)
	if facts := issueFactsOf(settled); len(facts) != 0 || !slices.ContainsFunc(settled, func(event loggedEvent) bool { return event.kind == "ask.opened" }) {
		t.Fatalf("the events after the close's reading = %+v, want the settlement's ask.opened and no status event", settled)
	}
	raw, err := r.client.EventsAfter(r.ctx, mnwRoot, reading.LastSeq)
	if err != nil {
		t.Fatal(err)
	}
	if change, err := intake.FirstStatusChange(raw, true); err != nil || change != nil {
		t.Fatalf("the daemon's status change after the close's reading = %+v, %v; want none", change, err)
	}
	if pending, asks, open := scratchSettlementOf(t, database, artifact, mnwRoot); pending != 0 || asks != 1 || open != 1 {
		t.Fatalf("after the close the document owes %d settlements and %s holds %d asks, %d open; want the document settled into its one open ask",
			pending, mnwRoot, asks, open)
	}

	rows := []string{ownWriteRowText(reading.LastSeq, record.DoneStatus, "", "")}
	setBack := []record.StatusWrite{record.ReassertStatusWrite("in_progress", record.DoneStatus, reading.LastSeq)}
	reserved := func(when string) {
		t.Helper()
		if got := ownWriteRowsIn(t, r.pool, mnwRoot); !slices.Equal(got, rows) {
			t.Fatalf("%s: the rows of %s = %q, want the close's own at its reading, %q", when, mnwRoot, got, rows)
		}
		if operation, landed := ownWriteOperationAt(t, r.pool, mnwRoot, reading.LastSeq); operation != first.write.Key || landed != 0 {
			t.Fatalf("%s: the close's row = operation %q landed %d, want %q unsettled", when, operation, landed, first.write.Key)
		}
		if got := statusWritesOf(t, r.mnwRig, mnwRoot); !slices.Equal(got, setBack) {
			t.Fatalf("%s: the status writes of %s = %+v, want the close's set-back alone, %+v", when, mnwRoot, got, setBack)
		}
	}
	reserved("after KEY_COMMITTED")
	admitted("after KEY_COMMITTED")

	deliverLogged(t, r, settled)
	reserved("after the consumer delivered what the close committed")
	admitted("after the consumer delivered what the close committed")

	answer = closeRoot()
	if answer.Code != http.StatusOK {
		t.Fatalf("the close made again = %d %s, want 200", answer.Code, answer.Body)
	}
	sent, _, _, _ = remote.outcome()
	if len(sent) != 3 {
		t.Fatalf("the requests after the close made again = %+v, want one more", sent)
	}
	again := sent[2]
	if again.err != nil || again.write.Key == first.write.Key || again.write.Sequence != shown.LastSeq || again.write.Status != record.DoneStatus ||
		again.written.Status != record.DoneStatus || again.written.LastSeq <= shown.LastSeq {
		t.Fatalf("the close made again sent %+v, answered %+v, %v; want done at %d under a new key, landed", again.write, again.written, again.err, shown.LastSeq)
	}
	settleOwedPasses(t, r.pool, r.handlers...)
	closed := r.issue(mnwRoot)
	if closed.Phase != phase.Done || closed.Status != record.DoneStatus || !closed.Lingers() || r.slotted(mnwRoot) {
		t.Fatalf("%s after the close made again stands in %s with %s, lingering %t, slotted %t; want the close taken: done, lingering, its slot freed",
			mnwRoot, closed.Phase, closed.Status, closed.Lingers(), r.slotted(mnwRoot))
	}
	if writes := statusWritesOf(t, r.mnwRig, mnwRoot); len(writes) != 1 || writes[0].Kind != record.CloseStatusRow || writes[0].Status != record.DoneStatus {
		t.Fatalf("the status writes of %s after the close = %+v, want the set-back dropped and the close's own row alone", mnwRoot, writes)
	}
	both := []string{rows[0], ownWriteRowText(shown.LastSeq, record.DoneStatus, "", "")}
	if got := ownWriteRowsIn(t, r.pool, mnwRoot); !slices.Equal(got, both) {
		t.Fatalf("the rows of %s before the done's event = %q, want both closes' own, %q", mnwRoot, got, both)
	}
	closing := loggedEventsAfter(t, r.client, mnwRoot, shown.LastSeq)
	done := issueFactsOf(closing)
	if len(done) != 1 || !done[0].DaemonActor || done[0].Requester != "" || done[0].Status != record.DoneStatus ||
		done[0].Seq <= shown.LastSeq || done[0].Seq > again.written.LastSeq {
		t.Fatalf("the status events of the close made again = %+v, want the daemon's one done through %d", done, again.written.LastSeq)
	}
	deliverLogged(t, r, closing)
	if left := ownWriteRowsIn(t, r.pool, mnwRoot); len(left) != 0 {
		t.Fatalf("the rows of %s after the done's event = %q, want none", mnwRoot, left)
	}
	if got := r.issue(mnwRoot); got.Phase != phase.Done || got.Status != record.DoneStatus || !got.Lingers() {
		t.Fatalf("%s after the done's event stands in %s with %s, want it closed as the close left it", mnwRoot, got.Phase, got.Status)
	}
	if requests := r.requests(mnwRoot); len(requests) != 0 {
		t.Fatalf("the requests of %s after the close = %+v, want none", mnwRoot, requests)
	}
	if all := issueFactsOf(loggedEventsAfter(t, r.client, mnwRoot, reading.LastSeq)); len(all) != 1 || all[0].Seq != done[0].Seq {
		t.Fatalf("the status events after the first close's reading = %+v, want only the done of the close made again", all)
	}
}
