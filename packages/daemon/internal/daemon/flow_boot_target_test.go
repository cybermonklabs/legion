package daemon

import (
	"context"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// The waiter's tree, approved gate and rank are in place during the first boot, so only the flow
// limit at T 24, limit 1 holds it. Only legion.yaml's target changes before the second boot, and
// that boot's catch-up starts the waiter at T 48, limit 2.
func TestFlowTargetTakesEffectAtBoot(t *testing.T) {
	t.Parallel()
	const project, first, waiting = "FP", "FP-1", "FP-2"
	natsURL := workflowNATS(t)
	clock := newWaveClock()
	cfg := workflowConfig(t, natsURL)
	cfg.Project = project
	file := filepath.Join(t.TempDir(), "legion.yaml")
	writeTarget := func(target int) {
		t.Helper()
		body := fmt.Sprintf(`project: FP
state_dir: %q
postgres_dsn: %q
dispatch_url: http://127.0.0.1:8080
dispatch_token_file: ./dispatch-token
projects:
  FP:
    flow_target_hours:
      %s: %d
gates:
  design: root-issues
github_apps:
  implement:
    app_id: "1"
    private_key: implement-test-key
  review:
    app_id: "2"
    private_key: review-test-key
nats_urls: [%q]
`, cfg.StateDir, cfg.PostgresDSN, liveRepo, target, natsURL)
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	loadTarget := func() map[string]config.Project {
		t.Helper()
		loaded, err := config.Load(file, func(string) string { return "" })
		if err != nil {
			t.Fatalf("load the changed legion.yaml: %v", err)
		}
		return loaded.Projects
	}
	writeTarget(24)
	cfg.Projects = loadTarget()
	r := &flowLive{liveProof: newLiveProofWithConfig(t, cfg, false, true), clock: clock}
	r.boot()
	r.move(1, "todo", 2)
	r.waitSlot(first)
	fixture := loadFlowEnvelopes(t)
	r.publishPull(fixture, "pr-1-opened", true)
	r.publishPull(fixture, "pr-1-closed", true)
	r.move(2, "todo", 2)
	settled(t, r.d, "first boot records "+waiting, func(state api.State) bool {
		return holdsSlot(state, waiting) || state.Issues[waiting].WaitingLine != nil
	})
	artifact := "spec-" + waiting
	if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		token, err := claim.ProjectToken(project)
		if err != nil {
			return err
		}
		if _, err := r.records.OpenTreeLifecycle(ctx, tx, token, waiting, treelifecycle.AuthorityWorkflow); err != nil {
			return err
		}
		return r.records.PutGate(ctx, tx, record.DesignGate{Issue: waiting, ArtifactID: artifact,
			Step: record.DesignStepSpec, LatestVersion: 1, ApprovedVersion: new(1), EverOpened: true})
	}); err != nil {
		t.Fatal(err)
	}
	r.board.approve(artifact, 1, 1)
	seedFixtureRank(t, r.st.Pool(), project, []string{waiting}, nil, nil)
	r.setFlowHolds(true)
	waitingBefore := func(stage string) {
		t.Helper()
		state, _ := settled(t, r.d, stage+" lists "+waiting+" as a first phase", func(state api.State) bool {
			line := state.Issues[waiting].WaitingLine
			return holdsSlot(state, waiting) || line != nil && line.Kind == record.LineFirstPhase.String()
		})
		if holdsSlot(state, waiting) {
			t.Fatalf("%s: got %s admitted, want it waiting at flow limit 1", stage, waiting)
		}
		var flowHeld bool
		if err := r.st.Pool().QueryRow(t.Context(), `select exists(select from flow_held where project=$1 and issue=$2)`,
			project, waiting).Scan(&flowHeld); err != nil || !flowHeld {
			t.Fatalf("%s: got %s's flow hold %v (%v), want the last pass to hold it by flow after its gate, approval and rank", stage, waiting, flowHeld, err)
		}
		wantFlowTargetReading(t, state, liveRepo, 24, 1)
	}
	waitingBefore("first boot")
	writeTarget(48)
	waitingBefore("edited file before restart")
	r.d.stop()
	rebindHeldPorts(t, &r.cfg)
	r.cfg.Projects = loadTarget()
	r.boot()
	var started bool
	var event string
	testwait.Eventually(t, waiting+" finishes boot catch-up", func() bool {
		err := r.st.Pool().QueryRow(t.Context(), `select p.event_id, exists(
			select from flow_runs f where f.project=$1 and f.issue=$2 and f.xmin=p.xmin)
			from processed_events p where p.source=$3 and starts_with(p.event_id,$4)`,
			project, waiting, catchUpSource, catchUpEventID("caught-up:"+waiting+":")).Scan(&event, &started)
		if err == pgx.ErrNoRows {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		return true
	})
	if !started {
		t.Fatalf("boot catch-up %s did not start %s in its transaction", event, waiting)
	}
	state := r.state()
	wantFlowTargetReading(t, state, liveRepo, 48, 2)
}

func TestFlowTargetUnderTheOldNameOutlivesTheRenameAlias(t *testing.T) {
	t.Parallel()
	const project, first, waiting, kept, oldName = "FP", "FP-1", "FP-2", "FP-50", "acme/old-widgets"
	cfg := workflowConfig(t, workflowNATS(t))
	cfg.Project = project
	cfg.Projects = map[string]config.Project{project: {FlowTargetHours: map[string]*big.Rat{oldName: big.NewRat(24, 1)}}}
	renames, err := ghrepo.NewRenames([]ghrepo.Rename{ghrepo.MustRename(oldName, liveRepo)})
	if err != nil {
		t.Fatal(err)
	}
	cfg.RepositoryRenames = renames
	r := &flowLive{liveProof: newLiveProofWithConfig(t, cfg, false, true), clock: newWaveClock()}
	r.boot()
	write := func(what string, change func(ctx context.Context, tx pgx.Tx) error) {
		t.Helper()
		if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if err := testpg.TakeExclusive(ctx, tx); err != nil {
				return err
			}
			return change(ctx, tx)
		}); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	aliases := func() int {
		t.Helper()
		var n int
		if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from flow_repo_renames where project=$1 and old_repo=$2`, project, oldName).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	write("keep a record on the old name and confirm the rename", func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, r.records, record.Issue{Key: kept, Tree: kept, Title: kept, Project: project,
			Repo: oldName, GitHubRepo: oldName, DefaultBranch: "main", Phase: phase.Done, Generation: 1,
			Status: "done", DispatchStatus: "done"}); err != nil {
			return err
		}
		_, err := record.RenameFlowRepository(ctx, tx, project, oldName, liveRepo)
		return err
	})
	if got := aliases(); got != 1 {
		t.Fatalf("after the confirmed rename with %s still on %s: got %d aliases, want 1", kept, oldName, got)
	}
	r.move(1, "todo", 2)
	r.waitSlot(first)
	r.move(2, "todo", 2)
	wantHeld := func(stage string) {
		t.Helper()
		state, _ := settled(t, r.d, stage+" records "+waiting, func(state api.State) bool {
			return holdsSlot(state, waiting) || state.Issues[waiting].WaitingLine != nil
		})
		if holdsSlot(state, waiting) || state.Issues[waiting].WaitingLine == nil {
			t.Fatalf("%s: got %s admitted, want it waiting at flow limit 1 by the target under %s", stage, waiting, oldName)
		}
		wantFlowTargetReading(t, state, liveRepo, 24, 1)
	}
	wantHeld("with the rename's alias")
	write("release the last record on the old name", func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.RenameIssueRepository(ctx, tx, kept, oldName, liveRepo)
		return err
	})
	if got := aliases(); got != 0 {
		t.Fatalf("after %s left %s: got %d aliases, want 0", kept, oldName, got)
	}
	r.setFlowHolds(true)
	wantHeld("after the alias went")
}

func wantFlowTargetReading(t *testing.T, state api.State, repo string, target, limit int) {
	t.Helper()
	flow := state.Admission.Flow
	if flow == nil {
		t.Fatal("state has no flow readings")
	}
	for _, r := range flow.Repositories {
		if r.Repo != repo {
			continue
		}
		if r.TargetHours == nil || *r.TargetHours != fmt.Sprint(target) || r.Limit == nil || *r.Limit != fmt.Sprint(limit) {
			t.Fatalf("%s flow reading: got T=%v and limit=%v, want T=%d and limit=%d", repo,
				flowTargetValue(r.TargetHours), flowTargetValue(r.Limit), target, limit)
		}
		return
	}
	t.Fatalf("%s flow reading: got no repository, want T=%d and limit=%d", repo, target, limit)
}

func flowTargetValue(value *string) string {
	if value == nil {
		return "null"
	}
	return *value
}
