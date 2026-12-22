//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const composedTreesWait = 30 * time.Second

func TestComposedAppliesOfTwoTreesOfOneProjectOverlapLive(t *testing.T) {
	// Not parallel: a live proof on the one NATS server LEGION_E2E_NATS_URL names, and it reads and
	// resets the process's own minute reading (treelock.Minute), which a test beside it would move.
	fixtureenv.Live(t)
	natsURL := os.Getenv(liveNATSURLEnv)
	if natsURL == "" {
		t.Skipf("%s is unset; scripts/e2e/composed-trees.sh starts the broker", liveNATSURLEnv)
	}
	evidence := t.TempDir()
	if log := os.Getenv(liveDaemonLogEnv); log != "" {
		evidence = filepath.Dir(log)
	}
	for _, name := range []string{"same-tree", "overlap"} {
		t.Run(name, func(t *testing.T) {
			fmt.Printf("== %s\n", name)
			verdict := "judged nothing"
			defer func() {
				if verdict == "" {
					fmt.Printf("ok %s\n", name)
				} else {
					fmt.Printf("FAIL %s: %s\n", name, verdict)
				}
			}()
			trace := &composedTreesTrace{backends: make(map[string]*composedTreesBackend, 2)}
			r, root, other, child := newComposedTreesRig(t, natsURL, filepath.Join(evidence, name), trace)
			sameTree := name == "same-tree"
			if sameTree {
				other = child
			}
			if err := runComposedTrees(t, r, root, other, sameTree, trace); err != nil {
				verdict = err.Error()
				t.Error(err)
				return
			}
			verdict = ""
		})
	}
}

func newComposedTreesRig(t *testing.T, natsURL, evidence string, trace *composedTreesTrace) (*stepRecordsRig, *stepClaimant, *stepClaimant, *stepClaimant) {
	t.Helper()
	if err := os.MkdirAll(evidence, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(liveDaemonLogEnv, filepath.Join(evidence, "daemon.log"))
	testnats.Empty(t, natsURL)
	dispatch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, log: evidenceFile(t, filepath.Join(evidence, "dispatch.log"))})
	r := newStepRecordsRigWith(t, newLiveProofWith(t, natsURL, false, true), dispatch, 2, seedComposedTreesParentPlan,
		func(r *stepRecordsRig) {
			r.tune = func(o *overrides) { o.storeTracer = trace }
		})
	a, b := r.issues[0].key, r.issues[1].key
	var child createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{
		"project": r.cfg.Project, "parent": a, "title": "Publish the calibration chart",
	}, http.StatusCreated, &child)
	r.person(http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{
		"status": "todo", "labels": []string{"legion"},
	}, http.StatusOK, &child)

	planners := make([]*stepClaimant, 0, 3)
	for _, subject := range []struct{ issue, tree string }{{a, a}, {b, b}, {child.Key, a}} {
		r.waitPhaseOf(subject.issue, phase.Planning)
		worker := r.workerOf(subject.issue, claim.RolePlanner)
		if worker.tree != subject.tree {
			t.Fatalf("planner of %s is in tree %s, want %s", subject.issue, worker.tree, subject.tree)
		}
		worker.take()
		planners = append(planners, worker)
	}
	r.note("project %s at Dispatch %s: A=%s and B=%s are roots; C=%s runs in A's tree", r.cfg.Project, dispatch.base, a, b, child.Key)
	return r, planners[0], planners[1], planners[2]
}

// An open child stops a one-task parent's work. A plan with a second task that needs the first
// keeps the parent's planner and its next step eligible while the child's planner runs.
func seedComposedTreesParentPlan(r *stepRecordsRig) {
	t := r.t
	t.Helper()
	issue := r.issues[0].key
	planText := fmt.Sprintf("# Plan\n\n:::plan_task{#build}\nBuild the calibration report.\n:::\n\n"+
		":::plan_task{#ship needs=\"dispatch://%s/artifact/plan-md#b-build\"}\nShip the report.\n:::\n", issue)
	owner := &ownerStepsRig{stepRecordsRig: r}
	artifact := owner.documentOf(issue, "plan.md", planText)
	version := record.PlanVersion{Issue: issue, Generation: 1, Version: 1, ArtifactID: artifact, Source: record.PlanSourceOwner,
		GivenBy: r.tokenOf(issue, claim.RoleArchitect), GivenAt: time.Now().UTC()}
	tasks := []record.PlanTask{
		{Issue: issue, Generation: 1, Task: "build", PlanVersion: 1, BlockText: "Build the calibration report.", StepsByDefault: true, State: record.TaskWaiting},
		{Issue: issue, Generation: 1, Task: "ship", PlanVersion: 1, BlockText: "Ship the report.", Needs: []string{"build"}, Merges: true, StepsByDefault: true, State: record.TaskWaiting},
	}
	var steps []record.PlanStep
	for _, task := range tasks {
		for _, step := range record.TodaysSteps {
			step.Issue, step.Generation, step.Task = issue, 1, task.Task
			steps = append(steps, step)
		}
	}
	if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPlan(ctx, tx, version, tasks, record.NameAgents(nil, nil, nil, steps))
	}); err != nil {
		t.Fatalf("seed the parent's two-task plan: %v", err)
	}
}

func runComposedTrees(t *testing.T, r *stepRecordsRig, a, other *stepClaimant, sameTree bool, trace *composedTreesTrace) error {
	t.Helper()
	observer := r.st.Pool()
	reqA, reqOther := composedTreesReport(a), composedTreesReport(other)
	for _, c := range []*stepClaimant{a, other} {
		if got := composedTreesRead(t, t.Context(), observer, c.issue); got != (composedTreesRows{}) {
			t.Fatalf("before %s's planner completed: %s, want no receipts or implementer starts", c.issue, got)
		}
	}
	var phases int
	if err := observer.QueryRow(t.Context(), `select count(*) from phases where issue = $1 and role = 'planner'`, a.issue).Scan(&phases); err != nil || phases != 1 {
		t.Fatalf("planner phase rows of %s = %d, %v; want one row to hold", a.issue, phases, err)
	}
	// The phase upsert in workflowcore.Save runs after the runner took the composition locks.
	// The route's earlier reads of the phase row do not take a lock.
	hold := holdLock(t, observer.Config(), "the planner's phase row of "+a.issue,
		`select 1 from phases where issue = $1 and role = 'planner' for update`, a.issue)
	defer func() { _ = hold.tx.Rollback(context.Background()) }()
	treelock.Minute(time.Now())
	r.note("send the planner's completion of %s with its phase row held by backend %d", a.issue, hold.pid)
	ctx, cancel := context.WithTimeout(t.Context(), 3*composedTreesWait)
	defer cancel()
	trace.watchHandoff(a.issue)
	doneA := postComposedTreesReport(t, ctx, r.d, reqA)
	var held *composedTreesBackend
	var phaseWait composedTreesLockWait
	var early string
	if !testwait.Holds(composedTreesWait, testwait.Poll, func() bool {
		select {
		case early = <-doneA:
			return true
		default:
		}
		held = trace.backend(a.issue)
		phaseWait = held.waitsOn(t, ctx, observer, hold.pid, a.issue)
		return strings.HasPrefix(phaseWait.query, "insert into phases ")
	}) || early != "" {
		r.note("no phase upsert of %s waited on backend %d within %s; completion answer: %s", a.issue, hold.pid, composedTreesWait, early)
		return fmt.Errorf("judged nothing")
	}
	r.note("%s's apply waits on the driver's row lock: %s", a.issue, phaseWait.description)
	r.note("send the planner's completion of %s in tree %s while %s is held", other.issue, other.tree, a.issue)
	trace.watchHandoff(other.issue)
	doneOther := postComposedTreesReport(t, ctx, r.d, reqOther)

	var rows composedTreesRows
	var wait composedTreesLockWait
	var second *composedTreesBackend
	answered := ""
	seen := testwait.Holds(composedTreesWait, testwait.Poll, func() bool {
		select {
		case answered = <-doneOther:
			doneOther = nil
		default:
		}
		rows = composedTreesRead(t, ctx, observer, other.issue)
		second = trace.backend(other.issue)
		if rows == composedTreesOnce || doneOther == nil {
			return true
		}
		wait = second.waitsOn(t, ctx, observer, held.pid, a.issue)
		return wait.description != ""
	})
	peak := treelock.Minute(time.Now()).ComposedPeak
	stillHeld := held.waitsOn(t, ctx, observer, hold.pid, a.issue).query == phaseWait.query
	beforeRelease := composedTreesRead(t, ctx, observer, a.issue)
	var otherPID int
	if second != nil {
		otherPID = second.pid
	}
	r.note("while %s (backend %d) was held: ComposedPeak=%d; %s: %s; %s (backend %d): %s; wait: %q",
		a.issue, held.pid, peak, a.issue, beforeRelease, other.issue, otherPID, rows, wait.description)
	hold.commit(t)
	if answered == "" {
		answered = awaitComposedTreesReport(ctx, doneOther)
	}
	answerA := awaitComposedTreesReport(ctx, doneA)
	finalA := composedTreesRead(t, t.Context(), observer, a.issue)
	finalOther := composedTreesRead(t, t.Context(), observer, other.issue)
	r.note("after release: %s: %s (%s); %s: %s (%s)", a.issue, finalA, answerA, other.issue, finalOther, answered)
	if !seen || otherPID == 0 || (rows == (composedTreesRows{}) && wait.description == "") || peak == 0 || !stillHeld {
		return fmt.Errorf("judged nothing")
	}
	if answerA != "200 OK" || answered != "200 OK" || finalA != composedTreesOnce || finalOther != composedTreesOnce {
		return fmt.Errorf("after release, want HTTP 200 and one receipt and one start per completion; see the readings above")
	}
	a.endTurn()
	other.endTurn()
	if beforeRelease != (composedTreesRows{}) {
		return fmt.Errorf("the held apply was visible before release: %s", beforeRelease)
	}
	if sameTree {
		if rows != (composedTreesRows{}) || peak != 1 || !wait.treeKey {
			return fmt.Errorf("want %s waiting on %s's tree key with nothing committed and ComposedPeak=1; got %s, wait %q, ComposedPeak=%d", other.issue, a.issue, rows, wait.description, peak)
		}
	} else if rows != composedTreesOnce || peak != 2 {
		return fmt.Errorf("want %s committed while %s is held and ComposedPeak=2; got %s, wait %q, ComposedPeak=%d", other.issue, a.issue, rows, wait.description, peak)
	}
	return nil
}

func composedTreesReport(c *stepClaimant) api.HandoffCompleteRequest {
	return api.HandoffCompleteRequest{GrantID: c.grant(), Summary: "planned", Report: handoffReport(c.issue, c.session, "plan")}
}

func postComposedTreesReport(t *testing.T, ctx context.Context, d *daemon, body api.HandoffCompleteRequest) <-chan string {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.base+"/legion/v1/handoff/complete", bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan string, 1)
	go func() {
		res, err := d.client.Do(req)
		if err != nil {
			done <- err.Error()
			return
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		switch {
		case err != nil:
			done <- err.Error()
		case res.StatusCode == http.StatusOK:
			done <- res.Status
		default:
			done <- fmt.Sprintf("%s: %s", res.Status, body)
		}
	}()
	return done
}

func awaitComposedTreesReport(ctx context.Context, done <-chan string) string {
	select {
	case answer := <-done:
		return answer
	case <-ctx.Done():
		return ctx.Err().Error()
	}
}

type composedTreesRows struct{ intake, core, starts int }

var composedTreesOnce = composedTreesRows{intake: 1, core: 1, starts: 1}

func (r composedTreesRows) String() string {
	return fmt.Sprintf("processed_events=%d core_events=%d implementer starts=%d", r.intake, r.core, r.starts)
}

func composedTreesRead(t *testing.T, ctx context.Context, pool *store.Pool, issue string) composedTreesRows {
	t.Helper()
	var rows composedTreesRows
	// Each fixture sends just the first planner completion of each issue. The prefix avoids
	// duplicating the route's composition of the receipt key from its task and run position.
	if err := pool.QueryRow(ctx, `select
		(select count(*) from processed_events where source = 'api' and starts_with(event_id, 'handoff:' || $1 || ':')),
		(select count(*) from core_events where core = $2 and subject = $1 and starts_with(key, 'handoff:')),
		(select count(*) from step_starts where issue = $1 and generation = 1 and kind = 'step' and place = 2 and role = 'implementer' and entry > 0)`,
		issue, workflowcore.Name).Scan(&rows.intake, &rows.core, &rows.starts); err != nil {
		t.Fatalf("read the committed completion receipts and next start of %s: %v", issue, err)
	}
	return rows
}

type composedTreesTrace struct {
	mu       sync.Mutex
	backends map[string]*composedTreesBackend
}

type composedTreesBackend struct {
	pid   int
	ended atomic.Bool
}

func (c *composedTreesTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	switch {
	case strings.HasPrefix(data.SQL, "select roots, projects from legion_take_trees(") &&
		pg.ClassOf(ctx) == pg.ClassFacts && ctx.Value(http.ServerContextKey) != nil && len(data.Args) >= 2:
		// ScopeOf names the completion's subject in the required issues. The other trees
		// the fact has to read are resolved into separate arguments. The fixture sends
		// only one HTTP fact on each of these issues during the proof.
		if issues, ok := data.Args[1].([]string); ok && len(issues) == 1 {
			c.mu.Lock()
			if _, watching := c.backends[issues[0]]; watching {
				c.backends[issues[0]] = &composedTreesBackend{pid: int(conn.PgConn().PID())}
			}
			c.mu.Unlock()
		}
	case data.SQL == "commit" || data.SQL == "rollback":
		// A later borrower of this connection can wait, but it cannot prove this handoff waited.
		pid := int(conn.PgConn().PID())
		c.mu.Lock()
		for _, backend := range c.backends {
			if backend != nil && backend.pid == pid {
				backend.ended.Store(true)
			}
		}
		c.mu.Unlock()
	}
	return ctx
}

func (*composedTreesTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *composedTreesTrace) watchHandoff(issue string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.backends[issue] = nil
}

func (c *composedTreesTrace) backend(issue string) *composedTreesBackend {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.backends[issue]
}

func (b *composedTreesBackend) waitsOn(t *testing.T, ctx context.Context, pool *store.Pool, holder int, tree string) composedTreesLockWait {
	t.Helper()
	if b == nil || b.ended.Load() {
		return composedTreesLockWait{}
	}
	wait := composedTreesWaitsOn(t, ctx, pool, holder, b.pid, tree)
	if b.ended.Load() {
		return composedTreesLockWait{}
	}
	return wait
}
