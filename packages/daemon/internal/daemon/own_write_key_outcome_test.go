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
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// scratchAgentKeyLogin is the login a scratch Dispatch keeps the keys of the shared agent bearer
// under (Dispatch's requestKeyAgentToken): the bearer the daemon's client sends.
const scratchAgentKeyLogin = "agent-token"

// loseScratchAnswer leaves a key's row as a Dispatch process that died after its request committed,
// and before the answer was kept, leaves it (loseAnswer of Dispatch's request_keys_test.go): the
// stored answer cleared and the lease long lapsed. It touches only a row that kept a 409 beside a
// commit its request's own transaction marked, and it writes no committed_at.
const loseScratchAnswer = `update request_keys set status = null, headers = null, response = null,
	leased_at = now() - interval '2 minutes'
	where login = $1 and idempotency_key = $2 and status = 409 and committed_at is not null`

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

// keyCommittedSend is one request of close_root's status write, and Dispatch's real answer to it.
type keyCommittedSend struct {
	write   dispatch.AcceptanceWrite
	written dispatch.Issue
	err     error
}

// keyCommittedClose is the real Dispatch client of close_root, but for the answer to the close's
// first request. Once Dispatch has refused that request ISSUE_CHANGED, after its key's request
// committed something, and has kept that answer under the key, the client leaves the key's row as
// a Dispatch process that died between the request's commit and the keeping of its answer leaves
// it (loseScratchAnswer), and the route gets a broken connection in place of the answer. Every
// request is the route's own, sent by the route through the real client, and every other answer is
// Dispatch's, unchanged: the route's own retry under the same key meets what Dispatch makes of the
// row. A first answer of any other kind, or a row it does not find so, goes to the route as it came.
type keyCommittedClose struct {
	dispatch.Client
	database string
	mu       sync.Mutex
	sent     []keyCommittedSend
	// kept is the first request's key row as Dispatch kept it, lost the rows loseScratchAnswer
	// changed, and lostErr why it could not read or change them.
	kept    scratchKeyRow
	lost    int64
	lostErr error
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
	if d.lost, d.lostErr = updateScratchKey(ctx, d.database, loseScratchAnswer, write.Key); d.lostErr != nil || d.lost != 1 {
		return written, err
	}
	return dispatch.Issue{}, errCloseAnswerLost
}

// outcome is every request the client sent, and what it found and changed of the first one's row.
func (d *keyCommittedClose) outcome() ([]keyCommittedSend, scratchKeyRow, int64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.sent), d.kept, d.lost, d.lostErr
}

// keyCommittedAsk is a document that holds one ask block, which becomes an ask only once Dispatch
// settles the document.
const keyCommittedAsk = "# Close decision\n\n:::ask{#close-unchanged urgency=\"med\" multiple=\"false\"}\nDoes the tree close with no change?\n:::\n"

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

// newKeyCommittedRig is the smallest close_root the real workflow takes, over a real Dispatch
// whose documents settle an hour after a change (DISPATCH_TEST_SETTLE_DELAY) and so wait for a
// close to settle them first. The person makes project ACME on acme/widgets and its one issue,
// ACME-1, and uploads a document with an ask block while the issue is open and carries no label,
// which leaves the document owing its settlement and no ask indexed; then the person moves ACME-1
// to in_progress under the legion label. The daemon records it as admission leaves a root, at
// that sequence: admitted, holding its slot, its tree's lifecycle open, with no child, gate, pull
// request or resting root anywhere. The root's architect is supervised so that its grant redeems,
// as newCausalRig's is. It answers the rig and the document's id.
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

// The root architect's close_root of an admitted root, judged by the real workflow, over a real
// Dispatch where the root's document owes its settlement of an ask block. Dispatch settles the
// document before the close's status transaction (issue_patch.go's settleIssueBeforeClose): that
// commit opens the ask, appends ask.opened and marks the request's key committed, so the status
// transaction finds the issue past the close's reading and refuses it ISSUE_CHANGED, writing no
// status. The first answer is then lost as a crash after the commit loses it (loseScratchAnswer),
// and the route's own retry of the same request under the same key meets Dispatch's KEY_COMMITTED:
// a commit of the key's request that is not its status. The route reads the issue's event log,
// finds no status change of the daemon's and answers 502 DISPATCH_FAILED, the status uncertain: the
// close's row at its reading and its set-back stand, no close is recorded, the root stays admitted
// in its slot, no request is made, and Dispatch shows the root open. The consumer's delivery of
// what Dispatch did commit changes none of it. The close made again is a new request under a new
// key at Dispatch's reading now: it lands, the workflow takes the close, which drops the set-back,
// and the done's own event, once delivered, takes both rows. Dispatch's log after the first
// reading then holds one status change, the daemon's done.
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
	if lostErr != nil || lost != 1 || kept.status != http.StatusConflict || !kept.committed || kept.expired {
		t.Fatalf("the first request's key row = %+v, lost %d rows, %v; want the 409 kept beside the commit its own settlement marked, then its answer lost",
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

	// The close made again, at Dispatch's reading now.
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
	// This synchronous rig has no timer to pay the close's admission pass.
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
