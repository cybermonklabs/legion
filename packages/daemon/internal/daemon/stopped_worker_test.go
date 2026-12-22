package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testrank"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// stopTickInterval is how often the daemon of the stop's tests applies its controller tick, which
// is one admission pass each (workflowRuntime.tickController). They drive the daemon's own
// ticks rather than applying a ControllerTick of their own, as boot_slots_test.go and
// hold_place_test.go do, because what each test reads is what the outbox did with the rows a pass
// wrote: a pass of the test's own writes through a store that wakes no outbox lane, so a row it
// wrote would wait up to one outbox lease (30 seconds) before the daemon ran it, while a row the
// daemon's own pass writes wakes its lane at the commit. The tick's period is the whole wait in
// these tests, so it is short; no other timer of the daemon is armed anywhere near as soon.
const stopTickInterval = 20 * time.Millisecond

// stoppedWorkerDaemon is the configuration the stop's tests boot: its own database, its own
// project, the shipped defaults, a controller tick every stopTickInterval from shortly after the
// runtime starts, the Dispatch board a start of a stopped worker writes to
// (startedAgainDispatch), and an outbox sweep every second.
func stoppedWorkerDaemon(t *testing.T) (*store.Pool, config.Config, overrides, *fake.Runtime) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	cfg := workflowConfigOn(t, workflowNATS(t), stoppedWorkerDispatch)
	cfg.PostgresDSN = pool.Config().ConnString()
	cfg.ControllerWakeInterval = stopTickInterval
	cfg.DispatchURL = startedAgainDispatch(t, cfg.Project)
	rt := fake.NewRuntime()
	// A pods runtime provisions each claim's workspace itself, so the daemon clones and fetches
	// nothing: these issues name a repository that exists in no GitHub these tests reach. The
	// start of a queued claim that ran before provisions its workspace before it launches (the
	// outbox's start executor), so without this the start that brings a stopped worker back
	// would fail on that fetch rather than reach the runtime, and the launch these tests read for
	// would never be asked for.
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.controllerFirstWake = stopTickInterval
	// A start row that waited for a slot, or for its issue's branch row, runs at the outbox's next
	// sweep once that slot or row frees, which at outboxLease is up to 30 s of the wall clock.
	o.outboxSweep = time.Second
	return pool, cfg, o, rt
}

// A stop can leave a notice for an architect this fixture has not started.
// Dispatch accepts its keyed fallback post; every other route stays strict.
func stoppedWorkerDispatch(t *testing.T, project string) string {
	t.Helper()
	return workflowDispatchWith(t, project, func(w http.ResponseWriter, r *http.Request) bool {
		path, ok := strings.CutPrefix(r.URL.Path, "/api/v1/issues/")
		issue, route, hasRoute := strings.Cut(path, "/")
		if !ok || !hasRoute || !claim.IsIssueKey(issue) || !strings.HasPrefix(issue, project+"-") {
			return false
		}
		switch {
		case r.Method == http.MethodGet && route == "events":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("[]"))
		case r.Method == http.MethodPost && route == "messages":
			key := r.Header.Get(dispatch.IdempotencyKeyHeader)
			var id int64
			var body struct {
				Body string `json:"body"`
			}
			_, keyErr := fmt.Sscanf(key, "legion-"+project+"-outbox-%d", &id)
			decodeErr := json.NewDecoder(r.Body).Decode(&body)
			if keyErr != nil || id <= 0 || key != messageKey(project, id) ||
				decodeErr != nil || !strings.Contains(body.Body, record.MessageMarker(id)) {
				t.Errorf("fallback on %s did not carry its original row: key %q, body %q, key error %v, decode error %v",
					issue, key, body.Body, keyErr, decodeErr)
				w.WriteHeader(http.StatusBadRequest)
				return true
			}
			w.Header().Set(dispatch.IdempotencyKeyHeader, key)
			w.WriteHeader(http.StatusCreated)
		default:
			return false
		}
		return true
	})
}

// controllerTicks is how many controller ticks this database has recorded. Each tick's event id
// is its own — the project, the boot and the tick's time — and every one of them is applied under
// the source `controller` (workflowRuntime.applyControllerTick), so counting the rows of that
// source counts the admission passes the daemon has actually made, across a restart as well.
func controllerTicks(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var ticks int
	if err := pool.QueryRow(context.Background(),
		`select count(*) from processed_events where source = 'controller'`).Scan(&ticks); err != nil {
		t.Fatalf("count the controller ticks the daemon applied: %v", err)
	}
	return ticks
}

// passed waits for the daemon to apply three more controller ticks than it had, which is three
// more admission passes over the whole waiting line.
func passed(t *testing.T, pool *store.Pool, what string) {
	t.Helper()
	ticks := controllerTicks(t, pool)
	testwait.Eventually(t, "three admission passes "+what, func() bool {
		return controllerTicks(t, pool) >= ticks+3
	})
}

// startRowsOf is every start the outbox still owes issue, spelled for a failure message: the role,
// the phase, and whether the row waits for the issue's admission slot. The repair of a slot writes
// one such row for a worker it starts again (workflow.StartOrOwe), and the repair of a start that
// can no longer act deletes it.
func startRowsOf(t *testing.T, pool *store.Pool, issue string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select coalesce(payload->>'role', ''), coalesce(payload->>'phase', ''),
		coalesce(payload->>'needsSlot', 'false') from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' order by id`, issue)
	if err != nil {
		t.Fatalf("read the starts %s still owes its workers: %v", issue, err)
	}
	defer rows.Close()
	var owed []string
	for rows.Next() {
		var role, stands, needsSlot string
		if err := rows.Scan(&role, &stands, &needsSlot); err != nil {
			t.Fatalf("read the starts %s still owes its workers: %v", issue, err)
		}
		owed = append(owed, role+" "+stands+" needsSlot="+needsSlot)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the starts %s still owes its workers: %v", issue, err)
	}
	return owed
}

// launchesOf is every launch of token the runtime was asked for: its spawns and its resumes. Those
// two are the whole of it — the fake records no method named Launch — so a worker brought back
// after it was stopped is one more of these calls and nothing else.
func launchesOf(rt *fake.Runtime, token claim.Token) []fake.Call {
	launches := resumesOf(rt, token)
	for _, call := range rt.CallsOf("Spawn") {
		if call.Spec.Claim == token {
			launches = append(launches, call)
		}
	}
	return launches
}

// launchedAgainOnItsSession waits for start to have the runtime launch token's claim once more
// than the before launches it had been asked for, and reads the newest launch of that claim
// resuming sessionFile, the session the claim kept at its stop: a stop ends the session's process
// and keeps the session, and the start that brings the worker back resumes it.
func launchedAgainOnItsSession(t *testing.T, rt *fake.Runtime, token claim.Token, sessionFile string, before int, start string) {
	t.Helper()
	testwait.Eventually(t, start+" to launch "+string(token)+" again", func() bool {
		return len(launchesOf(rt, token)) > before
	})
	var newest fake.Call
	for _, call := range rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			newest = call
		}
	}
	if newest.Spec.ResumeSessionFile != sessionFile {
		t.Fatalf("%s launched %s by %s resuming %q, want the session file the claim kept at its stop, %q",
			start, token, newest.Method, newest.Spec.ResumeSessionFile, sessionFile)
	}
}

// nothingStartedTheWorker is the two reads that together say the passes just made started nothing
// of the worker: the issue owes it no start row, and the runtime was asked for no launch of it
// beyond the before launches. A stopped worker that was given the work of the entry its run names
// is owed none of that work again (admit's owedEntryRoles), so the passes write it nothing, and
// the start a test makes next is the one that launches it.
//
// The rows are read first and the launches second, and that order is the whole of why the pair is
// an answer rather than a race. A row a pass wrote is deleted only after the launch it carries
// has been made (the outbox's execute, then finish), so a read that finds no row has either found
// a pass that wrote none or a row whose launch was already recorded — and the launches read after
// it then names that launch.
func nothingStartedTheWorker(t *testing.T, pool *store.Pool, rt *fake.Runtime, issue string, token claim.Token, before int, when string) {
	t.Helper()
	if owed := startRowsOf(t, pool, issue); len(owed) != 0 {
		t.Fatalf("%s %s owes the start rows %v, want none: its worker was given the work of the entry its run names, so no admission pass owes it a start",
			when, issue, owed)
	}
	if launches := launchesOf(rt, token); len(launches) != before {
		t.Fatalf("%s the runtime was asked for %d launches of %s, want the %d it had been asked for before: no pass owes the worker a start",
			when, len(launches), token, before)
	}
}

// theOperatorStops is the stop itself, over the route an operator uses, and the two reads that
// say the route made it: the request is answered 200, and the claim reads queued from the next
// read of the operator's own list. Every test of the stop goes through here, so none of them
// reads what a pass did to a claim the route left in some other state.
func theOperatorStops(t *testing.T, d *daemon, token claim.Token) {
	t.Helper()
	if status, body := d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil, true); status != http.StatusOK {
		t.Fatalf("the operator's stop of %s = %d; body %s; want 200, the stop made", token, status, body)
	}
	if c := d.claim(token); !claimHeldIn(c, supervise.StateQueued, nil) {
		t.Fatalf("%s reads %s straight after the stop, want %s: the stop route ends the claim's session and leaves it queued", token, c.State, supervise.StateQueued)
	}
}

// stopTheWorker is what a test of a start of the workflow's own does before that start, on an
// issue that owes its worker nothing: the daemon's own passes over the fixture write the worker
// nothing, the operator stops it over their route, and the passes after the stop start nothing
// of it, since the worker was given the work of its entry (nothingStartedTheWorker). It answers
// how many launches of that claim the runtime had been asked for before any of those passes,
// which is the number every read of the launches after it is made against.
//
// A test whose issue owes its worker a start row before the stop calls theOperatorStops itself:
// the read here that the issue owes no start reads that row and fails on it.
func stopTheWorker(t *testing.T, pool *store.Pool, rt *fake.Runtime, d *daemon, issue string, token claim.Token) int {
	t.Helper()
	launches := len(launchesOf(rt, token))
	passed(t, pool, "before the stop")
	nothingStartedTheWorker(t, pool, rt, issue, token, launches, "before the stop")
	theOperatorStops(t, d, token)
	passed(t, pool, "after the stop")
	nothingStartedTheWorker(t, pool, rt, issue, token, launches, "three passes after the stop")
	return launches
}

// standsSlotted reads that issue stands at stands and holds an admission slot, as the state the
// daemon serves says: a stop ends its worker's session and moves no issue, so the issue keeps its
// slot for the worker's next start.
func standsSlotted(t *testing.T, d *daemon, issue string, stands phase.Phase, when string) {
	t.Helper()
	state := d.state()
	if at := state.Issues[issue].Phase; at != stands {
		t.Fatalf("%s %s stands at %s, want %s: a stop ends the worker's session and moves no issue", when, issue, at, stands)
	}
	if !slices.Contains(state.Admission.Active, issue) {
		t.Fatalf("%s the admission slots are held by %v, want %s among them: the stop leaves the issue its slot for its worker's next start",
			when, state.Admission.Active, issue)
	}
}

// waitsInTheLine reads that issue waits for an admission slot in the line the state serves and
// holds none: an unslotted issue that owes its worker a start stands in the line's first part
// (record.Waiting).
func waitsInTheLine(t *testing.T, d *daemon, issue, when string) {
	t.Helper()
	state := d.state()
	if !slices.Contains(state.Admission.Waiting, issue) || slices.Contains(state.Admission.Active, issue) {
		t.Fatalf("%s the waiting line is %v and the slots are held by %v, want %s in the line and holding no slot: it owes its worker a start and holds none",
			when, state.Admission.Waiting, state.Admission.Active, issue)
	}
}

// An operator's `legion claims stop` of a slotted phase worker, over the route an operator uses
// (POST /legion/v1/operator/claims/{token}/stop), ends the worker's session and moves nothing
// else: the claim is queued with its session kept, the issue keeps its phase, and it keeps its
// admission slot for the worker's next start. A stop keeps nothing off. The next start of the
// worker's phase launches it again on the session it kept, and the restart's boot is such a
// start: it starts every queued claim that owns an open step of its issue, whoever ended its
// session (workflow's booted, startQueuedOwners).
//
// The fixture is a member that holds a slot, stands in a worker phase of a tree that runs, and
// whose implementer works the task of that phase confirmed, so no pass before the stop writes it
// anything (supervise.Delivery.StillWorked is true for a confirmed task only while the claim
// works it). The stop is the one thing that changes.
func TestAnOperatorsStopOfASlottedWorkerKeepsItsSlotForItsNextStart(t *testing.T) {
	t.Parallel()
	pool, cfg, o, rt := stoppedWorkerDaemon(t)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	root := cfg.Project + "-1"
	implementer, err := claim.NewToken(project, root, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	sessionFile := filepath.Join(cfg.StateDir, "implementer.jsonl")
	now := time.Now().UTC()
	seedWorkflowTree(t, cfg.PostgresDSN, project, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: cfg.Project, Tree: root, Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", HandedOver: true, Rank: "U"},
		supervise.Claim{Token: implementer, Project: project, Tree: root, Issue: root, Role: claim.RoleImplementer, Generation: 1,
			State: supervise.StateWorking, Session: "ses_implementer", SessionFile: sessionFile,
			PluginContract: api.DaemonAPIVersion(), Locator: workingPane(implementer),
			Pending: &supervise.Delivery{ID: "outbox:11", Task: "Carry on implementing.", Generation: 1, Phase: phase.Implementing,
				QueuedAt: now, DeliveredAt: now, ConfirmedAt: now}})
	writePrompt(t, cfg, implementer)
	d := startDaemon(t, cfg, o)

	passed(t, pool, "before the stop")
	launches := len(launchesOf(rt, implementer))
	theOperatorStops(t, d, implementer)
	passed(t, pool, "after the stop")
	if stored := storedClaim(t, cfg, implementer); stored.Session != "ses_implementer" || stored.SessionFile != sessionFile {
		t.Fatalf("the store holds %s on session %q in %q after the stop, want ses_implementer in %q: a stop ends the session's process and keeps the session for the next start",
			implementer, stored.Session, stored.SessionFile, sessionFile)
	}
	standsSlotted(t, d, root, phase.Implementing, "after the stop")

	d.stop()
	rebindHeldPorts(t, &cfg)
	d = startDaemon(t, cfg, o)
	launchedAgainOnItsSession(t, rt, implementer, sessionFile, launches, "the restart's boot")
	standsSlotted(t, d, root, phase.Implementing, "after the restart")
}

// workingPane is the process a claim at work records, as a launch under the tmux runtime leaves
// it. A claim restored with no process of its own is put back to launching with no process, an
// unfinished launch, whatever state it was stored in (supervisor.restore), and a worker the
// operator is about to stop is one whose process is up.
func workingPane(token claim.Token) *runtime.Locator {
	return &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "pane-" + string(token),
		Tmux: &runtime.TmuxLocator{Window: "legion", Pane: "%1"}}
}

// seedWaitingMember records member as a tree member holding no admission slot, with the claim of
// its role and the start its transition owes that role. A phase worker's start is one row, which
// carries the task and waits for the issue's slot (record.SuperviseRequest.NeedsSlot), and that
// row has never run against this claim: a row held for a slot its issue does not hold is not
// claimable at all (record's outboxInOrder), so it stands in the outbox exactly where it was
// written and nothing of it has reached the claim. The claim is the live one of the round
// before — the transition that wrote this row found the role already claimed — which is why it
// is ready, with a session and a process of its own, while the row it is owed waits for the
// slot.
func seedWaitingMember(t *testing.T, dsn string, member record.Issue, worker supervise.Claim, owed record.SuperviseRequest) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	records := record.NewStore()
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, member, member.Phase); err != nil {
			return err
		}
		row, err := record.NewOutboxRow(member.Key, owed, time.Now().UTC())
		if err != nil {
			return err
		}
		return records.Enqueue(ctx, tx, row)
	}); err != nil {
		t.Fatalf("record %s and the start it owes its %s: %v", member.Key, owed.Role, err)
	}
	if _, err := st.AdmitClaim(ctx, worker); err != nil {
		t.Fatalf("put %s: %v", worker.Token, err)
	}
}

// seedCappedRoots records a running tree for each of roots, its root at work in implementing.
// The tests of a waiting member seed exactly two, the members' own tree and a tree of another
// root, which is the cap: with both slots held, nothing is granted a member until one of the two
// gives its slot back.
func seedCappedRoots(t *testing.T, cfg config.Config, project string, roots ...string) {
	t.Helper()
	for _, at := range roots {
		seedWorkflowTree(t, cfg.PostgresDSN, project, record.Issue{Key: at, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: cfg.Project, Tree: at, Title: "root " + at, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
			DispatchStatus: "in_progress", HandedOver: true, Rank: "A"})
	}
}

// owedTesterStart is the row seedWaitingTester's member owes its tester, spelled as startRowsOf
// spells a start row: the tester's, in testing, waiting for the member's own admission slot.
const owedTesterStart = "tester testing needsSlot=true"

// seedWaitingTester records key as a member of root's tree waiting for an admission slot, which
// is the fixture every test of a stop that meets a waiting issue is built from: the member stands
// in testing holding no slot, and the one row its start is — the row that carries the task —
// stands in the outbox unrun, held for the slot its issue does not hold, with its tester ready
// and holding no task. rank is the member's rank; the order two of these are written in is what
// orders them in the line, which goes by the age of the row each issue is owed (record.Waiting).
// It answers the session file the tester's claim records.
func seedWaitingTester(t *testing.T, cfg config.Config, project, root, key, rank string, tester claim.Token) string {
	t.Helper()
	parent := root
	sessionFile := filepath.Join(cfg.StateDir, key+".jsonl")
	seedWaitingMember(t, cfg.PostgresDSN, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: cfg.Project, Tree: root, Parent: &parent, Title: "member " + key, Phase: phase.Testing, Generation: 1,
		Status: "testing", DispatchStatus: "testing", Rank: rank},
		supervise.Claim{Token: tester, Project: project, Tree: root, Issue: key, Role: claim.RoleTester, Generation: 1,
			State: supervise.StateReady, Session: "ses_" + key, SessionFile: sessionFile,
			PluginContract: api.DaemonAPIVersion(), Locator: workingPane(tester)},
		record.SuperviseRequest{Op: "start", Tree: root, Role: claim.RoleTester, Generation: 1, Phase: phase.Testing,
			Task: "Test the change.", NeedsSlot: true})
	writePrompt(t, cfg, tester)
	return sessionFile
}

// A stop keeps the start its issue is owed. An issue waiting for an admission slot holds the row
// that carries its worker's task in the outbox, held for the slot its issue does not hold
// (record.SuperviseRequest.NeedsSlot). The operator's stop of that worker ends its session and
// leaves the claim queued with the session kept; it moves neither the issue nor its run, so the
// repair of a start that can no longer act (admit's finishFencedStarts) leaves the row standing.
// The issue keeps its place in the waiting line, which owing its worker a start gives it
// (record.Waiting), and when a slot comes to it the row starts the stopped worker again on the
// session it kept.
//
// The fixture is that row waiting. The member stands in a worker phase with no slot of its own,
// its one start row stands in the outbox unrun — a row held for a slot is claimable by nothing
// until the slot comes — and its tester is ready with no task. Two roots hold the cap's two
// slots, so the member is in the line and nothing is granted it.
//
// What the passes after the stop do is read twice. First with both slots still held: the issue
// still owes its tester that row and stands in the waiting line, and the runtime is asked for no
// launch of the tester, since nothing has granted the issue a slot. Then with a slot freed: the
// issue takes it, and its row launches the tester the operator stopped on the session its claim
// kept.
func TestAStopKeepsTheOwedStartOfAWaitingIssue(t *testing.T) {
	t.Parallel()
	pool, cfg, o, rt := stoppedWorkerDaemon(t)
	cfg.AdmissionCap = 2
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	root, member, other := cfg.Project+"-1", cfg.Project+"-2", cfg.Project+"-3"
	tester, err := claim.NewToken(project, member, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	// The member's own tree, whose root is at work and holds one of the two slots, and a tree of
	// another root holding the other: with the cap full, nothing is granted the member until the
	// test frees a slot.
	seedCappedRoots(t, cfg, project, root, other)
	sessionFile := seedWaitingTester(t, cfg, project, root, member, "B", tester)
	d := startDaemon(t, cfg, o)

	passed(t, pool, "before the stop")
	waitsInTheLine(t, d, member, "before the stop")
	launches := len(launchesOf(rt, tester))
	theOperatorStops(t, d, tester)

	// The first read, with both slots still held.
	passed(t, pool, "after the stop")
	if owed := startRowsOf(t, pool, member); !slices.Equal(owed, []string{owedTesterStart}) {
		t.Fatalf("three passes after the stop %s owes the start rows %v, want [%s]: a stop moves neither the issue nor its run, so the start the issue was owed stands",
			member, owed, owedTesterStart)
	}
	waitsInTheLine(t, d, member, "three passes after the stop")
	if got := len(launchesOf(rt, tester)); got != launches {
		t.Fatalf("with both slots held the runtime was asked for %d launches of %s, want the %d it had been asked for before the stop: its issue holds no slot, so the row that starts it has not run",
			got, tester, launches)
	}

	// The second read, with a slot free: the other root's work ends, so the next pass takes its
	// slot back and grants it to the member, the one issue in the line, and the row it owes runs.
	finish(t, pool, record.NewStore(), other)
	launchedAgainOnItsSession(t, rt, tester, sessionFile, launches, "the slot that came free")
	if held := slotHolders(t, pool); !slices.Contains(held, member) {
		t.Fatalf("the admission slots are held by %v once %s launched again, want %s among them: the row that started it waits for its issue's slot",
			held, tester, member)
	}
}

// A slot freed by the pass that meets a stop goes to the stopped worker's issue in its turn. The
// line offers a slot to any unslotted issue that owes its worker a start, the oldest owed row
// first, and reads no claim at all (record.Waiting); a stop keeps the start its issue was owed
// (TestAStopKeepsTheOwedStartOfAWaitingIssue), so the stopped worker's issue stands in the line as
// it stood before the stop, and stands first, its row being the oldest. The one free slot reaches
// it, its row launches the stopped tester again on the session its claim kept, and the issue
// behind it waits on.
//
// The fixture is TestAStopKeepsTheOwedStartOfAWaitingIssue's with a second waiting member behind
// the stopped one: two roots hold the cap's two slots, and two members of the first root's tree
// each owe their tester the row that carries its task. Their order in the line is read before the
// stop, since the whole test is which of the two the one free slot reaches.
//
// The stop and the slot coming free reach the daemon as one state, so the pass that hands out the
// slot has the stopped claim in front of it. The test makes both while it holds the lock every
// fact applies under (intake.SerializeFacts, which boot_replay_test.go's live fact holds in the
// same way). The daemon's own ticks wait on that lock, and the first pass to take it once the
// test lets it go is the pass this test is about: one pass, with the stopped claim and the free
// slot both in front of it.
func TestAFreedSlotGoesToTheStoppedIssueInItsTurn(t *testing.T) {
	t.Parallel()
	pool, cfg, o, rt := stoppedWorkerDaemon(t)
	cfg.AdmissionCap = 2
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	root, stopped, next, other := cfg.Project+"-1", cfg.Project+"-2", cfg.Project+"-3", cfg.Project+"-4"
	stoppedTester, err := claim.NewToken(project, stopped, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	nextTester, err := claim.NewToken(project, next, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	// The members' own tree, whose root is at work and holds one of the two slots, and a tree of
	// another root holding the other: the cap is full until this test frees the second, which is
	// the one slot the two members compete for.
	seedCappedRoots(t, cfg, project, root, other)
	// Both members wait as TestAStopKeepsTheOwedStartOfAWaitingIssue's member does. The stopped
	// one is written first, which is what puts it ahead of the other in the line (record.Waiting
	// orders that part by the age of the row the issue is owed).
	sessionFile := seedWaitingTester(t, cfg, project, root, stopped, "B", stoppedTester)
	seedWaitingTester(t, cfg, project, root, next, "C", nextTester)
	d := startDaemon(t, cfg, o)

	passed(t, pool, "before the stop")
	line := []string{stopped, next}
	if waits := d.state().Admission.Waiting; !slices.Equal(waits, line) {
		t.Fatalf("the waiting line is %v, want %v before the stop: both members owe their tester a start and hold no slot, and the oldest owed row stands first, so the issue about to be stopped is the one the next free slot reaches",
			waits, line)
	}
	launches, nextLaunches := len(launchesOf(rt, stoppedTester)), len(launchesOf(rt, nextTester))

	// The stop and the end of the other root's work, under the lock every fact takes, so that the
	// first pass after them is one pass with both.
	lock, err := pool.BeginTx(pg.InClass(context.Background(), pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatalf("open the transaction the fact lock is held in: %v", err)
	}
	// A failed read below must not leave the lock held: the pool's close at cleanup waits for
	// this connection.
	defer func() { _ = lock.Rollback(context.Background()) }()
	if err := intake.SerializeFacts(context.Background(), lock); err != nil {
		t.Fatalf("take the lock every fact applies under, which holds the daemon's passes: %v", err)
	}
	theOperatorStops(t, d, stoppedTester)
	finish(t, pool, record.NewStore(), other)
	if err := lock.Rollback(context.Background()); err != nil {
		t.Fatalf("let the daemon's passes have the fact lock back: %v", err)
	}

	launchedAgainOnItsSession(t, rt, stoppedTester, sessionFile, launches, "the pass that met the stop with a slot free")
	if held := slotHolders(t, pool); !slices.Contains(held, stopped) || slices.Contains(held, next) {
		t.Fatalf("the admission slots are held by %v, want %s among them and %s not: the freed slot goes to the first issue in the line, and the stopped worker's issue stands first, its owed row the oldest",
			held, stopped, next)
	}
	passed(t, pool, "after the freed slot was given out")
	waitsInTheLine(t, d, next, "after the freed slot was given out")
	if got := len(launchesOf(rt, nextTester)); got != nextLaunches {
		t.Fatalf("the runtime was asked for %d launches of %s, want the %d it had been asked for before the slot came free: its issue still waits for a slot",
			got, nextTester, nextLaunches)
	}
}

// applyFact applies one fact against the daemon's database, under the source and through the
// handlers the route that carries it applies it under (intake.ApplyFact): a fact of the
// workflow's own under `api` through the engine, and a Dispatch event under `dispatch` through
// the pair of handlers the daemon applies one through, the workflow then admission. The rows it
// writes wake no outbox lane of the daemon's (projectRecords is what wakes them), so the passes
// the daemon's own ticks make while those rows wait are passes over the state the fact left. The
// event id is the test's, so it is never one of the daemon's.
// After it commits, applyFact settles its owed pass and answers rank asks from the stored records.
func applyFact(t *testing.T, pool store.TxPool, source, eventID string, fact intake.Fact, handlers ...intake.Handler) {
	t.Helper()
	result, err := intake.ApplyFact(context.Background(), pool, source, eventID, fact, handlers...)
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply %s = %+v, %v; want it accepted", eventID, result.Refusal, err)
	}
	settleOwedPasses(t, pool, handlers...)
	testrank.Drain(t, pool, handlers...)
}

// applyCompletion is applyFact of a phase worker's completion the workflow takes, applied as the
// completion route applies one (complete).
func applyCompletion(t *testing.T, pool *store.Pool, eventID string, fact intake.HandoffComplete, handlers ...intake.Handler) {
	t.Helper()
	result, err := complete(t, context.Background(), pool, eventID, fact, handlers...)
	if err != nil || result.Refusal != nil {
		t.Fatalf("complete %s = %+v, %v; want it accepted", eventID, result.Refusal, err)
	}
	settleOwedPasses(t, pool, handlers...)
	testrank.Drain(t, pool, handlers...)
}

// complete applies fact, a phase worker's completion, under eventID as the completion route applies
// one (api's handoffComplete): the fact as the route builds it (routeFact), in one intake.ApplyFact
// under `api`, first through the workflow core's runner over the engine among handlers
// (completionRunner, workflowcore.Completion), which decides what the completion advances, then
// through handlers, which react to the move it made. pool is a *store.Pool, as the route's is: the
// runner applies in the fact's transaction, which it can join only on the pool that opened it.
func complete(t testing.TB, ctx context.Context, pool *store.Pool, eventID string, fact intake.HandoffComplete, handlers ...intake.Handler) (intake.Result, error) {
	t.Helper()
	for _, handler := range handlers {
		if engine, ok := handler.(*workflow.Engine); ok {
			built, err := routeFact(ctx, pool, fact)
			if err != nil {
				return intake.Result{}, err
			}
			through := append([]intake.Handler{workflowcore.Completion(completionRunner(pool, engine), eventID)}, handlers...)
			return intake.ApplyFact(ctx, pool, "api", eventID, built, through...)
		}
	}
	t.Fatalf("the handlers of completion %s hold no workflow engine for the runner to write through", eventID)
	return intake.Result{}, nil
}

// routeFact is fact as the completion route builds it from the claim that completes (api's
// completionStanding): on an issue with a plan, a fact that names no task is of the task of the
// claim's run at the issue's generation, else of the task that merges; the claim serves the run
// whose generation the fact names (Serving); OwnClaim says whether it is the role's own claim of
// the issue; and a fact that names the handoff record the route wrote carries the report the
// record holds, as one JSON object.
func routeFact(ctx context.Context, pool store.TxPool, fact intake.HandoffComplete) (intake.HandoffComplete, error) {
	if fact.Task == "" {
		if err := store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			records := record.NewStore()
			issue, err := records.Issue(ctx, tx, fact.Issue)
			if err != nil || issue == nil {
				return err
			}
			stored, err := records.Plan(ctx, tx, issue.Key, issue.Generation)
			if err != nil || stored == nil {
				return err
			}
			run, ran, err := records.RunOfClaim(ctx, tx, issue.Key, issue.Generation, fact.Claim)
			if err != nil {
				return err
			}
			id := run.Ref.Task().String()
			if !ran {
				id, _ = stored.MergingTask()
			}
			if task, ok := stored.TaskOf(id); ok {
				fact.Task = task.Task
			}
			return nil
		}); err != nil {
			return fact, fmt.Errorf("read the task of completion of %s: %w", fact.Issue, err)
		}
	}
	if fact.Serving == 0 {
		fact.Serving = fact.Generation
	}
	if project, ok := fact.Claim.Project(); ok {
		own, err := claim.NewToken(project, fact.Issue, fact.Role)
		fact.OwnClaim = err == nil && own == fact.Claim
	}
	if fact.HandoffRecord != "" && fact.Report == "" {
		report, _ := json.Marshal(map[string]string{"record": fact.HandoffRecord})
		fact.Report = string(report)
	}
	return fact, nil
}

// completionRunner is the workflow core's runner on pool that the completion route applies a
// completion through (api.Options.Completions), writing through engine and reading its clock, as
// the daemon's own does.
func completionRunner(pool *store.Pool, engine *workflow.Engine) workflowcore.CompletionRunner {
	return workflowcore.Runner(pool, workflowcore.New(record.NewStore(), engine)).WithClock(engine)
}

// heldAndRetried is the held phase's retry, one of the workflow's ways back from a stop: the stop
// fails no claim, so the hold is applied here as the daemon applies it when the worker of a live
// phase is gone (workflow's claimFailed), the issue is read standing at held, and the architect's
// retry of that held phase is applied. The failure carries what the daemon's own carries beside
// its sentence (applyTerminal): the cause of a process that died until its deaths ran out, those
// counters, and the limits they ran out against. What the retry then writes is each caller's own
// read: the phase it put the issue back in, the start rows it wrote, or the launch they reach.
func heldAndRetried(t *testing.T, pool store.TxPool, d *daemon, engine *workflow.Engine, issue string, role claim.Role) {
	t.Helper()
	applyFact(t, pool, "api", "worker-died:"+issue, intake.ClaimFailed{Issue: issue, Role: role,
		Reason: "the operator stopped it", Cause: supervise.CauseDied, Budgets: supervise.Budgets{LaunchFailures: 2, Deaths: 3},
		Limits: supervise.Limits{LaunchFailures: 3, PromptFailures: 3, PromptRetires: 2}}, engine)
	if held := d.state().Issues[issue].Phase; held != phase.Held {
		t.Fatalf("%s stands at %s, want %s: the worker of its phase is gone, so the phase is held for its architect to decide",
			issue, held, phase.Held)
	}
	applyFact(t, pool, "api", "retry:"+issue, intake.RetryOrEscalate{Issue: issue, Decision: intake.RetryDecision}, engine)
}
