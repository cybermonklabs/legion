package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fleetalert"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

var reachBoot = time.Date(2026, 11, 12, 15, 0, 0, 0, time.UTC)

func TestReachKeeperRefusesMissingGuardInputs(t *testing.T) {
	t.Parallel()
	for _, contract := range []int{0, -1} {
		if k, err := newReachKeeper(reachKeeperOptions{heartbeatContract: contract}); err == nil || k != nil || !strings.Contains(err.Error(), "heartbeatContract") {
			t.Fatalf("heartbeatContract %d: keeper %v, error %v", contract, k, err)
		}
	}
}

type reachRig struct {
	t *testing.T
	k *reachKeeper
	logged *testlog.Buffer
	mu sync.Mutex
	now time.Time
	sessions []notify.ListedSession
	listErr error
	listReads int
	puts map[claim.Token]supervise.Reach
	held map[claim.Token]bool
	committed map[claim.Token]supervise.Claim
	relaunched []supervise.Claim
	relaunch error
}

func newReachRig(t *testing.T, controller bool) *reachRig {
	t.Helper()
	r := &reachRig{t: t, now: reachBoot, logged: &testlog.Buffer{}, puts: map[claim.Token]supervise.Reach{}, held: map[claim.Token]bool{}, committed: map[claim.Token]supervise.Claim{}}
	log := slog.New(slog.NewJSONHandler(r.logged, nil))
	var err error
	r.k, err = newReachKeeper(reachKeeperOptions{
		log: log, project: "legion", boot: reachBoot, daemonController: controller, heartbeatContract: 100,
		now: func() time.Time { r.mu.Lock(); defer r.mu.Unlock(); return r.now },
		list: func(context.Context) ([]notify.ListedSession, error) { r.mu.Lock(); defer r.mu.Unlock(); r.listReads++; return append([]notify.ListedSession(nil), r.sessions...), r.listErr },
		put: func(_ context.Context, token claim.Token, rec supervise.Reach) (bool, error) { r.mu.Lock(); defer r.mu.Unlock(); r.puts[token] = rec; return true, nil },
		operatorHolds: func(token claim.Token) bool { r.mu.Lock(); defer r.mu.Unlock(); return r.held[token] },
		alerts: fleetalert.New(log, "legion"),
		relaunch: func(_ context.Context, c supervise.Claim, at time.Time) (supervise.Claim, error) {
			r.mu.Lock(); defer r.mu.Unlock()
			r.relaunched = append(r.relaunched, c)
			if r.relaunch != nil { return c, r.relaunch }
			c.Generation++
			c.LastRelaunch, c.LastRelaunchGeneration = at, c.Generation
			r.committed[c.Token] = c
			return c, nil
		},
	})
	if err != nil { t.Fatal(err) }
	return r
}

func reachClaim(t *testing.T, tree, issue string, role claim.Role, session string) supervise.Claim {
	t.Helper()
	project, err := claim.ProjectToken("legion")
	if err != nil { t.Fatal(err) }
	token, err := claim.NewToken(project, issue, role)
	if err != nil { t.Fatal(err) }
	return supervise.Claim{Token: token, Project: project, Tree: tree, Issue: issue, Role: role, Generation: 3,
		State: supervise.StateIdle, Session: session, LastReady: reachBoot.Add(-time.Hour), Locator: pluginTestLocator(token), ActivityAt: reachBoot}
}

func settledWorker(t *testing.T) supervise.Claim {
	return reachClaim(t, "LEGION-208", "LEGION-209", claim.RoleImplementer, "ses_implementer")
}

func (r *reachRig) at(d time.Duration) { r.mu.Lock(); defer r.mu.Unlock(); r.now = reachBoot.Add(d) }
func (r *reachRig) listing(seen map[string]time.Duration) {
	r.mu.Lock(); defer r.mu.Unlock()
	r.sessions = nil
	for session, at := range seen {
		last := reachBoot.Add(at)
		state := notify.StateLive
		if r.now.Sub(last) > 5*time.Minute { state = notify.StateUnresponsive }
		r.sessions = append(r.sessions, notify.ListedSession{Session: session, State: state, LastSeen: last})
	}
}
func (r *reachRig) reach(token claim.Token) supervise.Reach { r.mu.Lock(); defer r.mu.Unlock(); return r.puts[token] }
func (r *reachRig) with(c supervise.Claim) supervise.Claim {
	r.mu.Lock(); defer r.mu.Unlock()
	c.Reach = r.puts[c.Token]
	if committed, ok := r.committed[c.Token]; ok { c.LastRelaunch, c.LastRelaunchGeneration = committed.LastRelaunch, committed.LastRelaunchGeneration }
	return c
}
func (r *reachRig) sweep(claims ...supervise.Claim) { r.t.Helper(); r.k.sweep(context.Background(), claims); r.k.wait() }
func (r *reachRig) lines(word string) int { return strings.Count(r.logged.String(), `"case":"`+word+`"`) }
func (r *reachRig) sweepAt(at time.Duration, claims ...supervise.Claim) {
	r.at(at); r.listing(map[string]time.Duration{"non-legion-canary": at}); r.sweep(claims...)
}

func TestAClaimIsMarkedTwentyMinutesAfterItsLastRegistrationCountedFromTheBoot(t *testing.T) {
	t.Parallel()
	r := newReachRig(t, false)
	c := settledWorker(t)
	c.State = supervise.StateWorking
	for _, at := range []time.Duration{19*time.Minute + 59*time.Second, 20*time.Minute} {
		r.sweepAt(at, r.with(c))
		if r.reach(c.Token).Unreachable() { t.Fatalf("marked at %s", at) }
	}
	r.sweepAt(20*time.Minute+time.Second, r.with(c))
	if got := r.reach(c.Token); !got.Unreachable() || !got.Since.Equal(reachBoot) { t.Fatalf("mark %+v", got) }
	if c.State != supervise.StateWorking { t.Fatal("mark changed claim state") }
	if r.listReads != 3 { t.Fatalf("list reads %d, want one per sweep", r.listReads) }
}

func TestTheNewestReachCountInputStartsTheTwentyMinutes(t *testing.T) {
	t.Parallel()
	for _, input := range []string{"registration", "boot", "first-ready", "failed-read-end", "no-live-read"} {
		t.Run(input, func(t *testing.T) {
			r := newReachRig(t, false)
			c := settledWorker(t)
			later := reachBoot.Add(10*time.Minute)
			switch input {
			case "registration": r.k.registrationRead(c.Session, later)
			case "boot": r.k.boot = later
			case "first-ready": c.LastReady = later
			case "failed-read-end":
				r.at(10*time.Minute); r.listErr = errors.New("503 refilling"); r.sweep(c); r.listErr = nil
			case "no-live-read": r.at(10*time.Minute); r.sweep(c)
			}
			r.sweepAt(30*time.Minute, r.with(c))
			if r.reach(c.Token).Unreachable() { t.Fatal("marked at the bound") }
			r.sweepAt(30*time.Minute+time.Second, r.with(c))
			if got := r.reach(c.Token); !got.Unreachable() || !got.Since.Equal(later) { t.Fatalf("mark %+v", got) }
		})
	}
}

func TestAFailedReadOrAnEmptyListLeavesAMarkAsItIs(t *testing.T) {
	t.Parallel()
	for _, failure := range []bool{false, true} {
		t.Run(fmt.Sprint(failure), func(t *testing.T) {
			r := newReachRig(t, false); c := settledWorker(t)
			r.sweepAt(21*time.Minute, c); before := r.reach(c.Token)
			r.at(22*time.Minute); r.sessions = nil
			if failure { r.listErr = errors.New("503 bus unavailable") }
			r.sweep(r.with(c))
			if after := r.reach(c.Token); after != before { t.Fatalf("read changed %+v to %+v", before, after) }
			if len(r.relaunched) != 1 { t.Fatalf("new requests while list cannot authorize them: %d", len(r.relaunched)) }
		})
	}
}

func TestARegistrationEndsTheEpisodeWithoutErasingItsCooldown(t *testing.T) {
	t.Parallel()
	r := newReachRig(t, false); c := settledWorker(t)
	r.sweepAt(21*time.Minute, c)
	r.at(22*time.Minute); r.listing(map[string]time.Duration{c.Session: 22*time.Minute}); r.sweep(r.with(c))
	if got := r.reach(c.Token); got.Unreachable() || got.RelaunchedAt.IsZero() { t.Fatalf("after registration %+v", got) }
	r.sweepAt(43*time.Minute, r.with(c))
	if len(r.relaunched) != 1 || r.lines(fleetalert.ClaimUnreachable.Word) != 1 { t.Fatalf("cooldown lost: %s", r.logged.String()) }
}

func TestTheGuardReasonIsLoggedOnceWhileItsRefusalHolds(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"missing-report", "background", "old-contract", "claude", "unknown-backend"} {
		t.Run(kind, func(t *testing.T) {
			r := newReachRig(t, false); c := settledWorker(t)
			switch kind {
			case "missing-report": c.ActivityAt = time.Time{}
			case "background": c.ActivityBackground = true
			default:
				c.State = supervise.StateWorking; c.LastTurnStart = reachBoot.Add(time.Minute); c.PluginContract = 100
				if kind == "old-contract" { c.PluginContract = 99 }
				if kind == "claude" { c.ProcessBackend = supervise.ProcessBackend{Backend: runtime.BackendClaude, Generation: c.Generation, Incarnation: c.Locator.Incarnation} }
			}
			for _, at := range []time.Duration{21*time.Minute, 22*time.Minute, 80*time.Minute, 81*time.Minute, 82*time.Minute} { r.sweepAt(at, r.with(c)) }
			if n := strings.Count(r.logged.String(), "was refused; it asks again"); n != 1 { t.Fatalf("reason lines %d: %s", n, r.logged.String()) }
			if r.lines(fleetalert.ClaimRelaunchRefused.Word) != 1 || len(r.relaunched) != 0 { t.Fatalf("refusal did not hold: %s", r.logged.String()) }
			r.at(83*time.Minute); r.listing(map[string]time.Duration{c.Session: 83*time.Minute}); r.sweep(r.with(c))
			r.sweepAt(104*time.Minute, r.with(c)); r.sweepAt(105*time.Minute, r.with(c))
			if n := strings.Count(r.logged.String(), "was refused; it asks again"); n != 2 { t.Fatalf("new episode reason lines %d", n) }
		})
	}
}

func TestAnOperatorsSuspensionWritesNoLineOnAnyPath(t *testing.T) {
	t.Parallel()
	r := newReachRig(t, true); c := settledWorker(t); c.ActivityBackground = true
	r.held[c.Token] = true
	for _, at := range []time.Duration{21*time.Minute, 81*time.Minute, 200*time.Minute} { r.sweepAt(at, r.with(c)) }
	if len(r.relaunched) != 0 || strings.Contains(r.logged.String(), fleetalert.Prefix) { t.Fatalf("operator hold: %s", r.logged.String()) }
	if n := strings.Count(r.logged.String(), "an operator's suspension holds"); n != 1 { t.Fatalf("hold lines %d", n) }
}

func TestALateRefusalOfAnEndedEpisodeWritesNoLine(t *testing.T) {
	t.Parallel()
	r := newReachRig(t, false); c := settledWorker(t)
	asked, release := make(chan struct{}), make(chan struct{})
	r.k.relaunch = func(context.Context, supervise.Claim, time.Time) (supervise.Claim, error) { close(asked); <-release; return c, runtime.ErrLauncherNotConnected }
	r.at(21*time.Minute); r.listing(map[string]time.Duration{"canary": 21*time.Minute}); r.k.sweep(context.Background(), []supervise.Claim{c})
	<-asked
	r.at(22*time.Minute); r.listing(map[string]time.Duration{c.Session: 22*time.Minute}); r.k.sweep(context.Background(), []supervise.Claim{r.with(c)})
	close(release); r.k.wait()
	if strings.Contains(r.logged.String(), fleetalert.Prefix) { t.Fatalf("late refusal: %s", r.logged.String()) }
}
