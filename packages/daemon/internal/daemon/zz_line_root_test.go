package daemon

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// rootStands says whether a store of TestLineLeave is a root that waits in awaiting_children over a child at work.
func rootStands(stands string) bool { return strings.HasPrefix(stands, "root") }

// rootPauseRuntime gives the daemon of a paused root store the runtime that production runs and that a pause
// needs (pause.Unavailable refuses runtime tmux), as firstMessagePauseRuntime does; its agents stay the rig's.
func rootPauseRuntime(t *testing.T, stands string, cfg *config.Config) {
	if !rootStands(stands) || !strings.HasSuffix(stands, "paused") {
		return
	}
	cfg.Runtime = config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{
		Namespace: "legion", Image: idleRigImage, StorageClass: "standard", IssueVolume: "1Gi",
		Kubeconfig: writeKubeconfig(t, "https://127.0.0.1:1", "test"), Resources: config.DefaultResources(),
		RepositoryCache: config.DefaultRepositoryCache(),
		IdleRelease:     config.IdleReleaseConfig{IdleMinutes: 60, BackstopMinutes: 120},
	}}
	if setting, unavailable := pause.Unavailable(*cfg); unavailable {
		t.Fatalf("the pause configuration of %s is unavailable: %s", stands, setting)
	}
}

// leaveRoot brings a root issue with the default steps to wait in awaiting_children over one child whose first
// agent is in its turn: with no step of its own begun (rootwaits), after its planner passed (rootplanned; the
// planner reports as the real tool sends it, with the head of its report as the commit, or without a head in
// rootplannednohead), or with its planner stopped by the wait (rootplanstopped). A name that ends in paused also
// pauses the project: the child's agent ends its turn with no report, and the pause suspends every agent.
// rootlifted is the shape of OSSV-1393 under OSSV-276: the root waits for a middle issue, the middle issue waits
// for its own child at work, and then a person clears the middle issue's parent in Dispatch while the old daemon
// runs; its event is not relayed, and no issue but the root bears the label legion.
func leaveRoot(t *testing.T, r *ownerStepsRig, name, stands string) (*stepClaimant, string, string) {
	ctx := context.Background()
	kind, paused := strings.CutSuffix(stands, "paused")
	root := r.key
	phaseOf := func(key string) phase.Phase { return r.d.state().Issues[key].Phase }
	waits := func(what string) {
		testwait.WithinPolling(t, 90*time.Second, 100*time.Millisecond, what, func() bool { return phaseOf(root) == phase.AwaitingChildren })
		fmt.Printf("OLD %s the root %s stands in %s: %s\n", name, root, phaseOf(root), what)
	}
	known := func(child string) bool {
		var found bool
		if err := r.st.Pool().QueryRow(ctx, `select exists (select 1 from issues where key = $1)`, child).Scan(&found); err != nil {
			t.Fatal(err)
		}
		return found
	}
	var child, middle string
	releaser := func() *stepClaimant { return r.worker(claim.RoleArchitect) }
	switch kind {
	case "rootwaits":
		child = r.childInBacklog()
		seen := testwait.Holds(45*time.Second, 100*time.Millisecond, func() bool { return known(child) })
		fmt.Printf("OLD %s the old daemon holds the child %s before the root's gate opens: %t\n", name, child, seen)
		opened := r.firstStep()
		fmt.Printf("OLD %s the root's gate opened into %s\n", name, opened)
		if opened == phase.Planning {
			r.worker(claim.RolePlanner)
		}
		waits("the root waits for its child, and no step of its own finished")
	case "rootlifted":
		middle = r.childInBacklog()
		var grand createdIssue
		r.person(http.MethodPost, "/api/v1/issues", map[string]any{"project": r.cfg.Project, "title": "A child of the middle issue", "parent": middle}, http.StatusCreated, &grand)
		r.person(http.MethodPatch, "/api/v1/issues/"+grand.Key, map[string]any{"status": "backlog"}, http.StatusOK, nil)
		child = grand.Key
		opened := r.firstStep()
		fmt.Printf("OLD %s the root's gate opened into %s\n", name, opened)
		if opened == phase.Planning {
			r.worker(claim.RolePlanner)
		}
		waits("the root waits for its child, the middle issue")
		if status, body := r.d.request(http.MethodPost, "/legion/v1/waves/release", api.WaveReleaseRequest{GrantID: r.worker(claim.RoleArchitect).grant(), Issues: []string{middle}}, false); status != http.StatusOK {
			t.Fatalf("release_children of %s = %d %s", middle, status, body)
		}
		r.waitPhaseOf(middle, phase.AwaitingChildren, phase.Planning, phase.Implementing)
		if phaseOf(middle) == phase.Planning {
			r.workerOf(middle, claim.RolePlanner)
		}
		testwait.WithinPolling(t, 90*time.Second, 100*time.Millisecond, "the middle issue to wait for its child", func() bool { return phaseOf(middle) == phase.AwaitingChildren })
		fmt.Printf("OLD %s the middle issue %s stands in %s over its child %s\n", name, middle, phaseOf(middle), child)
		releaser = func() *stepClaimant { return r.workerOf(middle, claim.RoleArchitect) }
	case "rootplanned", "rootplannednohead":
		r.openGate(phase.Planning)
		planner := r.worker(claim.RolePlanner)
		planner.take()
		// The real tool (handoff_complete of the legion tool) sends the summary, the verdict it is given (none for
		// a planner), the report, and the report's head as the commit; a report without a head goes without one.
		req := api.HandoffCompleteRequest{Summary: "The plan keeps the default steps.", Report: `{"head": "` + stepRecordsHead + `", "note": "The plan keeps the default steps."}`,
			Commit: stepRecordsHead}
		if kind == "rootplannednohead" {
			req.Report, req.Commit = `{"note": "The plan keeps the default steps."}`, ""
		}
		status, body := r.complete(planner, req)
		fmt.Printf("OLD %s the planner's report as the real tool sends it: summary %q, verdict %q, commit %q, report %s; answered %d %.300s\n", name, req.Summary, req.Verdict,
			req.Commit, req.Report, status, body)
		if status != http.StatusOK {
			t.Fatalf("the planner's report = %d %s", status, body)
		}
		planner.endTurn()
		r.waitPhase(phase.Implementing)
		r.worker(claim.RoleImplementer)
		child = r.childInBacklog()
		waits("the planner passed, and the root waits for its child in place of its implementer")
	case "rootplanstopped":
		r.openGate(phase.Planning)
		planner := r.worker(claim.RolePlanner)
		planner.take()
		child = r.childInBacklog()
		waits("the wait stopped the planner in its turn")
		time.Sleep(2 * time.Second)
		planner.endTurn()
	default:
		t.Fatalf("no root store %s", stands)
	}
	architect := releaser()
	if status, body := r.d.request(http.MethodPost, "/legion/v1/waves/release", api.WaveReleaseRequest{GrantID: architect.grant(), Issues: []string{child}}, false); status != http.StatusOK {
		t.Fatalf("release_children of %s = %d %s", child, status, body)
	}
	r.waitPhaseOf(child, phase.Implementing, phase.Planning)
	first := claim.RoleImplementer
	if phaseOf(child) == phase.Planning {
		first = claim.RolePlanner
	}
	worker := r.workerOf(child, first)
	worker.take()
	r.workerOf(child, claim.RoleArchitect)
	time.Sleep(3 * time.Second)
	fmt.Printf("OLD %s the child %s stands in %s, its %s is in its turn; the root stands in %s\n", name, child, phaseOf(child), first, phaseOf(root))
	if phaseOf(root) != phase.AwaitingChildren {
		t.Fatalf("the root %s left awaiting_children for %s once its child ran", root, phaseOf(root))
	}
	if middle != "" {
		trees := func() []string {
			rows, err := r.st.Pool().Query(ctx, `select key || ' tree ' || tree || ' parent ' || coalesce(parent, '-') || ' phase ' || phase || ' status ' || status from issues order by key`)
			if err != nil {
				t.Fatal(err)
			}
			lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			return lines
		}
		fmt.Printf("OLD %s TREE before the person's move: %q\n", name, trees())
		status, body := r.dispatchRequest(http.MethodPatch, "/api/v1/issues/"+middle, map[string]any{"parent": nil}, "X-Dispatch-User", "step-records")
		fmt.Printf("OLD %s MOVE a person clears the parent of the middle issue %s in Dispatch, and its event is not relayed: %d %.300s\n", name, middle, status, body)
		if status != http.StatusOK {
			t.Fatalf("the person's move of %s to the top = %d %s", middle, status, body)
		}
		time.Sleep(20 * time.Second)
		for _, key := range []string{root, middle, child} {
			var read struct {
				Key    string   `json:"key"`
				Parent *string  `json:"parent"`
				Labels []string `json:"labels"`
				Status string   `json:"status"`
			}
			if err := r.personRead("/api/v1/issues/"+key, &read); err != nil {
				t.Fatal(err)
			}
			parent := "none"
			if read.Parent != nil {
				parent = *read.Parent
			}
			fmt.Printf("OLD %s DISPATCH %s: parent %s, labels %q, status %s\n", name, key, parent, read.Labels, read.Status)
		}
		fmt.Printf("OLD %s TREE 20 seconds after the person's move: %q\n", name, trees())
	}
	if paused {
		status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/pause", api.OperatorPauseRequest{Reason: "the project stops for the move to the new release"}, true)
		fmt.Printf("OLD %s PAUSE asked: %d %.300s\n", name, status, body)
		if status != http.StatusOK {
			t.Fatalf("the pause = %d %s", status, body)
		}
		time.Sleep(3 * time.Second)
		worker.endTurn()
		states := func(where string) []string {
			rows, err := r.st.Pool().Query(ctx, `select token || ' ' || state || ' process ' || (locator is not null) from claims where `+where+` order by token`)
			if err != nil {
				t.Fatal(err)
			}
			lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			return lines
		}
		if !testwait.Holds(4*time.Minute, 500*time.Millisecond, func() bool { return len(states(`state not in ('suspended', 'retired', 'failed')`)) == 0 }) {
			t.Fatalf("the pause did not stop every agent in four minutes: %q", states("true"))
		}
		fmt.Printf("OLD %s PAUSED: the child's agent ended its turn with no report; the agents are %q\n", name, states("true"))
		time.Sleep(2 * time.Second)
	}
	return worker, child, middle
}
