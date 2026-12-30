package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestABootWritesNoStartForALaunchItsOwnRelaunchTakesUp(t *testing.T) {
	t.Parallel()
	ctx := pg.Worker(context.Background(), pg.ClassSupervise)
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	planning := func(key string) record.Issue {
		return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
			Tree: key, Title: key, Phase: phase.Planning, Generation: 1, Status: "in_progress", HandedOver: true, Rank: key}
	}
	unfinished, stopped := "LEGION-1", "LEGION-2"
	relaunched := mustClaimToken(t, unfinished, claim.RolePlanner)
	seedWorkflowTreeIn(t, st, "legion", planning(unfinished), supervise.Claim{
		Token: relaunched, Project: "legion", Tree: unfinished, Issue: unfinished, Role: claim.RolePlanner, Generation: 1,
		State: supervise.StateLaunching, PluginContract: api.DaemonAPIVersion(),
		BootTokenHash: supervise.HashBootToken("the previous daemon's launch"), ServingGeneration: 1,
	})
	seedWorkflowTreeIn(t, st, "legion", planning(stopped), supervise.Claim{
		Token: mustClaimToken(t, stopped, claim.RolePlanner), Project: "legion", Tree: stopped, Issue: stopped, Role: claim.RolePlanner,
		Generation: 1, State: supervise.StateQueued, PluginContract: api.DaemonAPIVersion(), Session: "ses_stopped",
	})

	sup := newSupervisor(ctx, st, "legion", "LEGION", t.TempDir(), quietLogger())
	sup.deps = supervise.Deps{
		Runtime: fake.NewRuntime(), Conns: fake.NewConns(), Store: st, Specs: outboxSpecs{}, Clock: &hourClock{}, Log: quietLogger(),
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: api.DaemonAPIVersion(),
		RefreshGate:    supervise.NewRefreshGate(0),
		Worker:         func(ctx context.Context) context.Context { return pg.Worker(ctx, pg.ClassSupervise) },
	}
	t.Cleanup(sup.stop)
	stored, err := sup.LiveClaims(ctx)
	if err != nil {
		t.Fatalf("read the live claims: %v", err)
	}
	restored, err := sup.restore(ctx, stored)
	if err != nil || len(restored) != 1 || restored[0] != relaunched {
		t.Fatalf("restore = %v, %v; want the planner's launch of %s restored as unfinished", restored, err, unfinished)
	}
	machine, _ := sup.Machine(relaunched)
	s := &supervision{log: quietLogger(), supervisor: sup}
	if outcome := s.releaseUnfinishedClaim(ctx, relaunched, machine); outcome != releaseQueued {
		t.Fatalf("the boot's release of the unfinished launch ended %v, want it released to queued for the boot's relaunch", outcome)
	}
	if state, _ := storedState(t, pool, relaunched); state != string(supervise.StateQueued) {
		t.Fatalf("the store holds the released claim %s, want it queued as the boot's fact reads it before the relaunch", state)
	}

	w := &workflowRuntime{}
	w.outboxWake.Store(&outbox{supervisor: sup})
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, BootRelaunches: w.bootRelaunches}, quietLogger(), workflowtest.Core)
	if _, err := intake.ApplyFact(ctx, pool, "daemon", "boot:LEGION:2", intake.DaemonBooted{Boot: 2}, engine); err != nil {
		t.Fatalf("apply the boot: %v", err)
	}

	if got := deliverableStarts(t, pool, unfinished); got != 0 {
		t.Errorf("the boot wrote %d start rows for the planner of %s, whose launch its own relaunch takes up; want none", got, unfinished)
	}
	if got := deliverableStarts(t, pool, stopped); got != 1 {
		t.Errorf("the boot wrote %d start rows for the planner of %s, which a stop left queued; want the one start of its phase", got, stopped)
	}
}

func storedState(t *testing.T, pool *store.Pool, token claim.Token) (string, string) {
	t.Helper()
	var state, session string
	if err := pool.QueryRow(context.Background(), `select state, session from claims where token = $1`, string(token)).Scan(&state, &session); err != nil {
		t.Fatalf("read the stored claim %s: %v", token, err)
	}
	return state, session
}

func init() {
	if !slices.Contains(os.Args, "-test.run=TestPairs") {
		return
	}
	must := func(err error) {
		if err != nil {
			fmt.Println("PAIRS BROKEN", err)
			os.Exit(3)
		}
	}
	here, err := os.Getwd()
	must(err)
	root := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(here))))
	raw, err := os.ReadFile("testdata/ab/map.json")
	must(err)
	replaced := map[string]map[string]string{}
	must(json.Unmarshal(raw, &replaced))
	work, err := os.MkdirTemp("", "pairs")
	must(err)
	for _, side := range []string{"M", "S", "V"} {
		overlay := map[string]string{}
		for path, by := range replaced[side] {
			if by != "" {
				by = filepath.Join(root, by)
			}
			overlay[filepath.Join(root, path)] = by
		}
		body, err := json.Marshal(map[string]any{"Replace": overlay})
		must(err)
		must(os.WriteFile(filepath.Join(work, side+".json"), body, 0o600))
		began := time.Now()
		build := exec.Command("go", "test", "-c", "-overlay", filepath.Join(work, side+".json"), "-o", filepath.Join(work, side+".test"), ".")
		build.Stdout, build.Stderr = os.Stdout, os.Stdout
		must(build.Run())
		fmt.Println("PAIRS BUILT", side, time.Since(began).Round(time.Second))
	}
	const name = "TestARoleMessageThePauseHeldForARoleItStoppedSurvivesASecondPauseWhoseStopItsResumeCancels"
	sides := []string{"M", "S", "V"}
	for round := range 15 {
		for i := range sides {
			side := sides[(round+i)%len(sides)]
			began := time.Now()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			fmt.Printf("\nPAIRS RUN %s %d\n", side, round)
			child := exec.CommandContext(ctx, filepath.Join(work, side+".test"), "-test.run=^"+name+"$", "-test.v", "-test.count=1", "-test.timeout=75s", "-test.paniconexit0")
			child.Stdout, child.Stderr = os.Stdout, os.Stdout
			child.WaitDelay = 10 * time.Second
			err := child.Run()
			cancel()
			verdict := "PASS"
			if err != nil {
				verdict = "FAIL"
			}
			fmt.Printf("\nPAIRS %s %s %d %s\n", verdict, side, round, time.Since(began).Round(100*time.Millisecond))
		}
	}
	fmt.Println("PAIRS DONE")
	os.Exit(0)
}
