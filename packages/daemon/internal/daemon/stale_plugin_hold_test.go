package daemon

// A process on a plugin contract this daemon does not speak, whose own report says background
// work of its own runs, is not replaced by the automatic refresh: the refresh is held until the
// process reports that the work has ended (supervise.ReplacementHold), and then it runs once. The
// cases that read what a whole daemon does — its boot pass, its restart, the activity route and a
// turn on the worker stream — boot the real daemon over claims seeded in the store first
// (seedWorkflowTree), with each report written through the store's own write
// (store.Store.PutClaimActivity). The cases that count what one refresh pass admits and says
// drive that pass directly over a bare supervisor (newPluginSupervisor), as refresh_drop_test.go
// does, since what they pin is the pass's own count for each call of it. Settled reports from
// workers in an issue pod drive the activity route over the pod update rig (newPodUpdateRigWith)
// and raise the refresh through the daemon's own lane predicate.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	// replacementHeldLine is the line a machine writes where its stale-plugin refresh is held
	// for what the process reported (supervise's holdsReplacement), once for each change of hold
	// or generation.
	replacementHeldLine = "supervise: the process speaks another plugin contract; its relaunch waits for the work its process reported"
	// stalePassLine is the line each stale-plugin pass that posts at least one claim writes
	// (refreshStalePlugins), with the counts of what it posted.
	stalePassLine = "daemon: the stale-plugin pass posted its claims"
)

// reportedSettled is reportedWith of the report that nothing of the process's own runs, dated now:
// an automatic stale-plugin refresh replaces a worker's process only once that process has
// reported so (supervise.ReplacementHold).
func reportedSettled(t *testing.T, sup *supervisor, claims ...supervise.Claim) []supervise.Claim {
	t.Helper()
	return reportedWith(t, sup, claim.SessionActivity{At: time.Now()}, claims...)
}

// reportedWith writes each of claims to the store of sup, which holds every claim a boot
// restores, and then activity as its process's report onto the claim's generation
// (outboxClaimStore.PutClaimActivity, by the store's own rules). It answers the claims with the
// report the store then holds on each, which is how a boot and a sweep read them.
func reportedWith(t *testing.T, sup *supervisor, activity claim.SessionActivity, claims ...supervise.Claim) []supervise.Claim {
	t.Helper()
	ctx := context.Background()
	rows := sup.deps.Store.(*outboxClaimStore)
	reported := make([]supervise.Claim, 0, len(claims))
	for _, c := range claims {
		if err := rows.PutClaim(ctx, c); err != nil {
			t.Fatalf("store %s: %v", c.Token, err)
		}
		if known, err := rows.PutClaimActivity(ctx, c.Token, c.Generation, activity); err != nil || !known {
			t.Fatalf("report the activity of %s's process: known %v, %v", c.Token, known, err)
		}
		report, held, err := rows.ClaimActivity(ctx, c.Token, c.Generation)
		if err != nil || !held {
			t.Fatalf("read the report of %s back: held %v, %v", c.Token, held, err)
		}
		c.ActivityAt, c.ActivityBackground, c.ActivityKinds = report.At, report.Background, report.Kinds
		reported = append(reported, c)
	}
	return reported
}

// runningJobAt is a session's report that an async job of its own runs, read at at, as the store
// keeps it (microseconds, UTC).
func runningJobAt(at time.Time) claim.SessionActivity {
	return claim.SessionActivity{At: at.UTC().Truncate(time.Microsecond),
		BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}}}
}

// settledAt is a session's report that nothing of its own runs, read at at, as the store keeps it
// (microseconds, UTC): what an automatic stale-plugin refresh waits for before it replaces a
// worker's process (supervise.ReplacementHold).
func settledAt(at time.Time) claim.SessionActivity {
	return claim.SessionActivity{At: at.UTC().Truncate(time.Microsecond)}
}

// reportsActivity writes activity as the report of each of tokens onto launch generation of its
// claim, through the store's own write (store.Store.PutClaimActivity, the activity route's).
func reportsActivity(t *testing.T, cfg config.Config, generation uint64, activity claim.SessionActivity, tokens ...claim.Token) {
	t.Helper()
	st, err := store.Open(context.Background(), cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	for _, token := range tokens {
		if known, err := st.PutClaimActivity(context.Background(), token, generation, activity); err != nil || !known {
			t.Fatalf("report the activity of %s at generation %d: known %v, %v", token, generation, known, err)
		}
	}
}

// capabilityOf is the capability hash a registration's secret is stored by (api's
// capabilityHash), so a claim seeded with it authenticates a call that names the secret.
func capabilityOf(secret string) []byte {
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}

// heldWorker is one stale worker a daemon of this file boots over: its claim and the secret,
// boot token and session file its process holds.
type heldWorker struct {
	token       claim.Token
	secret      string
	bootToken   string
	sessionFile string
	running     claim.SessionActivity
}

// seedHeldWorker seeds cfg's store with an admitted tree whose implementer is live and idle on
// plugin contract 0 at generation 1, holding a task it has not been sent, and whose process
// reported an async job of its own running a minute ago: the claim the refresh holds.
func seedHeldWorker(t *testing.T, cfg config.Config) heldWorker {
	t.Helper()
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	root := cfg.Project + "-1"
	token, err := claim.NewToken(project, root, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	w := heldWorker{token: token, secret: "the-held-worker-secret", bootToken: "the-held-worker-boot-" + randomSuffix(t),
		sessionFile: filepath.Join(cfg.StateDir, "implementer.jsonl"), running: runningJobAt(time.Now().Add(-time.Minute))}
	seedWorkflowTree(t, cfg.PostgresDSN, project,
		record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: cfg.Project, Tree: root, Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", HandedOver: true, Rank: "U"},
		supervise.Claim{Token: token, Project: project, Tree: root, Issue: root, Role: claim.RoleImplementer,
			Generation: 1, State: supervise.StateIdle, Session: "ses_implementer", SessionFile: w.sessionFile,
			PluginContract: 0, Locator: pluginTestLocator(token),
			BootTokenHash: supervise.HashBootToken(w.bootToken), CapabilityHash: capabilityOf(w.secret),
			Pending: &supervise.Delivery{ID: "outbox:1", Task: "implement the plan", Generation: 1, Phase: phase.Implementing, QueuedAt: time.Now().Add(-time.Minute)},
		},
	)
	reportsActivity(t, cfg, 1, w.running, token)
	return w
}

// heldAt holds that the daemon's pass of trigger has held w's refresh for the async job its
// process reported: one hold line naming the claim, its generation 1, the report's time and
// kinds and trigger, and no relaunch, no generation moved and no wake waiting for it. It waits
// first for the claim's own decision of the pass's post, which is that line, or a relaunch.
func heldAt(t *testing.T, d *daemon, rt *fake.Runtime, logs *syncBuffer, w heldWorker, trigger string) {
	t.Helper()
	holds := func() []map[string]any {
		var lines []map[string]any
		for _, line := range loggedLines(t, logs.String(), replacementHeldLine) {
			if line["claim"] == string(w.token) && line["trigger"] == trigger {
				lines = append(lines, line)
			}
		}
		return lines
	}
	testwait.Eventually(t, "the "+trigger+" pass's post to "+string(w.token)+" to be decided", func() bool {
		return len(resumesOf(rt, w.token)) > 0 || len(holds()) > 0
	})
	if resumes := resumesOf(rt, w.token); len(resumes) != 0 {
		t.Fatalf("the %s pass relaunched %s %d times, want none: its process reported an async job of its own running", trigger, w.token, len(resumes))
	}
	lines := holds()
	if len(lines) != 1 {
		t.Fatalf("the %s pass wrote %d hold lines for %s, want one: %v", trigger, len(lines), w.token, lines)
	}
	line := lines[0]
	reported, err := time.Parse(time.RFC3339Nano, fmt.Sprint(line["reportedAt"]))
	if line["hold"] != "background" || line["generation"] != float64(1) || err != nil || !reported.Equal(w.running.At) ||
		fmt.Sprint(line["kinds"]) != "[async-job]" {
		t.Fatalf("the hold line of %s = %v, want hold background, generation 1, reportedAt %s and kinds [async-job]", w.token, line, w.running.At)
	}
	if c := d.claim(w.token); c.Generation != 1 || c.State != string(supervise.StateIdle) {
		t.Fatalf("the held claim is %s at generation %d, want it idle at generation 1", c.State, c.Generation)
	}
	for _, wake := range d.state().WakesWaiting {
		if wake.Claim == w.token {
			t.Fatalf("a wake waits for the held claim %s, want none: a hold parks no wake", w.token)
		}
	}
}

// tookBackOnce requires exactly one supervise.ResentInDoubtLine of token's machine for delivery: the
// confirmation in doubt was taken back once. The caller's check of the stored task proves its id.
func tookBackOnce(t *testing.T, logs *syncBuffer, token claim.Token, delivery string) {
	t.Helper()
	taken := 0
	for _, line := range loggedLines(t, logs.String(), supervise.ResentInDoubtLine) {
		if line["claim"] == string(token) && line["delivery"] == delivery {
			taken++
		}
	}
	if taken != 1 {
		t.Fatalf("%s's machine took back %s %d times, want once", token, delivery, taken)
	}
}

// A stale worker whose refresh its process's report of running work holds is refreshed once that
// process reports the work has ended: exactly one relaunch, a resume of the session its claim
// recorded, with the task it held still waiting for the next process. Two rows, by where the
// report that nothing runs lands:
//
//   - between turns: the activity route takes it while the claim is idle, and raises the claim's
//     refresh before its 204 (raiseStaleRefresh, which posts its machine supervise.StalePlugin
//     with trigger `activity`);
//   - in a turn: the plugin sends a turn's end report before the host publishes the turn's end,
//     so the report lands while the claim works; the route raises the refresh all the same, the
//     machine holds it for the turn's end (supervise's holdStaleRelaunch), and the turn's end
//     runs it (supervise's afterTurn). The daemon booted over a claim holding a task it never
//     confirmed, so the restart's question reads the agent's turn as possibly that task's
//     (supervise.AwaitsResultLine, event "restart question"), and the turn's end waits out the
//     bound of that doubt (supervise.TimerRestoredResult, one Timeouts.RPC) before afterTurn
//     runs the refresh: after such a restart the refresh comes one RPC timeout after the turn's
//     end, not at once.
//
// The orphan sweep is an hour out, so the relaunch each row waits for is the one the report or
// the turn's end raises, well inside one sweep interval and the pacing's own wait, which this
// daemon does not pace.
func TestASettledReportOfAHeldStaleClaimRefreshesItOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		inTurn bool
	}{
		{name: "the report lands between turns"},
		{name: "the report lands in a turn", inTurn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			cfg := testConfig(t)
			cfg.PostgresDSN = pool.Config().ConnString()
			w := seedHeldWorker(t, cfg)
			rt, logs, bound := fake.NewRuntime(), &syncBuffer{}, &built{}
			o := fakeRuntime(rt, bound)
			o.orphanSweep = time.Hour
			if tc.inTurn {
				// The restored-result bound is a timer, which the rig's still clock never fires.
				o.clock = supervise.RealClock{}
			}

			d := startDaemonLogging(t, cfg, o, jsonLogger(logs))
			heldAt(t, d, rt, logs, w, "boot")

			if tc.inTurn {
				bound.mu.Lock()
				address := bound.address
				bound.mu.Unlock()
				agent := dialCutoverAgent(t, address, w.bootToken, nil)
				agent.send(shimwire.AgentStart{})
				testwait.Eventually(t, string(w.token)+" to be in its turn", func() bool {
					return d.claim(w.token).State == string(supervise.StateWorking)
				})
				if err := d.reportActivity(w.token, "ses_implementer", w.secret, claim.BackgroundWork{}); err != nil {
					t.Fatalf("the turn's end report that nothing runs: %v", err)
				}
				// The route raises the refresh before its 204 and the machine decides it on its own
				// feed, so the decision is waited for by the line it writes: the relaunch held for
				// the turn's end, raised by the report.
				testwait.Eventually(t, "the activity raise of "+string(w.token)+" held for its turn's end", func() bool {
					for _, line := range loggedLines(t, logs.String(), staleRelaunchHeldLine) {
						if line["claim"] == string(w.token) && line["trigger"] == "activity" {
							return true
						}
					}
					return false
				})
				if resumes := resumesOf(rt, w.token); len(resumes) != 0 {
					t.Fatalf("%s was relaunched %d times inside its turn, want none: the turn's end is what raises the refresh", w.token, len(resumes))
				}
				agent.send(shimwire.AgentEnd{})
			} else if err := d.reportActivity(w.token, "ses_implementer", w.secret, claim.BackgroundWork{}); err != nil {
				t.Fatalf("the report that nothing runs any more: %v", err)
			}

			// The claim is published at generation 2 and launching before its launch calls the
			// runtime, so the wait is for the resume itself too.
			testwait.Eventually(t, "the refresh of "+string(w.token)+" once its work has ended", func() bool {
				c := d.claim(w.token)
				return c.Generation == 2 && c.State == string(supervise.StateLaunching) && len(resumesOf(rt, w.token)) > 0
			})
			resumes := resumesOf(rt, w.token)
			if len(resumes) != 1 {
				t.Fatalf("%s was relaunched %d times, want once", w.token, len(resumes))
			}
			if spec := resumes[0].Spec; spec.ResumeSessionFile != w.sessionFile || spec.Generation != 2 {
				t.Fatalf("resumed %+v, want the recorded session %s at generation 2", spec, w.sessionFile)
			}
			// The task waits under the id it was seeded with. Where the restart's doubt was taken
			// back, the take-back sends the task again under its own id.
			want := "outbox:1"
			if tc.inTurn {
				tookBackOnce(t, logs, w.token, want)
			}
			if p := storedClaim(t, cfg, w.token).Pending; p == nil || p.ID != want || p.Task != "implement the plan" {
				t.Fatalf("the task after the refresh = %+v, want %s, the task it held, still waiting for the process the refresh starts", p, want)
			}
			if budgets := d.claim(w.token).Budgets; budgets.LaunchFailures != 0 || budgets.Deaths != 0 {
				t.Fatalf("the refresh charged %+v, want nothing", budgets)
			}
		})
	}
}

// A daemon that restarts over a held stale worker holds it again at its boot pass: the hold is
// read from the store's report, never from anything the earlier daemon kept in memory, and it
// parks no wake, so the restart loses none. The second boot relaunches nothing and writes the
// hold line again for its own pass.
func TestADaemonRestartOverAHeldStaleClaimHoldsItAgain(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	cfg := testConfig(t)
	cfg.PostgresDSN = pool.Config().ConnString()
	w := seedHeldWorker(t, cfg)
	rt, logs := fake.NewRuntime(), &syncBuffer{}

	d := startDaemonLogging(t, cfg, fakeRuntime(rt, &built{}), jsonLogger(logs))
	heldAt(t, d, rt, logs, w, "boot")
	d.stop()

	rebindHeldPorts(t, &cfg)
	restarted, relogs := fake.NewRuntime(), &syncBuffer{}
	second := startDaemonLogging(t, cfg, fakeRuntime(restarted, &built{}), jsonLogger(relogs))
	heldAt(t, second, restarted, relogs, w, "boot")
	if c := storedClaim(t, cfg, w.token); c.Generation != 1 || c.PluginContract != 0 {
		t.Fatalf("the held claim after the restart = generation %d on contract %d, want generation 1 on contract 0: its refresh is still owed", c.Generation, c.PluginContract)
	}
}

// The refresh gate's credits go to the stale claims the lane can relaunch now. A pass over held
// claims and settled ones, with the gate's rate the number of settled ones, admits each settled
// claim and relaunches it, and posts each held claim with no credit: no held claim takes a credit
// that a settled claim behind it then waits a sweep for. Every claim is idle and stale, and the
// held ones come first in the pass's order.
//
// The machines are restored before any process reports, and the reports are written to the store
// after, as a sweep meets reports its machines never read: the pass reads each report from the
// store's row it walks, merged into the claim its machine published (withRowActivity), so a pass
// that read the published claim alone would hold every claim as unreported and admit none.
func TestHeldStaleClaimsTakeNoRefreshCredit(t *testing.T) {
	t.Parallel()
	const rate = 4
	sup, rt := newPluginSupervisor(t, 24, true)
	claims := staleIdleClaims(t, 2*rate)
	if _, err := sup.restore(t.Context(), claims); err != nil {
		t.Fatalf("restore: %v", err)
	}
	held := reportedWith(t, sup, runningJobAt(time.Now().Add(-time.Minute)), claims[:rate]...)
	settled := reportedSettled(t, sup, claims[rate:]...)
	rows := append(slices.Clone(held), settled...)
	for _, c := range rows {
		if m, _ := sup.Machine(c.Token); !m.Published().ActivityAt.IsZero() {
			t.Fatalf("the machine of %s published a report, want none: it was restored before its process reported", c.Token)
		}
	}
	var admitted []claim.Token
	s := &supervision{log: quietLogger(), supervisor: sup, claims: rows, plan: plan{pluginRelaunchable: true},
		refreshGate: supervise.NewRefreshGate(rate),
		afterRefreshAdmit: func(token claim.Token, _ *supervise.RefreshCredit) {
			admitted = append(admitted, token)
		}}

	s.refreshStalePlugins(t.Context(), s.claims, "sweep")

	want := make([]claim.Token, 0, rate)
	for _, c := range settled {
		want = append(want, c.Token)
	}
	if !slices.Equal(admitted, want) {
		t.Fatalf("the pass admitted %v, want the %d settled claims %v: a held claim takes no credit", admitted, rate, want)
	}
	for _, c := range settled {
		testwait.Eventually(t, "the relaunch of the settled claim "+string(c.Token), func() bool {
			return len(resumesOf(rt, c.Token)) == 1
		})
	}
	for _, c := range held {
		m, ok := sup.Machine(c.Token)
		if !ok {
			t.Fatalf("%s is not supervised", c.Token)
		}
		m.Wait()
		if got := m.Claim(); got.Generation != 1 || got.State != supervise.StateIdle || len(resumesOf(rt, c.Token)) != 0 {
			t.Fatalf("the held claim %s is %s at generation %d with %d resumes, want it idle at generation 1 and never relaunched",
				c.Token, got.State, got.Generation, len(resumesOf(rt, c.Token)))
		}
	}
}

// Each stale-plugin pass that posts at least one claim writes exactly one line saying what it
// posted: its trigger, how many claims it posted, how many of them with a credit of the refresh
// gate and how many with none. A held claim and a claim in a turn are posted with none; a settled
// idle claim is posted with a credit. A pass that posts nothing writes no line, so the line is
// the operator's sign that the lane still has claims and the harness's sign that a sweep ran.
// The machines are restored before any process reports, as in TestHeldStaleClaimsTakeNoRefreshCredit,
// so the pass's counts are read from the reports of the store's rows it walks.
func TestTheStalePluginPassNamesWhatItPosted(t *testing.T) {
	t.Parallel()
	sup, rt := newPluginSupervisor(t, 24, true)
	claims := staleIdleClaims(t, 4)
	claims[1].State = supervise.StateWorking
	if _, err := sup.restore(t.Context(), claims); err != nil {
		t.Fatalf("restore: %v", err)
	}
	held := reportedWith(t, sup, runningJobAt(time.Now().Add(-time.Minute)), claims[0])[0]
	working := claims[1]
	settled := reportedSettled(t, sup, claims[2:]...)
	claims = append([]supervise.Claim{held, working}, settled...)
	for _, c := range []supervise.Claim{held, settled[0], settled[1]} {
		if m, _ := sup.Machine(c.Token); !m.Published().ActivityAt.IsZero() {
			t.Fatalf("the machine of %s published a report, want none: it was restored before its process reported", c.Token)
		}
	}
	logs := &syncBuffer{}
	s := &supervision{log: jsonLogger(logs), supervisor: sup, claims: claims,
		plan: plan{pluginRelaunchable: true}, refreshGate: supervise.NewRefreshGate(0)}
	passLines := func() []map[string]any { return loggedLines(t, logs.String(), stalePassLine) }
	wantLine := func(line map[string]any, trigger string, posted, credited, uncredited int) {
		t.Helper()
		if line["trigger"] != trigger || line["posted"] != float64(posted) || line["credited"] != float64(credited) ||
			line["uncredited"] != float64(uncredited) || line["level"] != slog.LevelInfo.String() {
			t.Fatalf("the pass line = %v, want an Info line with trigger %s, posted %d, credited %d and uncredited %d",
				line, trigger, posted, credited, uncredited)
		}
	}

	s.refreshStalePlugins(t.Context(), s.claims, "boot")
	lines := passLines()
	if len(lines) != 1 {
		t.Fatalf("the boot pass wrote %d pass lines, want one: %v", len(lines), lines)
	}
	wantLine(lines[0], "boot", 4, 2, 2)

	// The settled claims are relaunched, and the next pass passes over them: it posts the held
	// claim and the claim in a turn alone, with no credit.
	for _, c := range settled {
		testwait.Eventually(t, "the relaunch of the settled claim "+string(c.Token), func() bool {
			return len(resumesOf(rt, c.Token)) == 1
		})
		m, _ := sup.Machine(c.Token)
		m.Wait()
	}
	s.refreshStalePlugins(t.Context(), s.claims, "sweep")
	lines = passLines()
	if len(lines) != 2 {
		t.Fatalf("after the sweep's pass the passes wrote %d lines, want two: %v", len(lines), lines)
	}
	wantLine(lines[1], "sweep", 2, 0, 2)

	// A pass that posts nothing writes nothing.
	s.refreshStalePlugins(t.Context(), nil, "sweep")
	if lines = passLines(); len(lines) != 2 {
		t.Fatalf("a pass that posted nothing wrote a line; the passes wrote %d, want two: %v", len(lines), lines)
	}
}

// stalePosts is every StalePlugin event the claims' feeds took, by claim, with its trigger, as each
// feed hands the event to its machine (supervisor.beforeDecision).
type stalePosts struct {
	mu       sync.Mutex
	triggers map[claim.Token][]string
	// hold, where set, keeps each StalePlugin event from its machine until the test closes it.
	hold chan struct{}
}

// note is the feeds' hook (podUpdateRigOptions.beforeDecision): it keeps the trigger of each
// StalePlugin event, waits for hold where it is set, and passes over every other event.
func (p *stalePosts) note(token claim.Token, ev supervise.Event) {
	stale, ok := ev.(supervise.StalePlugin)
	if !ok {
		return
	}
	p.mu.Lock()
	p.triggers[token] = append(p.triggers[token], stale.Trigger)
	p.mu.Unlock()
	if p.hold != nil {
		<-p.hold
	}
}

// of is the trigger of each StalePlugin event token's feed took, in order.
func (p *stalePosts) of(token claim.Token) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.triggers[token])
}

// A stale worker's report that nothing of its own runs raises its refresh where the stale-plugin
// lane takes the claim by the lane's own rule (raiseStaleRefresh, staleForTheLane). A reviewer and
// an implementer in an issue pod each send the settled report between turns through the activity
// route: it is written and answered 204, and each machine is posted one StalePlugin with the
// trigger `activity` and relaunched once, at the next generation. The relaunch's launch write
// clears the report, so the raised refresh is held from the machine until the row is read.
func TestASettledReportRaisesTheRefreshOfAWorkerTheLaneTakes(t *testing.T) {
	t.Parallel()
	const secret = "the-stale-worker-secret"
	for _, role := range []claim.Role{claim.RoleReviewer, claim.RoleImplementer} {
		t.Run(string(role), func(t *testing.T) {
			t.Parallel()
			posts := &stalePosts{triggers: map[claim.Token][]string{}, hold: make(chan struct{})}
			release := sync.OnceFunc(func() { close(posts.hold) })
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{
				beforeDecision: posts.note,
			}, podUpdateRole{role: role, state: supervise.StateIdle, session: true, inPod: true,
				contract: api.DaemonAPIVersion() - 1, secret: secret})
			// Registered after the rig's own cleanups, so it runs before them: a feed held here
			// would otherwise keep the rig from stopping when the test ends early.
			t.Cleanup(release)
			token := rig.tokens[role]
			handler := api.NewServer("127.0.0.1", 0, api.Options{
				Supervisor: rig.sup, Project: podUpdateProject, DispatchProject: "LEGION", PluginRelaunchable: true,
				NoPluginInstall: func(ctx context.Context, c supervise.Claim) (bool, error) {
					return noPluginInstall(ctx, rig.s.cfg, rig.s.backends, c)
				},
				ClaimActivity: rig.st, Log: quietLogger(), RaiseStaleRefresh: rig.s.raiseStaleRefresh,
			}).Handler

			settled := claim.SessionActivity{At: time.Now().UTC().Truncate(time.Microsecond)}
			body, err := json.Marshal(claim.ActivityRequest{ClaimToken: token, SessionID: "ses_" + string(role), Secret: secret, Activity: settled})
			if err != nil {
				t.Fatal(err)
			}
			answer := httptest.NewRecorder()
			handler.ServeHTTP(answer, httptest.NewRequest(http.MethodPost, "/legion/v1/claims/activity", bytes.NewReader(body)))
			if answer.Code != http.StatusNoContent {
				t.Fatalf("the %s's report that nothing runs = %d %s, want 204", role, answer.Code, answer.Body)
			}
			if report, held, err := rig.st.ClaimActivity(rig.ctx, token, 1); err != nil || !held || !report.At.Equal(settled.At) || report.Background {
				t.Fatalf("the %s's row holds the report %+v (held %v, %v), want the settled one read at %s", role, report, held, err, settled.At)
			}
			release()
			// Whatever the report raised was posted before its 204, so the mark goes behind it.
			rig.awaitPosted(role)

			if got := posts.of(token); !slices.Equal(got, []string{"activity"}) {
				t.Fatalf("the %s's machine was posted StalePlugin with triggers %v, want one with the trigger activity", role, got)
			}
			testwait.Eventually(t, "the "+string(role)+"'s relaunch at generation 2", func() bool {
				return rig.claimOf(role).Generation == 2 && len(rig.launchesOf(role)) == 1
			})
		})
	}
}

// staleRaiseReadFailed is the line raiseStaleRefresh writes for a raise whose read of whether the
// claim's launch installs a plugin failed.
const staleRaiseReadFailed = "supervise: the stale-plugin raise could not read whether this claim's launch installs a plugin, so it posts nothing; the next sweep reads it again"

// A settled report's raise whose own read of whether the claim's launch installs a plugin fails
// decides nothing (raiseStaleRefresh): no StalePlugin is posted and the claim keeps its generation,
// and one Warn line names the claim, the trigger and the read's error. A raise whose request has
// ended writes no line, since the failure then says nothing of the store. Once the read succeeds,
// the next settled report raises the refresh once, and the claim is relaunched once. The activity
// route's own read of the same question is given a read that does not fail, so only the raise's
// read fails, and the route answers each report 204.
func TestARaiseWhosePluginInstallReadFailsPostsNothingUntilTheReadSucceeds(t *testing.T) {
	t.Parallel()
	const secret = "the-stale-worker-secret"
	role := claim.RoleImplementer
	posts := &stalePosts{triggers: map[claim.Token][]string{}}
	var failing atomic.Bool
	failing.Store(true)
	planRead := roleBackends(config.Config{}.BackendFor, nil)
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{
		beforeDecision: posts.note,
		backends: func(ctx context.Context, issue string, role claim.Role) (runtime.Backend, error) {
			if failing.Load() {
				return "", fmt.Errorf("the role %s of the plan of %s: connection refused", role, issue)
			}
			return planRead(ctx, issue, role)
		},
	}, podUpdateRole{role: role, state: supervise.StateIdle, session: true, inPod: true,
		contract: api.DaemonAPIVersion() - 1, secret: secret})
	token := rig.tokens[role]
	handler := api.NewServer("127.0.0.1", 0, api.Options{
		Supervisor: rig.sup, Project: podUpdateProject, DispatchProject: "LEGION", PluginRelaunchable: true,
		NoPluginInstall: func(ctx context.Context, c supervise.Claim) (bool, error) {
			return noPluginInstall(ctx, rig.s.cfg, planRead, c)
		},
		ClaimActivity: rig.st, Log: quietLogger(), RaiseStaleRefresh: rig.s.raiseStaleRefresh,
	}).Handler
	report := func(when string) {
		t.Helper()
		settled := claim.SessionActivity{At: time.Now().UTC().Truncate(time.Microsecond)}
		body, err := json.Marshal(claim.ActivityRequest{ClaimToken: token, SessionID: "ses_" + string(role), Secret: secret, Activity: settled})
		if err != nil {
			t.Fatal(err)
		}
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, httptest.NewRequest(http.MethodPost, "/legion/v1/claims/activity", bytes.NewReader(body)))
		if answer.Code != http.StatusNoContent {
			t.Fatalf("the report that nothing runs, %s = %d %s, want 204", when, answer.Code, answer.Body)
		}
		// Whatever the report raised was posted before its 204, so the mark goes behind it.
		rig.awaitPosted(role)
	}

	report("while the raise's read fails")
	if got := posts.of(token); len(got) != 0 {
		t.Fatalf("the raise over a failed read posted StalePlugin with triggers %v, want nothing posted", got)
	}
	if c := rig.claimOf(role); c.Generation != 1 || len(rig.launchesOf(role)) != 0 {
		t.Fatalf("the claim is at generation %d with %d launches after the raise over a failed read, want generation 1 and none", c.Generation, len(rig.launchesOf(role)))
	}
	lines := loggedLines(t, rig.logs.String(), staleRaiseReadFailed)
	if len(lines) != 1 {
		t.Fatalf("the raise over a failed read wrote %d lines of it, want one; it logged:\n%s", len(lines), rig.logs.String())
	}
	if line := lines[0]; line["level"] != "WARN" || line["claim"] != string(token) || line["trigger"] != "activity" ||
		!strings.Contains(fmt.Sprint(line["error"]), "connection refused") {
		t.Fatalf("the line of the failed read is %v, want a WARN naming %s, the trigger activity and the read's error", line, token)
	}

	ended, end := context.WithCancel(rig.ctx)
	end()
	rig.s.raiseStaleRefresh(ended, token, "activity")
	rig.awaitPosted(role)
	if got := posts.of(token); len(got) != 0 {
		t.Fatalf("a raise whose request had ended posted StalePlugin with triggers %v, want nothing posted", got)
	}
	if n := len(loggedLines(t, rig.logs.String(), staleRaiseReadFailed)); n != 1 {
		t.Fatalf("a raise whose request had ended wrote a line of its failed read: %d lines in all, want the one from before", n)
	}

	failing.Store(false)
	report("once the raise's read succeeds")
	if got := posts.of(token); !slices.Equal(got, []string{"activity"}) {
		t.Fatalf("the raise once its read succeeds posted StalePlugin with triggers %v, want one with the trigger activity", got)
	}
	testwait.Eventually(t, "the relaunch at generation 2", func() bool {
		return rig.claimOf(role).Generation == 2 && len(rig.launchesOf(role)) == 1
	})
}
