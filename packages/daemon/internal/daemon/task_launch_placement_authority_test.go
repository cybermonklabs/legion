package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestTaskLaunchKeepsPlacementOnlyInDispatch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.Specs = custodyPlacementSpecs{}
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "review", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	const repo = "acme/widgets"
	const head = "afc27ea4919b09d87d4eded8c9fd40ff2636f666"
	client := &custodyPlacementClient{taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
	definition := dispatch.WorkflowTask{ID: "review", Role: "reviewer", Repository: repo, PullRequest: 41}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		PullRequests: []dispatch.WorkflowPull{{Repository: repo, Number: 41, Head: head}},
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "review", TeamRun: take.TeamRun,
			Definition: definition, Current: true}},
	}
	slot := dispatch.WorkflowTaskSlot{Key: "review", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	calls := r.rt.CallsOf("Spawn")
	if len(calls) != 1 || calls[0].Spec.ReviewHead != head {
		t.Fatalf("runtime launches = %+v, want exactly one using Dispatch's confirmed revision %s", calls, head)
	}
	var localPlacement bool
	var generation uint64
	if err := st.Pool().QueryRow(ctx, `select to_jsonb(l) ? 'placement', process_generation from task_agent_launches l
		where issue = $1 and task_key = 'review' and attempt = $2::uuid and launch = 1`, custodyTestIssue, custodyTestAttempt).
		Scan(&localPlacement, &generation); err != nil {
		t.Fatal(err)
	}
	if generation == 0 || localPlacement {
		t.Fatalf("local custody has process generation %d and placement column %t, want a process generation with placement kept in Dispatch", generation, localPlacement)
	}
}

func TestNativeTaskLaunchUsesSeparateWorkingCopies(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	const repo, writer, dirty = "acme/widgets", "shared-writer", "unsaved issue edit\n"
	layout := fixturegit.NewIssueLayout(t, claim.IssueBranch(custodyTestIssue), strings.ToLower(custodyTestIssue))
	headA := layout.Push(layout.Commit("main", map[string]string{"a.txt": "A\n"}, "start A"), "source-a")
	headB := layout.Push(layout.Commit("main", map[string]string{"b.txt": "B\n"}, "start B"), "source-b")
	layout.Do(layout.Clone, "git", "fetch", "--quiet", "origin")
	layout.Do(layout.Issue, "git", "switch", "-c", "operator-branch")
	layout.Do(layout.Issue, "git", "commit", "--allow-empty", "-m", "Unpushed issue work")
	sharedHead := layout.Do(layout.Issue, "git", "rev-parse", "HEAD")
	if headA == headB || headA == sharedHead || headB == sharedHead {
		t.Fatalf("fixture needs three distinct Git heads: A=%s B=%s shared=%s", headA, headB, sharedHead)
	}
	if err := os.WriteFile(filepath.Join(layout.Issue, "base.txt"), []byte(dirty), 0o600); err != nil {
		t.Fatal(err)
	}
	processes := nativeTaskPlacementTmux(t, st, r, layout, writer, "isolated-a")
	stateDir := filepath.Join(layout.Root, "state")
	composer, err := prompts.New(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	r.sup.store, r.sup.deps.Store, r.sup.deps.Runtime = st, st, processes
	r.sup.deps.Specs = specs{stateDir: stateDir, project: r.project, runtimeName: "tmux", hostWorkspaces: true, prompts: composer,
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: ghrepo.MustParse(repo), DefaultBranch: "main"}, nil
		}}
	client := &nativeTaskPlacementClient{placements: make(map[string]report.Placement)}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project,
		outbox: &outbox{supervisor: r.sup}, log: quietLogger()}
	worktree := "worktree"
	stage := func(key string, role claim.Role, choice *string, revision string) (dispatch.WorkflowSnapshot, dispatch.WorkflowTaskSlot) {
		t.Helper()
		take, err := st.ReserveTaskTake(ctx, custodyTestIssue, key, 5)
		if err != nil {
			t.Fatal(err)
		}
		attemptID := fmt.Sprintf("00000000-0000-4000-8000-%012d", len(client.placements)+1)
		if err := st.RecordTaskTake(ctx, take, attemptID); err != nil {
			t.Fatal(err)
		}
		place := report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: repo, Revision: revision}
		if choice != nil {
			place.Workspace, place.PlaceKey = *choice, custodyTestIssue+"/"+key
		}
		client.placements[attemptID] = place
		attempt := dispatch.WorkflowAttempt{ID: attemptID, TaskKey: key, TeamRun: take.TeamRun, Current: true,
			Definition: dispatch.WorkflowTask{ID: key, Agent: key, Role: string(role), Repository: repo, Workspace: choice}}
		snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
			Attempts: []dispatch.WorkflowAttempt{attempt}}
		slot := dispatch.WorkflowTaskSlot{Key: key, TeamRun: take.TeamRun, Attempt: attemptID, LaunchReady: true, ReadinessRevision: 6}
		return snapshot, slot
	}
	type stagedTask struct {
		snapshot dispatch.WorkflowSnapshot
		slot     dispatch.WorkflowTaskSlot
	}
	prestaged := make(map[string]stagedTask)
	start := func(key string, role claim.Role, choice *string, revision string) (claim.Token, *runtime.Locator) {
		t.Helper()
		staged, found := prestaged[key]
		if !found {
			staged.snapshot, staged.slot = stage(key, role, choice, revision)
		}
		snapshot, slot := staged.snapshot, staged.slot
		if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
			t.Fatalf("start task %s: %v", key, err)
		}
		launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, key, slot.Attempt)
		if err != nil || !found {
			t.Fatalf("read native launch of %s: found=%t err=%v", key, found, err)
		}
		m, unpin, found, err := r.sup.MachineOf(ctx, launch.Claim)
		if err != nil || !found {
			t.Fatalf("read native claim of %s: found=%t err=%v", key, found, err)
		}
		defer unpin()
		return launch.Claim, m.Claim().Locator
	}
	type receipt struct{ dir, head string }
	startedProcesses := make(map[string]runtime.Locator)
	readMarkers := make(map[string][2]string)
	receipts := make(map[string]receipt)
	workerPIDs := make(map[string]int)
	readStart := func(key string, role claim.Role, choice *string, revision string) receipt {
		t.Helper()
		token, loc := start(key, role, choice, revision)
		if loc == nil || loc.Tmux == nil {
			t.Fatalf("task %s has no tmux process: %+v", key, loc)
		}
		startedProcesses[key] = *loc
		var started receipt
		testwait.WithinPolling(t, testwait.DefaultSpan, testwait.Poll, "process "+key+" to record its checkout", func() bool {
			raw, err := os.ReadFile(filepath.Join(layout.Root, string(token)+".started"))
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			parts := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
			if len(parts) != 4 || !strings.HasSuffix(string(raw), "\n") || parts[0] == "" || parts[1] == "" {
				return false
			}
			started = receipt{dir: parts[0], head: parts[1]}
			readMarkers[key] = [2]string{parts[2], parts[3]}
			return true
		})
		pid, args := placementWorkerOf(t, layout.Root, token)
		chain := processAncestry(pid)
		cwd, cwdErr := os.Readlink(fmt.Sprintf("/proc/%d/cwd", pid))
		receipts[key], workerPIDs[key] = started, pid
		if !slices.Contains(chain, panePID(*loc)) || !strings.Contains(args, string(token)) || cwdErr != nil || cwd != started.dir {
			t.Errorf("task %s: the launch %q in pane %s (process %d) reached process %d with ancestry %v in %q (%v), want a process of that pane started for %s in %s",
				key, args, loc.Tmux.Pane, panePID(*loc), pid, chain, cwd, cwdErr, token, started.dir)
		}
		t.Logf("task %s started in pane %s, process %s, worker %d, directory %s, HEAD %s",
			key, loc.Tmux.Pane, loc.Incarnation, pid, started.dir, started.head)
		return started
	}
	shared := readStart(writer, claim.RoleImplementer, nil, "")
	progress := filepath.Join(layout.Issue, "writer-progress")
	testwait.WithinPolling(t, testwait.DefaultSpan, testwait.Poll, "the issue's implementer to start writing before the shared attach", func() bool {
		info, err := os.Stat(progress)
		return err == nil && info.Size() > 0
	})
	sharedIntact := func(when string) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(layout.Issue, "base.txt"))
		if branch := layout.Do(layout.Issue, "git", "symbolic-ref", "--short", "HEAD"); branch != "operator-branch" ||
			layout.Do(layout.Issue, "git", "rev-parse", "HEAD") != sharedHead || err != nil || string(data) != dirty {
			t.Errorf("shared checkout changed %s: branch %q, base.txt %q (%v), want operator-branch at %s with %q", when, branch, data, err, sharedHead, dirty)
		}
	}
	readAgain := func(key, when string) {
		t.Helper()
		loc := startedProcesses[key]
		again := filepath.Join(layout.Root, string(loc.Claim)+".again")
		if err := os.Remove(again); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(layout.Root, string(loc.Claim)+".reread"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		var raw []byte
		testwait.WithinPolling(t, testwait.DefaultSpan, testwait.Poll, "process "+key+" to read its checkout again", func() bool {
			raw, _ = os.ReadFile(again)
			return strings.Count(string(raw), "\n") == 4
		})
		parts := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
		first := receipts[key]
		cwd, cwdErr := os.Readlink(fmt.Sprintf("/proc/%d/cwd", workerPIDs[key]))
		observed, probeErr := processes.Probe(ctx, loc)
		if len(parts) != 4 || parts[0] != first.dir || parts[1] != first.head || [2]string{parts[2], parts[3]} != readMarkers[key] ||
			cwdErr != nil || cwd != first.dir || probeErr != nil || observed.Kind != runtime.Alive || observed.Locator.Incarnation != loc.Incarnation {
			t.Errorf("%s task %s reads %q from process %d in %q (%v), probe %s (%v), want its first checkout %+v with markers %q in the same process",
				when, key, parts, workerPIDs[key], cwd, cwdErr, observed.Kind, probeErr, first, readMarkers[key])
		}
	}
	for _, pair := range []struct{ key, revision string }{{"isolated-a", headA}, {"isolated-b", headB}} {
		snapshot, slot := stage(pair.key, claim.RoleImplementer, &worktree, pair.revision)
		prestaged[pair.key] = stagedTask{snapshot: snapshot, slot: slot}
	}
	a := readStart("isolated-a", claim.RoleImplementer, &worktree, headA)
	b := readStart("isolated-b", claim.RoleImplementer, &worktree, headB)
	progressA := filepath.Join(a.dir, "writer-progress")
	testwait.WithinPolling(t, testwait.DefaultSpan, testwait.Poll, "task isolated-a to start writing in its own checkout before the shared attach", func() bool {
		info, err := os.Stat(progressA)
		return err == nil && info.Size() > 0
	})
	beforeAttach, err := os.Stat(progress)
	if err != nil {
		t.Fatal(err)
	}
	beforeAttachA, err := os.Stat(progressA)
	if err != nil {
		t.Fatal(err)
	}
	attached := readStart("shared-check", claim.RoleTester, nil, "")
	testwait.WithinPolling(t, testwait.DefaultSpan, testwait.Poll, "the issue's implementer and task isolated-a to go on writing across the shared attach", func() bool {
		info, err := os.Stat(progress)
		infoA, errA := os.Stat(progressA)
		return err == nil && errA == nil && info.Size() > beforeAttach.Size() && infoA.Size() > beforeAttachA.Size()
	})
	sharedIntact("by the tester's attach")
	readAgain("isolated-a", "after the tester's attach")
	if shared != (receipt{layout.Issue, sharedHead}) || attached != shared {
		t.Errorf("shared processes started at %+v and %+v, want %s at %s", shared, attached, layout.Issue, sharedHead)
	}
	if a.dir == b.dir || a.dir == shared.dir || b.dir == shared.dir {
		t.Errorf("native placement used shared directory %q, A %q and B %q, want three distinct directories", shared.dir, a.dir, b.dir)
	}
	if a.head != headA || b.head != headB {
		t.Errorf("native worktree heads A=%s B=%s, want A=%s B=%s", a.head, b.head, headA, headB)
	}
	if markersA, markersB := readMarkers["isolated-a"], readMarkers["isolated-b"]; markersA != [2]string{"A", "<absent>"} ||
		markersB != [2]string{"<absent>", "B"} {
		t.Errorf("isolated processes read markers A=%q B=%q, want A's marker only in A and B's marker only in B", markersA, markersB)
	}
	const missing = "dddddddddddddddddddddddddddddddddddddddd"
	_, bad := start("unavailable", claim.RoleImplementer, &worktree, missing)
	if bad != nil || client.mismatch != "unavailable" {
		t.Errorf("unavailable checkout started %+v and reported a mismatch for %q, want no process and a mismatch for unavailable", bad, client.mismatch)
	}
	unavailable, err := claim.AgentToken(r.project, custodyTestIssue, "unavailable")
	if err != nil {
		t.Fatal(err)
	}
	starts, err := os.ReadFile(filepath.Join(layout.Root, "starts"))
	if err != nil {
		t.Fatal(err)
	}
	var startedClaims, wantStarts []string
	for _, line := range strings.Split(strings.TrimSuffix(string(starts), "\n"), "\n") {
		name, _, _ := strings.Cut(line, " ")
		startedClaims = append(startedClaims, name)
	}
	for _, key := range []string{writer, "isolated-a", "isolated-b", "shared-check"} {
		wantStarts = append(wantStarts, string(startedProcesses[key].Claim))
	}
	if !slices.Equal(startedClaims, wantStarts) || slices.Contains(startedClaims, string(unavailable)) {
		t.Errorf("the process starts up to the failed checkout were %q, want only %q and none for %s", startedClaims, wantStarts, unavailable)
	}
	for _, key := range []string{writer, "isolated-a", "isolated-b"} {
		readAgain(key, "after the failed checkout")
	}
	t.Run("pod-placement", func(t *testing.T) {
		pod := "pod"
		snapshot, slot := stage("pod-task", claim.RoleImplementer, &pod, headA)
		err := w.launchSelectedTask(ctx, snapshot, slot)
		token, tokenErr := claim.AgentToken(r.project, custodyTestIssue, "pod-task")
		if tokenErr != nil {
			t.Fatal(tokenErr)
		}
		c, exists, readErr := st.ReadClaim(ctx, token)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if c.Locator != nil {
			var ran []byte
			testwait.WithinPolling(t, testwait.DefaultSpan, testwait.Poll, "unsupported pod to record physical checkout", func() bool {
				ran, _ = os.ReadFile(filepath.Join(layout.Root, string(token)+".started"))
				return strings.Count(string(ran), "\n") == 4
			})
			t.Errorf("pod placement started pane %s in checkout %q", c.Locator.Tmux.Pane, strings.Split(string(ran), "\n")[0])
		}
		if err == nil || !strings.Contains(err.Error(), "pod") || exists && c.Budgets != (supervise.Budgets{}) {
			t.Errorf("unsupported pod placement returned %v for claim %t with budget %+v, want refusal without a charge", err, exists, c.Budgets)
		}
	})
	for _, row := range []struct {
		key, physical string
		valid         bool
	}{{key: writer, physical: shared.dir}, {key: "isolated-a", physical: a.dir, valid: true}} {
		t.Run("reuse-"+row.key, func(t *testing.T) {
			loc := startedProcesses[row.key]
			m, unpin, found, err := r.sup.MachineOf(ctx, loc.Claim)
			if err != nil || !found {
				t.Fatalf("load the live claim: %v, found=%t", err, found)
			}
			defer unpin()
			conn := fake.NewConn()
			r.conns.Register(loc.Claim, conn)
			session := "ses-" + row.key
			generation := m.Claim().Generation
			if err := m.Handle(ctx, supervise.RequestRegister{Claim: loc.Claim, Generation: generation,
				Session: session, SessionFile: filepath.Join(layout.Root, session+".jsonl")}); err != nil {
				t.Fatal(err)
			}
			if err := m.Handle(ctx, supervise.RequestReady{Claim: loc.Claim, Generation: generation, Session: session}); err != nil {
				t.Fatal(err)
			}
			before := m.Claim()
			if before.State != supervise.StateReady || before.Session != session {
				t.Fatalf("the attached pane was not ready: state=%s session=%q", before.State, before.Session)
			}
			held, err := st.TaskClaimLaunches(ctx, loc.Claim)
			if err != nil || len(held) != 1 {
				t.Fatalf("read the pane's launch: %+v, %v", held, err)
			}
			attemptID := held[0].Attempt
			placement := client.placements[attemptID]
			if !row.valid {
				placement.Workspace, placement.PlaceKey = "worktree", custodyTestIssue+"/isolated-a"
				client.placements[attemptID] = placement
			}
			attempt := dispatch.WorkflowAttempt{ID: attemptID, TaskKey: row.key, TeamRun: held[0].TeamRun, Current: true,
				Definition: dispatch.WorkflowTask{ID: row.key, Agent: row.key, Role: "implementer", Repository: repo, Workspace: &worktree},
				Launches:   []dispatch.WorkflowLaunch{{Number: held[0].Launch, Placement: &placement, ReportWriteRoute: report.DurableWriteRoute}}}
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Attempts: []dispatch.WorkflowAttempt{attempt}}
			slot := dispatch.WorkflowTaskSlot{Key: row.key, TeamRun: attempt.TeamRun, Attempt: attemptID, LaunchReady: true, ReadinessRevision: 6}
			launchErr := w.launchSelectedTask(ctx, snapshot, slot)
			testwait.Returns(t, "the ready pane's delivery", m.Wait)
			after := m.Claim()
			observed, err := processes.Probe(ctx, loc)
			if err != nil || observed.Kind != runtime.Alive || after.Locator == nil || after.Locator.Incarnation != loc.Incarnation ||
				after.Budgets != before.Budgets {
				t.Fatalf("reuse disturbed the original pane %s: %+v, %v, claim %+v", loc.Incarnation, observed, err, after)
			}
			delivered := len(conn.Prompts())
			persisted, err := st.ReadTaskLaunch(ctx, held[0].TaskLaunch, held[0].TeamRun)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("pane %s at %s with recorded place %s got %d prompts, recorded session %q, error %v",
				loc.Tmux.Pane, row.physical, placement.PlaceKey, delivered, persisted.Session, launchErr)
			if row.valid && (launchErr != nil || delivered != 1 || persisted.Session != before.Session) {
				t.Errorf("the pane in its assigned checkout did not receive its task")
			}
			if !row.valid && (delivered != 0 || persisted.Session != "") {
				t.Errorf("the shared-checkout pane received a new worktree task")
			}
		})
	}
	moved := readStart("reconnect-moved", claim.RoleImplementer, &worktree, headA)
	broken := readStart("reconnect-layout", claim.RoleImplementer, &worktree, headA)
	for _, row := range []struct {
		name, key, dir, physical string
		displace                 func(string) error
	}{
		{name: "moved", key: "reconnect-moved", dir: moved.dir, physical: moved.dir + ".aside", displace: func(dir string) error {
			if err := os.Rename(dir, dir+".aside"); err != nil {
				return err
			}
			return os.Mkdir(dir, 0o700)
		}},
		{name: "layout", key: "reconnect-layout", dir: broken.dir, physical: broken.dir, displace: func(dir string) error {
			dotGit := filepath.Join(dir, ".git")
			return os.Rename(dotGit, dotGit+".aside")
		}},
		{name: "valid", key: "isolated-b", dir: b.dir, physical: b.dir},
	} {
		t.Run("reconnect-"+row.name, func(t *testing.T) {
			loc := startedProcesses[row.key]
			held, err := st.TaskClaimLaunches(ctx, loc.Claim)
			if err != nil || len(held) != 1 {
				t.Fatalf("read the pane's launch: %+v, %v", held, err)
			}
			placement := client.placements[held[0].Attempt]
			checkReconnectedTaskPane(t, w, r, loc, held[0], placement, stateDir, row.dir, row.physical, row.displace)
		})
	}
	writerProcess := startedProcesses[writer]
	writerObserved, err := processes.Probe(ctx, writerProcess)
	if err != nil || writerObserved.Kind != runtime.Alive || writerObserved.Locator.Incarnation != writerProcess.Incarnation {
		t.Errorf("the original writer %s changed during delayed delivery: %+v (%v)", writerProcess.Incarnation, writerObserved, err)
	}
	bProcess := startedProcesses["isolated-b"]
	observed, err := processes.Probe(ctx, bProcess)
	if err != nil || observed.Kind != runtime.Alive || observed.Locator.Incarnation != bProcess.Incarnation {
		t.Errorf("the failed launch disturbed B's process %s: %+v (%v)", bProcess.Incarnation, observed, err)
	}
	before, err := os.Stat(progress)
	if err != nil {
		t.Fatal(err)
	}
	testwait.WithinPolling(t, testwait.DefaultSpan, testwait.Poll, "the original process to keep writing after the failed checkout", func() bool {
		after, err := os.Stat(progress)
		return err == nil && after.Size() > before.Size()
	})
	sharedIntact("after the failed checkout")
}

func checkReconnectedTaskPane(t *testing.T, w *workflowRuntime, r *issueRig, loc runtime.Locator,
	initial store.SavedTaskLaunch, placement report.Placement, stateDir, dir, wantPhysical string, displace func(string) error,
) {
	t.Helper()
	ctx, st := t.Context(), w.bootStore
	m, unpin, found, err := r.sup.MachineOf(ctx, loc.Claim)
	if err != nil || !found {
		t.Fatalf("load the live pane's claim: found=%t, %v", found, err)
	}
	defer unpin()
	session, generation := "delayed-"+initial.Task, m.Claim().Generation
	if err := m.Handle(ctx, supervise.RequestRegister{Claim: loc.Claim, Generation: generation, Session: session,
		SessionFile: filepath.Join(t.TempDir(), session+".jsonl"), PluginContract: api.DaemonAPIVersion()}); err != nil {
		t.Fatal(err)
	}
	if err := m.Handle(ctx, supervise.RequestReady{Claim: loc.Claim, Generation: generation, Session: session}); err != nil {
		t.Fatal(err)
	}
	pid, _, _ := strings.Cut(loc.Incarnation, ":")
	cwd := filepath.Join("/proc", pid, "cwd")
	physical, err := os.Readlink(cwd)
	if err != nil || physical != dir {
		t.Fatalf("pane %s starts at %q (%v), want its assigned checkout %q", loc.Tmux.Pane, physical, err, dir)
	}
	attempt := dispatch.WorkflowAttempt{ID: initial.Attempt, TaskKey: initial.Task, TeamRun: initial.TeamRun, Current: true,
		Definition: dispatch.WorkflowTask{ID: initial.Task, Agent: initial.Task, Role: "implementer", Repository: placement.Repository, Workspace: &placement.Workspace},
		Launches:   []dispatch.WorkflowLaunch{{Number: initial.Launch, Placement: &placement, ReportWriteRoute: report.DurableWriteRoute}}}
	snapshot := dispatch.WorkflowSnapshot{Issue: initial.Issue, Project: "LEGION", Open: true, Attempts: []dispatch.WorkflowAttempt{attempt}}
	slot := dispatch.WorkflowTaskSlot{Key: initial.Task, TeamRun: initial.TeamRun, Attempt: initial.Attempt, LaunchReady: true, ReadinessRevision: 6}
	if _, connected := r.conns.Conn(loc.Claim); connected {
		t.Fatal("the pane already has a connection before the first send")
	}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatalf("bind the pane's task while it has no connection: %v", err)
	}
	before := m.Claim()
	held, err := st.ReadTaskLaunch(ctx, initial.TaskLaunch, initial.TeamRun)
	if err != nil || held.Session != session || held.ProcessGeneration != generation ||
		held.ProcessLocator == nil || held.ProcessLocator.Incarnation != loc.Incarnation ||
		before.Pending == nil || before.Pending.TaskLaunch == nil || *before.Pending.TaskLaunch != held.TaskLaunch ||
		before.Pending.ID != held.BindingID || before.Pending.TaskLaunchProof != held.TaskLaunchProof || before.Pending.Prompted {
		t.Fatalf("the first delivery was not held unsent under the exact process and binding: launch=%+v pending=%+v error=%v", held, before.Pending, err)
	}
	snapshot.Attempts[0].Launches[0].Session = session
	authority := reconnectTaskAuthority{snapshot: snapshot, held: held}
	server := httptest.NewServer(api.NewServer("127.0.0.1", 0, api.Options{Supervisor: r.sup, BootTokens: api.NewBootTokens(st), Project: r.project,
		DispatchProject: "LEGION", Pool: st.Pool(), Record: record.NewStore(), Trees: st, Dispatch: authority,
		Pause: retroLaunchPause{store: st}, TaskDeliveryCheck: w.verifyTaskDeliveryPlacement, Log: quietLogger()}).Handler)
	t.Cleanup(server.Close)
	boot, err := os.ReadFile(filepath.Join(runtime.SecretsDir(stateDir), string(loc.Claim)))
	if err != nil {
		t.Fatal(err)
	}
	conn := &deliveryCheckedConn{Conn: fake.NewConn(), mayRun: func(ctx context.Context, send runtime.Send) error {
		if send.TaskLaunch == nil {
			return errors.New("the reconnect did not send a task launch")
		}
		return (claim.TaskDeliveryRequest{BootCaller: claim.BootCaller{BootToken: strings.TrimSpace(string(boot))},
			Generation: generation, DeliveryID: send.Delivery, TaskLaunch: *send.TaskLaunch}).Check(ctx, http.DefaultClient, server.URL)
	}}
	wantPrompts := 1
	if displace != nil {
		wantPrompts = 0
		if err := displace(dir); err != nil {
			t.Fatal(err)
		}
	}
	physical, err = os.Readlink(cwd)
	if err != nil || physical != wantPhysical {
		t.Fatalf("pane %s before reconnect is at %q (%v), want %q", loc.Tmux.Pane, physical, err, wantPhysical)
	}
	r.conns.Register(loc.Claim, conn)
	if err := m.Handle(ctx, supervise.StreamHello{Claim: loc.Claim, Generation: generation, TurnEnds: true}); err != nil {
		t.Fatal(err)
	}
	testwait.Returns(t, "the reconnected pane's first delivery", m.Wait)
	prompts, refused := conn.Prompts(), int(conn.refused.Load())
	after := m.Claim()
	observed, err := r.sup.deps.Runtime.Probe(ctx, loc)
	if err != nil || observed.Kind != runtime.Alive || after.Locator == nil || after.Locator.Incarnation != loc.Incarnation ||
		after.Generation != before.Generation || after.Session != before.Session || after.Budgets != before.Budgets {
		t.Errorf("reconnect disturbed the original pane, session, generation or budgets: observation=%+v (%v), claim=%+v", observed, err, after)
	}
	if len(prompts) != wantPrompts || refused != 1-wantPrompts {
		t.Errorf("first reconnect delivery sent %d prompts and got %d refusals, want %d and %d", len(prompts), refused, wantPrompts, 1-wantPrompts)
	}
	if len(prompts) == 1 && prompts[0].DeliveryID != held.BindingID {
		t.Errorf("the reconnect sent %q, want binding %q", prompts[0].DeliveryID, held.BindingID)
	}
}

type reconnectTaskAuthority struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	snapshot dispatch.WorkflowSnapshot
	held     store.SavedTaskLaunch
}

func (a reconnectTaskAuthority) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	if issue != a.snapshot.Issue {
		return dispatch.WorkflowSnapshot{}, fmt.Errorf("unexpected workflow read of %s", issue)
	}
	return a.snapshot, nil
}

func (a reconnectTaskAuthority) TaskLaunchEligible(_ context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof) (bool, error) {
	return launch == a.held.TaskLaunch && session == a.held.Session && proof == a.held.TaskLaunchProof, nil
}

func nativeTaskPlacementTmux(t *testing.T, st *store.Store, r *issueRig, layout *fixturegit.IssueLayout, writers ...string) runtime.Runtime {
	t.Helper()
	bin, err := exec.LookPath("tmux")
	if err != nil {
		t.Fatal(err)
	}
	var writing []string
	for _, writer := range writers {
		token, err := claim.AgentToken(r.project, custodyTestIssue, claim.Agent(writer))
		if err != nil {
			t.Fatal(err)
		}
		writing = append(writing, shellQuote(string(token)))
	}
	worker := filepath.Join(layout.Root, "placement-worker")
	script := `#!/bin/sh
args="$*"
while [ "$#" -gt 0 ]; do
  case "$1" in
    --dir) cd "$2" || exit 1; shift ;;
    --boot-token-file) claim=${2##*/}; shift ;;
    --) break ;;
  esac
  shift
done
root=` + shellQuote(layout.Root) + `
observe() {
  dir=$(pwd -P) && head=$(git rev-parse HEAD) || exit 1
  a='<absent>'
  b='<absent>'
  if [ -e a.txt ]; then a=$(cat a.txt) || exit 1; fi
  if [ -e b.txt ]; then b=$(cat b.txt) || exit 1; fi
  printf '%s\n%s\n%s\n%s\n' "$dir" "$head" "$a" "$b" > "$1"
}
printf '%s\n%s\n' "$$" "$args" > "$root/$claim.proc"
printf '%s %s\n' "$claim" "$$" >> "$root/starts"
observe "$root/$claim.started"
while :; do
  case "$claim" in ` + strings.Join(writing, "|") + `) printf 'writing\n' >> writer-progress ;; esac
  if [ -e "$root/$claim.reread" ]; then
    observe "$root/$claim.again.part" && mv "$root/$claim.again.part" "$root/$claim.again" && rm -f "$root/$claim.reread"
  fi
  sleep 0.05
done
`
	if err := execfile.Write(worker, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	socket := "legion-" + r.project
	sockets := testtmp.Dir(t, filepath.Join("tmux-"+strconv.Itoa(os.Getuid()), socket))
	cfg := testConfig(t)
	cfg.Project = strings.ToUpper(r.project)
	cfg.StateDir = filepath.Join(layout.Root, "state")
	cfg.WorkerStopTimeout = time.Second
	env := tmuxBootEnviron(cfg.StateDir, "TMUX_TMPDIR="+sockets, "HOME="+layout.Root, "SHELL=/bin/sh", "LEGION_TMUX_PATH="+bin)
	log := quietLogger()
	p, err := prepare(cfg, log, overrides{environ: env, paneLegion: worker, getenv: getenvOf(map[string]string{"LEGION_OMP_PATH": worker})})
	if err != nil {
		t.Fatalf("prepare tmux daemon: %v", err)
	}
	p.stream = "tcp://127.0.0.1:0"
	runner := workspace.NewRunnerIn(procgroup.NoReaper, fixturegit.Isolated(t, layout.Root).Env, workspace.CommandTimeout,
		map[string]string{"jj": layout.JJ, "git": fixturegit.CompiledGit(t)})
	p.provisionTask = func(ctx context.Context, issue string, repo ghrepo.Repository, defaultBranch string, task runtime.TaskWorktree) (string, error) {
		located, err := workspace.Location(cfg.StateDir, repo, issue)
		if err != nil {
			return "", err
		}
		located.DefaultBranch = defaultBranch
		made, err := workspace.ProvisionTaskAt(ctx, runner, located, task.Name, task.Revision, func(string) {}, nil, workspace.ReviewOrigin{})
		return made.Dir, err
	}
	started, err := openSupervision(t.Context(), cfg, log, *p, st, liveClaimsOf(t, st, p.project), nil, appauth.RoleApps{}, nil, nil, 0, supervise.NewRefreshGate(0), nil)
	if err != nil {
		t.Fatalf("open tmux supervision: %v", err)
	}
	t.Cleanup(started.stop)
	t.Cleanup(func() {
		cmd := exec.Command(bin, "-L", socket, "kill-server")
		cmd.Env = env
		_ = cmd.Run()
	})
	return started.runtime
}

type nativeTaskPlacementClient struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	dispatch.RunReports
	placements map[string]report.Placement
	mismatch   string
}

func (c *nativeTaskPlacementClient) ConfirmTaskLaunch(_ context.Context, _ string, attempt string, _ uint64, binding report.Binding) (report.Confirmation, error) {
	p, ok := c.placements[attempt]
	if !ok || binding.Repository != p.Repository || binding.Revision != "" && binding.Revision != p.Revision {
		return report.Confirmation{}, fmt.Errorf("unexpected placement confirmation for %s at %q", attempt, binding.Revision)
	}
	return report.Confirmation{Placement: &p, ReportWriteRoute: report.DurableWriteRoute}, nil
}

func (c *nativeTaskPlacementClient) EndTaskCheckoutMismatch(_ context.Context, launch claim.TaskLaunch, _ claim.TaskLaunchProof) (report.Retirement, error) {
	c.mismatch = launch.Task
	return report.Retirement{}, nil
}

type custodyPlacementClient struct{ taskConfirmationTestClient }

func (c *custodyPlacementClient) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	confirmed, err := c.taskConfirmationTestClient.ConfirmTaskLaunch(ctx, issue, attempt, number, binding)
	if err == nil {
		confirmed.Placement = &report.Placement{Workspace: "issue", PlaceKey: issue, Repository: binding.Repository,
			Revision: binding.Revision, PullRequest: binding.PullRequest}
	}
	return confirmed, err
}

type custodyPlacementSpecs struct{}

func (custodyPlacementSpecs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	spec, err := (outboxSpecs{}).SpawnSpec(ctx, c)
	if launch, found := taskLaunchFrom(ctx); found {
		spec.ReviewHead = launch.Placement.Revision
		if launch.Placement.Repository != "" {
			repository, parseErr := ghrepo.Parse("the test placement's repository", launch.Placement.Repository)
			spec.Repository, err = repository, errors.Join(err, parseErr)
		}
	}
	return spec, err
}

func placementWorkerOf(t *testing.T, root string, token claim.Token) (int, string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, string(token)+".proc"))
	if err != nil {
		t.Fatalf("read the process record of %s: %v", token, err)
	}
	pidText, args, _ := strings.Cut(strings.TrimSuffix(string(raw), "\n"), "\n")
	pid, err := strconv.Atoi(pidText)
	if err != nil {
		t.Fatalf("the process record of %s names no process: %q", token, raw)
	}
	return pid, args
}

func processAncestry(pid int) []int {
	var chain []int
	for pid > 1 && len(chain) < 64 {
		chain = append(chain, pid)
		raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil {
			break
		}
		text := string(raw)
		fields := strings.Fields(text[strings.LastIndexByte(text, ')')+1:])
		if len(fields) < 2 {
			break
		}
		if pid, err = strconv.Atoi(fields[1]); err != nil {
			break
		}
	}
	return chain
}

func panePID(loc runtime.Locator) int {
	text, _, _ := strings.Cut(loc.Incarnation, ":")
	pid, _ := strconv.Atoi(text)
	return pid
}
