//go:build e2e

package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const takeoverTask = "selected"

type composedTakeover struct {
	*personHandoverRig
	root             string
	person           cliShell
	starts, receipts outboxHold
	loseFinish       atomic.Bool
	lostRow          atomic.Int64
}

func composedUnplannedTakeover(t *testing.T) {
	r, upgrade := newComposedTakeover(t)
	runComposedUnplannedTakeover(t, r, upgrade)
}

func runComposedUnplannedTakeover(t *testing.T, r *composedTakeover, upgrade map[string][2]int) {
	t.Helper()
	tree, other := r.admitCLI("Compiler"), r.admitCLI("Telemetry")
	live := r.admitCLI("Instrumentation")
	silent := r.admitCLI("Scheduler")
	r.makeIdle(silent)
	r.refused("live-manager", tree, live, supervise.StateReady)
	r.refused("silent-holder", tree, silent, supervise.StateIdle)
	r.openTakeoverGate(tree)

	queued := r.createCLI("Serialization")
	r.queueCLI(queued)
	state := r.waitForCapacity(queued)
	if len(state.Admission.Active) != state.Admission.Cap || r.count(`select count(*) from tree_lifecycles where tree = $1`, queued) != 0 {
		t.Fatalf("queued row is not a root waiting for capacity: %+v", state.Admission)
	}
	r.receipts.hold(queued, record.OutboxKindTakeIn)
	r.take(tree, queued)
	parked := r.moveByPerson(live, "backlog")
	r.waitState("free the live manager's slot", func(s api.State) bool { return !slices.Contains(s.Admission.Active, live) })
	r.waitAdmissionAfter(parked)
	if r.count(`select count(*) from slots where issue = $1`, queued) != 0 || r.count(`select count(*) from tree_lifecycles where tree = $1`, queued) != 0 {
		t.Fatal("exclusive ownership: queued admission gave an independent reservation while take-in held it")
	}
	r.receipts.release(queued)
	r.adopted(queued, tree)
	// The receipt event can reach admission while its reservation still holds.
	r.cli(r.person, "issue-update", "--issue", queued, "--title", "Encoding")
	r.quiet(queued)
	r.awaitPlan(queued)
	released := r.admitCLI("Documentation")
	// The parent releases its own slot while it waits for the newly adopted child.
	r.waitState("report the parent waiting without a slot", func(s api.State) bool {
		return slices.Contains(s.Admission.Trees, tree) && !slices.Contains(s.Admission.Active, tree)
	})
	filler := r.admitCLI("Persistence")
	r.selectPlan(tree, queued)
	waiting := r.waitForCapacity(queued)
	if len(waiting.Admission.Active) != waiting.Admission.Cap || !slices.Equal(waiting.Admission.Waiting, []string{queued}) ||
		r.count(`select count(*) from slots where issue = $1`, queued) != 0 {
		t.Fatalf("a selected child should wait once for its additional slot: %+v", waiting.Admission)
	}
	r.noIndependentLaunch(queued, tree, 0)
	releasedBefore := r.record(released).Generation
	r.moveByPerson(released, "backlog")
	firstRun := r.selectedLaunch(queued, tree)
	r.cleaned(released)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the released architect's claim to end in Dispatch and the daemon", func() bool {
		return len(r.holders(released)) == 0 && r.count(`select count(*) from claims where issue = $1 and not retired`, released) == 0
	})
	if r.count(`select count(*) from plan_tasks where issue = $1`, released) != 0 {
		t.Fatal("released row has a plan from its earlier architect")
	}
	r.moveByPerson(silent, "backlog")
	r.waitState("free the silent holder's slot", func(s api.State) bool { return !slices.Contains(s.Admission.Active, silent) })

	promoted := r.createCLI("Compression")
	r.starts.hold(promoted, record.OutboxKindSupervise)
	r.queueCLI(promoted)
	r.waitState("promote the root without acting on its start", func(s api.State) bool { return slices.Contains(s.Admission.Active, promoted) })
	var oldStart, oldEpoch int64
	var oldGeneration uint64
	if err := r.pool.QueryRow(t.Context(), `select o.id, l.epoch, (o.payload->>'generation')::bigint from outbox o join tree_lifecycles l on l.tree = o.issue
		where o.issue = $1 and o.kind = 'supervise' and o.payload->>'op' = 'start' and o.payload->>'role' = 'architect'
		and o.lease_token = ''`, promoted).Scan(&oldStart, &oldEpoch, &oldGeneration); err != nil {
		t.Fatalf("promotion did not queue an unacted independent start: %v", err)
	}
	r.moveByPerson(released, "todo")
	r.waitForCapacity(released)
	r.take(tree, released)
	if got := r.adopted(released, tree); got <= releasedBefore {
		t.Fatalf("released row did not move to a new generation: %d -> %d", releasedBefore, got)
	}
	r.awaitPlan(released)
	r.take(tree, promoted)
	if current := r.adopted(promoted, tree); current <= oldGeneration {
		t.Fatalf("adopting %s did not supersede root start generation %d: now %d", promoted, oldGeneration, current)
	}
	r.awaitPlan(promoted)
	if r.count(`select count(*) from outbox where id = $1`, oldStart) != 1 {
		t.Fatal("the test did not exercise the superseded root start")
	}
	r.starts.release(promoted)
	r.waitOutboxGone(oldStart)
	if r.count(`select count(*) from tree_lifecycles where tree = $1 and epoch = $2`, promoted, oldEpoch) != 1 {
		t.Fatal("superseded start replaced the original root lifecycle")
	}
	if r.count(`select count(*) from claims where issue = $1 and last_start_row = $2`, promoted, oldStart) != 0 {
		t.Fatal("superseded start reached the architect claim")
	}
	r.noIndependentLaunch(promoted, tree, 0)

	competed := r.createCLI("Backpressure")
	r.moveByPerson(competed, "todo")
	r.receipts.hold(competed, record.OutboxKindTakeIn)
	winner := r.compete(competed, tree, other)
	r.loseFinish.Store(true)
	r.receipts.release(competed)
	r.adopted(competed, winner)
	r.awaitPlan(competed)
	testwait.Eventually(t, "a committed take-in whose outbox finish was lost", func() bool { return r.lostRow.Load() != 0 })

	adopted := []struct{ key, tree string }{{queued, tree}, {released, tree}, {promoted, tree}, {competed, winner}}
	generations := map[string]uint64{}
	for _, a := range adopted {
		generations[a.key] = r.expectOneOwner(a.key, a.tree)
	}
	r.capacity(queued, tree, other, filler)
	r.replay(queued, released, promoted, competed)
	r.waitOutboxGone(r.lostRow.Load())
	for _, a := range adopted {
		if got := r.expectOneOwner(a.key, a.tree); got != generations[a.key] {
			t.Fatalf("replay adopted %s again: %d -> %d", a.key, generations[a.key], got)
		}
		if a.key == queued {
			r.noIndependentLaunch(a.key, a.tree, -1)
		} else {
			r.noIndependentLaunch(a.key, a.tree, 0)
			r.awaitPlan(a.key)
		}
	}
	if replayedRun := r.expectSelectedRun(queued); replayedRun != firstRun {
		t.Fatalf("replay replaced %s's selected step record: %s -> %s", queued, firstRun, replayedRun)
	}
	r.capacity(queued, tree, other, filler)
	composedCapture(t, "unplanned-takeover-complete.json", map[string]any{
		"case": "unplanned-takeover", "complete": true, "upgraded": upgrade,
		"rows": map[string]string{"queued": queued, "released": released, "promoted-not-acted": promoted,
			"live-manager": live, "silent-holder": silent, "competing-takers": competed},
		"competing_winner": winner, "generations": generations, "selected_task": takeoverTask,
		"selected_run":    firstRun,
		"outbox_replayed": r.lostRow.Load(),
		"capacity_filler": filler,
	})
}

func newComposedTakeover(t *testing.T) (*composedTakeover, map[string][2]int) {
	t.Helper()
	previous := os.Getenv("LEGION_E2E_COMPOSED_PREVIOUS_DISPATCH")
	previousRoot := os.Getenv("LEGION_E2E_COMPOSED_PREVIOUS_ROOT")
	migrator := os.Getenv("LEGION_E2E_COMPOSED_PREVIOUS_MIGRATOR")
	if previous == "" || previousRoot == "" || migrator == "" {
		t.Fatal("takeover proof requires the previous Dispatch and daemon store builds")
	}
	root := liveCLICheckout(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{
		root: previousRoot, binary: previous, natsURL: os.Getenv(liveNATSURLEnv),
		log: evidenceFile(t, filepath.Join(composedEvidence(t), "takeover-dispatch.log")),
	})
	boardStore, err := store.Open(t.Context(), board.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(boardStore.Close)
	versions := func(pool *store.Pool, table string) int {
		var count int
		if err := pool.QueryRow(t.Context(), "select count(*) from "+table).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count == 0 {
			t.Fatalf("%s records no migrations", table)
		}
		return count
	}
	oldDispatch := versions(boardStore.Pool(), "schema_migrations")
	board.stop()
	board.binary = testbuild.EnvoyBinary(t, "./cmd/dispatch")
	board.dir = filepath.Join(root, "packages", "envoy")
	board.webDist = filepath.Join(root, "packages", "dispatch", "web", "dist")
	board.start()
	newDispatch := versions(boardStore.Pool(), "schema_migrations")

	dsn := testdb.Database(t, "legion_takeover_upgrade")
	command := exec.CommandContext(t.Context(), migrator)
	command.Env = []string{"LEGION_POSTGRES_DSN=" + dsn}
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("previous daemon's store migrations: %v\n%s", err, output)
	}
	upgraded, err := store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(upgraded.Close)
	oldDaemon := versions(upgraded.Pool(), "schema_version")

	r := bootComposedTakeover(t, board, upgraded, dsn)
	newDaemon := versions(r.pool, "schema_version")
	if newDispatch <= oldDispatch || newDaemon <= oldDaemon {
		t.Fatalf("migration did not move both stores forward: Dispatch %d -> %d; daemon %d -> %d", oldDispatch, newDispatch, oldDaemon, newDaemon)
	}
	return r, map[string][2]int{"dispatch_migrations": {oldDispatch, newDispatch}, "daemon_migrations": {oldDaemon, newDaemon}}
}

func bootComposedTakeover(t *testing.T, board *scratchDispatch, upgraded *store.Store, dsn string) *composedTakeover {
	t.Helper()
	root := liveCLICheckout(t)
	r := &composedTakeover{personHandoverRig: composedRig(t, board), root: root}
	r.pool, r.cfg.PostgresDSN = upgraded.Pool(), dsn
	r.cfg.Linger = 2 * time.Second
	r.tune = func(o *overrides) {
		o.outboxSweep = time.Second
		o.holdOutbox = func(row record.OutboxRow) bool { return r.starts.holds(row) || r.receipts.holds(row) }
		o.failOutboxFinish = func(row record.OutboxRow) error {
			if row.Kind == record.OutboxKindTakeIn && r.loseFinish.CompareAndSwap(true, false) {
				r.receipts.hold(row.Issue, row.Kind)
				r.lostRow.Store(row.ID)
				return errors.New("lost finish after Dispatch take-in")
			}
			return nil
		}
	}
	r.restart()
	r.person = cliShell{t: t, dir: t.TempDir(), session: "takeover-person", base: r.baseURL, token: r.mintPersonalToken("composed-takeover", "person", "approve")}
	return r
}

func (r *composedTakeover) cli(shell cliShell, args ...string) string {
	r.t.Helper()
	out, code := shell.bun(nil, dispatchCLI(r.root), args...)
	if code != 0 {
		r.t.Fatalf("dispatch %s exited %d: %s %s", args[0], code, out.stdout, out.stderr)
	}
	return string(out.stdout)
}

func (r *composedTakeover) createCLI(title string, issueArgs ...string) string {
	r.t.Helper()
	args := []string{"issue", "--project", r.cfg.Project, "--title", title, "--spec", "# " + title + "\n\n" + title + ".\n"}
	out := r.cli(r.person, append(args, issueArgs...)...)
	key, _, ok := strings.Cut(strings.TrimPrefix(out, "Created "), ":")
	if !ok || !strings.HasPrefix(key, r.cfg.Project+"-") {
		r.t.Fatalf("CLI did not create %q: %s", title, out)
	}
	return key
}

func (r *composedTakeover) queueCLI(key string) {
	r.t.Helper()
	r.moveByPerson(key, "todo")
	r.cli(r.person, "issue-update", "--issue", key, "--labels-add", "legion")
	r.quiet(key)
}

func (r *composedTakeover) moveByPerson(key, status string) scratchEvent {
	r.t.Helper()
	// A named CLI session stays the event's actor even when its token holds person scope.
	moved := r.setStatus(key, status)
	event := r.newestEvent(key, "issue.updated", func(event scratchEvent) bool { return event.Seq == moved.LastSeq })
	if event.Actor != (scratchActor{Kind: "user", ID: "smoke"}) || event.status() != status {
		r.t.Fatalf("person's move of %s to %s wrote actor %+v and status %q", key, status, event.Actor, event.status())
	}
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, "apply the person's status event "+event.factID(), func() bool {
		return r.processed("dispatch", event.factID())
	})
	return event
}

func (r *composedTakeover) waitAdmissionAfter(event scratchEvent) {
	r.t.Helper()
	var at time.Time
	if err := r.pool.QueryRow(r.t.Context(), `select processed_at from processed_events where source = 'dispatch' and event_id = $1`, event.factID()).Scan(&at); err != nil {
		r.t.Fatal(err)
	}
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, "run an admission pass after "+event.factID(), func() bool {
		r.owedPasses.mu.Lock()
		defer r.owedPasses.mu.Unlock()
		return r.owedPasses.last.Began.After(at) && r.owedPasses.paid >= r.owedPasses.owed
	})
}

func (r *composedTakeover) waitState(what string, want func(api.State) bool) api.State {
	r.t.Helper()
	var state api.State
	if !testwait.Holds(stepRecordsWait, 50*time.Millisecond, func() bool {
		state = r.d.state()
		return want(state)
	}) {
		r.t.Fatalf("Legion did not %s; admission: %+v", what, state.Admission)
	}
	return state
}

func (r *composedTakeover) waitForCapacity(key string) api.State {
	r.t.Helper()
	return r.waitState("queue "+key+" for capacity", func(s api.State) bool {
		return slices.Contains(s.Admission.Waiting, key)
	})
}

func (r *composedTakeover) admitCLI(title string, issueArgs ...string) string {
	r.t.Helper()
	key := r.createCLI(title, issueArgs...)
	r.queueCLI(key)
	r.waitState("admit "+key+" through Dispatch", func(s api.State) bool {
		return slices.Contains(s.Admission.Active, key)
	})
	token := r.architectToken(key)
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, "launch "+key+"'s architect", func() bool {
		for _, call := range r.rt.Calls() {
			if call.Method == "Spawn" && call.Spec.Claim == token {
				return true
			}
		}
		return false
	})
	launch := lastLaunch(r.t, r.rt, token)
	session, secret := registerLaunch(r.t, r.d, launch)
	r.architects[key] = rigArchitect{launch: launch, session: session, secret: secret}
	r.ready(key)
	awaitDispatchStatus(r.t, r.baseURL, key, "in_progress")
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, "Dispatch to publish the architect holder of "+key, func() bool {
		return hasTakeoverArchitect(r.holders(key), session)
	})
	r.quiet(key)
	return key
}

func (r *composedTakeover) makeIdle(key string) {
	r.t.Helper()
	a := r.architects[key]
	sh := dialShim(r.t, filepath.Join(r.cfg.StateDir, streamSocket), a.launch.BootToken)
	sh.send(shimwire.AgentStart{})
	testwait.Eventually(r.t, key+" to take a turn", func() bool { return r.d.claim(a.launch.Claim).State == string(supervise.StateWorking) })
	sh.send(shimwire.AgentEnd{})
	testwait.Eventually(r.t, key+" to go idle", func() bool { return r.d.claim(a.launch.Claim).State == string(supervise.StateIdle) })
}

func (r *composedTakeover) holders(key string) []dispatch.RoleHolder {
	r.t.Helper()
	var answer struct {
		Holders []dispatch.RoleHolder `json:"holders"`
	}
	dispatchCallAs(r.t, r.baseURL, http.MethodGet, "/api/v1/issues/"+key+"/role-holders", nil, &answer, asPerson)
	return answer.Holders
}

func hasTakeoverArchitect(holders []dispatch.RoleHolder, session string) bool {
	return slices.ContainsFunc(holders, func(h dispatch.RoleHolder) bool { return h.Role == "architect" && h.Session == session })
}

func (r *composedTakeover) grant(tree string) string {
	r.t.Helper()
	a := r.architects[tree]
	return sessionGrants(r.t, r.d, a.session, a.secret, tree)()
}

func (r *composedTakeover) openTakeoverGate(tree string) {
	r.t.Helper()
	r.registerGate(tree, r.issue(tree).PrimaryArtifactID, func() string { return r.grant(tree) })
	r.cli(r.person, "review", "--issue", tree, "--version", "1", "--verdict", "approved")
	r.waitState(tree+"'s gate to open", func(s api.State) bool {
		gate := s.Issues[tree].DesignGate
		return gate != nil && gate.ApprovedVersion != nil && *gate.ApprovedVersion == 1
	})
}

func (r *composedTakeover) take(tree, key string) {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, takeInPath, takeInBody(r.grant(tree), tree, key), false)
	if status != http.StatusOK {
		r.t.Fatalf("take_in %s under %s = %d %s", key, tree, status, body)
	}
}

func (r *composedTakeover) refused(row, tree, key string, want supervise.ClaimState) {
	r.t.Helper()
	grant := r.grant(tree)
	token := r.architectToken(key)
	before, events, held, issue := r.issue(key), r.issueEvents(key), r.holders(key), r.record(key)
	owner := r.d.claim(token)
	if owner.State != string(want) || owner.Session == "" || owner.Issue != key || before.Parent != nil ||
		!hasTakeoverArchitect(held, owner.Session) ||
		r.count(`select count(*) from plan_tasks where issue = $1`, key) != 0 {
		r.t.Fatalf("%s did not reach an independent %s architect without a plan: %s %s", row, want, owner.State, owner.Session)
	}
	r.receipts.hold(key, record.OutboxKindTakeIn)
	status, body := r.d.request(http.MethodPost, takeInPath, takeInBody(grant, tree, key), false)
	if reservations := r.count(`select count(*) from take_ins where issue = $1 and tree = $2`, key, tree); reservations != 0 {
		r.t.Fatalf("%s ownership: take_in gave %s a second managing reservation without %s's consent (HTTP %d)", row, tree, owner.Session, status)
	}
	if status != http.StatusConflict || !strings.Contains(string(body), "TAKE_IN_HELD") || !strings.Contains(string(body), owner.Session) {
		r.t.Fatalf("%s ownership: take_in = %d %s, want 409 TAKE_IN_HELD naming %s", row, status, body, owner.Session)
	}
	if !reflect.DeepEqual(before, r.issue(key)) || !reflect.DeepEqual(events, r.issueEvents(key)) || !reflect.DeepEqual(held, r.holders(key)) ||
		!reflect.DeepEqual(issue, r.record(key)) || !reflect.DeepEqual(owner, r.d.claim(token)) || r.count(`select count(*) from take_ins where issue = $1`, key) != 0 {
		r.t.Fatalf("%s ownership: refusal changed the issue, its events, or its holder", row)
	}
	composedCapture(r.t, "takeover-"+row+".json", map[string]any{"key": key, "status": status, "answer": json.RawMessage(body), "holder": owner.Session})
}

func (r *composedTakeover) compete(key, first, second string) string {
	r.t.Helper()
	t := r.t
	type answer struct {
		tree   string
		status int
		body   []byte
	}
	a, b := r.grant(first), r.grant(second)
	barrier := holdLock(t, r.pool.Config(), "the take-in reservation insert", `lock table take_ins in share mode`)
	answers := make(chan answer, 2)
	for tree, grant := range map[string]string{first: a, second: b} {
		go func() {
			status, body := r.d.request(http.MethodPost, takeInPath, takeInBody(grant, tree, key), false)
			answers <- answer{tree, status, body}
		}()
	}
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "take-in to reach the fact transaction barrier", func() bool {
		_, waiting, err := waiterOn(t.Context(), r.pool, "%insert into take_ins%", barrier)
		return err == nil && waiting
	})
	barrier.commit(t)
	var winner string
	var loser answer
	for range 2 {
		got := testwait.Receive(t, "one architect's take-in answer", answers)
		if got.status == http.StatusOK {
			if winner != "" {
				t.Fatalf("exclusive ownership: both %s and %s became managing owners of %s", winner, got.tree, key)
			}
			winner = got.tree
		} else {
			loser = got
		}
	}
	if winner == "" || loser.status != http.StatusConflict || !strings.Contains(string(loser.body), winner) ||
		r.count(`select count(*) from take_ins where issue = $1`, key) != 1 {
		t.Fatalf("exclusive ownership: want one reservation and a refusal naming its holder: winner %q, loser %s answered %d %s", winner, loser.tree, loser.status, loser.body)
	}
	return winner
}

func (r *composedTakeover) adopted(key, tree string) uint64 {
	r.t.Helper()
	state := r.waitState(key+" to adopt into "+tree, func(s api.State) bool {
		if s.Issues[key].Tree == tree {
			return true
		}
		var refusal string
		if err := r.pool.QueryRow(r.t.Context(), `select coalesce(max(refusal_message), '') from take_ins where issue = $1 and tree = $2 and state = 'refused'`, key, tree).Scan(&refusal); err != nil {
			r.t.Fatal(err)
		}
		if refusal != "" {
			r.t.Fatalf("Dispatch refused take-in of %s under %s: %s", key, tree, refusal)
		}
		return false
	})
	if parent := r.issue(key).Parent; parent == nil || *parent != tree {
		r.t.Fatalf("Dispatch and the daemon disagree about %s's managing tree %s", key, tree)
	}
	return state.Issues[key].Generation
}

func (r *composedTakeover) awaitPlan(key string) {
	r.t.Helper()
	state := r.waitState(key+" to hold for its first plan or start the default pipeline", func(s api.State) bool {
		return r.count(`select count(*) from step_starts where issue = $1 and task = 'default'`, key) != 0 || slices.ContainsFunc(s.Admission.Held, func(h api.HeldIssue) bool {
			return h.Issue == key && h.Reason == "awaiting_plan"
		})
	})
	if r.count(`select count(*) from step_starts where issue = $1 and task = 'default'`, key) != 0 {
		r.t.Fatalf("plan before start: %s started an independent default pipeline before its owner selected a plan", key)
	}
	if slices.Contains(state.Admission.Active, key) || r.count(`select count(*) from plan_tasks where issue = $1`, key) != 0 ||
		r.count(`select count(*) from step_starts where issue = $1`, key) != 0 {
		r.t.Fatalf("%s took a plan, step or slot before its owner selected a plan", key)
	}
}

func (r *composedTakeover) selectPlan(tree, key string) {
	r.t.Helper()
	artifact := r.writeTakeoverPlan(tree, key,
		":::plan_task{#"+takeoverTask+" steps=\"implementer\"}\nImplement the selected serialization path.\n:::\n")
	status, result := r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: r.grant(tree), Issue: key, ArtifactID: artifact, Version: 1,
	}, false)
	var answer api.PlanRegisterResponse
	if status != http.StatusOK || json.Unmarshal(result, &answer) != nil || len(answer.Plan.Tasks) != 1 ||
		answer.Plan.Tasks[0].ID != takeoverTask || !slices.Equal(answer.Plan.Tasks[0].Steps, []string{"implementer"}) {
		r.t.Fatalf("register_plan did not select the named step on %s: %d %s", key, status, result)
	}
	composedCapture(r.t, "takeover-selected-plan.json", answer)
}

func (r *composedTakeover) writeTakeoverPlan(tree, key, markdown string) string {
	r.t.Helper()
	writer := cliShell{t: r.t, dir: r.t.TempDir(), base: r.baseURL, session: r.architects[tree].session, token: r.scratch.token}
	r.cli(writer, "artifact", "--issue", key, "--name", "plan.md", "--content", markdown)
	var summary struct {
		Documents []struct{ ID, Slug string } `json:"documents"`
	}
	dispatchCallAs(r.t, r.baseURL, http.MethodGet, "/api/v1/issues/"+key+"/summary", nil, &summary, asPerson)
	artifact := ""
	for _, doc := range summary.Documents {
		if doc.Slug == "plan-md" {
			artifact = doc.ID
		}
	}
	if artifact == "" {
		r.t.Fatal("the architect's CLI did not write the child's plan")
	}
	return artifact
}

func (r *composedTakeover) noIndependentLaunch(key, tree string, want int) {
	r.t.Helper()
	seen := 0
	for _, call := range r.rt.Calls() {
		if call.Spec.Issue != key || (call.Method != "Spawn" && call.Method != "Resume") {
			continue
		}
		if call.Spec.Tree != tree {
			r.t.Fatalf("exclusive ownership: %s launched %s in %s, outside its taking tree %s", key, call.Spec.Role, call.Spec.Tree, tree)
		}
		if call.Spec.Role == claim.RoleArchitect && want != 0 {
			continue
		}
		if call.Spec.Role != claim.RoleImplementer {
			r.t.Fatalf("%s launched %s instead of its selected worker in %s", key, call.Spec.Role, tree)
		}
		seen++
	}
	if want >= 0 && seen != want {
		r.t.Fatalf("%s launched %d selected steps, want %d", key, seen, want)
	}
}

func (r *composedTakeover) selectedLaunch(key, tree string) string {
	r.t.Helper()
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, "launch the selected implementer on the original issue", func() bool {
		for _, call := range r.rt.Calls() {
			if call.Spec.Issue == key && call.Spec.Role == claim.RoleImplementer && call.Method == "Spawn" {
				return true
			}
		}
		return false
	})
	r.noIndependentLaunch(key, tree, 1)
	return r.expectSelectedRun(key)
}

func (r *composedTakeover) expectSelectedRun(key string) string {
	r.t.Helper()
	if total, selected := r.count(`select count(*) from step_starts where issue = $1 and kind = 'step'`, key),
		r.count(`select count(*) from step_starts where issue = $1 and kind = 'step' and task = $2 and place = 1 and starts = 1 and role = 'implementer' and plan_version = 1`, key, takeoverTask); total != 1 || selected != 1 {
		r.t.Fatalf("%s has %d step runs (%d selected); want one canonical execution of the selected step", key, total, selected)
	}
	if r.count(`select count(*) from plan_tasks where issue = $1 and task = 'default'`, key) != 0 {
		r.t.Fatalf("%s has a default task beside the selected plan", key)
	}
	type step struct {
		ID      string `json:"id"`
		Kind    string `json:"kind"`
		Role    string `json:"role"`
		Attempt int    `json:"attempt"`
	}
	type task struct {
		Task  string `json:"task"`
		Steps []step `json:"steps"`
	}
	var answer struct {
		Issue string `json:"issue"`
		Tasks []task `json:"tasks"`
	}
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, "Dispatch to show the original issue's step run", func() bool {
		dispatchCallAs(r.t, r.baseURL, http.MethodGet, "/api/v1/issues/"+key+"/steps", nil, &answer, asPerson)
		return slices.ContainsFunc(answer.Tasks, func(task task) bool { return len(task.Steps) != 0 })
	})
	if answer.Issue != key || len(answer.Tasks) != 1 || answer.Tasks[0].Task != takeoverTask || len(answer.Tasks[0].Steps) != 1 {
		r.t.Fatalf("Dispatch has a different canonical plan or run for %s: %+v", key, answer)
	}
	got := answer.Tasks[0].Steps[0]
	if got.ID == "" || got.Kind != "step" || got.Role != "implementer" || got.Attempt != 1 {
		r.t.Fatalf("Dispatch's selected step run for %s is %+v", key, got)
	}
	return got.ID
}

func (r *composedTakeover) expectOneOwner(key, tree string) uint64 {
	r.t.Helper()
	gen := r.adopted(key, tree)
	if r.count(`select count(*) from take_ins where issue = $1`, key) != 1 ||
		r.count(`select count(*) from take_ins where issue = $1 and tree = $2 and (moved->>issue)::bigint = $3 and state = 'taken'`, key, tree, gen) != 1 {
		r.t.Fatalf("exclusive ownership: %s does not have exactly one taken reservation in %s at generation %d", key, tree, gen)
	}
	if done := r.takeInEvents(key); len(done) != 1 {
		r.t.Fatalf("%s has %d Dispatch adoption receipts, want one", key, len(done))
	}
	return gen
}

func (r *composedTakeover) takeInEvents(key string) []scratchEvent {
	r.t.Helper()
	var receipts []scratchEvent
	for _, e := range r.issueEvents(key) {
		var data struct {
			TakenIn *dispatch.TakeInReceipt `json:"taken_in"`
		}
		if e.Type == "issue.updated" && json.Unmarshal(e.Payload, &data) == nil && data.TakenIn != nil {
			receipts = append(receipts, e)
		}
	}
	return receipts
}

func (r *composedTakeover) capacity(key, tree string, otherHolders ...string) {
	r.t.Helper()
	state := r.d.state().Admission
	want := append([]string{key}, otherHolders...)
	got := slices.Clone(state.Active)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) || len(state.Waiting) != 0 || state.Slots == nil || state.Slots.InUse != len(want) ||
		!slices.Contains(state.Trees, tree) || slices.Contains(state.Trees, key) ||
		r.count(`select count(*) from slots where issue = $1`, key) != 1 || r.count(`select count(*) from tree_lifecycles where tree = $1`, key) != 0 {
		r.t.Fatalf("capacity bindings: active %v, waiting %v, slots %+v, trees %v; want active %v and %s's tree %s", got, state.Waiting, state.Slots, state.Trees, want, key, tree)
	}
}

func (r *composedTakeover) count(query string, args ...any) int {
	r.t.Helper()
	var count int
	if err := r.pool.QueryRow(r.t.Context(), query, args...).Scan(&count); err != nil {
		r.t.Fatal(err)
	}
	return count
}

func (r *composedTakeover) waitOutboxGone(id int64) {
	r.t.Helper()
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, fmt.Sprintf("outbox row %d to finish", id), func() bool {
		return r.count(`select count(*) from outbox where id = $1`, id) == 0
	})
}

func (r *composedTakeover) replay(keys ...string) {
	r.t.Helper()
	t := r.t
	js := workflowJetStream(t, os.Getenv(liveNATSURLEnv))
	receipts := make([]scratchEvent, len(keys))
	for i, key := range keys {
		receipts[i] = r.takeInEvents(key)[0]
		testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the original receipt to apply for "+key, func() bool {
			return r.processed("dispatch", receipts[i].factID())
		})
	}
	r.d.stop()
	if n := r.count(`select count(*) from outbox where id = $1`, r.lostRow.Load()); n != 1 {
		t.Fatal("no unfinished take-in row remained at restart")
	}
	before := len(r.logs.String())
	ids := make([]string, 0, len(keys))
	for i, key := range keys {
		receipt := receipts[i]
		var stored []json.RawMessage
		dispatchCallAs(t, r.baseURL, http.MethodGet, fmt.Sprintf("/api/v1/issues/%s/events?ids=%d", key, receipt.ID), nil, &stored, asPerson)
		if len(stored) != 1 {
			t.Fatalf("read takeover receipt %d of %s: got %d stored events, want one", receipt.ID, key, len(stored))
		}
		id := receipt.factID()
		publishEnvelopeOn(t, js, "notifications.dispatch.issue."+key+"."+receipt.Type, "dispatch", id, string(stored[0]))
		ids = append(ids, id)
		r.receipts.release(key)
	}
	r.restart()
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the restarted consumer to recognize the replayed receipts", func() bool {
		duplicates := make(map[string]bool, len(ids))
		for _, line := range strings.Split(r.logs.String()[before:], "\n") {
			var entry struct {
				Message string `json:"msg"`
				Event   string `json:"event_id"`
			}
			if json.Unmarshal([]byte(line), &entry) == nil && entry.Message == "an intake fact was delivered again and dropped as already applied" {
				duplicates[entry.Event] = true
			}
		}
		for _, id := range ids {
			if !duplicates[id] {
				return false
			}
		}
		return true
	})
}
