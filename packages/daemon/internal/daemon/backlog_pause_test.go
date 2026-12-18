<<<<<<< A
=======
package daemon

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planmodel "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	workershim "github.com/sjawhar/legion/daemon/internal/shim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// pausedChild is the rig's child started (startedChild), each worker its phase launched booted
// and given its task, then moved to backlog by a person (childToBacklog), with each worker's turn
// ended and the rows that waited for its stops run again: where the save succeeds, the close of
// its pod then gives its slot back.
func pausedChild(t *testing.T, rig *childArchitectRig) (before record.Issue, architect supervise.Claim) {
	t.Helper()
	before, architect = startedChild(t, rig)
	var workers []*supervise.Machine
	for _, role := range []claim.Role{claim.RolePlanner, claim.RoleImplementer} {
		if m, found := rig.sup.Machine(mustClaimToken(t, doorChild, role)); found && m.Claim().State == supervise.StateLaunching {
			workers = append(workers, rig.boot(doorChild, role, "ses-child-"+string(role)))
		}
	}
	rig.drain()
	childToBacklog(rig)
	for _, worker := range workers {
		handleAll(t, worker, supervise.StreamTurnEnd{Claim: worker.Claim().Token})
	}
	if _, err := rig.pool.Exec(rig.ctx, `update outbox set next_at = now() where issue = $1`, doorChild); err != nil {
		t.Fatal(err)
	}
	rig.drain()
	return before, architect
}

// startedChild is the rig's child released and its architect booted on ses-child-architect.
func startedChild(t *testing.T, rig *childArchitectRig) (before record.Issue, architect supervise.Claim) {
	t.Helper()
	rig.written("release", childAt("todo", 2))
	rig.drain()
	machine := rig.boot(doorChild, claim.RoleArchitect, "ses-child-architect")
	rig.drain()
	return *readIssue(t, rig.pool, doorChild), machine.Claim()
}

// childToBacklog is a person's move of the rig's child to backlog, with the outbox run once the
// move applied.
func childToBacklog(rig *childArchitectRig) {
	rig.t.Helper()
	rig.dispatch.issue = childAt("backlog", 3)
	rig.apply("person-backlog", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated",
		Status: "backlog", Title: doorChild, Parent: doorRoot, Rank: "V"})
	rig.drain()
}

func calls(rig *childArchitectRig, method string) int {
	return len(slices.DeleteFunc(rig.rt.Calls(), func(c fake.Call) bool { return c.Method != method }))
}

// podEndingRuntime is the rig's runtime with a Kubernetes runtime's issue close: it asks the
// store under its pod lock and records each issue whose pod the store let it end.
type podEndingRuntime struct {
	*fake.Runtime
	mu         sync.Mutex
	ended      []string
	gone, kept bool
}

func (r *podEndingRuntime) SuspendIssue(ctx context.Context, issue, _ string, authorize func(context.Context) (bool, error)) error {
	act, err := authorize(ctx)
	if err == nil && act {
		r.mu.Lock()
		r.ended = append(r.ended, issue)
		r.mu.Unlock()
	}
	return err
}

func (r *podEndingRuntime) endedPods() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.ended)
}

// IssuePod answers, as a Kubernetes runtime does, no pod for an issue once gone is set, and
// otherwise that it cannot say.
func (r *podEndingRuntime) IssuePod(string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return "", r.gone
}

// IssueKeepsVolume answers kept, as a runtime whose issue's Sandbox keeps its volume across its
// pods does.
func (r *podEndingRuntime) IssueKeepsVolume(string, time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.kept
}

type backlogShimSaver struct {
	*podEndingRuntime
	conn   net.Conn
	reader *shimwire.Reader
	writer *shimwire.Writer
}

func (r *backlogShimSaver) SaveWorkspaceWork(ctx context.Context, issue string, token claim.Token, heads []string) (runtime.SavedWork, error) {
	// Keep the runtime's call record without using its scripted answer.
	if _, err := r.Runtime.SaveWorkspaceWork(ctx, issue, token, heads); err != nil {
		return runtime.SavedWork{}, err
	}
	answer, err := r.workspaceWork(issue, heads, true)
	if err != nil {
		return runtime.SavedWork{}, err
	}
	saved, refusal, err := runtime.SavedWorkOf(answer)
	if err != nil {
		return runtime.SavedWork{}, err
	}
	if refusal != "" {
		return runtime.SavedWork{}, errors.New(refusal)
	}
	return saved, nil
}

func (r *backlogShimSaver) PodWorkspaceWork(_ context.Context, issue string, heads []string) (runtime.WorkspaceWork, error) {
	answer, err := r.workspaceWork(issue, heads, false)
	if err != nil {
		return runtime.WorkspaceWork{}, err
	}
	work, refusal, err := runtime.WorkspaceWorkOf(answer)
	if err != nil {
		return runtime.WorkspaceWork{}, err
	}
	if refusal != "" {
		return runtime.WorkspaceWork{}, errors.New(refusal)
	}
	return work, nil
}

func (r *backlogShimSaver) workspaceWork(issue string, heads []string, save bool) (shimwire.WorkspaceWorkResult, error) {
	if err := r.conn.SetDeadline(time.Now().Add(3 * time.Minute)); err != nil {
		return shimwire.WorkspaceWorkResult{}, err
	}
	if err := r.writer.WriteFrame(shimwire.WorkspaceWork{ID: "backlog-work", Issue: issue, TimeoutMs: 120000, MergedHeads: heads, Save: save}); err != nil {
		return shimwire.WorkspaceWorkResult{}, err
	}
	for {
		line, err := r.reader.ReadLine()
		if err != nil {
			return shimwire.WorkspaceWorkResult{}, err
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			return shimwire.WorkspaceWorkResult{}, err
		}
		if answer, ok := frame.(shimwire.WorkspaceWorkResult); ok && answer.ID == "backlog-work" {
			return answer, nil
		}
	}
}

func backlogWorkOnRealShim(t *testing.T, pods *podEndingRuntime) (*backlogShimSaver, fixturegit.Runner, string, string) {
	t.Helper()
	testbin.RequireJJFilters(t)
	root := t.TempDir()
	home, remote, seed := filepath.Join(root, "home"), filepath.Join(root, "origin.git"), filepath.Join(root, "seed")
	clone, work := filepath.Join(root, "clone"), filepath.Join(root, "legion-2")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	run := fixturegit.Isolated(t, home)
	jj := fixturegit.CompiledJJ(t)
	run.Run(root, fixturegit.InitBare(remote, "main")...)
	run.Run(root, fixturegit.InitWorkTree(seed, "main")...)
	if err := os.WriteFile(filepath.Join(seed, "base.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run.Run(seed, "git", "add", "-A")
	run.Run(seed, "git", "commit", "--quiet", "-m", "base")
	run.Run(seed, "git", "remote", "add", "origin", remote)
	run.Run(seed, "git", "push", "--quiet", "origin", "main", "main:refs/heads/legion/"+doorChild)
	run.Run(root, "git", "clone", "--quiet", "--no-local", remote, clone)
	run.Run(clone, append([]string{jj}, fixturegit.JJInit(clone, true)[1:]...)...)
	run.Run(clone, jj, "config", "set", "-R", clone, "--repo", "git.abandon-unreachable-commits", "false")
	run.Run(clone, jj, "bookmark", "track", "-R", clone, "main@origin", "legion/"+doorChild+"@origin")
	run.Run(clone, jj, "workspace", "add", "-R", clone, "--name", filepath.Base(work), "-r", "legion/"+doorChild, work)
	if err := os.WriteFile(filepath.Join(work, "committed.txt"), []byte("committed work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run.Run(work, jj, "commit", "-R", work, "-m", "unpushed work")
	unpushed := run.Run(work, jj, "log", "-R", work, "--ignore-working-copy", "-r", "@-", "--no-graph", "-T", "commit_id")
	if err := os.WriteFile(filepath.Join(work, "edit.txt"), []byte("uncommitted edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := run.Try(root, "git", "--git-dir="+remote, "cat-file", "-e", unpushed); err == nil {
		t.Fatal("origin already holds the unpushed commit")
	}

	path := testtmp.Socket(t, "backlog")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = workershim.Run(ctx, workershim.Config{Network: "unix", Address: path, BootToken: "backlog-test",
			Argv: []string{"/bin/sh", "-c", "exec sleep 600"},
			Env:  append(fixtureenv.Isolated(home), "LEGION_WORKSPACE="+work, "LEGION_ISSUE="+doorChild), Log: io.Discard})
	}()
	t.Cleanup(func() { cancel(); <-done })
	if err := listener.(*net.UnixListener).SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	conn, err := listener.Accept()
	if err != nil {
		t.Fatalf("accept the role's shim: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	reader, writer := shimwire.NewReader(conn), shimwire.NewWriter(conn)
	line, err := reader.ReadLine()
	if err != nil {
		t.Fatal(err)
	}
	frame, err := shimwire.Decode(line)
	if hello, ok := frame.(shimwire.Hello2); err != nil || !ok || hello.BootToken != "backlog-test" {
		t.Fatalf("the shim's hello = %#v, %v", frame, err)
	}
	if err := writer.WriteFrame(shimwire.HelloAck{}); err != nil {
		t.Fatal(err)
	}
	return &backlogShimSaver{podEndingRuntime: pods, conn: conn, reader: reader, writer: writer}, run, remote, unpushed
}

// (a) A child in its run moved to backlog by a person is paused, not taken out: its generation,
// phase and claims stay, its work is saved through a live role's shim, its agents' sessions end
// with their sessions kept — the planner's running turn cut off at once, since a move to backlog
// freezes every writer of its issue (RequestEnd.CutsTurn) — its pod goes and its slot is given back.
func TestABacklogMoveSavesTheChildsWorkStopsItsAgentsAndGivesBackItsSlot(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	pods := &podEndingRuntime{Runtime: rig.rt}
	saver, run, remote, unpushed := backlogWorkOnRealShim(t, pods)
	rig.sup.deps.Runtime = saver
	before, architect := startedChild(t, rig)
	planner := rig.boot(doorChild, claim.RolePlanner, "ses-child-planner")
	rig.drain()
	working := planner.Claim()
	handleAll(t, planner, supervise.StreamTurnStart{Claim: working.Token})
	const waiting = "LEGION-8"
	for _, key := range []string{"LEGION-5", "LEGION-6"} {
		rig.put(rig.member(key, doorRoot, phase.Implementing, "in_progress", "T"))
		if _, err := rig.pool.Exec(rig.ctx, `insert into slots (issue, index, admitted_at) select $1, coalesce(max(index), -1) + 1, now() from slots`, key); err != nil {
			t.Fatalf("give %s its working slot: %v", key, err)
		}
		rig.apply("busy-"+key, intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
			Status: "in_progress", Title: key, Parent: doorRoot, Rank: "T"})
	}
	rig.apply("waiting-child", intake.DispatchIssue{Key: waiting, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated",
		Status: "todo", Title: waiting, Parent: doorRoot, Rank: "W"})
	rig.drain()
	var line []record.LineEntry
	var slots []record.Slot
	var rankCurrent bool
	var mirrored bool
	var waitingOn []string
	if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		issues, err := rig.records.Issues(ctx, tx)
		if err != nil {
			return err
		}
		slots, err = rig.records.Slots(ctx, tx)
		if err != nil {
			return err
		}
		facts, err := record.ReadLineFacts(ctx, tx, rig.records, "LEGION", issues, nil)
		if err != nil {
			return err
		}
		rows, judged, ordered, _, err := blockers.JudgeLine(ctx, tx, rig.records, "LEGION", issues, slots, facts, nil, time.Now())
		if err != nil {
			return err
		}
		line, rankCurrent = ordered, judged.RankCurrent
		row, found := rows[waiting]
		mirrored = found && row.Status == "todo"
		for _, entry := range line {
			if entry.Issue.Key == waiting {
				waitingOn = blockers.LineWaitsOn(rows, entry)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("read the admission line: %v", err)
	}
	if len(slots) != 3 || !slotHeld(t, rig.pool, doorChild) || slotHeld(t, rig.pool, waiting) || !rankCurrent || !mirrored ||
		len(waitingOn) != 0 || !slices.ContainsFunc(line, func(entry record.LineEntry) bool {
		return entry.Issue.Key == waiting && entry.Kind == record.LineFirstPhase
	}) {
		t.Fatalf("before the backlog, slots = %+v, line = %+v, rank current = %t, mirrored todo = %t, blockers = %v; want the child holding one of three slots and %s waiting without one", slots, line, rankCurrent, mirrored, waitingOn, waiting)
	}
	childToBacklog(rig)
	const savedRef = "refs/heads/legion-saved/LEGION-2/legion-2"
	savedHead := run.Run(filepath.Dir(remote), "git", "--git-dir="+remote, "rev-parse", savedRef)
	run.Run(filepath.Dir(remote), "git", "--git-dir="+remote, "merge-base", "--is-ancestor", unpushed, savedRef)
	for file, want := range map[string]string{"committed.txt": "committed work\n", "edit.txt": "uncommitted edit\n"} {
		if got := run.Out(filepath.Dir(remote), "git", "--git-dir="+remote, "show", savedRef+":"+file); got != want {
			t.Fatalf("%s on the saved ref = %q, want %q", file, got, want)
		}
	}
	// The phase task the cut turn held is retired with the session's end, so the start that
	// brings the child back hands over its step's task; the record keeps the turn it cut off.
	if cut := rig.machine(doorChild, claim.RolePlanner).Claim(); !cut.EndedWork.Turn || cut.Pending != nil {
		t.Fatalf("the planner after the backlog = %+v, want its running turn recorded cut off and its phase task retired", cut)
	}

	got := readIssue(t, rig.pool, doorChild)
	if got.Phase != before.Phase || got.Generation != before.Generation || got.Status != record.BacklogStatus {
		t.Fatalf("the child after the backlog = %s at generation %d, %s; want %s at %d in backlog", got.Phase, got.Generation, got.Status, before.Phase, before.Generation)
	}
	if got.Backlog == nil || got.Backlog.SavedAt == nil || got.SavedWorkGeneration != before.Generation {
		t.Fatalf("the child's pause = %+v, saved work of generation %d; want a saved pause of generation %d", got.Backlog, got.SavedWorkGeneration, before.Generation)
	}
<<<<<<< A
=======
	if !slices.Equal(got.Backlog.SavedHeads, []string{savedHead}) {
		t.Fatalf("the pause saved heads %v, want the origin ref's head %s", got.Backlog.SavedHeads, savedHead)
	}
<<<<<<< A
	if calls(rig, "SaveWorkspaceWork") == 0 {
		t.Fatal("the backlog saved nothing through a role's shim")
	}
>>>>>>> A-target
=======
	if n := calls(rig, "SaveWorkspaceWork"); n != 0 {
		t.Fatalf("the backlog asked %d saves, want none: a backlog move saves nothing", n)
	}
>>>>>>> A-target
	for _, agent := range []supervise.Claim{architect, working} {
		stopped := rig.machine(doorChild, agent.Role).Claim()
		if stopped.State != supervise.StateQueued || stopped.Session != agent.Session {
			t.Fatalf("the child's %s after the backlog = %+v, want its session ended and kept (%s) and the claim queued", agent.Role, stopped, agent.Session)
		}
	}
	if ended := pods.endedPods(); !slices.Equal(ended, []string{doorChild}) {
		t.Fatalf("the pods ended = %v, want the paused child's alone", ended)
	}
	if !slotHeld(t, rig.pool, waiting) {
		t.Fatalf("%s did not receive the slot returned by the paused child's close", waiting)
	}
	if slotHeld(t, rig.pool, doorChild) {
		t.Fatal("the paused child still holds its admission slot after its save")
	}
	for _, key := range []string{"LEGION-5", "LEGION-6"} {
		if !slotHeld(t, rig.pool, key) {
			t.Fatalf("the working issue %s lost its slot before %s was promoted", key, waiting)
		}
	}
}

// Work an agent makes in the turn it is in between the save and the end that cuts that turn off is
// not on origin, so once every stop has landed the pod's launcher reads the workspace again before
// the pod goes, leaving out the commits the save pushed, which origin now holds: a pod that holds
// other work stays, the pause shows what it holds, the owner is told and the issue keeps its slot;
// the pod goes and the slot comes back once a read finds nothing unsaved.
func TestAPausedPodThatHoldsWorkMadeAfterTheSaveStays(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	pods := &podEndingRuntime{Runtime: rig.rt}
	rig.sup.deps.Runtime = pods
	saved := strings.Repeat("b", 40)
	rig.rt.ScriptSavedWork(doorChild, []shimwire.SavedRef{{Ref: "refs/heads/legion-saved/LEGION-2/legion-2", Commit: saved}})
	startedChild(t, rig)
	planner := rig.boot(doorChild, claim.RolePlanner, "ses-child-planner")
	rig.drain()
	handleAll(t, planner, supervise.StreamTurnStart{Claim: planner.Claim().Token})
	rig.rt.ScriptWorkspaceWork(doorChild, runtime.WorkspaceWork{Head: "h", Commits: []string{"late1"}, Count: 1})
	childToBacklog(rig)
	due := func() {
		if _, err := rig.pool.Exec(rig.ctx, `update outbox set next_at = now() where issue = $1`, doorChild); err != nil {
			t.Fatal(err)
		}
		rig.drain()
	}
	due()

	if ended := pods.endedPods(); len(ended) != 0 {
		t.Fatalf("the pods %v ended while the paused pod holds work made after the save, want it kept", ended)
	}
	reads := slices.DeleteFunc(rig.rt.Calls(), func(c fake.Call) bool { return c.Method != "PodWorkspaceWork" })
	if len(reads) == 0 || !slices.Contains(reads[len(reads)-1].MergedHeads, saved) {
		t.Fatalf("the launcher's last reads = %+v, want the commit %s the save pushed among the heads it leaves out", reads, saved)
	}
	if got := readIssue(t, rig.pool, doorChild); got.Backlog == nil || !strings.Contains(got.Backlog.SaveFailure, "late1") {
		t.Fatalf("the pause = %+v, want it to show the commit made after the save", got.Backlog)
	}
	told := append(rig.noticesTo(doorChild), rig.noticesTo(doorRoot)...)
	if !slices.ContainsFunc(told, func(n record.Notice) bool { return n.Kind == record.BacklogSaveFailedNotice }) {
		t.Fatalf("the notices published = %+v, want the owner told the pod holds unsaved work", told)
	}
	if !slotHeld(t, rig.pool, doorChild) {
		t.Fatal("the paused child gave back its slot while its pod holds work made after the save")
	}

	rig.rt.ScriptWorkspaceWork(doorChild, runtime.WorkspaceWork{})
	due()
	if ended := pods.endedPods(); !slices.Equal(ended, []string{doorChild}) {
		t.Fatalf("the pods ended once the workspace read clean = %v, want the paused child's", ended)
	}
	if got := readIssue(t, rig.pool, doorChild); got.Backlog == nil || got.Backlog.SaveFailure != "" {
		t.Fatalf("the pause after its pod went = %+v, want it with no failure", got.Backlog)
	}
	if slotHeld(t, rig.pool, doorChild) {
		t.Fatal("the paused child still holds its slot once the close's read found nothing unsaved")
	}
}

// A todo restores a paused issue at the same generation, so a second pause of it has the same
// generation as the first. Its release at the close must still give the slot back: the release
// fact is keyed by the pause's moment, not the generation, so the second does not reuse the
// first's event id and get dropped.
func TestASecondPauseAtTheSameGenerationGivesItsSlotBack(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	before, _ := pausedChild(t, rig)
	if slotHeld(t, rig.pool, doorChild) {
		t.Fatal("the first pause did not give back its slot")
	}
	rig.dispatch.issue = childAt("todo", 4)
	rig.apply("person-todo", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated",
		Status: "todo", Title: doorChild, Parent: doorRoot, Rank: "V"})
	rig.drain()
	if got := readIssue(t, rig.pool, doorChild); got.Backlog != nil || got.Generation != before.Generation || !slotHeld(t, rig.pool, doorChild) {
		t.Fatalf("the child after its todo = pause %+v, generation %d, slot held %t; want it resumed at generation %d on a slot", got.Backlog, got.Generation, slotHeld(t, rig.pool, doorChild), before.Generation)
	}
	// The todo resumed every claim of the child, which the second pause suspends again; each stop
	// lands once its launch has booted and its turn has ended, as the first pause's workers did.
	var resumed []*supervise.Machine
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RolePlanner, claim.RoleImplementer} {
		if m, found := rig.sup.Machine(mustClaimToken(t, doorChild, role)); found && m.Claim().State == supervise.StateLaunching {
			resumed = append(resumed, rig.boot(doorChild, role, "ses-child-"+string(role)))
		}
	}
	rig.drain()

	rig.dispatch.issue = childAt("backlog", 5)
	rig.apply("person-backlog-again", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 5, Type: "issue.updated",
		Status: "backlog", Title: doorChild, Parent: doorRoot, Rank: "V"})
	rig.drain()
	for _, m := range resumed {
		handleAll(t, m, supervise.StreamTurnEnd{Claim: m.Claim().Token})
	}
	if _, err := rig.pool.Exec(rig.ctx, `update outbox set next_at = now() where issue = $1`, doorChild); err != nil {
		t.Fatal(err)
	}
	rig.drain()

	if got := readIssue(t, rig.pool, doorChild); got.Backlog == nil || got.Backlog.ReleasedAt == nil || slotHeld(t, rig.pool, doorChild) {
		t.Fatalf("the child after its second pause and close = pause %+v, slot held %t; want its slot given back", got.Backlog, slotHeld(t, rig.pool, doorChild))
	}
}

// A todo can wait for Dispatch's rank decision before admission promotes it. The pending close
// must survive that interval: another backlog can arrive first, and then that same close must
// release the pod and the slot.
func TestBacklogAgainBeforeHeldTodoPromotionStillClosesPod(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	pods := &podEndingRuntime{Runtime: rig.rt}
	rig.sup.deps.Runtime = pods
	startedChild(t, rig)
	planner := rig.boot(doorChild, claim.RolePlanner, "ses-child-planner")
	rig.drain()
	handleAll(t, planner, supervise.StreamTurnStart{Claim: planner.Claim().Token})
	childToBacklog(rig)
	if got := readIssue(t, rig.pool, doorChild); got.Backlog == nil || got.Backlog.SavedAt == nil || !slotHeld(t, rig.pool, doorChild) {
		t.Fatalf("after the backlog: pause %+v, slot held %t; want a saved pause holding its slot", got.Backlog, slotHeld(t, rig.pool, doorChild))
	}
	var closeID int64
	if err := rig.pool.QueryRow(rig.ctx, `select id from outbox where issue = $1 and kind = $2`, doorChild, string(record.OutboxKindIssueSuspend)).Scan(&closeID); err != nil {
		t.Fatalf("read the pending close: %v", err)
	}
	admission := rig.handlers[2].(*admit.Admission)
	// The todo changes the returned line, so admission asks Dispatch for a new rank decision.
	// Do not answer that ask until after the close has had a chance to run.
	rig.dispatch.issue = childAt("todo", 4)
	result, err := intake.ApplyFact(rig.ctx, rig.pool, "test", "held-todo", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated",
		Status: "todo", Title: doorChild, Parent: doorRoot, Rank: "V"}, rig.handlers...)
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply the todo = %+v, %v; want it accepted", result.Refusal, err)
	}
	settleOwedPasses(t, rig.pool, rig.handlers...)
	ask, asked := admission.TakeRankAsk()
	if !asked || !slices.Contains(ask.Returned, doorChild) {
		got := readIssue(t, rig.pool, doorChild)
		t.Fatalf("rank ask after the todo = %+v, asked %t, child %+v; want Dispatch asked to rank the returning child", ask, asked, got)
	}
	handleAll(t, planner, supervise.StreamTurnEnd{Claim: planner.Claim().Token})
	if _, err := rig.pool.Exec(rig.ctx, `update outbox set next_at = now() where issue = $1`, doorChild); err != nil {
		t.Fatal(err)
	}
	settleOwedPasses(t, rig.pool, rig.handlers...)
	for range 3 {
		if err := rig.runner.RunOnce(rig.ctx); err != nil {
			t.Fatalf("run the outbox while the rank read waits: %v", err)
		}
		for _, m := range rig.sup.supervised() {
			m.Wait()
		}
	}
	if got := readIssue(t, rig.pool, doorChild); got.Status != "todo" || got.Backlog == nil || !slotHeld(t, rig.pool, doorChild) {
		t.Fatalf("held todo: status %s, pause %+v, slot held %t; want the saved pause holding its slot", got.Status, got.Backlog, slotHeld(t, rig.pool, doorChild))
	}
	var waited string
	if err := rig.pool.QueryRow(rig.ctx, `select coalesce(last_error, '') from outbox where id = $1`, closeID).Scan(&waited); err != nil || !strings.Contains(waited, "waits for its todo to resume it") {
		t.Errorf("close %d after the todo: last error %q, %v; want it pending on the todo", closeID, waited, err)
	}
	rig.dispatch.issue = childAt("backlog", 5)
	rig.apply("backlog-again-before-promotion", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 5, Type: "issue.updated",
		Status: "backlog", Title: doorChild, Parent: doorRoot, Rank: "V"})
	var closes []int64
	if err := rig.pool.QueryRow(rig.ctx, `select coalesce(array_agg(id), '{}') from outbox where issue = $1 and kind = $2`, doorChild, string(record.OutboxKindIssueSuspend)).Scan(&closes); err != nil || !slices.Equal(closes, []int64{closeID}) {
		t.Errorf("closes after the second backlog = %v, %v; want only the original close %d", closes, err, closeID)
	}
	if _, err := rig.pool.Exec(rig.ctx, `update outbox set next_at = now() where issue = $1`, doorChild); err != nil {
		t.Fatal(err)
	}
	// One pass can run the original close, but not a new row that this pass enqueues.
	if err := rig.runner.RunOnce(rig.ctx); err != nil {
		t.Fatalf("run the original close after the second backlog: %v", err)
	}
	for _, m := range rig.sup.supervised() {
		m.Wait()
	}
	settleOwedPasses(t, rig.pool, rig.handlers...)
	var stillPending bool
	if err := rig.pool.QueryRow(rig.ctx, `select exists(select 1 from outbox where id = $1)`, closeID).Scan(&stillPending); err != nil || stillPending {
		t.Errorf("original close %d after its pass: pending %t, %v; want it finished", closeID, stillPending, err)
	}
	if ended := pods.endedPods(); !slices.Equal(ended, []string{doorChild}) || slotHeld(t, rig.pool, doorChild) {
		t.Fatalf("after the second backlog: pods ended %v, slot held %t; want the pod closed and the slot returned", ended, slotHeld(t, rig.pool, doorChild))
	}
}

// A todo on a paused issue that still holds its slot, its pod kept for work made after the save,
// resumes it at once on that slot: the work was never safe, so the slot was never given back, and
// no second admission is asked of a full cap. The close that waited takes nothing.
func TestATodoOnAPauseThatStillHoldsItsSlotResumesItAtOnce(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	pods := &podEndingRuntime{Runtime: rig.rt}
	rig.sup.deps.Runtime = pods
	_, architect := startedChild(t, rig)
	planner := rig.boot(doorChild, claim.RolePlanner, "ses-child-planner")
	rig.drain()
	handleAll(t, planner, supervise.StreamTurnStart{Claim: planner.Claim().Token})
	childToBacklog(rig)
	rig.rt.ScriptWorkspaceWork(doorChild, runtime.WorkspaceWork{Head: "h", Commits: []string{"late1"}, Count: 1})
	handleAll(t, planner, supervise.StreamTurnEnd{Claim: planner.Claim().Token})
	if _, err := rig.pool.Exec(rig.ctx, `update outbox set next_at = now() where issue = $1`, doorChild); err != nil {
		t.Fatal(err)
	}
	rig.drain()
	// Members at work fill the cap's three slots with the child's, if it still holds one; the root's
	// own slot is left out, since the root gives it back while it waits for its open children.
	var taken int
	if err := rig.pool.QueryRow(rig.ctx, `select count(*) from slots where issue <> $1`, doorRoot).Scan(&taken); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"LEGION-5", "LEGION-6", "LEGION-7"}[:3-taken] {
		rig.put(rig.member(key, doorRoot, phase.Implementing, "in_progress", "T"))
		if _, err := rig.pool.Exec(rig.ctx, `insert into slots (issue, index, admitted_at) select $1, coalesce(max(index), -1) + 1, now() from slots`, key); err != nil {
			t.Fatalf("give %s a slot: %v", key, err)
		}
	}
	called := len(rig.rt.Calls())

	rig.dispatch.issue = childAt("todo", 4)
	rig.apply("person-todo", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated",
		Status: "todo", Title: doorChild, Parent: doorRoot, Rank: "V"})
	rig.drain()

	if got := readIssue(t, rig.pool, doorChild); got.Backlog != nil || !slotHeld(t, rig.pool, doorChild) {
		t.Fatalf("the child after a todo on its held slot = pause %+v, slot held %t; want the pause ended on its slot", got.Backlog, slotHeld(t, rig.pool, doorChild))
	}
	if launches := launchesSince(rig.rt, architect.Token, called); len(launches) != 1 || launches[0].Method != "Resume" {
		t.Fatalf("the todo launched the child's architect %+v, want one resume of its session", launches)
	}
	if _, err := rig.pool.Exec(rig.ctx, `update outbox set next_at = now() where issue = $1`, doorChild); err != nil {
		t.Fatal(err)
	}
	rig.drain()
	if ended := pods.endedPods(); len(ended) != 0 {
		t.Fatalf("the pods %v ended after the child resumed, want its pod kept", ended)
	}
}

// pausedWithPlannerTurn is the rig's child started with its planner in a turn, then moved to
// backlog by a person and saved, and the turn ended, with between the save and the turn's end
// whatever between does; the rows that waited for the stop are made due again and run.
func pausedWithPlannerTurn(t *testing.T, rig *childArchitectRig, between func()) {
	t.Helper()
	startedChild(t, rig)
	planner := rig.boot(doorChild, claim.RolePlanner, "ses-child-planner")
	rig.drain()
	handleAll(t, planner, supervise.StreamTurnStart{Claim: planner.Claim().Token})
	childToBacklog(rig)
	between()
	handleAll(t, planner, supervise.StreamTurnEnd{Claim: planner.Claim().Token})
	if _, err := rig.pool.Exec(rig.ctx, `update outbox set next_at = now() where issue = $1`, doorChild); err != nil {
		t.Fatal(err)
	}
	rig.drain()
}

// A pod that is gone by the time every stop has landed leaves no disk to read: the close runs
// with no last read, whatever a read would have found.
func TestAPausedIssueWhosePodIsGoneClosesWithNoLastRead(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	pods := &podEndingRuntime{Runtime: rig.rt}
	rig.sup.deps.Runtime = pods
	pausedWithPlannerTurn(t, rig, func() {
		rig.rt.ScriptWorkspaceWork(doorChild, runtime.WorkspaceWork{Head: "h", Commits: []string{"late1"}, Count: 1})
		pods.mu.Lock()
		pods.gone = true
		pods.mu.Unlock()
	})

	if ended := pods.endedPods(); !slices.Equal(ended, []string{doorChild}) {
		t.Fatalf("the closes = %v, want the paused child's run with no read", ended)
	}
	if got := readIssue(t, rig.pool, doorChild); got.Backlog == nil || got.Backlog.SaveFailure != "" {
		t.Fatalf("the pause after its close = %+v, want no failure", got.Backlog)
	}
}

// A pod that is gone while the issue's Sandbox keeps its volume leaves the work on that volume,
// which no launcher can read with no pod: the close waits rather than delete the volume, and the
// pause says why.
func TestAPausedIssueWhosePodIsGoneButWhoseVolumeIsKeptWaits(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	pods := &podEndingRuntime{Runtime: rig.rt}
	rig.sup.deps.Runtime = pods
	pausedWithPlannerTurn(t, rig, func() {
		pods.mu.Lock()
		pods.gone, pods.kept = true, true
		pods.mu.Unlock()
	})

	if ended := pods.endedPods(); len(ended) != 0 {
		t.Fatalf("the closes = %v, want none while a kept volume holds unread work", ended)
	}
	if got := readIssue(t, rig.pool, doorChild); got.Backlog == nil || !strings.Contains(got.Backlog.SaveFailure, "kept volume") {
		t.Fatalf("the pause = %+v, want it to say its kept volume was not read", got.Backlog)
	}
}

// A last read that cannot be made keeps the pod as a read that finds work does: the pause shows
// why, and the close waits.
func TestAPausedPodWhoseLastReadFailsStaysAndSaysWhy(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	pods := &podEndingRuntime{Runtime: rig.rt}
	rig.sup.deps.Runtime = pods
	pausedWithPlannerTurn(t, rig, func() {
		rig.rt.FailWorkspaceWork(doorChild, errors.New("the launcher is not ready"))
	})

	if ended := pods.endedPods(); len(ended) != 0 {
		t.Fatalf("the pods %v ended with no read of their workspace, want the pod kept", ended)
	}
	if got := readIssue(t, rig.pool, doorChild); got.Backlog == nil || !strings.Contains(got.Backlog.SaveFailure, "the launcher is not ready") {
		t.Fatalf("the pause = %+v, want it to say the read failed", got.Backlog)
	}
}

// (b) A save that fails keeps the pod, the agents and the slot, shows why and tells the owner once;
// the next save that succeeds stops the agents, and the close of the pod that then finds nothing
// unsaved frees the slot.
func TestAFailedBacklogSaveKeepsTheSlotAndShowsWhyUntilASaveSucceeds(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	pods := &podEndingRuntime{Runtime: rig.rt}
	rig.sup.deps.Runtime = pods
	rig.rt.FailSaveWorkspaceWork(doorChild, errors.New("push refused by origin"))
	pausedChild(t, rig)

	got := readIssue(t, rig.pool, doorChild)
	if got.Backlog == nil || got.Backlog.SavedAt != nil || !strings.Contains(got.Backlog.SaveFailure, "push refused by origin") {
		t.Fatalf("the child's pause after a failed save = %+v, want it unsaved with the failure", got.Backlog)
	}
	if !slotHeld(t, rig.pool, doorChild) {
		t.Fatal("the child gave back its slot while its save fails")
	}
	if state := rig.machine(doorChild, claim.RoleArchitect).Claim().State; state == supervise.StateQueued {
		t.Fatal("the child's architect stopped while its work is unsaved")
	}
	if ended := pods.endedPods(); len(ended) != 0 {
		t.Fatalf("the pods %v ended while the save fails, want the child's pod kept", ended)
	}
	told := append(rig.noticesTo(doorChild), rig.noticesTo(doorRoot)...)
	if !slices.ContainsFunc(told, func(n record.Notice) bool { return n.Kind == record.BacklogSaveFailedNotice }) {
		t.Fatalf("the notices published = %+v, want the owner told the save failed", told)
	}

	rig.rt.FailSaveWorkspaceWork(doorChild, nil)
	if _, err := rig.pool.Exec(rig.ctx, `update outbox set next_at = now() where issue = $1 and kind = $2`, doorChild, string(record.OutboxKindIssueBundle)); err != nil {
		t.Fatal(err)
	}
	rig.drain()
	if got := readIssue(t, rig.pool, doorChild); got.Backlog == nil || got.Backlog.SavedAt == nil {
		t.Fatalf("the child's pause after a save that succeeded = %+v, want it saved", got.Backlog)
	}
	if _, err := rig.pool.Exec(rig.ctx, `update outbox set next_at = now() where issue = $1`, doorChild); err != nil {
		t.Fatal(err)
	}
	rig.drain()
	if ended := pods.endedPods(); !slices.Equal(ended, []string{doorChild}) || slotHeld(t, rig.pool, doorChild) {
		t.Fatalf("after its save and its close: pods ended %v, slot held %t; want the child's pod gone and its slot back", ended, slotHeld(t, rig.pool, doorChild))
	}
}

// A pause whose pod no role process runs in has no shim to push with, so the pod's launcher reads
// the workspace: a workspace that holds no unsaved work is saved, since there is nothing to lose,
// and one that holds some fails the save with what it holds.
func TestASaveWithNoRoleRunningReadsThePodThroughItsLauncher(t *testing.T) {
	t.Parallel()
	const idle = "LEGION-9"
	for _, tc := range []struct {
		name  string
		work  runtime.WorkspaceWork
		saved bool
	}{
		{name: "a clean workspace", saved: true},
		{name: "a workspace with an unpushed commit", work: runtime.WorkspaceWork{Head: "h", Commits: []string{"c1"}, Count: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newChildArchitectRig(t)
			rig.rt.ScriptIssuePod(idle, "pod-9")
			rig.rt.ScriptWorkspaceWork(idle, tc.work)
			_, err := rig.runner.saveWorkspace(rig.ctx, record.Issue{Key: idle, Tree: idle, Project: "LEGION", Generation: 1})
			if tc.saved != (err == nil) {
				t.Fatalf("the save of %s with no role running = %v, want saved %t", tc.name, err, tc.saved)
			}
			if !tc.saved && !strings.Contains(err.Error(), "c1") {
				t.Fatalf("the failed save = %v, want it to name the commit the pod holds", err)
			}
			if calls(rig, "PodWorkspaceWork") != 1 {
				t.Fatalf("the launcher read %d times, want once", calls(rig, "PodWorkspaceWork"))
			}
		})
	}
}

// A backlog save asks every process of the issue's pod that can write its work, the reviewer's
// among them (row 30 of the 2026-12-15 design): the reviewer writes to the issue's workspace, and a
// save through any process pushes every working copy. The reviewer's is asked last, since an
// earlier deployment's reviewer may still point at a private clone. An issue whose only process is
// the reviewer's saves through it, rather than through the launcher's read, which fails whenever
// the workspace holds work. Claims with no process are not asked.
func TestABacklogSaveAsksEveryProcessTheReviewersLast(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-209"
	running := &runtime.Locator{Runtime: "sandbox", Incarnation: "p"}
	of := func(role claim.Role, locator *runtime.Locator) supervise.Claim {
		return supervise.Claim{Token: mustClaimToken(t, issue, role), Issue: issue, Role: role, Locator: locator}
	}
	for _, tc := range []struct {
		name   string
		claims []supervise.Claim
		want   []claim.Token
	}{
		{name: "the reviewer alone", claims: []supervise.Claim{of(claim.RoleReviewer, running)},
			want: []claim.Token{mustClaimToken(t, issue, claim.RoleReviewer)}},
		{name: "the reviewer beside the implementer and the architect", claims: []supervise.Claim{
			of(claim.RoleReviewer, running), of(claim.RoleImplementer, running), of(claim.RoleArchitect, running),
			{Token: mustClaimToken(t, "LEGION-210", claim.RoleImplementer), Issue: "LEGION-210", Role: claim.RoleImplementer, Locator: running},
		}, want: []claim.Token{
			mustClaimToken(t, issue, claim.RoleArchitect), mustClaimToken(t, issue, claim.RoleImplementer),
			mustClaimToken(t, issue, claim.RoleReviewer),
		}},
		{name: "a reviewer with no process", claims: []supervise.Claim{of(claim.RoleReviewer, nil)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := saveOrder(tc.claims, issue); !slices.Equal(got, tc.want) {
				t.Fatalf("the save asks %v, want %v", got, tc.want)
			}
		})
	}
}

// A start that comes while the save of a pause runs waits for the save: a todo before the save
// succeeds ends the pause with nothing stopped, and no promotion queues the start again, so the
// start runs once that todo comes.
func TestAStartDuringTheSaveWaitsAndRunsOnceATodoEndsThePause(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	rig.rt.FailSaveWorkspaceWork(doorChild, errors.New("push refused by origin"))
	_, architect := pausedChild(t, rig)
	start, err := record.NewOutboxRow(doorChild, record.SuperviseRequest{Op: "start", Tree: doorRoot, Role: claim.RoleArchitect,
		Generation: architect.Generation}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	start.ID = 9001
	if err := rig.runner.execute(rig.ctx, start); !routineWait(err) {
		t.Fatalf("the start during the save = %v, want it waiting for the save", err)
	}

	rig.dispatch.issue = childAt("todo", 4)
	rig.apply("person-todo", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated",
		Status: "todo", Title: doorChild, Parent: doorRoot, Rank: "V"})
	if got := readIssue(t, rig.pool, doorChild); got.Backlog != nil {
		t.Fatalf("the pause after a todo before its save = %+v, want it ended", got.Backlog)
	}
	if err := rig.runner.execute(rig.ctx, start); err != nil {
		t.Fatalf("the start after the todo = %v, want it run", err)
	}
	if got := rig.machine(doorChild, claim.RoleArchitect).Claim().LastStartRow; got != start.ID {
		t.Fatalf("the architect's last start row after the todo = %d, want the start %d that waited", got, start.ID)
	}
}

// A production check's look of an issue a backlog stopped waits for the pause to end rather than
// launching its checker in a pod the pause gave back: no promotion queues a look again.
func TestALookOfAPausedIssueWaitsForThePauseToEnd(t *testing.T) {
	t.Parallel()
	pool, records, root := isolatedOutboxPool(t), record.NewStore(), checkRoot()
	putOutboxIssue(t, pool, records, root)
	check := openCheck(root, "first")
	check.Generation = root.Generation
	putProductionCheck(t, pool, records, check)
	if _, err := pool.Exec(t.Context(), `update issues set backlog_paused_at = now(), backlog_saved_at = now() where key = $1`, root.Key); err != nil {
		t.Fatal(err)
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	queuedImplementer(t, sup, root)
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		handlers: []intake.Handler{&outboxFactHandler{}}, log: quietLogger(), now: time.Now}
	look := mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: check.Role, Generation: root.Generation,
		CheckLook: 1, CheckOpenedAt: check.OpenedAt, LookID: check.CurrentLookID(), Task: "Production check of " + root.Key}, time.Now())

	if err := runner.execute(t.Context(), look); !routineWait(err) {
		t.Fatalf("the look of the paused issue = %v, want it waiting for the pause to end", err)
	}
	if resumes := rt.CallsOf("Resume"); len(resumes) != 0 {
		t.Fatalf("the look of the paused issue resumed %+v, want nothing launched", resumes)
	}
}

// (c) A todo brings the paused child back at the same generation and phase once admission gives it
// a slot: its architect resumes on its session, and the launch asks the shim to restore the saved
// work. The rig's launches are built as the daemon builds them (specs over the record's launch
// read), since the restore is the record's answer to that read.
func TestATodoBringsThePausedChildBackAtTheSameGenerationAndResumesItsClaims(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	rig.sup.deps.Specs = specs{stateDir: t.TempDir(), project: "legion", prompts: composer, appOwners: noAppOwners,
		repository: launchReadRuntime(rig.pool, rig.records, quietLogger(), "acme/widgets").issueLaunchRepository}
	rig.rt.ScriptSavedWork(doorChild, []shimwire.SavedRef{{Ref: "refs/heads/legion-saved/LEGION-2/legion-2", Commit: strings.Repeat("a", 40)}})
	before, architect := pausedChild(t, rig)
	called := len(rig.rt.Calls())

	rig.dispatch.issue = childAt("todo", 4)
	rig.apply("person-todo", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated",
		Status: "todo", Title: doorChild, Parent: doorRoot, Rank: "V"})
	rig.drain()

	got := readIssue(t, rig.pool, doorChild)
	if got.Generation != before.Generation || got.Phase != before.Phase || got.Backlog != nil {
		t.Fatalf("the child after the todo = %s at generation %d, pause %+v; want %s at %d with no pause", got.Phase, got.Generation, got.Backlog, before.Phase, before.Generation)
	}
	if !slotHeld(t, rig.pool, doorChild) {
		t.Fatal("the returned child holds no slot")
	}
	launches := launchesSince(rig.rt, architect.Token, called)
	if len(launches) != 1 || launches[0].Method != "Resume" || launches[0].Spec.ResumeSessionFile != architect.SessionFile || !launches[0].Spec.RestoreSavedWork {
		t.Fatalf("the todo launched the child's architect %+v, want one resume of %s that restores the saved work", launches, architect.SessionFile)
	}
}

// (d) A root moved to backlog takes the same path: it is paused at its generation, and its tree
// does not linger.
func TestARootMovedToBacklogIsPausedAndItsTreeDoesNotLinger(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	before := readIssue(t, rig.pool, doorRoot)
	rig.apply("root-backlog", intake.DispatchIssue{Key: doorRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "backlog", Title: "root", Rank: "U", HandedOver: true})
	rig.drain()

	got := readIssue(t, rig.pool, doorRoot)
	if got.Lingers() || got.Phase != before.Phase || got.Generation != before.Generation || got.Backlog == nil {
		t.Fatalf("the root after its backlog = %s at %d, linger %v, pause %+v; want it paused at %s and %d with no linger",
			got.Phase, got.Generation, got.LingerUntil, got.Backlog, before.Phase, before.Generation)
	}
}

// pausedPlannedChild is pausedChild of a child that runs its owner's plan of one task a, given
// before its release, so it stands in implementing, its implementer launched beside its architect.
// GitHub holds the branch of a task b a later version adds (laterVersion), so that version moves b
// into its first step.
func pausedPlannedChild(t *testing.T, rig *childArchitectRig) (paused record.Issue, architect supervise.Claim) {
	t.Helper()
	github := (&branchGitHub{answer: branchExists, defaultBranch: "main"}).handle(t, nil)
	taskB := "/repos/acme/widgets/git/ref/heads/legion/" + doorChild + ".b"
	rig.runner.githubAPI = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == taskB {
			_, _ = io.WriteString(w, `{"ref":"refs/heads/legion/`+doorChild+`.b","object":{"sha":"`+branchBaseCommit+`","type":"commit"}}`)
			return
		}
		github(w, r)
	}})
	rig.apply("plan-v1", intake.PlanGiven{Issue: doorChild, Generation: 0, GivenBy: mustClaimToken(t, doorRoot, claim.RoleArchitect), Plan: firstVersion})
	_, architect = pausedChild(t, rig)
	paused = *readIssue(t, rig.pool, doorChild)
	if paused.Phase != phase.Implementing {
		t.Fatalf("the paused child stands at %s, want implementing, where its plan's task a runs", paused.Phase)
	}
	return paused, architect
}

// firstVersion is the owner's plan of pausedPlannedChild: task a, of one implementer's step.
var firstVersion = planmodel.Plan{ArtifactID: "plan-artifact", Version: 1, Tasks: []planmodel.Task{
	{ID: "a", Text: "Do a.", Steps: []planmodel.Step{{Role: "implementer"}}}}}

// laterVersion is register_plan's fact of version 2 of firstVersion, given by the child's owner at
// generation: task a as it was, and a task b of an implementer's step of its own.
func laterVersion(t *testing.T, generation uint64) intake.PlanGiven {
	second := firstVersion
	second.Version = 2
	second.Tasks = append(slices.Clone(firstVersion.Tasks), planmodel.Task{ID: "b", Text: "Do b.", Steps: []planmodel.Step{{Role: "implementer", Key: "b"}}})
	return intake.PlanGiven{Issue: doorChild, Generation: generation, GivenBy: mustClaimToken(t, doorRoot, claim.RoleArchitect), Plan: second,
		Held: intake.HeldPlanOf(firstVersion)}
}

// (e) Nothing starts a paused child: not the controller's tick, a boot's resume by rule, a
// project's resume, a later version of its plan nor a message to one of its roles. The version is
// taken and moves its task b into its first step, which starts no agent of a paused issue and
// writes the child no status of its phase.
func TestNothingStartsAPausedChild(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	paused, architect := pausedPlannedChild(t, rig)
	called, wrote := len(rig.rt.Calls()), len(rig.dispatch.statuses)

	rig.apply("tick", intake.ControllerTick{})
	rig.apply("boot", intake.DaemonBooted{})
	rig.apply("resumed", intake.ProjectResumed{})
	rig.apply("plan-v2", laterVersion(t, paused.Generation))
	messageRole(t, rig, architect.Token)
	rig.drain()

	if version := planVersionOf(t, rig, doorChild, paused.Generation); version != 2 {
		t.Fatalf("the paused child's plan in force is version %d, want version 2 taken", version)
	}
	if launches := launchesOfIssueSince(rig.rt, doorChild, called); len(launches) != 0 {
		t.Fatalf("the paused child's roles were launched %+v, want nothing started", launches)
	}
	if got := readIssue(t, rig.pool, doorChild); got.Backlog == nil || got.Status != record.BacklogStatus || len(rig.dispatch.statuses) != wrote {
		t.Fatalf("the child = %+v, with the statuses %v written; want it still paused in backlog and no status written", got, rig.dispatch.statuses[wrote:])
	}
}

// (e) A todo on a paused child brings it back through admission alone: while every slot is taken,
// neither a later version of its plan, a boot's resume by rule, a project's resume, the
// controller's tick nor a message to one of its roles starts any of its agents or writes it a
// status of its phase, and the slot that frees then resumes its claims.
func TestAPausedChildBackInTodoWaitsForASlotWhateverComes(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	paused, architect := pausedPlannedChild(t, rig)
	// Three members at work fill the rig's three slots whatever the root does with its own: it
	// gives it back while it waits for its open children.
	busy := []string{"LEGION-5", "LEGION-6", "LEGION-7"}
	for _, key := range busy {
		rig.put(rig.member(key, doorRoot, phase.Implementing, "in_progress", "T"))
		if _, err := rig.pool.Exec(rig.ctx, `insert into slots (issue, index, admitted_at) select $1, coalesce(max(index), -1) + 1, now() from slots`, key); err != nil {
			t.Fatalf("give %s a slot: %v", key, err)
		}
	}
	called, wrote := len(rig.rt.Calls()), len(rig.dispatch.statuses)

	rig.dispatch.issue = childAt("todo", 4)
	rig.apply("person-todo", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated",
		Status: "todo", Title: doorChild, Parent: doorRoot, Rank: "V"})
	rig.apply("plan-v2", laterVersion(t, paused.Generation))
	rig.apply("boot", intake.DaemonBooted{})
	rig.apply("resumed", intake.ProjectResumed{})
	rig.apply("tick", intake.ControllerTick{})
	messageRole(t, rig, architect.Token)
	rig.drain()
	// A start that waits for no slot runs as soon as it is due, as an architect's start does and the
	// starts of accepting, retro and merging do (workflow's startOrOwe): only the pause holds it.
	unslotted, err := record.NewOutboxRow(doorChild, record.SuperviseRequest{Op: "start", Tree: doorRoot, Role: claim.RoleArchitect,
		Generation: architect.Generation}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.runner.execute(rig.ctx, unslotted); err != nil {
		t.Fatalf("the start of the waiting child's architect = %v, want it finished without acting", err)
	}

	if got := readIssue(t, rig.pool, doorChild); got.Backlog == nil || got.Status != "todo" || slotHeld(t, rig.pool, doorChild) {
		t.Fatalf("the child back in todo with every slot taken = %+v, slot held %t; want it paused at todo with no slot", got, slotHeld(t, rig.pool, doorChild))
	}
	if launches := launchesOfIssueSince(rig.rt, doorChild, called); len(launches) != 0 || len(rig.dispatch.statuses) != wrote {
		t.Fatalf("the child waiting for a slot had its roles launched %+v and the statuses %v written, want nothing started or written",
			launches, rig.dispatch.statuses[wrote:])
	}

	if _, err := rig.pool.Exec(rig.ctx, `delete from slots where issue = $1`, busy[0]); err != nil {
		t.Fatal(err)
	}
	rig.put(rig.member(busy[0], doorRoot, phase.Done, "done", "T"))
	rig.apply("slot-freed", intake.ControllerTick{})
	rig.drain()
	if got := readIssue(t, rig.pool, doorChild); got.Backlog != nil || !slotHeld(t, rig.pool, doorChild) {
		t.Fatalf("the child after a slot freed = %+v, want it back with a slot", got)
	}
	if launches := launchesSince(rig.rt, architect.Token, called); len(launches) != 1 || launches[0].Method != "Resume" {
		t.Fatalf("the slot that freed launched the child's architect %+v, want one resume", launches)
	}
}

// messageRole applies a listener's report of a message to token's role through an engine that
// reads the claims, as the daemon's does (workflow.Config.Pods): the rig's own engine has none, and
// without them the report wakes nothing.
func messageRole(t *testing.T, rig *childArchitectRig, token claim.Token) {
	t.Helper()
	pods, err := rig.sup.deps.Store.(*store.Store).PodRecordsOf("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	listening := workflow.New(rig.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Linger: time.Hour, Pods: pods}, quietLogger())
	applyFact(t, rig.pool, "listener", "role-message", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(token),
		At: time.Now(), Report: "role-message"}, listening)
}

// planVersionOf is the version of issue's plan in force at generation, 0 for none.
func planVersionOf(t *testing.T, rig *childArchitectRig, issue string, generation uint64) int {
	t.Helper()
	var stored *record.StoredPlan
	if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stored, err = rig.records.Plan(ctx, tx, issue, generation)
		return err
	}); err != nil {
		t.Fatalf("read the plan of %s: %v", issue, err)
	}
	if stored == nil {
		return 0
	}
	return stored.Version.Version
}

// launchesSince is every launch the runtime was asked for of token's process, in order, among the
// calls rt recorded after its first after: each a Spawn, which starts a fresh session, or a
// Resume, which continues the session its spec names (launchesOf reads the two apart).
func launchesSince(rt *fake.Runtime, token claim.Token, after int) []fake.Call {
	return launchesWhere(rt, after, func(spec runtime.SpawnSpec) bool { return spec.Claim == token })
}

// launchesOfIssueSince is launchesSince of every claim of issue.
func launchesOfIssueSince(rt *fake.Runtime, issue string, after int) []fake.Call {
	return launchesWhere(rt, after, func(spec runtime.SpawnSpec) bool { return spec.Issue == issue })
}

func launchesWhere(rt *fake.Runtime, after int, of func(runtime.SpawnSpec) bool) []fake.Call {
	var launches []fake.Call
	for _, call := range rt.Calls()[after:] {
		if (call.Method == "Spawn" || call.Method == "Resume") && of(call.Spec) {
			launches = append(launches, call)
		}
	}
	return launches
}

// (f) The owning architect's backlog on its child is set back: only a person or the project
// controller pauses work.
func TestTheOwningArchitectsBacklogOnItsChildIsSetBack(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	rig.written("release", childAt("todo", 2))
	rig.drain()
	rig.boot(doorChild, claim.RoleArchitect, "ses-child-architect")
	rig.drain()
	before := readIssue(t, rig.pool, doorChild)

	rig.dispatch.issue = childAt("backlog", 3)
	rig.apply("owner-backlog", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "backlog",
		Title: doorChild, Parent: doorRoot, Rank: "V", ActorSession: "ses-root-architect"})
	rig.drain()

	got := readIssue(t, rig.pool, doorChild)
	if got.Backlog != nil || got.Phase != before.Phase || got.Status != before.Status {
		t.Fatalf("the child after its owning architect's backlog = %s, %s, pause %+v; want it running as %s, %s", got.Phase, got.Status, got.Backlog, before.Phase, before.Status)
	}
	if state := rig.machine(doorChild, claim.RoleArchitect).Claim().State; state == supervise.StateQueued {
		t.Fatal("the owning architect's backlog stopped the child's architect")
	}
	told := append(rig.noticesTo(doorChild), rig.noticesTo(doorRoot)...)
	if !slices.ContainsFunc(told, func(n record.Notice) bool {
		return strings.Contains(n.Reason, "only a person or the project controller pauses work")
	}) {
		t.Fatalf("the notices published = %+v, want the architect told that only a person or the controller pauses work", told)
	}
}
>>>>>>> A-target
