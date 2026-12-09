//go:build e2e

package daemon

// The index case of scripts/e2e/composed-workflows.sh: Dispatch's canonical-work routes, served by
// two processes of the build under test on one database, and written by the daemon's own client
// with the token the secrets broker trades for the daemon's pod identity.
//
// The previous release's Dispatch creates and migrates the case's database and the build under
// test migrates it forward, as in the reader case. Then two processes of the build under test, A
// and B, serve that database on ports and homes of their own, each with
// DISPATCH_CANONICAL_WORKFLOWS_ENABLED=true and the rig's broker to read tokens back at. The
// public-admission rig's daemon boots against A and makes the sources: the parent issue, its
// owner's plan document and the plan the daemon registers and writes onto Dispatch at the run's
// first step. Nothing writes a canonical or a plan row with SQL.
//
// A canonical write needs a credential that proves its session, and the shared agent token the
// scratch server takes proves none (canonicalCaller), so every canonical write goes as a deployed
// source daemon's does under dispatch_token_broker: the secrets broker of dispatch_broker_live_test.go
// trades the pod identity of its DaemonExchangeAccount for a DPoP-bound token of the session
// legion-daemon:EXAMPLE, which holds legion-status, and the daemon's client (daemonDispatchClient)
// presents it. That session is the daemon's of the project EXAMPLE, which is why the case's project
// is the broker rig's and the daemon's plan names that session as its writer.
//
// Each race is held at a transaction barrier of the test's own: a transaction that holds the owner
// locks of the case's issues and project, which every canonical write takes before it reads what it
// decides on (writeCanonical, store.LockOwners). The barrier lets go only once each request's
// backend waits on a lock in pg_locks behind it, read by the backend's process (its
// application_name) and its owner-lock statement, never after a sleep.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/lockwaittest"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The fixed texts of the index case's races. A race prints its line, as the failure of the case,
// only where it let a second write win or left a selection that no one write made. The controls of
// scripts/e2e/composed-workflows.sh require the first and the third.
const (
	composedSelectionSecondWinner   = "index selection race: second winner"
	composedSelectionPartial        = "index selection race: partial selection"
	composedReservationSecondWinner = "index reservation race: second winner"
)

// The application names Postgres shows for the connections of A, of B and of the test's own
// barrier and observer (PGAPPNAME, which pgx reads where the URL names none): the barrier reads by
// it which process a waiting backend serves.
const (
	composedIndexAppA    = "composed-index-a"
	composedIndexAppB    = "composed-index-b"
	composedIndexAppTest = "composed-index-test"
)

// composedOwnerLockNamespace is store.OwnerLockNamespace ("OWNR"), and composedOwnerLock is the
// ownerLock statement, both of packages/envoy/internal/dispatch/store/ownerlock.go: one owner's
// transaction advisory lock, its second key the hashtext of the owner's lock key (`<kind>:<key>`,
// Owner.LockKey). public.owner_lock, which store.LockOwners calls, takes each owner's lock with
// the same two keys (migration 20261115200014_owner_lock_legacy_gate). The daemon's module cannot
// import Dispatch's internal packages, so both are spelled again here.
const (
	composedOwnerLockNamespace int32 = 0x4F574E52
	composedOwnerLock                = `select pg_advisory_xact_lock($1, hashtext($2::text)) as owner_lock`
)

// composedBehindBarrier reads the backend of the process whose connections name themselves $1
// that waits on a lock (lockwaittest.Waiting) in an owner-lock statement (store.LockOwners runs
// public.owner_lock) behind the barrier's backend $2: blocked by it, or by a backend it blocks.
const composedBehindBarrier = `select a.pid from pg_stat_activity a
	where a.datname = current_database() and a.application_name = $1 and a.query like '%owner_lock(%'
		and ` + lockwaittest.Waiting + `
		and ($2::int = any(pg_blocking_pids(a.pid)) or exists (select from pg_stat_activity h
			where h.pid = any(pg_blocking_pids(a.pid)) and $2::int = any(pg_blocking_pids(h.pid))))
	order by a.pid limit 1`

// composedIndexPlan is the owner's plan of the case's parent issue: one task, parser, whose run
// starts at implementing.
const composedIndexPlan = ":::plan_task{#parser steps=\"implementer reviewer\"}\nBuild the parser.\n:::\n"

// composedIndexSigning is the one DISPATCH_SIGNING_KEY every Dispatch process of the case carries,
// of both builds: a process whose signing keys a live server process does not share refuses to
// start (processes.Register), and one with none signs with a key it keeps in its own data dir,
// under a home of its own. A process killed without deregistering counts as live for a while, so
// the restarts after a kill and the previous release's process after them carry it too, and the
// previous release reads the setting as well (its cmd/dispatch main.go).
const composedIndexSigning = "DISPATCH_SIGNING_KEY=composed-index-signing-key"

// The sessions the case's reservations name: the child view's manager and three workers. Each
// holds its claim, an opaque reference qualified by the child issue (composedIndexRig.holding).
const (
	composedManager = "example-child-manager"
	composedWorkerA = "example-worker-a"
	composedWorkerB = "example-worker-b"
	composedWorkerC = "example-worker-c"
)

// composedIndex is the index case: its rows in the order the plan names them, then its completion
// record, written only once every row passed.
func composedIndex(t *testing.T) {
	ix := newComposedIndexRig(t)
	ix.capability()
	ix.selectionRace()
	ix.reservationRace()
	ix.killBeforeCommit()
	ix.killAfterCommit()
	ix.refusal()
	ix.oldServer()
	composedCapture(t, "index-complete.json", map[string]any{
		"case": "index", "complete": true, "rows": ix.rows,
		"composition_issue": ix.parent, "child_issue": ix.child,
		"plan":                map[string]any{"document": ix.document, "version": 1, "generation": ix.generation, "writer": dispatch.DaemonSession(ix.parent)},
		"processes":           []string{"A", "B"},
		"database_created_by": composedPinnedWriter,
		"credential":          "the secrets broker's DPoP token for DaemonExchangeAccount's pod, proving " + dispatch.DaemonSession(ix.parent) + " with legion-status",
		"barrier":             "the owner advisory locks (store.LockOwners) of " + strings.Join(ix.owners(), ", "),
	}, ix.a.base, "http://dispatch-a.example", ix.b.base, "http://dispatch-b.example")
}

// composedIndexRig is the index case's processes, sources and clients.
type composedIndexRig struct {
	t                            *testing.T
	root, previous, previousRoot string
	// current is the Dispatch binary of the build under test, which A, B and every restart run.
	current string
	a, b    *scratchDispatch
	// broker is the broker rig of dispatch_broker_live_test.go, reduced to what its daemon clients
	// read: the broker, a directory for their token files, and the Dispatch they call (A).
	broker *dispatchBrokerRig
	// transport presents the daemon's broker token; clientA and clientB are the daemon's clients of
	// A and of B over it, which record each request and answer in traffic.
	transport        http.RoundTripper
	traffic          *composedTraffic
	clientA, clientB *dispatch.HTTPClient
	// barrier holds the barrier's transactions; observer reads pg_stat_activity, each read a
	// transaction of its own, since one transaction keeps the first activity it read.
	barrier, observer *pgx.Conn
	// The sources: the parent issue and its child, the plan's document, version 1 of which the
	// plan was read from, and the plan's generation.
	parent, child, document string
	generation              int64
	// The originals: the plan's workflow, which every selection composes, and its task, parser.
	composition, task string
	// worker is the holder of the task's execution reservation since the reservation race, at
	// workerRevision.
	worker         string
	workerRevision int64
	rows           []map[string]any
}

// newComposedIndexRig starts the case's processes and makes its sources, and stops the daemon,
// whose part is done once Dispatch holds its plan: the canonical writes are its client's, and a
// daemon that kept running would add writes of its own behind the barrier.
func newComposedIndexRig(t *testing.T) *composedIndexRig {
	t.Helper()
	previous := os.Getenv("LEGION_E2E_COMPOSED_PREVIOUS_DISPATCH")
	previousRoot := os.Getenv("LEGION_E2E_COMPOSED_PREVIOUS_ROOT")
	if previous == "" || previousRoot == "" {
		t.Fatal("the index case requires a real previous Dispatch build")
	}
	// ciphertest.NewRig skips without its database, and a skip reads as a pass.
	if os.Getenv("BROKER_TEST_DATABASE_URL") == "" {
		t.Fatal("the index case requires BROKER_TEST_DATABASE_URL for the secrets broker's store; scripts/e2e/composed-workflows.sh sets it to LEGION_TEST_PG_DSN")
	}
	nats := os.Getenv(liveNATSURLEnv)
	evidence := composedEvidence(t)
	ix := &composedIndexRig{t: t, root: liveCLICheckout(t), previous: previous, previousRoot: previousRoot, traffic: &composedTraffic{}}
	ix.broker = &dispatchBrokerRig{t: t, dir: t.TempDir(), broker: ciphertest.NewRig(t)}
	accountToken := ix.broker.file("dispatch-account-token", ix.broker.broker.UIToken)

	// The previous build creates and migrates the database, and the build under test migrates it
	// forward at A's first start (composedReaders says why).
	ix.a = startScratchDispatchOn(t, scratchDispatchOptions{root: previousRoot, binary: previous, natsURL: nats,
		log: evidenceFile(t, filepath.Join(evidence, "index-dispatch-a.log")), env: []string{composedIndexSigning}})
	ix.a.stop()
	ix.current = testbuild.EnvoyBinary(t, "./cmd/dispatch")
	ix.useCurrent(ix.a, composedIndexEnv(composedIndexAppA, ix.broker.broker.URL, accountToken))
	ix.a.start()
	ix.b = newScratchDispatch(t, ix.root, ix.current, ix.a.database, filepath.Join(t.TempDir(), "home"))
	if err := os.MkdirAll(ix.b.home, 0o700); err != nil {
		t.Fatalf("create B's home: %v", err)
	}
	ix.b.natsURL, ix.b.log = nats, evidenceFile(t, filepath.Join(evidence, "index-dispatch-b.log"))
	ix.b.env = composedIndexEnv(composedIndexAppB, ix.broker.broker.URL, accountToken)
	t.Cleanup(func() { ix.b.stop() })
	ix.b.start()
	ix.barrier, ix.observer = composedIndexConn(t, ix.a.database), composedIndexConn(t, ix.a.database)
	for _, application := range []string{composedIndexAppA, composedIndexAppB} {
		if !testwait.Holds(30*time.Second, 100*time.Millisecond, func() bool { return ix.connected(application) }) {
			t.Fatalf("no connection of the case's database names itself %s: the test DSN names an application_name of its own, so the barrier cannot tell A's backends from B's", application)
		}
	}
	// The broker's token names its person, who must have signed in once (setUp in
	// dispatch_broker_live_test.go).
	if status, body := dispatchAnswerWith(t, ix.a.base, http.MethodGet, "/api/v1/whoami", nil, func(request *http.Request) {
		request.Header.Set("X-Dispatch-User", ix.broker.broker.Operator)
	}); status != http.StatusOK {
		t.Fatalf("the broker's person's sign-in = %d %s", status, body)
	}

	r := composedProjectRig(t, ix.a, rigP, "index-daemon.log")
	parent := r.create(asSession, "Service boundary", map[string]any{"labels": []string{"legion"}})
	if parent.Key != rigP+"-1" {
		t.Fatalf("the case's parent issue is %s, want %s-1", parent.Key, rigP)
	}
	ix.parent = parent.Key
	grant := r.admit(parent.Key)
	ix.document = r.uploadDocument(parent.Key, "plan.md", composedIndexPlan)
	if answer := r.givePlan(parent.Key, ix.document, grant); answer.status != http.StatusOK {
		t.Fatalf("register_plan of %s's plan = %d %+v, want 200", parent.Key, answer.status, answer.failure)
	}
	r.registerGate(parent.Key, parent.PrimaryArtifactID, grant)
	r.approve(parent.PrimaryArtifactID)
	state, _ := settled(t, r.d, "the first step of "+parent.Key+" to start", func(s api.State) bool {
		started := s.Issues[parent.Key].Phase
		return started != "" && started != phase.Admitted
	})
	ix.generation = int64(state.Issues[parent.Key].Generation)
	ix.awaitPlan()
	r.d.stop()
	child := r.create(asPerson, "Parser implementation", map[string]any{"parent": parent.Key})
	if child.Key != rigP+"-2" {
		t.Fatalf("the case's child issue is %s, want %s-2", child.Key, rigP)
	}
	ix.child = child.Key

	ix.broker.url = ix.a.base
	subject, _ := ix.broker.daemonSubject()
	_, ix.transport = ix.broker.daemonClient(subject)
	ix.clientA, ix.clientB = ix.client("A", ix.a.base), ix.client("B", ix.b.base)
	return ix
}

// composedIndexEnv is the settings of a process of the build under test: its connections' name,
// the case's signing key, canonical-work entry on, and the broker it reads each broker token back
// at, with the token of the account the broker rig lists for Dispatch (newDispatchBrokerRig).
func composedIndexEnv(application, broker, accountToken string) []string {
	return []string{
		"PGAPPNAME=" + application,
		composedIndexSigning,
		"DISPATCH_CANONICAL_WORKFLOWS_ENABLED=true",
		"DISPATCH_AGENT_SECRETS_URL=" + broker,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + accountToken,
	}
}

// useCurrent points d at the build under test, with env as its settings.
func (ix *composedIndexRig) useCurrent(d *scratchDispatch, env []string) {
	d.binary, d.env = ix.current, env
	d.dir = filepath.Join(ix.root, "packages", "envoy")
	d.webDist = filepath.Join(ix.root, "packages", "dispatch", "web", "dist")
}

// composedIndexConn is a connection of the test's own to the case's database, closed when t ends,
// before the database is dropped.
func composedIndexConn(t *testing.T, database string) *pgx.Conn {
	t.Helper()
	settings, err := pgx.ParseConfig(database)
	if err != nil {
		t.Fatalf("read the case's database URL: %v", err)
	}
	settings.RuntimeParams["application_name"] = composedIndexAppTest
	conn, err := pgx.ConnectConfig(context.Background(), settings)
	if err != nil {
		t.Fatalf("connect to the case's database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// connected is whether a connection of the case's database names itself application.
func (ix *composedIndexRig) connected(application string) bool {
	var listed bool
	if err := ix.observer.QueryRow(context.Background(), `select exists (select from pg_stat_activity
		where datname = current_database() and application_name = $1)`, application).Scan(&listed); err != nil {
		ix.t.Fatalf("read the connections of %s: %v", application, err)
	}
	return listed
}

// awaitPlan waits until Dispatch holds the plan the daemon wrote at the first step of the parent:
// the steps read lists the plan's task with the steps the plan gives it.
func (ix *composedIndexRig) awaitPlan() {
	t := ix.t
	t.Helper()
	path := "/api/v1/issues/" + ix.parent + "/steps"
	testwait.Until(t, "Dispatch to hold the plan of "+ix.parent, func() (string, bool) {
		status, body := dispatchAnswerAs(t, ix.a.base, http.MethodGet, path, nil, asPerson)
		if status != http.StatusOK {
			return string(body), false
		}
		var steps struct {
			Tasks []struct {
				Task    string            `json:"task"`
				Planned []json.RawMessage `json:"planned"`
			} `json:"tasks"`
		}
		if err := json.Unmarshal(body, &steps); err != nil {
			t.Fatalf("decode %s: %v: %s", path, err, body)
		}
		for _, task := range steps.Tasks {
			if task.Task == "parser" && len(task.Planned) > 0 {
				return string(body), true
			}
		}
		return string(body), false
	})
}

// client is the daemon's client of the Dispatch at base, as boot builds it under
// dispatch_token_broker (daemonDispatchClient), presenting the broker token, and recording each
// request and answer in traffic as process's.
func (ix *composedIndexRig) client(process, base string) *dispatch.HTTPClient {
	cfg := config.Config{Project: rigP, DispatchURL: base, DispatchTokenBroker: true}
	return daemonDispatchClient(cfg, composedRecorder{process: process, inner: ix.transport, traffic: ix.traffic}, "", quietLogger())
}

// owners is the lock key of every owner a canonical write of the case takes: its two issues and
// its project (canonicalResolution: each issue named, each original's origin and view, each claim's
// issue, and each document's issue and project).
func (ix *composedIndexRig) owners() []string {
	return []string{"issue:" + ix.parent, "issue:" + ix.child, "project:" + rigP}
}

// The sources and bodies the case's writes name.

func (ix *composedIndexRig) prepared() json.RawMessage {
	prepared, err := json.Marshal(map[string]any{"plan_document": ix.document, "plan_version": 1, "plan_generation": ix.generation})
	if err != nil {
		ix.t.Fatal(err)
	}
	return prepared
}

func (ix *composedIndexRig) workflowSource() dispatch.WorkSource {
	return dispatch.WorkSource{Kind: dispatch.WorkKindWorkflow, Issue: ix.parent, Generation: ix.generation,
		DefinitionDocument: ix.document, DefinitionVersion: 1}
}

func (ix *composedIndexRig) taskSource() dispatch.WorkSource {
	source := ix.workflowSource()
	source.Kind, source.Block = dispatch.WorkKindTask, "parser"
	return source
}

// selection composes the plan's workflow at the expected revision, selecting the version of the
// plan Dispatch holds, with bindings.
func (ix *composedIndexRig) selection(operation string, revision int64, bindings []dispatch.WorkBindingInput) dispatch.WorkSelection {
	return dispatch.WorkSelection{OperationID: operation, PreparedState: ix.prepared(),
		Composition: ix.workflowSource(), CompositionIssue: ix.parent, ExpectedCompositionRevision: revision,
		SelectedVersions:            []dispatch.WorkSourceVersion{{Issue: ix.parent, Generation: ix.generation, Document: ix.document, Version: 1}},
		ExpectedManagementRevisions: map[string]int64{}, Bindings: bindings}
}

// holding is a reservation change of the task, kind and action at the expected revision, for
// holder's claim on the child.
func (ix *composedIndexRig) holding(operation, kind, action string, revision int64, holder string) dispatch.WorkReservation {
	return dispatch.WorkReservation{OperationID: operation, PreparedState: ix.prepared(), Kind: kind, Action: action,
		ExpectedRevision: revision, HolderSession: holder, HolderClaim: holder + "-claim", HolderClaimIssue: ix.child}
}

// capability is the capability row: A and B each answer GET /api/v2/work-capabilities with the
// daemon's protocol version and entry on, which is what the daemon's capability read grants
// entry for, and neither holds canonical work yet.
func (ix *composedIndexRig) capability() {
	t := ix.t
	mark := ix.traffic.mark()
	for _, side := range ix.sides() {
		if entry := side.client.WorkCapabilities(context.Background()); !entry.Granted() {
			t.Fatalf("Dispatch %s grants the daemon no canonical-work entry: %v", side.process, entry.Unavailable())
		}
	}
	state := ix.structure("before the first canonical write", ix.clientA, ix.clientB)
	if len(state.Composition.Works) != 0 || state.Composition.Selection != nil || len(state.Child.Works) != 0 {
		t.Fatalf("the case's issues hold canonical work before its first write: %s", state.text(t))
	}
	ix.row("capability", mark, state, map[string]any{"protocol_version": dispatch.WorkProtocolVersion, "enabled": true})
}

// selectionRace is the selection race: two selections of the plan's workflow at composition
// revision 0, one through A and one through B, held at the barrier. Exactly one commits and the
// other answers 409 WORK_REVISION_CONFLICT, and A and B read one selection at revision 1, the
// winner's whole. They bind nothing, so the composition revision is the one comparison between
// them.
func (ix *composedIndexRig) selectionRace() {
	t := ix.t
	ctx := context.Background()
	mark := ix.traffic.mark()
	requested := [2]dispatch.WorkSelection{ix.selection("index-selection-a", 0, nil), ix.selection("index-selection-b", 0, nil)}
	answers := ix.race(
		func(client *dispatch.HTTPClient) (dispatch.WorkReceipt, error) {
			return client.PostWorkSelection(ctx, "index-selection-a", requested[0])
		},
		func(client *dispatch.HTTPClient) (dispatch.WorkReceipt, error) {
			return client.PostWorkSelection(ctx, "index-selection-b", requested[1])
		})
	winner, loser := composedWinner(t, composedSelectionSecondWinner, answers)
	composedRefused(t, "the selection race's loser", answers[loser], http.StatusConflict, "WORK_REVISION_CONFLICT")
	after := ix.structure("after the selection race", ix.clientA, ix.clientB)
	selection, won := after.Composition.Selection, requested[winner]
	if selection == nil {
		t.Fatalf("%s: %s committed and the composition holds no selection: %s", composedSelectionPartial, answers[winner], after.text(t))
	}
	if selection.CompositionRevision > 1 {
		t.Fatalf("%s: the composition stands at revision %d after one committed selection: %s", composedSelectionSecondWinner, selection.CompositionRevision, after.text(t))
	}
	var receipt dispatch.WorkSelectionRecord
	if err := json.Unmarshal(answers[winner].receipt.Receipt, &receipt); err != nil {
		t.Fatalf("decode the winner's receipt %s: %v", answers[winner].receipt.Receipt, err)
	}
	var versions []dispatch.WorkSourceVersion
	if err := json.Unmarshal(selection.SelectedVersions, &versions); err != nil {
		t.Fatalf("decode the stored selected versions %s: %v", selection.SelectedVersions, err)
	}
	if selection.CompositionRevision != 1 || selection.OperationID != won.OperationID || receipt.OperationID != won.OperationID ||
		receipt.CompositionRevision != 1 || receipt.CompositionWorkID != selection.CompositionWorkID ||
		!reflect.DeepEqual(versions, won.SelectedVersions) || len(after.Composition.Works) != 1 ||
		after.Composition.Works[0].WorkID != selection.CompositionWorkID || after.Composition.Works[0].Kind != dispatch.WorkKindWorkflow ||
		len(after.Composition.Bindings) != 0 || len(after.Composition.Reservations) != 0 || len(after.Child.Works) != 0 {
		t.Fatalf("%s: the stored state is not %s's selection %s alone: %s", composedSelectionPartial, answers[winner].process, won.OperationID, after.text(t))
	}
	ix.composition = selection.CompositionWorkID
	ix.row("selection-race", mark, after, map[string]any{"answers": composedAnswerFacts(answers[:]), "winner": answers[winner].process,
		"waited_behind_barrier": []string{"A", "B"}})
}

// reservationRace is the reservation race. A selection at the next revision binds the plan's task
// to the child as its view, managed by the child's manager. Then two acquisitions of the task's
// execution reservation by two workers, both at its revision 0, one through A and one through B,
// meet at the barrier: exactly one commits, and the expected-revision comparison of the reservation
// refuses the other 409 WORK_REVISION_CONFLICT before the live-reservation rule is read (the
// reservation's commit checks the revision in checkReservation before applyReservation checks that
// none is live). So two more acquisitions meet at the barrier, each at the revision it reads, the
// held one: the first round's loser again, through the process it used, and a third worker
// through the other. Both answer 409 WORK_RESERVATION_CONFLICT. Exactly one execution reservation
// is live throughout.
func (ix *composedIndexRig) reservationRace() {
	t := ix.t
	ctx := context.Background()
	mark := ix.traffic.mark()
	binding := dispatch.WorkBindingInput{Source: ix.taskSource(), ViewIssue: ix.child, SourceWriter: dispatch.DaemonSession(ix.parent),
		ManagerSession: composedManager, ManagerClaim: composedManager + "-claim", ManagerClaimIssue: ix.child}
	composedCommitted(t, "the binding selection", composedAnswerOf("A")(ix.clientA.PostWorkSelection(ctx, "index-binding",
		ix.selection("index-binding", 1, []dispatch.WorkBindingInput{binding}))))
	bound := ix.structure("after the binding selection", ix.clientA, ix.clientB)
	for _, work := range bound.Composition.Works {
		if work.Kind == dispatch.WorkKindTask && work.OriginBlock == "parser" {
			ix.task = work.WorkID
		}
	}
	if ix.task == "" || bound.Composition.Selection == nil || bound.Composition.Selection.CompositionRevision != 2 ||
		len(bound.Child.Bindings) != 1 || bound.Child.Bindings[0].WorkID != ix.task || bound.Child.Bindings[0].ManagerSession != composedManager ||
		len(bound.Composition.Reservations) != 0 {
		t.Fatalf("the binding selection did not bind the task to %s under its manager at revision 2: %s", ix.child, bound.text(t))
	}

	holders := [2]string{composedWorkerA, composedWorkerB}
	first := ix.race(
		func(client *dispatch.HTTPClient) (dispatch.WorkReceipt, error) {
			return client.PostWorkReservation(ctx, "index-execution-a", ix.task, ix.holding("index-execution-a", "execution", "acquire", 0, holders[0]))
		},
		func(client *dispatch.HTTPClient) (dispatch.WorkReceipt, error) {
			return client.PostWorkReservation(ctx, "index-execution-b", ix.task, ix.holding("index-execution-b", "execution", "acquire", 0, holders[1]))
		})
	winner, loser := composedWinner(t, composedReservationSecondWinner, first)
	composedRefused(t, "the first round's loser", first[loser], http.StatusConflict, "WORK_REVISION_CONFLICT")
	held := ix.structure("after the reservation race's first round", ix.clientA, ix.clientB)
	live := held.reservations(ix.task, "execution")
	if len(live) > 1 {
		t.Fatalf("%s: %d execution reservations of the task are live after the first round: %s", composedReservationSecondWinner, len(live), held.text(t))
	}
	if len(live) == 0 || live[0].HolderSession != holders[winner] || live[0].Revision != 1 || live[0].State != "active" {
		t.Fatalf("the first round's winner %s holds no active execution reservation at revision 1: %s", holders[winner], held.text(t))
	}

	again := [2]func(*dispatch.HTTPClient) (dispatch.WorkReceipt, error){}
	again[loser] = func(client *dispatch.HTTPClient) (dispatch.WorkReceipt, error) {
		return client.PostWorkReservation(ctx, "index-execution-again", ix.task, ix.holding("index-execution-again", "execution", "acquire", 1, holders[loser]))
	}
	again[winner] = func(client *dispatch.HTTPClient) (dispatch.WorkReceipt, error) {
		return client.PostWorkReservation(ctx, "index-execution-c", ix.task, ix.holding("index-execution-c", "execution", "acquire", 1, composedWorkerC))
	}
	second := ix.race(again[0], again[1])
	// Every answer is read for a commit before any for its refusal: the second acquisition after a
	// commit answers WORK_REVISION_CONFLICT, which would hide the winner.
	for _, answer := range second {
		if answer.err == nil && answer.receipt.Status == dispatch.WorkCommitted {
			t.Fatalf("%s: an acquisition of the held reservation committed: %s; %s", composedReservationSecondWinner, second[0], second[1])
		}
	}
	for _, answer := range second {
		composedRefused(t, "an acquisition of the held reservation", answer, http.StatusConflict, "WORK_RESERVATION_CONFLICT")
	}
	after := ix.structure("after the reservation race", ix.clientA, ix.clientB)
	if live := after.reservations(ix.task, "execution"); len(live) != 1 {
		t.Fatalf("%s: %d execution reservations of the task are live: %s", composedReservationSecondWinner, len(live), after.text(t))
	}
	if after.text(t) != held.text(t) {
		t.Fatalf("the refused acquisitions changed the structural state:\nbefore %s\nafter  %s", held.text(t), after.text(t))
	}
	ix.worker, ix.workerRevision = holders[winner], 1
	ix.row("reservation-race", mark, after, map[string]any{"first_round": composedAnswerFacts(first[:]), "second_round": composedAnswerFacts(second[:]),
		"holder": ix.worker, "waited_behind_barrier": []string{"A", "B"}})
}

// killBeforeCommit is the row of a requester killed before its write commits: the acquisition of
// the child's management reservation by its manager, keyed, goes to A while the barrier holds.
// Once A's backend waits behind the barrier, A is killed, its backend ended and gone, and only then
// does the barrier let go. B reads the operation by its id as one Dispatch does not hold, and the
// state is as it was. The same operation through B under a fresh key commits, once.
func (ix *composedIndexRig) killBeforeCommit() {
	t := ix.t
	ctx := context.Background()
	mark := ix.traffic.mark()
	before := ix.structure("before the kill before commit", ix.clientA, ix.clientB)
	operation := "index-ownership"
	ownership := ix.holding(operation, "management", "acquire", 0, composedManager)
	barrier := ix.hold()
	sent := make(chan composedAnswer, 1)
	go func() {
		sent <- composedAnswerOf("A")(ix.clientA.PostWorkReservation(ctx, operation+"-a", ix.task, ownership))
	}()
	backend := barrier.waiter(composedIndexAppA, sent)
	ix.a.kill()
	ix.endBackend(backend)
	barrier.release()
	killed := testwait.Receive(t, "the killed process's answer to its requester", sent)
	if killed.err == nil {
		t.Fatalf("the killed process answered its requester: %s", killed)
	}
	_, err := ix.clientB.WorkOperation(ctx, operation)
	read := composedAnswer{process: "B", err: err}
	composedRefused(t, "B's read of the operation the killed process held", read, http.StatusNotFound, "WORK_NOT_FOUND")
	if unchanged := ix.structure("after the kill", ix.clientB); unchanged.text(t) != before.text(t) {
		t.Fatalf("the killed request changed the structural state:\nbefore %s\nafter  %s", before.text(t), unchanged.text(t))
	}
	committed := composedCommitted(t, "the operation through B", composedAnswerOf("B")(ix.clientB.PostWorkReservation(ctx, operation+"-b", ix.task, ownership)))
	byID := composedCommitted(t, "B's read of the operation", composedAnswerOf("B")(ix.clientB.WorkOperation(ctx, operation)))
	composedSameReceipt(t, "B's read of the operation", byID, committed)
	ix.a.start()
	after := ix.structure("after the kill before commit", ix.clientA, ix.clientB)
	managed := after.reservations(ix.task, "management")
	if len(managed) != 1 || managed[0].HolderSession != composedManager || managed[0].Revision != 1 || managed[0].State != "active" ||
		len(after.Child.Bindings) != 1 || len(before.Child.Bindings) != 1 ||
		after.Child.Bindings[0].ManagementRevision != before.Child.Bindings[0].ManagementRevision+1 ||
		after.without(t, "management", true) != before.without(t, "management", true) {
		t.Fatalf("the operation did not commit exactly once:\nbefore %s\nafter  %s", before.text(t), after.text(t))
	}
	ix.row("kill-before-commit", mark, after, map[string]any{"killed_request": killed.String(), "read_after_kill": composedAnswerFacts([]composedAnswer{read}),
		"committed_through_B": composedAnswerFacts([]composedAnswer{{process: "B", receipt: committed}}), "backend_ended_before_release": true})
}

// killAfterCommit is the row of a requester killed after its write commits: the consumption of
// the worker's execution reservation, keyed, goes to A through a client of its own, whose answer
// nobody reads. Once B reads the operation as committed, A is killed. B answers the same receipt
// by the operation's id, the same key through B answers the stored receipt, and the state is the
// state after one commit, on B with A down and on both once A is back.
func (ix *composedIndexRig) killAfterCommit() {
	t := ix.t
	ctx := context.Background()
	mark := ix.traffic.mark()
	before := ix.structure("before the kill after commit", ix.clientA, ix.clientB)
	operation, key := "index-consume", "index-consume-a"
	consume := ix.holding(operation, "execution", "consume", ix.workerRevision, ix.worker)
	consume.StepRef = "example-step-implementer"
	requester := daemonDispatchClient(config.Config{Project: rigP, DispatchURL: ix.a.base, DispatchTokenBroker: true}, ix.transport, "", quietLogger())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = requester.PostWorkReservation(ctx, key, ix.task, consume)
	}()
	committed := testwait.Until(t, "B to read "+operation+" as committed", func() (dispatch.WorkReceipt, bool) {
		// Whether the requester has ended is read before B is: A commits before it answers, so a
		// requester that ended before a read that finds no operation ended with nothing committed.
		ended := false
		select {
		case <-done:
			ended = true
		default:
		}
		receipt, err := ix.clientB.WorkOperation(ctx, operation)
		if dispatch.Missing(err) {
			if ended {
				t.Fatalf("A's requester of %s ended and B holds no such operation: nothing committed", operation)
			}
			return receipt, false
		}
		if err != nil || receipt.Status != dispatch.WorkCommitted {
			t.Fatalf("B reads %s as %s, %v, want it committed", operation, receipt.Status, err)
		}
		return receipt, true
	})
	ix.a.kill()
	testwait.Receive(t, "the killed process's requester to end", done)
	byID := composedCommitted(t, "B's read of the operation", composedAnswerOf("B")(ix.clientB.WorkOperation(ctx, operation)))
	composedSameReceipt(t, "B's read of the operation after the kill", byID, committed)
	// A key whose holder died after its commit and before it kept its answer answers KEY_IN_FLIGHT
	// until the holder's lease lapses (IdempotencyLease, 60 s), then the receipt.
	var replayed composedAnswer
	if !testwait.Holds(3*time.Minute, 2*time.Second, func() bool {
		replayed = composedAnswerOf("B")(ix.clientB.PostWorkReservation(ctx, key, ix.task, consume))
		var refused *dispatch.Error
		return !errors.As(replayed.err, &refused) || refused.Code != "KEY_IN_FLIGHT"
	}) {
		t.Fatalf("the key %s through B answered KEY_IN_FLIGHT past the killed holder's lease: %s", key, replayed)
	}
	composedSameReceipt(t, "the key's replay through B", composedCommitted(t, "the key's replay through B", replayed), committed)
	onB := ix.structure("after the kill after commit, with A down", ix.clientB)
	ix.a.start()
	after := ix.structure("after the kill after commit", ix.clientA, ix.clientB)
	if after.text(t) != onB.text(t) {
		t.Fatalf("the state moved once A was back:\nwith A down %s\nafter       %s", onB.text(t), after.text(t))
	}
	consumed := after.reservations(ix.task, "execution")
	if len(consumed) != 1 || consumed[0].HolderSession != ix.worker || consumed[0].State != "consumed" ||
		consumed[0].Revision != ix.workerRevision+1 || consumed[0].StepRef != consume.StepRef ||
		after.without(t, "execution", false) != before.without(t, "execution", false) {
		t.Fatalf("the state is not the state after one consumption:\nbefore %s\nafter  %s", before.text(t), after.text(t))
	}
	ix.workerRevision++
	ix.row("kill-after-commit", mark, after, map[string]any{"requester": "A, its answer unread", "committed_read_on_B": composedAnswerFacts([]composedAnswer{{process: "B", receipt: committed}}),
		"replay_on_B": composedAnswerFacts([]composedAnswer{replayed})})
}

// refusal is the refusal row: a selection at a stale composition revision through B, and an
// acquisition of the task's execution reservation by another project's session through A, whose
// token proves its session but makes it no source of the task, each answer their refusal, and the
// selection, the bindings, the management and execution reservations and the child's view stay as
// they were on A and on B.
func (ix *composedIndexRig) refusal() {
	t := ix.t
	ctx := context.Background()
	mark := ix.traffic.mark()
	before := ix.structure("before the refusals", ix.clientA, ix.clientB)
	stale := composedAnswerOf("B")(ix.clientB.PostWorkSelection(ctx, "index-stale-selection", ix.selection("index-stale-selection", 0, nil)))
	composedRefused(t, "the stale selection", stale, http.StatusConflict, "WORK_REVISION_CONFLICT")
	other := ix.broker.otherProjectDaemonClient()
	held := before.reservations(ix.task, "execution")
	if len(held) != 1 {
		t.Fatalf("the task holds %d live execution reservations before the refusals, want 1: %s", len(held), before.text(t))
	}
	unauthorized := composedAnswerOf("A, as " + ciphertest.OtherProjectSession)(other.PostWorkReservation(ctx, "index-unauthorized-reservation", ix.task,
		ix.holding("index-unauthorized-reservation", "execution", "acquire", held[0].Revision, ciphertest.OtherProjectSession)))
	composedRefused(t, "the other project's acquisition", unauthorized, http.StatusForbidden, "WORK_UNAUTHORIZED")
	after := ix.structure("after the refusals", ix.clientA, ix.clientB)
	if after.text(t) != before.text(t) {
		t.Fatalf("a refusal changed the selection, a binding, a reservation or the child's view:\nbefore %s\nafter  %s", before.text(t), after.text(t))
	}
	ix.row("refusal", mark, after, map[string]any{"refusals": composedAnswerFacts([]composedAnswer{stale, unauthorized})})
}

// oldServer is the row of the previous release over the canonical store: A and B stop, and the
// previous release's Dispatch serves the database on A's port, with the case's signing key alone. A
// canonical write sent to it is refused before it changes anything; the issue, the plan document's
// version, the steps and the results read through its routes answer as the build under test
// answered them; the capability read of the daemon's client grants no entry there, and the guard
// sends no write. Then the build under test serves again, and the state is the one before the row.
func (ix *composedIndexRig) oldServer() {
	t := ix.t
	ctx := context.Background()
	mark := ix.traffic.mark()
	before := ix.structure("before the previous release", ix.clientA, ix.clientB)
	current := ix.readableForms("the build under test")
	ix.b.stop()
	ix.a.stop()
	env := ix.a.env
	ix.a.binary, ix.a.dir, ix.a.env = ix.previous, filepath.Join(ix.previousRoot, "packages", "envoy"), []string{composedIndexSigning}
	ix.a.webDist = filepath.Join(ix.previousRoot, "packages", "dispatch", "web", "dist")
	ix.a.start()
	old := ix.client("previous", ix.a.base)
	operation := "index-previous-selection"
	write := composedAnswerOf("previous")(old.PostWorkSelection(ctx, operation, ix.selection(operation, before.Composition.Selection.CompositionRevision, nil)))
	var refused *dispatch.Error
	if !errors.As(write.err, &refused) {
		t.Fatalf("the previous release answered a canonical write %s, want a refusal", write)
	}
	entry := old.WorkCapabilities(ctx)
	if entry.Granted() {
		t.Fatal("the daemon's capability read grants canonical-work entry at the previous release")
	}
	guardMark := ix.traffic.mark()
	guard := dispatch.NewWorkGuard(old)
	guarded := map[string]func() error{
		"Select": func() error {
			_, err := guard.Select(ctx, "index-previous-guarded-selection", ix.selection("index-previous-guarded-selection", 0, nil))
			return err
		},
		"Reserve": func() error {
			_, err := guard.Reserve(ctx, "index-previous-guarded-reservation", ix.task,
				ix.holding("index-previous-guarded-reservation", "execution", "acquire", 0, composedWorkerC))
			return err
		},
		"Transition": func() error {
			parent := ix.composition
			_, err := guard.Transition(ctx, "index-previous-guarded-transition", ix.task, dispatch.WorkTransition{
				OperationID: "index-previous-guarded-transition", PreparedState: ix.prepared(),
				ParentChange:                &dispatch.WorkParentChange{Kind: dispatch.WorkParentReparent, ContainingWorkflowID: &parent},
				ExpectedManagementRevisions: map[string]int64{parent: 0}})
			return err
		},
	}
	for name, call := range guarded {
		var unavailable *dispatch.WorkUnavailable
		if err := call(); !errors.As(err, &unavailable) {
			t.Fatalf("the guard's %s at the previous release = %v, want the capability read's refusal and no write", name, err)
		}
	}
	sent := ix.traffic.since(guardMark)
	for _, exchange := range sent {
		if exchange.Method != http.MethodGet || exchange.Path != "/api/v2/work-capabilities" {
			t.Fatalf("the guard sent %s %s to the previous release, want only capability reads: %+v", exchange.Method, exchange.Path, sent)
		}
	}
	if len(sent) == 0 {
		t.Fatal("the guard read no capability at the previous release")
	}
	previous := ix.readableForms("the previous release")
	composedSameForms(t, current, previous)
	ix.a.stop()
	ix.useCurrent(ix.a, env)
	ix.a.start()
	ix.b.start()
	after := ix.structure("after the build under test serves again", ix.clientA, ix.clientB)
	if after.text(t) != before.text(t) {
		t.Fatalf("the previous release changed the structural state:\nbefore %s\nafter  %s", before.text(t), after.text(t))
	}
	read := composedAnswerOf("B")(ix.clientB.WorkOperation(ctx, operation))
	composedRefused(t, "B's read of the operation the previous release refused", read, http.StatusNotFound, "WORK_NOT_FOUND")
	unavailable := entry.Unavailable()
	ix.row("old-server", mark, after, map[string]any{
		"previous_producer": composedPinnedWriter, "canonical_write": composedAnswerFacts([]composedAnswer{write}),
		"capability":           map[string]any{"granted": false, "reason": unavailable.Reason, "detail": unavailable.Detail},
		"guard":                map[string]any{"writes": slices.Sorted(maps.Keys(guarded)), "requests": sent},
		"readable":             map[string]any{"build_under_test": current, "previous_release": previous},
		"operation_read_after": composedAnswerFacts([]composedAnswer{read}),
	})
}

// composedForm is one readable form as a server answered it: the route's path, its status and its
// body.
type composedForm struct {
	Path   string          `json:"path"`
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body"`
}

// readableForms reads the parent issue, version 1 of its plan document, its steps and its results
// from the server on A's port, as the person, through each one's /api/v1 route.
func (ix *composedIndexRig) readableForms(server string) map[string]composedForm {
	t := ix.t
	t.Helper()
	forms := map[string]composedForm{}
	for name, path := range map[string]string{
		"issue":         "/api/v1/issues/" + ix.parent,
		"plan_document": "/api/v1/artifacts/" + ix.document + "/versions/1",
		"steps":         "/api/v1/issues/" + ix.parent + "/steps",
		"results":       "/api/v1/issues/" + ix.parent + "/results",
	} {
		status, body := dispatchAnswerAs(t, ix.a.base, http.MethodGet, path, nil, asPerson)
		if name != "results" && status != http.StatusOK {
			t.Fatalf("%s answered GET %s with %d %s, want 200", server, path, status, body)
		}
		forms[name] = composedForm{Path: path, Status: status, Body: composedJSON(body)}
	}
	return forms
}

// composedSameForms fails the test unless the previous release answered each readable form as the
// build under test did: the same status, and the facts the previous release's readers read of
// each — the issue's key, title and status, the version's text, the steps' task ids — the same.
func composedSameForms(t *testing.T, current, previous map[string]composedForm) {
	t.Helper()
	for name, form := range current {
		if previous[name].Status != form.Status {
			t.Fatalf("the previous release answered %s %d, and the build under test %d:\n%s\n%s", form.Path, previous[name].Status, form.Status, previous[name].Body, form.Body)
		}
	}
	var facts [2]struct {
		issue struct {
			Key    string `json:"key"`
			Title  string `json:"title"`
			Status string `json:"status"`
		}
		version struct {
			Markdown string `json:"markdown"`
		}
		steps struct {
			Tasks []struct {
				Task string `json:"task"`
			} `json:"tasks"`
		}
	}
	for i, forms := range []map[string]composedForm{current, previous} {
		for _, read := range []struct {
			name string
			into any
		}{{"issue", &facts[i].issue}, {"plan_document", &facts[i].version}, {"steps", &facts[i].steps}} {
			if err := json.Unmarshal(forms[read.name].Body, read.into); err != nil {
				t.Fatalf("decode %s: %v: %s", forms[read.name].Path, err, forms[read.name].Body)
			}
		}
	}
	if facts[0].issue != facts[1].issue || facts[0].version != facts[1].version || !reflect.DeepEqual(facts[0].steps, facts[1].steps) ||
		facts[0].issue.Key == "" || facts[0].version.Markdown == "" || len(facts[0].steps.Tasks) == 0 {
		t.Fatalf("the previous release reads the issue, the plan document or the steps otherwise than the build under test:\nbuild under test %+v\nprevious release %+v", facts[0], facts[1])
	}
}

// The structural state.

// composedStructure is the canonical control state of the case's two issues as one process answers
// it (GET /api/v2/issues/{key}/work): the parent's, the composition issue, and the child's, the
// task's view.
type composedStructure struct {
	Composition dispatch.IssueWork `json:"composition"`
	Child       dispatch.IssueWork `json:"child"`
}

// text is the state's JSON, which two reads of one state share byte for byte.
func (s composedStructure) text(t *testing.T) string {
	t.Helper()
	encoded, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// reservations is each live reservation of kind of the work.
func (s composedStructure) reservations(work, kind string) []dispatch.WorkReservationRecord {
	var live []dispatch.WorkReservationRecord
	for _, reservation := range s.Composition.Reservations {
		if reservation.WorkID == work && reservation.Kind == kind {
			live = append(live, reservation)
		}
	}
	return live
}

// without is the state's JSON with every reservation of kind left out and, where bindings is set,
// each binding's management revision and update time: what a change of kind's reservation leaves
// as it was, a management reservation's moving its binding's revision too.
func (s composedStructure) without(t *testing.T, kind string, bindings bool) string {
	t.Helper()
	strip := func(view dispatch.IssueWork) dispatch.IssueWork {
		view.Reservations = slices.DeleteFunc(slices.Clone(view.Reservations), func(reservation dispatch.WorkReservationRecord) bool {
			return reservation.Kind == kind
		})
		if bindings {
			view.Bindings = slices.Clone(view.Bindings)
			for i := range view.Bindings {
				view.Bindings[i].ManagementRevision, view.Bindings[i].UpdatedAt = 0, time.Time{}
			}
		}
		return view
	}
	return composedStructure{Composition: strip(s.Composition), Child: strip(s.Child)}.text(t)
}

// structure reads the state through each client and fails the test unless they read one state:
// A and B are two processes of one database.
func (ix *composedIndexRig) structure(what string, clients ...*dispatch.HTTPClient) composedStructure {
	t := ix.t
	t.Helper()
	var first composedStructure
	for i, client := range clients {
		var read composedStructure
		var err error
		if read.Composition, err = client.IssueWork(context.Background(), ix.parent); err != nil {
			t.Fatalf("read the work of %s %s: %v", ix.parent, what, err)
		}
		if read.Child, err = client.IssueWork(context.Background(), ix.child); err != nil {
			t.Fatalf("read the work of %s %s: %v", ix.child, what, err)
		}
		if i == 0 {
			first = read
		} else if read.text(t) != first.text(t) {
			t.Fatalf("A and B read two structural states %s:\nA %s\nB %s", what, first.text(t), read.text(t))
		}
	}
	return first
}

// row writes the evidence of one row, index-<name>.json: every request and answer of the case's
// clients since mark, the structural state after the row and the row's own facts, and adds the row
// to the completion record.
func (ix *composedIndexRig) row(name string, mark int, state composedStructure, facts map[string]any) {
	record := map[string]any{"row": name, "exchanges": ix.traffic.since(mark), "structure": state}
	maps.Copy(record, facts)
	composedCapture(ix.t, "index-"+name+".json", record, ix.a.base, "http://dispatch-a.example", ix.b.base, "http://dispatch-b.example")
	ix.rows = append(ix.rows, map[string]any{"row": name, "passed": true, "evidence": "index-" + name + ".json"})
}

// The races and the barrier.

// composedSide is one of the case's two processes as a race sends to it.
type composedSide struct {
	process, application string
	client               *dispatch.HTTPClient
}

func (ix *composedIndexRig) sides() [2]composedSide {
	return [2]composedSide{{"A", composedIndexAppA, ix.clientA}, {"B", composedIndexAppB, ix.clientB}}
}

// composedAnswer is one write's or read's answer through a process: its receipt, or its error.
type composedAnswer struct {
	process string
	receipt dispatch.WorkReceipt
	err     error
}

func (a composedAnswer) String() string {
	if a.err != nil {
		return a.process + ": " + a.err.Error()
	}
	return fmt.Sprintf("%s: %s %s (%d)", a.process, a.receipt.OperationID, a.receipt.Status, a.receipt.HTTPStatus)
}

// composedAnswerOf makes a call's two results the answer through process.
func composedAnswerOf(process string) func(dispatch.WorkReceipt, error) composedAnswer {
	return func(receipt dispatch.WorkReceipt, err error) composedAnswer {
		return composedAnswer{process: process, receipt: receipt, err: err}
	}
}

// composedAnswerFacts is each answer as its row's evidence names it.
func composedAnswerFacts(answers []composedAnswer) []map[string]any {
	facts := make([]map[string]any, len(answers))
	for i, answer := range answers {
		facts[i] = map[string]any{"process": answer.process}
		var refused *dispatch.Error
		switch {
		case errors.As(answer.err, &refused):
			facts[i]["status"], facts[i]["code"], facts[i]["message"] = refused.Status, refused.Code, refused.Message
		case answer.err != nil:
			facts[i]["error"] = answer.err.Error()
		default:
			facts[i]["operation_id"], facts[i]["status"], facts[i]["http_status"] = answer.receipt.OperationID, answer.receipt.Status, answer.receipt.HTTPStatus
		}
	}
	return facts
}

// composedWinner is the one answer of a race that committed and the other's index. Two that
// committed fail the test with secondWinner, the race's fixed text.
func composedWinner(t *testing.T, secondWinner string, answers [2]composedAnswer) (int, int) {
	t.Helper()
	var committed []int
	for i, answer := range answers {
		if answer.err == nil && answer.receipt.Status == dispatch.WorkCommitted {
			committed = append(committed, i)
		}
	}
	switch len(committed) {
	case 2:
		t.Fatalf("%s: both writes committed: %s; %s", secondWinner, answers[0], answers[1])
	case 0:
		t.Fatalf("no write of the race committed: %s; %s", answers[0], answers[1])
	}
	return committed[0], 1 - committed[0]
}

// composedRefused fails the test unless Dispatch refused answer with status and code.
func composedRefused(t *testing.T, what string, answer composedAnswer, status int, code string) {
	t.Helper()
	var refused *dispatch.Error
	if !errors.As(answer.err, &refused) || refused.Status != status || refused.Code != code {
		t.Fatalf("%s answered %s, want %d %s", what, answer, status, code)
	}
}

// composedCommitted is answer's receipt, failing the test unless Dispatch committed it.
func composedCommitted(t *testing.T, what string, answer composedAnswer) dispatch.WorkReceipt {
	t.Helper()
	if answer.err != nil || answer.receipt.Status != dispatch.WorkCommitted {
		t.Fatalf("%s answered %s, want it committed", what, answer)
	}
	return answer.receipt
}

// composedSameReceipt fails the test unless got is want's receipt: the same operation, intent
// digest, state, status, code and public result.
func composedSameReceipt(t *testing.T, what string, got, want dispatch.WorkReceipt) {
	t.Helper()
	var gotResult, wantResult any
	if err := json.Unmarshal(got.Receipt, &gotResult); err != nil {
		t.Fatalf("decode %s's receipt %s: %v", what, got.Receipt, err)
	}
	if err := json.Unmarshal(want.Receipt, &wantResult); err != nil {
		t.Fatalf("decode the stored receipt %s: %v", want.Receipt, err)
	}
	if got.OperationID != want.OperationID || got.PayloadSHA256 != want.PayloadSHA256 || got.Status != want.Status ||
		got.HTTPStatus != want.HTTPStatus || got.ErrorCode != want.ErrorCode || !reflect.DeepEqual(gotResult, wantResult) {
		t.Fatalf("%s answered another receipt than the stored one:\ngot  %+v\nwant %+v", what, got, want)
	}
}

// race sends the two writes at once, A's through A and B's through B, while the barrier holds,
// waits until each one's backend waits behind it, then lets it go, and answers the two answers,
// A's first.
func (ix *composedIndexRig) race(throughA, throughB func(*dispatch.HTTPClient) (dispatch.WorkReceipt, error)) [2]composedAnswer {
	t := ix.t
	t.Helper()
	barrier := ix.hold()
	sides := ix.sides()
	writes := [2]func(*dispatch.HTTPClient) (dispatch.WorkReceipt, error){throughA, throughB}
	var sent [2]chan composedAnswer
	for i, side := range sides {
		sent[i] = make(chan composedAnswer, 1)
		go func() { sent[i] <- composedAnswerOf(side.process)(writes[i](side.client)) }()
	}
	for i, side := range sides {
		barrier.waiter(side.application, sent[i])
	}
	barrier.release()
	var answers [2]composedAnswer
	for i, side := range sides {
		answers[i] = testwait.Receive(t, "the answer through "+side.process, sent[i])
	}
	return answers
}

// composedBarrier is one transaction of the test's barrier connection that holds the owner locks
// of the case's issues and project (owners), which every canonical write of the case takes in
// writeCanonical before it reads what it decides on, so each such write waits behind it.
type composedBarrier struct {
	ix  *composedIndexRig
	tx  pgx.Tx
	pid int32
}

// hold begins the barrier and takes its locks with Dispatch's own statement (composedOwnerLock).
// The test's end lets go of a barrier a failure left held.
func (ix *composedIndexRig) hold() *composedBarrier {
	t := ix.t
	t.Helper()
	ctx := context.Background()
	tx, err := ix.barrier.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the barrier: %v", err)
	}
	barrier := &composedBarrier{ix: ix, tx: tx}
	t.Cleanup(barrier.release)
	for _, owner := range ix.owners() {
		if _, err := tx.Exec(ctx, composedOwnerLock, composedOwnerLockNamespace, owner); err != nil {
			t.Fatalf("take the owner lock of %s: %v", owner, err)
		}
	}
	if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&barrier.pid); err != nil {
		t.Fatalf("read the barrier's backend: %v", err)
	}
	return barrier
}

// waiter waits until a backend of the process whose connections name themselves application waits
// behind the barrier (composedBehindBarrier), and answers its pid. answered is where the request's
// answer comes: one that comes first fails the test, since that request never met the barrier.
func (b *composedBarrier) waiter(application string, answered <-chan composedAnswer) int32 {
	t := b.ix.t
	t.Helper()
	return testwait.Until(t, "a backend of "+application+" to wait behind the barrier", func() (int32, bool) {
		select {
		case answer := <-answered:
			t.Fatalf("the request through %s was answered before its backend waited behind the barrier: %s", application, answer)
		default:
		}
		var pid int32
		err := b.ix.observer.QueryRow(context.Background(), composedBehindBarrier, application, b.pid).Scan(&pid)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false
		}
		if err != nil {
			t.Fatalf("read the backends waiting behind the barrier: %v", err)
		}
		return pid, true
	})
}

// release lets go of the barrier's locks, once.
func (b *composedBarrier) release() {
	if b.tx == nil {
		return
	}
	if err := b.tx.Rollback(context.Background()); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
		b.ix.t.Errorf("let the barrier go: %v", err)
	}
	b.tx = nil
}

// endBackend ends the backend pid of a killed process, which still waits on its lock since
// nothing reads its connection (pg_terminate_backend, waiting up to 10 s for it to exit), and waits
// until pg_stat_activity lists it no more.
func (ix *composedIndexRig) endBackend(pid int32) {
	t := ix.t
	t.Helper()
	ctx := context.Background()
	var ended bool
	if err := ix.observer.QueryRow(ctx, `select pg_terminate_backend($1, 10000)`, pid).Scan(&ended); err != nil {
		t.Fatalf("end backend %d: %v", pid, err)
	}
	testwait.Until(t, fmt.Sprintf("backend %d of the killed process to be gone", pid), func() (string, bool) {
		var listed bool
		if err := ix.observer.QueryRow(ctx, `select exists (select from pg_stat_activity where pid = $1)`, pid).Scan(&listed); err != nil {
			t.Fatalf("read whether backend %d is gone: %v", pid, err)
		}
		return fmt.Sprintf("terminated %t, listed %t", ended, listed), !listed
	})
}

// kill ends the running server with SIGKILL, as a crash does, and waits for it to exit: nothing of
// its shutdown runs, and a request it holds gets no answer. A Postgres backend of the killed server
// that waits on a lock still waits, since nothing reads its connection; the test that holds the
// lock ends the backend itself (composedIndexRig.endBackend). Then kill takes the socket out of
// listening as stop does, so a request made before the next start is refused rather than queued
// on a port nothing serves. The kill's exit status is no error. It returns at once when d.command
// is nil.
func (d *scratchDispatch) kill() {
	if d.command == nil {
		return
	}
	command := d.command
	d.command = nil
	if err := command.Process.Kill(); err != nil {
		d.t.Errorf("kill scratch Dispatch: %v", err)
	}
	<-d.exited
	d.unlisten()
}

// The evidence of the case's clients.

// composedTraffic is every request the case's recorded clients made, in order, with Dispatch's
// answer: no header but the request's Idempotency-Key and the answer's replay mark, so no
// credential.
type composedTraffic struct {
	mu        sync.Mutex
	exchanges []composedExchange
}

// composedExchange is one request and its answer, or the failure that left it with none.
type composedExchange struct {
	Process  string          `json:"process"`
	Method   string          `json:"method"`
	Path     string          `json:"path"`
	Key      string          `json:"idempotency_key,omitempty"`
	Request  json.RawMessage `json:"request,omitempty"`
	Status   int             `json:"status,omitempty"`
	Replayed bool            `json:"replayed,omitempty"`
	Answer   json.RawMessage `json:"answer,omitempty"`
	Failure  string          `json:"failure,omitempty"`
}

func (traffic *composedTraffic) mark() int {
	traffic.mu.Lock()
	defer traffic.mu.Unlock()
	return len(traffic.exchanges)
}

func (traffic *composedTraffic) since(mark int) []composedExchange {
	traffic.mu.Lock()
	defer traffic.mu.Unlock()
	return slices.Clone(traffic.exchanges[mark:])
}

func (traffic *composedTraffic) add(exchange composedExchange) {
	traffic.mu.Lock()
	defer traffic.mu.Unlock()
	traffic.exchanges = append(traffic.exchanges, exchange)
}

// composedRecorder is the transport of a recorded client: inner sends each request, and the
// recorder keeps it in traffic with its answer, which it hands on unread.
type composedRecorder struct {
	process string
	inner   http.RoundTripper
	traffic *composedTraffic
}

func (r composedRecorder) RoundTrip(request *http.Request) (*http.Response, error) {
	exchange := composedExchange{Process: r.process, Method: request.Method, Path: request.URL.RequestURI(),
		Key: request.Header.Get(dispatch.IdempotencyKeyHeader)}
	if request.GetBody != nil {
		if body, err := request.GetBody(); err == nil {
			sent, _ := io.ReadAll(body)
			_ = body.Close()
			exchange.Request = composedJSON(sent)
		}
	}
	response, err := r.inner.RoundTrip(request)
	if err != nil {
		exchange.Failure = err.Error()
		r.traffic.add(exchange)
		return nil, err
	}
	answer, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	exchange.Status, exchange.Answer = response.StatusCode, composedJSON(answer)
	exchange.Replayed = strings.TrimSpace(response.Header.Get(dispatch.IdempotencyReplayedHeader)) == "?1"
	if err != nil {
		exchange.Failure = err.Error()
		r.traffic.add(exchange)
		return nil, err
	}
	r.traffic.add(exchange)
	response.Body = io.NopCloser(bytes.NewReader(answer))
	return response, nil
}

// composedJSON is data as JSON: itself where it is JSON, as a JSON string where it is not, and
// nothing where it is empty.
func composedJSON(data []byte) json.RawMessage {
	data = bytes.TrimSpace(data)
	switch {
	case len(data) == 0:
		return nil
	case json.Valid(data):
		return json.RawMessage(data)
	}
	quoted, _ := json.Marshal(string(data))
	return quoted
}
