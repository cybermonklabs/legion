//go:build e2e

// c-boot-intake's driver: one restart scenario of the admission-pass load rig a run, at the head
// alone, on the rig of admission_load_rig_live_test.go, which scripts/e2e/admission-pass-load.sh
// starts once for each scenario, each on a PostgreSQL and a JetStream of its own
// (scripts/e2e/docs/admission-pass-load.md, "c-boot-intake"). The held scenario restarts with the
// settle held after the stop and publishes one event of each stream that names a claim whose
// replay is held, then the next of each stream; the loaded one restarts with each replayed launch
// slowed while the publishers run at R3's rates. Each writes c-boot-intake-<scenario>.json, which
// admission_load_boot_judge_test.go's rules judge.

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// The driver's inputs for c-boot-intake, which the script sets for each scenario's run.
const (
	// loadBootScenarioEnv is the run's scenario, held or loaded; the script runs `both` as one run
	// of each.
	loadBootScenarioEnv = "ADMISSION_LOAD_BOOT_SCENARIO"
	// loadBootHoldEnv is how long after the stop the held restart holds its settle, a Go duration.
	loadBootHoldEnv = "ADMISSION_LOAD_BOOT_HOLD"
	// loadBootReplayDelayEnv is the sleep in each replayed launch fact of the loaded restart.
	loadBootReplayDelayEnv = "ADMISSION_LOAD_BOOT_REPLAY_DELAY"
	// loadBootHoldPatchEnv is the sha256 of the rig-only patch that reads both of the restart's
	// variables below, as the script applied it to the head's tree.
	loadBootHoldPatchEnv = "ADMISSION_LOAD_BOOT_HOLD_PATCH"
)

// The variables the hold patch reads, each handed only to the restart it is for: the moment until
// which the held restart holds its settle, in RFC 3339, and the sleep, a Go duration, inside each
// replayed launch fact's transaction once it holds the fact lock.
const (
	loadBootHoldDaemonEnv   = "LEGION_RIG_SETTLE_HOLD_UNTIL"
	loadBootReplayDaemonEnv = "LEGION_RIG_REPLAY_FACT_DELAY"
)

// The restart's own lines the driver reads: its boot stages and the end of its settle.
const (
	loadBootStageMsg   = "legion workflow boot stage"
	loadBootStartedMsg = "legion daemon started"
)

// loadBootFactCost is the time a replayed launch fact may take beyond the patch's delay, and
// loadBootStepsCost the time of the restart's other boot steps. They bound the driver's wait for
// the restart's lines in place of the rig's ten minutes of boot, so a settle that the order
// control holds for the whole hold plus its replays still writes its lines within the wait; they
// are no bound of the pass rule.
const (
	loadBootFactCost  = 50 * time.Millisecond
	loadBootStepsCost = 15 * time.Minute
)

// TestAdmissionPassLoadBootIntake drives one restart scenario of c-boot-intake: the seed, the
// first boot, the stop, the replays seeded after it, and the restart, with its readings of each
// consumer's acknowledged floor until the restart writes `legion daemon started`.
func TestAdmissionPassLoadBootIntake(t *testing.T) {
	// Not parallel: it owns the one PostgreSQL, nats-server and tmux server the script started for this scenario.
	in := loadInputsOf(t)
	scenario := os.Getenv(loadBootScenarioEnv)
	if scenario != "held" && scenario != "loaded" {
		t.Fatalf("%s is %q, want held or loaded: scripts/e2e/admission-pass-load.sh runs `both` as one run of each", loadBootScenarioEnv, scenario)
	}
	hold, delay := bootDuration(t, loadBootHoldEnv), bootDuration(t, loadBootReplayDelayEnv)
	patch := os.Getenv(loadBootHoldPatchEnv)
	if patch == "" || patch == "none" {
		t.Fatalf("%s is %q, want the sha256 of the boot hold patch the head runs with", loadBootHoldPatchEnv, patch)
	}
	shape := infraShape(in.scale, 0)
	shape.completions = 0
	r := startLoadRig(t, in, shape)
	st, err := store.Open(t.Context(), r.dsnFor(in.adminDSN, ""))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	plan := r.seedBootClaims(st, scenario)
	rep := loadBootReport{Scenario: scenario, Arm: in.arm, Legion: in.legion, Commit: in.commit,
		DelayMs: in.delay.Milliseconds(), LiveIssuesSleep: in.liveIssuesSleep.Seconds(), PassReadSleep: in.passReadSleep.Seconds(),
		SleepPatch: in.sleepPatch, TurnPatch: in.turnPatch, RankPatch: in.rankPatch, HoldPatch: patch, Scale: in.scale,
		Hold: hold, ReplayDelay: delay, Planned: plan.counts}
	if err := r.pool.QueryRow(t.Context(), "select count(*), count(*) filter (where phase = 'admitted') from issues where project = $1",
		loadProject).Scan(&rep.Seed.Issues, &rep.Seed.Line); err != nil {
		t.Fatalf("read the seeded issues: %v", err)
	}
	r.step("first-boot", func() {
		r.boot()
		r.settleBoot()
		if scenario == "held" {
			rep.Target = r.launchBootTarget(st, plan.target)
		}
	})
	mix := loadMixOf(t)
	r.keepSent = true
	var watch *loadBootWatch
	stopLoad := func() {}
	if scenario == "loaded" {
		rep.PublishedFrom = time.Now()
		stopLoad = r.publishBootLoad(mix)
		defer stopLoad()
		watch = r.watchBoot(loadBootLoadedCadence, nil)
		defer watch.stop()
		time.Sleep(time.Until(rep.PublishedFrom.Add(time.Minute)))
	}
	r.stop()
	rep.Stopped = time.Now()
	r.step("seed-the-replays", func() { r.seedBootReplays(st, plan, &rep) })
	var restartEnv string
	if scenario == "held" {
		rep.HoldUntil = rep.Stopped.Add(hold)
		restartEnv = loadBootHoldDaemonEnv + "=" + rep.HoldUntil.UTC().Format(time.RFC3339Nano)
		watch = r.watchBoot(time.Second, rep.Target)
		defer watch.stop()
	} else {
		restartEnv = loadBootReplayDaemonEnv + "=" + delay.String()
	}
	rep.Bound = hold + time.Duration(plan.counts.LaunchRows)*(loadBootFactCost+delay) + loadBootStepsCost
	lines := r.bootLines()
	before := r.launch(restartEnv)
	rep.Restarted = r.booted
	deadline := rep.Restarted.Add(rep.Bound)
	r.step("restart", func() {
		if scenario == "held" {
			lines.await(r, deadline, func() bool { return !lines.outbox.IsZero() })
			if !lines.outbox.IsZero() {
				rep.Events = r.publishHeldEvents(lines.outbox, r.issue(rep.Target.Issue), watch)
			}
		}
		lines.await(r, deadline, func() bool { return !lines.started.IsZero() })
		r.note("the restart's outbox stage %s, consumers stage %s and legion daemon started %s after the stop",
			rep.at(lines.outbox), rep.at(lines.consumers), rep.at(lines.started))
	})
	rep.OutboxLine, rep.ConsumersLine, rep.StartedLine = lines.outbox, lines.consumers, lines.started
	stopLoad()
	watch.stop()
	if scenario == "loaded" {
		publishedUntil := rep.StartedLine
		if publishedUntil.IsZero() {
			publishedUntil = time.Now()
		}
		for _, rate := range r.rates(publishedUntil.Sub(rep.PublishedFrom)) {
			rep.Rates = append(rep.Rates, loadBootRate{Kind: rate.Kind, Sent: rate.Sent, Window: rate.Window, Stated: rate.Stated,
				Reached: rate.Reached, Met: rate.Met})
		}
	}
	rep.Readings = watch.readings
	r.mu.Lock()
	rep.Sent = slices.Clone(r.sent)
	r.mu.Unlock()
	rep.LaunchMarks = r.seededLaunchMarks(rep.StartedLine)
	for n := range rep.Terminal {
		if err := r.pool.QueryRow(t.Context(), "select count(*) from processed_events where source = $1 and event_id = $2",
			terminalSource, rep.Terminal[n].EventID).Scan(&rep.Terminal[n].Marks); err != nil {
			t.Fatalf("read the terminal marks of %s: %v", rep.Terminal[n].Claim, err)
		}
	}
	if !rep.StartedLine.IsZero() {
		r.awaitHealthz(2 * time.Minute)
		r.checkBootSteps(before)
	}
	r.stop()
	log := r.readLog()
	rep.RankFallbacks, rep.NotStored = log.RankFallbacks, len(log.NotStored)
	r.copyStandinLog()
	r.writeReport("c-boot-intake-"+scenario, rep)
}

func bootDuration(t *testing.T, name string) time.Duration {
	t.Helper()
	d, err := time.ParseDuration(os.Getenv(name))
	if err != nil || d <= 0 {
		t.Fatalf("%s is %q, want a positive Go duration", name, os.Getenv(name))
	}
	return d
}

// loadBootPlan is the seed a scenario planned: its counts, the held target's claim, the claims the
// stop leaves failed, and the historical retired claims, which hold the launch rows the natural
// claims do not.
type loadBootPlan struct {
	counts     loadBootSeed
	target     claim.Token
	failed     []claim.Token
	historical []string
}

func (r *loadRig) bootClaim(st *store.Store, token claim.Token) supervise.Claim {
	r.t.Helper()
	c, found, err := st.ClaimOfProject(r.t.Context(), r.projectToken, token)
	if err != nil || !found {
		r.t.Fatalf("read the claim %s: found %t, %v", token, found, err)
	}
	return c
}

// seedBootClaims brings the rig's seed to c-boot-intake's claims before the first boot: the rig
// records one claim for each live issue outside the line, so the last of the child implementers
// past the claims not retired are retired, and the claims short of the total are historical retired
// claims of numbered planners, an agent no seeded issue's current phase works and no root's
// architect, so no boot repair or restart launches one. The child implementers before those keep
// their issues for the claims the stop leaves failed, phase workers no other part of the run
// publishes on. In the held scenario one non-P0 slot holder's worker is made launching, as the
// rig's completion roots are, so the first boot launches it.
func (r *loadRig) seedBootClaims(st *store.Store, scenario string) loadBootPlan {
	t, ctx := r.t, r.t.Context()
	p := loadBootPlan{counts: loadBootSeed{Issues: r.seed.shape.live, Line: r.seed.shape.line,
		Claims: loadBootScaled(loadBootFullClaims, r.in.scale), NotRetired: loadBootScaled(loadBootFullNotRetired, r.in.scale),
		Failed: loadBootTerminalFacts, LaunchRows: loadBootScaled(loadBootFullLaunchRows, r.in.scale), TerminalFacts: loadBootTerminalFacts}}
	p.counts.UnmarkedLaunchRows = p.counts.LaunchRows
	p.counts.Suspended, p.counts.Retired = p.counts.NotRetired-loadBootTerminalFacts, p.counts.Claims-p.counts.NotRetired
	r.seed.reserved = map[string]bool{}
	if scenario == "held" {
		target := r.nonP0Holder(0)
		p.target = r.token(target.key, target.role)
		p.counts.Failed, p.counts.Ready = loadBootTerminalFacts-1, 1
		r.seed.reserved[target.key] = true
	}
	var natural []*loadIssue
	for _, i := range r.seed.issues {
		if i.recorded && i.role != "" {
			natural = append(natural, i)
		}
	}
	retire := len(natural) - p.counts.NotRetired
	if retire < 0 || p.counts.Claims < len(natural) || p.counts.NotRetired <= loadBootTerminalFacts {
		t.Fatalf("a seed at scale %g of %d claims cannot hold %+v", r.in.scale, len(natural), p.counts)
	}
	for n := len(natural) - 1; n >= 0 && (retire > 0 || len(p.failed) < p.counts.Failed); n-- {
		i := natural[n]
		if i.parent == "" || i.role != claim.RoleImplementer {
			continue
		}
		r.seed.reserved[i.key] = true
		token := r.token(i.key, i.role)
		if retire == 0 {
			p.failed = append(p.failed, token)
			continue
		}
		c := r.bootClaim(st, token)
		c.State, c.SuspendedBy = supervise.StateRetired, ""
		if err := st.PutClaim(ctx, c); err != nil {
			t.Fatalf("retire %s: %v", token, err)
		}
		retire--
	}
	if retire != 0 || len(p.failed) != p.counts.Failed {
		t.Fatalf("the seed holds too few child implementers for %d retired and %d failed claims", retire, p.counts.Failed)
	}
	byTree := map[string][]supervise.Claim{}
	for n := range p.counts.Claims - len(natural) {
		i := natural[n%len(natural)]
		token, err := claim.AgentToken(r.projectToken, i.key, claim.NumberedAgentName(claim.RolePlanner, claim.FirstAgentNumber+n/len(natural)))
		if err != nil {
			t.Fatal(err)
		}
		p.historical = append(p.historical, string(token))
		byTree[i.tree] = append(byTree[i.tree], supervise.Claim{Token: token, Project: r.projectToken, Tree: i.tree, Issue: i.key,
			Role: claim.RolePlanner, State: supervise.StateRetired, Generation: 1, ServingGeneration: 1,
			BootTokenHash: supervise.HashBootToken("historical-" + string(token))})
	}
	started := time.Now()
	for tree, claims := range byTree {
		if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			epoch, err := treelifecycle.BindWork(ctx, tx, r.projectToken, tree)
			if err != nil {
				return err
			}
			for _, c := range claims {
				c.TreeEpoch = epoch
				if err := st.PutClaimTx(ctx, tx, c); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("record the historical claims of %s: %v", tree, err)
		}
	}
	r.note("seeded %d historical retired claims and retired %d child implementers in %s", len(p.historical), len(natural)-p.counts.NotRetired,
		time.Since(started).Round(time.Millisecond))
	if p.target != "" {
		c := r.bootClaim(st, p.target)
		c.State, c.SuspendedBy, c.Session, c.SessionFile = supervise.StateLaunching, "", "", ""
		c.BootTokenHash = supervise.HashBootToken("interrupted-" + c.Issue)
		if err := st.PutClaim(ctx, c); err != nil {
			t.Fatalf("make %s launching: %v", c.Token, err)
		}
		const task = "Carry the phase's work on."
		if err := st.PutDelivery(ctx, c.Token, supervise.Delivery{ID: "seeded-start-" + c.Issue, Task: task, Generation: 1,
			Phase: r.issue(c.Issue).phase, QueuedAt: time.Now()}); err != nil {
			t.Fatalf("record the start of %s left pending: %v", c.Token, err)
		}
		if err := os.WriteFile(filepath.Join(r.stateDir, "prompts", string(c.Token)+".md"), []byte(task), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

// launchBootTarget waits for the first boot's launch of the held target past its stand-in's report,
// until the store holds it ready or idle with the launch's real session and locator.
func (r *loadRig) launchBootTarget(st *store.Store, token claim.Token) *loadBootTarget {
	report := r.standin(token)
	var held supervise.Claim
	if !testwait.Holds(5*time.Minute, 250*time.Millisecond, func() bool {
		held = r.bootClaim(st, token)
		return (held.State == supervise.StateReady || held.State == supervise.StateIdle) && held.Session != "" && held.Locator != nil
	}) {
		r.t.Fatalf("the held target %s is %s with session %q and locator %v after 5 minutes, want it ready or idle with both", token, held.State,
			held.Session, held.Locator)
	}
	r.note("the held target %s is %s at generation %d, session %s", token, held.State, held.Generation, held.Session)
	return &loadBootTarget{Issue: held.Issue, Claim: string(token), Pid: report.Pid}
}

// seedBootReplays writes, once the first daemon stopped, what the restart replays: the held
// target stored ready over the process the stop kept, its terminal fact unmarked and its release
// marked as the idle release marks one; the failed claims with no locator and no terminal mark;
// and the launch rows with no launch-started mark, the target's own launch among them. It reads
// back the counts the database holds.
func (r *loadRig) seedBootReplays(st *store.Store, plan loadBootPlan, rep *loadBootReport) {
	t, ctx := r.t, r.t.Context()
	if plan.target != "" {
		c := r.bootClaim(st, plan.target)
		if c.Locator == nil || c.Session == "" {
			t.Fatalf("the stop left the held target %s with session %q and locator %v, want the launch's own", c.Token, c.Session, c.Locator)
		}
		c.State = supervise.StateReady
		if err := st.PutClaim(ctx, c); err != nil {
			t.Fatalf("store %s ready: %v", c.Token, err)
		}
		locator, err := json.Marshal(c.Locator)
		if err != nil {
			t.Fatal(err)
		}
		rep.Target.Generation, rep.Target.Session, rep.Target.Locator = c.Generation, c.Session, string(locator)
		if process, err := os.FindProcess(rep.Target.Pid); err == nil {
			rep.Target.KeptAlive = process.Signal(syscall.Signal(0)) == nil
		}
		rep.Terminal = append(rep.Terminal, loadBootTerminal{Claim: string(c.Token), State: string(c.State), Generation: c.Generation,
			EventID: terminalEventID(c, c.State)})
		marked, err := st.ReleaseIdleIssue(ctx, r.projectToken, c.Issue, func(view pods.IdleView) (store.IdleReleaseMark, error) {
			named, err := record.SuperviseClaimNamed(view.Project, view.Issue, c.Role, c.Token)
			if err != nil {
				return store.IdleReleaseMark{}, err
			}
			rows := markRows{issue: view.Issue, act: "release", now: time.Now()}
			if err := rows.add(record.SuperviseRequest{Op: "release", Tree: view.Tree, Role: c.Role, Claim: named, Generation: view.Generation,
				Reason: "the issue's pod has been idle for the release period"}, true); err != nil {
				return store.IdleReleaseMark{}, err
			}
			if err := rows.add(record.IssueRelease{Tree: view.Tree, Generation: view.Generation, TreeGeneration: view.Root.Generation,
				PodUID: view.PodUID}, false); err != nil {
				return store.IdleReleaseMark{}, err
			}
			return store.IdleReleaseMark{Generation: view.Generation, Role: c.Role, Rows: rows.rows}, nil
		}, nil)
		if err != nil || !marked {
			t.Fatalf("mark the release of %s: marked %t, %v", c.Issue, marked, err)
		}
		if err := r.pool.QueryRow(ctx, "select marked_at from issue_releases where project = $1 and issue = $2", r.projectToken, c.Issue).
			Scan(&rep.Target.Released); err != nil {
			t.Fatalf("read the release mark of %s: %v", c.Issue, err)
		}
	}
	for _, token := range plan.failed {
		c := r.bootClaim(st, token)
		c.State, c.SuspendedBy, c.Locator = supervise.StateFailed, "", nil
		c.Failure, c.FailedAt = "its last launch failed before the stop", rep.Stopped
		if err := st.PutClaim(ctx, c); err != nil {
			t.Fatalf("store %s failed: %v", token, err)
		}
		rep.Terminal = append(rep.Terminal, loadBootTerminal{Claim: string(c.Token), State: string(c.State), Generation: c.Generation,
			EventID: terminalEventID(c, c.State)})
	}
	for _, term := range rep.Terminal {
		if _, err := r.pool.Exec(ctx, "delete from processed_events where source = $1 and event_id = $2", terminalSource, term.EventID); err != nil {
			t.Fatalf("unmark %s: %v", term.EventID, err)
		}
	}
	var existing, natural int
	if err := r.pool.QueryRow(ctx, `select
		(select count(*) from claim_launches l join claims c on c.token = l.claim where c.project = $1 and c.role <> 'controller'),
		(select count(*) from claims c where c.project = $1 and c.role <> 'controller' and c.token <> all($2::text[])
			and not exists (select 1 from claim_launches l where l.claim = c.token and l.generation = c.generation))`,
		r.projectToken, plan.historical).Scan(&existing, &natural); err != nil {
		t.Fatalf("read the launch rows the first boot left: %v", err)
	}
	// Each natural claim gets the row of its own generation, a launch the first boot wrote counts
	// toward the total rather than being added on top, and the historical claims take the rest,
	// as many generations each as the rows they hold.
	rest := plan.counts.LaunchRows - existing - natural
	if rest < len(plan.historical) || len(plan.historical) == 0 {
		t.Fatalf("%d launch rows cannot be spread over %d historical claims", rest, len(plan.historical))
	}
	for _, statement := range []struct {
		what, sql string
		args      []any
	}{
		{"give the historical claims their generations", `update claims c set generation = $2::bigint + (case when h.n <= $3 then 1 else 0 end)
			from unnest($1::text[]) with ordinality as h(token, n) where c.token = h.token`,
			[]any{plan.historical, rest / len(plan.historical), rest % len(plan.historical)}},
		{"write the historical claims' launch rows", `insert into claim_launches (claim, generation)
			select c.token, g from claims c cross join lateral generate_series(1, c.generation) g where c.token = any($1::text[])
			on conflict do nothing`, []any{plan.historical}},
		{"write the natural claims' launch rows", `insert into claim_launches (claim, generation)
			select c.token, c.generation from claims c where c.project = $1 and c.role <> 'controller' and c.token <> all($2::text[])
			on conflict do nothing`, []any{r.projectToken, plan.historical}},
		{"unmark every launch row", `delete from processed_events p using claim_launches l, claims c
			where c.token = l.claim and c.project = $1 and c.role <> 'controller' and p.source = $2
			and p.event_id = 'launch-started:' || l.claim || ':' || l.generation::text`, []any{r.projectToken, terminalSource}},
	} {
		if _, err := r.pool.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("%s: %v", statement.what, err)
		}
	}
	if err := r.pool.QueryRow(ctx, `select count(*), count(*) filter (where not retired), count(*) filter (where state = 'suspended'),
		count(*) filter (where state = 'failed'), count(*) filter (where state = 'ready'), count(*) filter (where retired),
		count(*) filter (where state in ('ready', 'failed') and not exists (select 1 from processed_events p where p.source = $2
			and p.event_id = 'supervise:' || c.token || ':' || c.generation::text || ':' || c.state))
		from claims c where c.project = $1 and c.role <> 'controller'`, r.projectToken, terminalSource).Scan(&rep.Seed.Claims,
		&rep.Seed.NotRetired, &rep.Seed.Suspended, &rep.Seed.Failed, &rep.Seed.Ready, &rep.Seed.Retired, &rep.Seed.TerminalFacts); err != nil {
		t.Fatalf("read the seeded claims: %v", err)
	}
	if err := r.pool.QueryRow(ctx, `select count(*), count(*) filter (where not exists (select 1 from processed_events p
		where p.source = $2 and p.event_id = 'launch-started:' || l.claim || ':' || l.generation::text))
		from claim_launches l join claims c on c.token = l.claim where c.project = $1 and c.role <> 'controller'`,
		r.projectToken, terminalSource).Scan(&rep.Seed.LaunchRows, &rep.Seed.UnmarkedLaunchRows); err != nil {
		t.Fatalf("read the seeded launch rows: %v", err)
	}
	r.note("the seed the restart replays: %s", bootSeedText(*rep))
}

// seededLaunchMarks is how many of the project's launch rows hold a launch-started mark committed
// by settled, the restart's `legion daemon started` (every mark where it wrote none): the settle
// replays each seeded row before that line, and a launch the outbox starts after it is no replay.
func (r *loadRig) seededLaunchMarks(settled time.Time) int {
	var by *time.Time
	if !settled.IsZero() {
		by = &settled
	}
	var marks int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from claim_launches l join claims c on c.token = l.claim
		join processed_events p on p.source = $2 and p.event_id = 'launch-started:' || l.claim || ':' || l.generation::text
		where c.project = $1 and c.role <> 'controller' and ($3::timestamptz is null or p.processed_at <= $3)`,
		r.projectToken, terminalSource, by).Scan(&marks); err != nil {
		r.t.Fatalf("read the launch-started marks: %v", err)
	}
	return marks
}

// publishHeldEvents publishes the held run's events (loadBootHeldEvents) at their times after the
// restart's outbox stage line: the Dispatch event and the wake name the target, whose launch
// replay the hold keeps unrun and whose release is unfinished, and the GitHub event and the next
// event of each stream name other issues.
func (r *loadRig) publishHeldEvents(outbox time.Time, target *loadIssue, watch *loadBootWatch) []loadBootEvent {
	var events []loadBootEvent
	for n, e := range loadBootHeldEvents {
		time.Sleep(time.Until(outbox.Add(e.after)))
		var id string
		switch e.name {
		case loadBootDispatchNamed:
			id = r.publishIssue(target)
		case loadBootWakeNamed:
			id = r.publishWake(n, target)
			watch.setWake(id)
		case loadBootGitHubFirst, loadBootGitHubNext:
			id = r.publishChecks(r.drawHolder(func(i *loadIssue) bool { return i.pr != 0 }), n)
		case loadBootDispatchNext:
			id = r.publishIssue(r.drawIssue(classOther))
		case loadBootWakeNext:
			id = r.publishWake(n, nil)
		}
		sent := r.sentOf(id)
		events = append(events, loadBootEvent{Name: e.name, Stream: e.stream, EventID: id, Seq: sent.Seq, Published: sent.At})
		r.note("published %s (%s) at stream sequence %d", e.name, id, sent.Seq)
	}
	return events
}

func (r *loadRig) sentOf(eventID string) loadBootSent {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, sent := range r.sent {
		if sent.EventID == eventID {
			return sent
		}
	}
	r.t.Fatalf("no publish of %s was recorded", eventID)
	return loadBootSent{}
}

// publishBootLoad starts the loaded run's publishers at R3's rates, Dispatch issue events drawn by
// the mix's class shares, GitHub check settlements on the slot holders' pull requests and listener
// wakes, every other one a role message on a slot holder's claim, and answers the call that stops
// them and waits for them; a publisher whose helper failed the run stops the others.
func (r *loadRig) publishBootLoad(mix loadMix) func() {
	ctx, cancel := context.WithCancel(r.t.Context())
	r.resetRates()
	var wg sync.WaitGroup
	for _, publish := range []func(){
		func() { pace(ctx, r.in.dispatchRate, func(int) { r.publishIssue(r.drawIssue(r.drawClass(mix))) }) },
		func() {
			pace(ctx, r.in.githubRate, func(n int) { r.publishChecks(r.drawHolder(func(i *loadIssue) bool { return i.pr != 0 }), n+1) })
		},
		func() {
			pace(ctx, r.in.wakeRate, func(n int) {
				var holder *loadIssue
				if n%2 == 1 {
					holder = r.drawHolder(func(*loadIssue) bool { return true })
				}
				r.publishWake(n, holder)
			})
		},
	} {
		wg.Go(func() {
			defer func() {
				if r.t.Failed() {
					cancel()
				}
			}()
			publish()
		})
	}
	return func() {
		cancel()
		wg.Wait()
	}
}

type loadBootWatch struct {
	r        *loadRig
	target   *loadBootTarget
	cancel   context.CancelFunc
	done     chan struct{}
	mu       sync.Mutex
	wake     string
	readings []loadBootReading
}

// watchBoot starts reading every cadence; target, the held run's, adds its reads of the target's
// launch mark, the named wake's source mark and the outbox's listener_wake_apply rows.
func (r *loadRig) watchBoot(cadence time.Duration, target *loadBootTarget) *loadBootWatch {
	ctx, cancel := context.WithCancel(r.t.Context())
	w := &loadBootWatch{r: r, target: target, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(w.done)
		ticker := time.NewTicker(cadence)
		defer ticker.Stop()
		for {
			w.read(ctx)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return w
}

func (w *loadBootWatch) setWake(eventID string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.wake = eventID
}

// stop ends the readings after the one under way, and takes one more.
func (w *loadBootWatch) stop() {
	select {
	case <-w.done:
		return
	default:
	}
	w.cancel()
	<-w.done
	w.read(w.r.t.Context())
}

// read takes one reading: each consumer's floor from JetStream's consumer info first, then the
// database's marks, so a mark the reading counts was committed before any floor it holds moved.
func (w *loadBootWatch) read(ctx context.Context) {
	r := w.r
	var reading loadBootReading
	for n, name := range loadConsumers {
		f := loadBootFloor{Stream: []string{loadBootDispatch, loadBootGitHub, loadBootWake}[n], Consumer: name}
		lookup, cancel := context.WithTimeout(ctx, 5*time.Second)
		consumer, err := r.js.Consumer(lookup, "ENVOY_NOTIFICATIONS", name)
		cancel()
		f.At = time.Now()
		if err != nil {
			f.Error = err.Error()
		} else {
			info := consumer.CachedInfo()
			f.Floor, f.Delivered, f.Pending = info.AckFloor.Stream, info.Delivered.Stream, info.NumPending+uint64(info.NumAckPending)
		}
		reading.Floors = append(reading.Floors, f)
	}
	var launch, issue string
	if w.target != nil {
		launch, issue = launchEventID(claim.Token(w.target.Claim), w.target.Generation), w.target.Issue
	}
	w.mu.Lock()
	wake := w.wake
	w.mu.Unlock()
	query, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// Before the restart serves, every launch-started mark is a replay's: nothing else launches
	// during the settle, and the first boot's own launch was unmarked with the rest.
	if err := r.pool.QueryRow(query, `select
		(select count(*) from processed_events where source = $1 and event_id like 'launch-started:%'),
		exists(select 1 from processed_events where source = $1 and event_id = $2),
		exists(select 1 from processed_events where source = 'envoy' and event_id = $3),
		(select count(*) from outbox where kind = 'listener_wake_apply' and $4 <> '')`,
		terminalSource, launch, wake, issue).Scan(&reading.Marks, &reading.TargetMarked, &reading.WakeMarked, &reading.Accepted); err != nil {
		reading.Error = err.Error()
	}
	if ctx.Err() != nil {
		return
	}
	reading.At = time.Now()
	w.readings = append(w.readings, reading)
	r.writeSeries("boot-consumers.jsonl", reading)
}

// loadBootLines reads the restart's own lines of the daemon's log from where the log stood before
// the restart, so no line of the first boot is taken for the restart's.
type loadBootLines struct {
	offset                     int64
	partial                    []byte
	outbox, consumers, started time.Time
}

func (r *loadRig) bootLines() *loadBootLines {
	info, err := os.Stat(r.logPath)
	if err != nil {
		r.t.Fatalf("read the daemon's log %s: %v", r.logPath, err)
	}
	return &loadBootLines{offset: info.Size()}
}

// read takes each whole line written since the last read, keeping the restart's `outbox` and
// `consumers` boot stages and its `legion daemon started` in series boot-lines.jsonl.
func (l *loadBootLines) read(r *loadRig) {
	file, err := os.Open(r.logPath)
	if err != nil {
		r.t.Fatalf("open the daemon's log: %v", err)
	}
	defer file.Close()
	if _, err := file.Seek(l.offset, io.SeekStart); err != nil {
		r.t.Fatalf("seek the daemon's log: %v", err)
	}
	written, err := io.ReadAll(file)
	if err != nil {
		r.t.Fatalf("read the daemon's log: %v", err)
	}
	l.offset += int64(len(written))
	unread := append(l.partial, written...)
	end := bytes.LastIndexByte(unread, '\n') + 1
	l.partial = slices.Clone(unread[end:])
	for _, text := range bytes.Split(unread[:end], []byte("\n")) {
		text = bytes.TrimSpace(text)
		if len(text) == 0 || text[0] != '{' || !bytes.Contains(text, []byte(loadBootStageMsg)) && !bytes.Contains(text, []byte(loadBootStartedMsg)) {
			continue
		}
		line, err := readLoadLine(text)
		if err != nil {
			r.t.Fatalf("read the restart's line %s: %v", text, err)
		}
		switch line.Msg {
		case loadBootStartedMsg:
			l.started = line.Time
		case loadBootStageMsg:
			var stage string
			if err := line.field("stage", &stage); err != nil {
				r.t.Fatal(err)
			}
			switch stage {
			case "outbox":
				l.outbox = line.Time
			case "consumers":
				l.consumers = line.Time
			default:
				continue
			}
		default:
			continue
		}
		r.writeSeries("boot-lines.jsonl", json.RawMessage(bytes.TrimSpace(text)))
	}
}

func (l *loadBootLines) await(r *loadRig, deadline time.Time, done func() bool) {
	testwait.Holds(max(time.Second, time.Until(deadline)), 250*time.Millisecond, func() bool {
		l.read(r)
		return done()
	})
}

// judgeBootIntake judges each scenario's report of c-boot-intake the run asked for
// (ADMISSION_LOAD_BOOT_SCENARIO, held, loaded or both), prints each scenario's BOOT lines and, at
// smoke size, its SMOKE-VERDICT line, and answers one RESULT a scenario. A smoke records no check
// pass: its result is not-run where its smoke rule held, and fail where it did not.
func judgeBootIntake(t *testing.T, dir string) []loadResult {
	if !slices.Contains(strings.Fields(os.Getenv("ADMISSION_LOAD_CHECKS")), "c-boot-intake") {
		return nil
	}
	scenarios := []string{os.Getenv(loadBootScenarioEnv)}
	if scenarios[0] == "both" {
		scenarios = []string{"held", "loaded"}
	}
	var results []loadResult
	for _, scenario := range scenarios {
		rep, ok := readReport[loadBootReport](t, dir, "head", "c-boot-intake-"+scenario)
		if !ok {
			results = append(results, loadResult{"c-boot-intake", "head", "not-run", fmt.Sprintf("%s run: the driver produced no report", scenario)})
			continue
		}
		v := judgeBootReport(rep)
		for _, line := range v.Lines {
			fmt.Println(line)
		}
		if v.Smoke {
			fmt.Printf("SMOKE-VERDICT c-boot-intake %s %s %s\n", scenario, v.Outcome, v.Reason)
			if v.Outcome == "pass" {
				v.Outcome = "not-run"
			}
			v.Reason = fmt.Sprintf("a smoke at scale %g records no check result, its own verdict is on the SMOKE-VERDICT line; %s", rep.Scale, v.Reason)
		}
		results = append(results, loadResult{"c-boot-intake", "head", v.Outcome, v.Reason})
	}
	return results
}
