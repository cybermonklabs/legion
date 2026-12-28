package daemon

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const slotGivenLaunchBound = 10 * time.Second

type gateChecks struct {
	mu      sync.Mutex
	checks  map[claim.Token]int
	refused map[claim.Token]time.Time
}

func (g *gateChecks) took(token claim.Token, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.checks[token]++
	if _, seen := g.refused[token]; !seen && errors.Is(err, supervise.ErrLaunchWaits) {
		g.refused[token] = time.Now()
	}
}

func (g *gateChecks) of(token claim.Token) (int, time.Time, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	at, refused := g.refused[token]
	return g.checks[token], at, refused
}

func TestASlotGrantLaunchesAtOnceTheArchitectTheGateMadeWait(t *testing.T) {
	t.Parallel()
	r := newLiveProofOn(t, workflowNATS(t))
	r.cfg.AdmissionCap = 1
	r.cfg.Gates.Design = config.DesignGateOff.Steps()
	holder, granted, waiting := r.cfg.Project+"-1", r.cfg.Project+"-2", r.cfg.Project+"-3"
	architect := func(key string) claim.Token {
		token, err := claim.NewToken(r.project, key, claim.RoleArchitect)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	ctx := context.Background()
	root := func(key, rank string) record.Issue {
		return record.Issue{Key: key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: key, Project: r.cfg.Project,
			Title: key, Phase: phase.Admitted, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: rank,
			LastDispatchSeq: 1, HandedOver: true}
	}
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, r.records, root(holder, "A0"), phase.Planning); err != nil {
			return err
		}
		if err := r.records.PutSlot(ctx, tx, record.Slot{Issue: holder, Index: 0, AdmittedAt: time.Now().UTC()}); err != nil {
			return err
		}
		for _, issue := range []record.Issue{root(granted, "A1"), root(waiting, "A2")} {
			if err := recordtest.WriteIssue(ctx, tx, r.records, issue); err != nil {
				return err
			}
		}
		for _, key := range []string{holder, granted, waiting} {
			if err := r.records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: key, Project: r.cfg.Project, Seq: 1,
				Status: record.Carry("in_progress"), Parent: record.Carry(""), Blockers: record.Carry[[]string](nil)}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the three roots: %v", err)
	}
	for _, key := range []string{holder, granted, waiting} {
		r.board.show(key, "in_progress")
		if _, err := r.st.OpenTreeLifecycle(ctx, r.project, key, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the lifecycle of %s: %v", key, err)
		}
	}
	for _, key := range []string{granted, waiting} {
		if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
			Token: architect(key), Project: r.project, Tree: key, Issue: key, Role: claim.RoleArchitect,
			Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
		}); err != nil {
			t.Fatalf("record the architect's unfinished launch on %s: %v", key, err)
		}
		writePrompt(t, r.cfg, architect(key))
	}

	rt := fake.NewRuntime()
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = admissionIssuesGitHub(t)
	gate := &gateChecks{checks: map[claim.Token]int{}, refused: map[claim.Token]time.Time{}}
	o.bootSupervisor = func(s *supervisor) {
		check := s.deps.CheckProcessStart
		if check == nil {
			t.Error("the daemon wired no process-start check for its architects")
			return
		}
		s.deps.CheckProcessStart = func(ctx context.Context, c supervise.Claim) error {
			err := check(ctx, c)
			gate.took(c.Token, err)
			return err
		}
	}
	apply := make(chan func(context.Context, string, string, intake.Fact) (intake.Result, error), 1)
	o.supervising = func(_ *supervisor, fact func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		apply <- fact
	}
	r.d = startDaemonLogging(t, r.cfg, o, r.log())
	pay := testwait.Receive(t, "the daemon's fact writer", apply)

	launches := func(token claim.Token) int {
		n := 0
		for _, call := range rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
				n++
			}
		}
		return n
	}
	testwait.Eventually(t, "the gate's refusal of both boot relaunches, whose issues hold no slot under the cap the holder fills", func() bool {
		_, _, grantedRefused := gate.of(architect(granted))
		_, _, waitingRefused := gate.of(architect(waiting))
		return grantedRefused && waitingRefused
	})
	if n := launches(architect(granted)) + launches(architect(waiting)); n != 0 {
		t.Fatalf("the refused architects were launched %d times before any slot was free, want none: the case proves nothing", n)
	}
	_, waitingRefusedAt, _ := gate.of(architect(waiting))

	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.NewStore().MarkStopped(ctx, tx, []string{holder}, holder)
		return err
	}); err != nil {
		t.Fatalf("record the stop of %s: %v", holder, err)
	}
	if _, err := pay(ctx, "controller", "test-stop-holder", intake.ControllerTick{}); err != nil {
		t.Fatalf("pay the stop of %s through admission: %v", holder, err)
	}
	holds := func(key string) bool {
		held, err := store.ReadOnly(ctx, r.st.Pool(), "read the slot", func(ctx context.Context, tx pgx.Tx) (bool, error) {
			var held bool
			err := tx.QueryRow(ctx, `select exists (select 1 from slots where issue = $1)`, key).Scan(&held)
			return held, err
		})
		return err == nil && held
	}
	testwait.Eventually(t, "the freed slot given to "+granted, func() bool { return holds(granted) })
	slotted := time.Now()

	for launches(architect(granted)) == 0 {
		if waited := time.Since(slotted); waited > slotGivenLaunchBound {
			t.Fatalf("%s's architect, which the gate made wait for a slot, was not launched within %s of its issue's slot; want it launched at once, not at its relaunch timer %s after the refusal",
				granted, slotGivenLaunchBound, r.cfg.ProbeInterval)
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(liveSettle)
	if n := launches(architect(granted)); n != 1 {
		t.Fatalf("%s's architect was launched %d times after its issue's slot, want exactly one", granted, n)
	}
	if holds(waiting) {
		t.Fatalf("%s took a slot under a cap of %d the grant to %s filled: the case proves nothing", waiting, r.cfg.AdmissionCap, granted)
	}
	if time.Since(waitingRefusedAt) >= r.cfg.ProbeInterval {
		t.Fatalf("%s since %s's refusal reached its relaunch timer %s: the case cannot tell a release from the timer", time.Since(waitingRefusedAt), waiting, r.cfg.ProbeInterval)
	}
	if checks, _, _ := gate.of(architect(waiting)); checks != 1 || launches(architect(waiting)) != 0 {
		t.Fatalf("%s's architect, whose issue took no slot, was checked at the gate %d times and launched %d times; want only its boot relaunch's check and no launch before its relaunch timer",
			waiting, checks, launches(architect(waiting)))
	}
}
