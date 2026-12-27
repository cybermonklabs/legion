//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	heldMergeCloseBase       = "main"
	heldMergeCloseHead       = "hmc-root"
	heldMergeCloseArchitect  = "ses_architect"
	heldMergeCloseRank       = "U"
	heldMergeCloseWait       = time.Minute
	heldMergeClosePoll       = 50 * time.Millisecond
	heldMergeCloseEchoRounds = 10
)

type heldMergeCloseLive struct {
	liveIssueProof
	architect                                             *liveSession
	entry, closes, waits, echoes, refused, alone, running *heldMergeChild
	folded, missedFold                                    *heldMergeChild
	at                                                    string
}

type heldMergeChild struct {
	key         string
	number      int
	head, merge string
	check       string
	seq         int64
	fold        *heldMergeFold
}

type heldMergeFold struct {
	checks     []record.WaitCheck
	defect     int64
	closeSeq   int64
	slot       dispatch.WorkflowTaskSlot
	worker     *heldMergeFoldWorker
	openReads  int
	reads      int
	closeCalls int
	openCalls  int
	allowClose <-chan struct{}

	executionWrites int
	executionEnded  time.Time
}

const heldMergeFoldTask = "a"

func (c *heldMergeChild) verification() string {
	return "verification-" + c.key
}

//nolint:paralleltest // a live proof on the one NATS server LEGION_E2E_NATS_URL names: it creates the stream ENVOY_NOTIFICATIONS there and writes the file LEGION_E2E_DAEMON_LOG names, which a proof beside it would share, and its subtests watch liveSettle's 3 s for what must not happen.
func TestHeldMergeCloseLive(t *testing.T) {
	r := newHeldMergeCloseLive(t, false)
	r.awaitBootFact()
	r.run("a-the-done-stands-the-held-merged-child-in-verifying", r.doneStandsItInVerifying)
	r.run("b-a-child-whose-check-passes-closes-on-its-checks", r.passingCheckClosesIt)
	r.run("c-a-check-with-no-pass-keeps-it-in-verifying-and-close-wait-md-names-it", r.checkWithNoPassKeepsItWaiting)
	r.run("e-the-echoes-of-the-daemons-status-writes-leave-it-in-verifying", r.echoesLeaveItInVerifying)
	r.run("g-a-refused-first-status-write-still-leaves-dispatch-at-testing", r.refusedWriteStillLeavesItAtTesting)
	r.run("d-a-merge-with-no-done-leaves-the-held-child-held", r.mergeAloneLeavesItHeld)
	r.run("f-the-done-on-a-merged-running-child-is-set-back", r.doneOnARunningChildIsSetBack)
}

//nolint:paralleltest // The live proof owns the fixture's NATS stream and daemon log.
func TestCommittedFoldLeavesTheChecksAndTheParentLive(t *testing.T) {
	r := newHeldMergeCloseLive(t, true)
	r.run("g-the-committed-fold-leaves-the-checks-and-the-parents-session-in-place", r.foldLeavesTheChecksAndParent)
}

func newHeldMergeCloseLive(t *testing.T, nativeFold bool) *heldMergeCloseLive {
	t.Helper()
	r := prepareHeldMergeCloseLive(t, nativeFold)
	r.bootWithArchitect(nil)
	return r
}

func prepareHeldMergeCloseLive(t *testing.T, nativeFold bool) *heldMergeCloseLive {
	t.Helper()
	r := &heldMergeCloseLive{liveIssueProof: newLiveIssueProof(t, "scripts/e2e/held-merge-close.sh", heldMergeCloseBase,
		"the root whose children merge before their architect's done")}
	child := func(n int, scenario, check string) *heldMergeChild {
		return &heldMergeChild{key: fmt.Sprintf("%s-%d", r.cfg.Project, n), number: r.number + n - 1,
			head: "hmc-" + scenario + "-head", merge: "hmc-" + scenario + "-merge", check: check, seq: 1}
	}
	r.entry, r.closes, r.waits, r.echoes = child(2, "a", "c-entry"), child(3, "b", "c-passes"), child(4, "c", "c-no-pass"), child(5, "e", "c-echoes")
	r.alone, r.running, r.refused = child(6, "d", ""), child(7, "f", ""), child(8, "g", "c-refused")
	r.folded, r.missedFold = child(9, "fold", ""), child(10, "missed-fold", "")
	project := r.cfg.Projects[r.cfg.Project]
	project.ProductionCheck = ""
	r.cfg.Projects[r.cfg.Project] = project
	r.serveGitHub(&liveGitHub{sha: heldMergeCloseHead})
	if nativeFold {
		r.seedGatedRoot(heldMergeCloseHead)
		r.seedVerifyingFold(r.folded)
		r.seedVerifyingFold(r.missedFold)
		r.serveFoldWorkflows()
	} else {
		r.seed()
	}
	return r
}

func (r *heldMergeCloseLive) bootWithArchitect(tune func(*overrides)) {
	r.t.Helper()
	r.boot(tune)
	r.architect = r.register(claim.RoleArchitect, heldMergeCloseArchitect)
	r.architect.ready()
	r.note("the root's architect is registered and ready as session %s on the launch this boot made for the claim the fixture left mid-launch",
		r.architect.session)
}

func (r *heldMergeCloseLive) serveFoldWorkflows() {
	t := r.t
	server := httptest.NewServer(sharedScratchBroker().answersWhoami(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		key := issueOfDispatchPath(req.URL.Path)
		path := "/api/v2/issues/" + key
		var child *heldMergeChild
		switch key {
		case r.folded.key:
			child = r.folded
		case r.missedFold.key:
			child = r.missedFold
		}
		switch {
		case req.Method == http.MethodGet && req.URL.Path == path+"/workflow" && key != "":
			snapshot, present := r.foldWorkflow(key, child)
			if !present {
				http.NotFound(w, req)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(snapshot); err != nil && !clientGone(req, err) {
				t.Errorf("write the workflow snapshot of %s: %v", key, err)
			}
		case child != nil && req.Method == http.MethodPost && req.URL.Path == path+"/tasks/"+heldMergeFoldTask+"/release/close":
			r.closeFoldGrant(t, w, req, child)
		case child != nil && req.Method == http.MethodPost && req.URL.Path == path+"/tasks/"+heldMergeFoldTask+"/release/open":
			r.board.mu.Lock()
			child.fold.openCalls++
			r.board.mu.Unlock()
			t.Errorf("the daemon tried to reopen %s's task custody", key)
			http.Error(w, "a folded issue must keep its grant closed", http.StatusConflict)
		case req.Method == http.MethodPut && key != "" && strings.HasPrefix(req.URL.Path, path+"/runs/") &&
			strings.HasSuffix(req.URL.Path, "/execution"):
			r.writeFoldExecution(t, w, req, child)
		default:
			r.board.ServeHTTP(w, req)
		}
	})))
	t.Cleanup(server.Close)
	r.cfg.DispatchURL = server.URL
}

func (r *heldMergeCloseLive) foldWorkflow(key string, child *heldMergeChild) (dispatch.WorkflowSnapshot, bool) {
	r.board.mu.Lock()
	defer r.board.mu.Unlock()
	issue, present := r.board.issues[key]
	plan := &dispatch.WorkflowPlan{ID: "plan-" + key, Generation: 1, Source: "owner"}
	snapshot := dispatch.WorkflowSnapshot{
		Issue: key, Project: r.cfg.Project, Revision: r.board.lastSeq(key), Status: issue.status,
		Open: issue.status != record.DoneStatus, Labeled: issue.handed, Plan: plan,
	}
	if child != nil && present {
		grant := child.fold
		grant.reads++
		slot := grant.slot
		slot.ReleaseRequired = grant.closeSeq != 0
		task := dispatch.WorkflowTask{ID: slot.ID, BlockID: slot.Key, Role: slot.Role, Type: "implementation"}
		var launches []dispatch.WorkflowLaunch
		if grant.worker != nil {
			launches = []dispatch.WorkflowLaunch{grant.worker.confirmed}
		}
		plan.Tasks = []dispatch.WorkflowTask{task}
		snapshot.Parent = &dispatch.WorkflowTaskReference{Issue: r.key}
		snapshot.Approval.Required = true
		snapshot.Tasks = []dispatch.WorkflowTaskSlot{slot}
		snapshot.Attempts = []dispatch.WorkflowAttempt{{
			ID: slot.Attempt, Task: slot.ID, TaskKey: slot.Key, TeamRun: slot.TeamRun,
			TeamProject: r.cfg.Project, TeamIssue: key, PlanID: plan.ID, Definition: task, Current: slot.ClosedAt == nil,
			Launches: launches,
		}}
		if snapshot.Open && slot.ClosedAt == nil {
			grant.openReads++
		}
	}
	return snapshot, present
}

func (r *heldMergeCloseLive) closeFoldGrant(t *testing.T, w http.ResponseWriter, req *http.Request, c *heldMergeChild) {
	t.Helper()
	var input dispatch.TaskReleaseClose
	if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
		t.Errorf("decode the daemon's close of %s's task grant: %v", c.key, err)
		http.Error(w, "invalid close body", http.StatusBadRequest)
		return
	}
	r.board.mu.Lock()
	allowClose := c.fold.allowClose
	r.board.mu.Unlock()
	if allowClose != nil {
		select {
		case <-allowClose:
		case <-req.Context().Done():
			return
		}
	}
	r.board.mu.Lock()
	grant := c.fold
	grant.closeCalls++
	slot := &grant.slot
	shown := r.board.issues[c.key].status
	want := dispatch.TaskReleaseClose{TeamRun: slot.TeamRun, Attempt: slot.Attempt}
	if input != want || shown != record.DoneStatus {
		r.board.mu.Unlock()
		t.Errorf("daemon tried to close %s's grant at status %s with %+v, want done and %+v", c.key, shown, input, want)
		http.Error(w, "wrong grant or close before the fold", http.StatusConflict)
		return
	}
	if slot.ClosedAt == nil {
		if grant.worker != nil {
			if err := grant.worker.running(); err != nil {
				r.board.mu.Unlock()
				t.Errorf("%s's worker was already stopped when Dispatch received the grant close: %v", c.key, err)
				http.Error(w, "worker stopped before grant close", http.StatusConflict)
				return
			}
		}
		now := time.Now().UTC()
		slot.ClosedAt, slot.ReleaseID = &now, uuid.NewString()
		slot.ReadinessRevision++
	}
	receipt := dispatch.TaskRelease{Task: slot.Key, ReleaseID: slot.ReleaseID, ClosedAt: slot.ClosedAt, Launches: []dispatch.TaskLaunchEnd{}}
	if grant.worker != nil {
		launch := grant.worker.launch
		receipt.Launches = append(receipt.Launches, dispatch.TaskLaunchEnd{
			Attempt: launch.Attempt, Number: launch.Launch, BindingID: launch.BindingID,
		})
	}
	r.board.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(receipt); err != nil && !clientGone(req, err) {
		t.Errorf("write the grant close receipt of %s: %v", c.key, err)
	}
}

type foldExecutionEnd struct {
	BindingID string    `json:"binding_id"`
	TeamRun   string    `json:"team_run"`
	EndedAt   time.Time `json:"ended_at"`
}

func (r *heldMergeCloseLive) writeFoldExecution(t *testing.T, w http.ResponseWriter, req *http.Request, child *heldMergeChild) {
	t.Helper()
	var end foldExecutionEnd
	decoder := json.NewDecoder(req.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&end); err != nil {
		t.Errorf("decode end-only execution write to %s: %v", req.URL.Path, err)
		http.Error(w, "expected an end-only execution observation", http.StatusBadRequest)
		return
	}
	if err := decoder.Decode(new(struct{})); !errors.Is(err, io.EOF) || end.EndedAt.IsZero() {
		t.Errorf("execution write to %s has end %v and trailing body error %v", req.URL.Path, end.EndedAt, err)
		http.Error(w, "expected one execution observation with an end time", http.StatusBadRequest)
		return
	}
	if err := r.recordFoldExecutionEnd(child, req.URL.RequestURI(), end); err != nil {
		t.Errorf("refuse execution write to %s: %v", req.URL.Path, err)
		http.Error(w, "execution observation does not match the folded launch", http.StatusConflict)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if _, err := io.WriteString(w, "{}\n"); err != nil && !clientGone(req, err) {
		t.Errorf("acknowledge execution write to %s: %v", req.URL.Path, err)
	}
}

func (r *heldMergeCloseLive) recordFoldExecutionEnd(child *heldMergeChild, path string, end foldExecutionEnd) error {
	if child == nil {
		return fmt.Errorf("no folded child owns the requested launch")
	}
	r.board.mu.Lock()
	defer r.board.mu.Unlock()
	grant := child.fold
	worker := grant.worker
	if worker == nil || grant.slot.ClosedAt == nil {
		return fmt.Errorf("%s has no bound launch with closed custody", child.key)
	}
	launch := worker.launch
	wantPath := fmt.Sprintf("/api/v2/issues/%s/runs/%s/launches/%d/execution", launch.Issue, launch.Attempt, launch.Launch)
	if path != wantPath || end.TeamRun != launch.TeamRun || end.BindingID != launch.BindingID {
		return fmt.Errorf("got %s with team %s and binding %s, want %s with team %s and binding %s",
			path, end.TeamRun, end.BindingID, wantPath, launch.TeamRun, launch.BindingID)
	}
	select {
	case <-worker.process.done:
		if worker.process.command.ProcessState == nil {
			return fmt.Errorf("no reaped process for %s: %v", child.key, worker.process.waitErr)
		}
	default:
		return fmt.Errorf("pid %d has not been reaped", worker.process.command.Process.Pid)
	}
	ended := end.EndedAt.UTC().Truncate(time.Microsecond)
	if !grant.executionEnded.IsZero() && !grant.executionEnded.Equal(ended) {
		return fmt.Errorf("execution end changed from %s to %s", grant.executionEnded, ended)
	}
	grant.executionEnded = ended
	grant.executionWrites++
	return nil
}

func (r *heldMergeCloseLive) seedVerifyingFold(c *heldMergeChild) {
	r.t.Helper()
	ctx := r.t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	checks := []record.WaitCheck{
		{ID: "ci-build", When: "after_merge", Answer: "no", Reason: "no_result"},
		{ID: "check-production", When: "after_merge", Answer: "no", Reason: "no_result"},
	}
	fold := &heldMergeFold{checks: checks}
	r.board.place(c.key, "testing", r.key, true)
	r.board.feed(c.key, c.seq)
	r.write("the verifying child "+c.key+", its unfinished checks and open defect", func(tx pgx.Tx) error {
		issue := r.child(c, phase.Verifying, "testing")
		issue.OwnState = record.IssueVerifying
		issue.CloseWaitSince = &now
		issue.Merge = record.Merge{Repo: liveRepo, Number: c.number, Head: c.head, SHA: c.merge, Base: r.base, MergedAt: now}
		wait, err := json.Marshal(record.StoredWait{Entered: now, EnteredGeneration: issue.Generation, Checks: checks})
		if err != nil {
			return err
		}
		issue.CloseWait = wait
		if err := r.records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: phase.Verifying}); err != nil {
			return err
		}
		if err := r.seedPlan(ctx, tx, c, record.TaskWaiting, record.TaskPlace{}, true); err != nil {
			return err
		}
		if err := r.records.PutPullRequest(ctx, tx, record.PullRequest{
			Issue: c.key, Repo: liveRepo, Number: c.number, Branch: claim.IssueBranch(c.key),
			HeadSHA: c.head, MergeSHA: c.merge, Base: r.base, State: record.PullRequestMerged,
		}); err != nil {
			return err
		}
		if _, err := r.records.PutMergeSnapshot(ctx, tx, c.key, issue.Merge); err != nil {
			return err
		}
		fold.defect, err = r.records.PutDefect(ctx, tx, record.Defect{
			Issue: c.key, Generation: issue.Generation, Kind: record.DefectKindCheck,
			Check: checks[0].ID, Result: "the-earlier-failed-build", Text: "An earlier build did not pass.", ReportedAt: now,
		})
		if err != nil {
			return err
		}
		return r.admit(ctx, tx, c.key)
	})
	team, err := r.st.EnsureAdmittedTaskTeamRun(ctx, r.cfg.Project, c.key)
	if err != nil || team == "" {
		r.t.Fatalf("persist %s's native task team: %q, %v", c.key, team, err)
	}
	take, err := r.st.ReserveTaskTake(ctx, c.key, heldMergeFoldTask, 1)
	if err != nil || take.TeamRun != team {
		r.t.Fatalf("reserve %s's task take for team %s: %+v, %v", c.key, team, take, err)
	}
	attempt := uuid.NewString()
	if err := r.st.RecordTaskTake(ctx, take, attempt); err != nil {
		r.t.Fatalf("persist %s's accepted native task take: %v", c.key, err)
	}
	r.write("the slot returned by "+c.key+" while verifying", func(tx pgx.Tx) error {
		return r.records.ReleaseSlot(ctx, tx, c.key)
	})
	fold.slot = dispatch.WorkflowTaskSlot{
		ID: heldMergeFoldTask, Key: heldMergeFoldTask, Role: "implementer", Attempt: attempt, TeamRun: team, ReadinessRevision: 2,
	}
	c.fold = fold
}

func (r *heldMergeCloseLive) seed() {
	t := r.t
	t.Helper()
	ctx := context.Background()
	r.seedGatedRoot(heldMergeCloseHead)
	for _, c := range []*heldMergeChild{r.entry, r.closes, r.waits, r.echoes, r.refused, r.alone, r.folded} {
		r.board.place(c.key, "todo", r.key, true)
		r.write("the held child "+c.key+" and its plan", func(tx pgx.Tx) error {
			child := r.child(c, phase.Held, "todo")
			if err := recordtest.WriteIssue(ctx, tx, r.records, child); err != nil {
				return err
			}
			if err := r.seedPlan(ctx, tx, c, record.TaskStopped, record.TaskPlace{}, false); err != nil {
				return err
			}
			_, err := seedIssueAt(ctx, tx, r.records, child, phase.Held)
			return err
		})
	}
	running := r.running
	r.board.place(running.key, "in_progress", r.key, true)
	r.write("the running child "+running.key+", its plan and its slot", func(tx pgx.Tx) error {
		child := r.child(running, phase.Implementing, "in_progress")
		if err := recordtest.WriteIssue(ctx, tx, r.records, child); err != nil {
			return err
		}
		if err := r.seedPlan(ctx, tx, running, record.TaskWaiting, record.TaskPlace{}, false); err != nil {
			return err
		}
		if _, err := seedIssueAt(ctx, tx, r.records, child, phase.Implementing); err != nil {
			return err
		}
		return r.admit(ctx, tx, running.key)
	})
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
		Token: r.childToken(running, claim.RoleImplementer), Project: r.project, Tree: r.key, Issue: running.key, Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
		ServingGeneration: 1,
	}); err != nil {
		t.Fatalf("record the unfinished launch of %s's implementer: %v", running.key, err)
	}
	for _, c := range r.children() {
		for _, role := range claim.Roles {
			writePrompt(t, r.cfg, r.childToken(c, role))
		}
	}
	r.board.verify(r.entry.key, r.entry.verification(), r.afterMerge(r.entry, dispatch.PassStandsNo, dispatch.PassStandsReasonNoResult))
	r.board.verify(r.closes.key, r.closes.verification(), r.afterMerge(r.closes, dispatch.PassStandsYes, ""))
	r.board.verify(r.waits.key, r.waits.verification(), r.afterMerge(r.waits, dispatch.PassStandsNo, dispatch.PassStandsReasonNoResult))
	r.board.verify(r.echoes.key, r.echoes.verification(), r.afterMerge(r.echoes, dispatch.PassStandsNo, dispatch.PassStandsReasonNoResult))
	r.board.verify(r.refused.key, r.refused.verification(), r.afterMerge(r.refused, dispatch.PassStandsNo, dispatch.PassStandsReasonNoResult))
	r.note("seeded: %s implementing on pull request #%d at %s, base %s, holding its slot, its design gate approved, its implementer and its architect mid-launch",
		r.key, r.number, heldMergeCloseHead, r.base)
	r.note("seeded: %s, %s, %s, %s, %s, %s and %s held from admitted for their stopped task at todo under %s, and %s implementing under it with a slot, task a running at step 1",
		r.entry.key, r.closes.key, r.waits.key, r.echoes.key, r.refused.key, r.alone.key, r.folded.key, r.key, running.key)
	r.note("seeded: the board answers the results read of %s, %s, %s and %s with one check of no result, and of %s with one check that passes",
		r.entry.key, r.waits.key, r.echoes.key, r.refused.key, r.closes.key)
}

func (r *heldMergeCloseLive) children() []*heldMergeChild {
	return []*heldMergeChild{r.entry, r.closes, r.waits, r.echoes, r.refused, r.alone, r.running, r.folded}
}

func (r *heldMergeCloseLive) child(c *heldMergeChild, ph phase.Phase, status string) record.Issue {
	parent := r.key
	issue := record.Issue{
		Key: c.key, Repo: liveRepo, DefaultBranch: r.base, GitHubRepo: liveRepo, Tree: r.key, Parent: &parent, Project: r.cfg.Project,
		Title: c.key, Phase: ph, Generation: 1, Status: status, DispatchStatus: status, Rank: heldMergeCloseRank, LastDispatchSeq: c.seq,
		HandedOver: true,
	}
	if ph == phase.Held {
		issue.Hold = &record.Hold{From: phase.Admitted, Reason: record.HoldTaskStopped}
	}
	return issue
}

func (r *heldMergeCloseLive) seedPlan(ctx context.Context, tx pgx.Tx, c *heldMergeChild, state record.TaskState, place record.TaskPlace, verifies bool) error {
	version := record.PlanVersion{Issue: c.key, Generation: 1, Version: 1, ArtifactID: "plan-" + c.key, Source: record.PlanSourceOwner,
		GivenBy: r.token(claim.RoleArchitect), GivenAt: time.Now()}
	task := record.PlanTask{Issue: c.key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Do a.", State: state, Place: place}
	steps := []record.PlanStep{
		{Issue: c.key, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: planwords.TypeImplementation,
			Agent: claim.RoleAgentName(claim.RoleImplementer)},
		{Issue: c.key, Generation: 1, Task: "a", Position: 2, Role: string(claim.RoleReviewer), Type: planwords.TypeReview,
			Agent: claim.RoleAgentName(claim.RoleReviewer)},
	}
	tasks := []record.PlanTask{task}
	if verifies {
		tasks = append(tasks, record.PlanTask{
			Issue: c.key, Generation: 1, Task: "merged", PlanVersion: 1, BlockText: "Deliver the earlier change.",
			State: record.TaskDone, Place: record.TaskPlace{Kind: record.PlaceMerge}, Merges: true,
		})
		steps = append(steps, record.PlanStep{
			Issue: c.key, Generation: 1, Task: "merged", Position: 1, Role: string(claim.RoleImplementer), Type: planwords.TypeImplementation,
			Agent: claim.RoleAgentName(claim.RoleImplementer),
		})
	}
	if err := r.records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
		return err
	}
	stored, err := r.records.Plan(ctx, tx, c.key, 1)
	if err != nil {
		return err
	}
	planned, ok := stored.TaskOf("a")
	if !ok {
		return fmt.Errorf("the plan of %s holds no task a", c.key)
	}
	_, err = r.records.AssignTaskBranch(ctx, tx, planned.ID)
	return err
}

func (r *heldMergeCloseLive) childToken(c *heldMergeChild, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, c.key, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

func (r *heldMergeCloseLive) afterMerge(c *heldMergeChild, answer, reason string) dispatch.CheckBlock {
	return dispatch.CheckBlock{BlockID: c.check, ArtifactID: c.verification(), When: dispatch.CheckAfterMerge,
		ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: r.base, MergeCommit: c.merge}},
		PassStands:   dispatch.PassStands{Answer: answer, Reason: reason}}
}

func (r *heldMergeCloseLive) awaitBootFact() {
	r.t.Helper()
	testwait.Eventually(r.t, "the daemon's boot fact applied", func() bool {
		var applied bool
		if err := r.st.Pool().QueryRow(context.Background(),
			"select exists(select 1 from processed_events where source = 'daemon' and event_id like $1)", "boot:"+r.cfg.Project+":%").Scan(&applied); err != nil {
			r.t.Fatalf("read the processed event of the boot's fact: %v", err)
		}
		return applied
	})
	r.note("read back: the daemon applied its boot fact")
}

func (r *heldMergeCloseLive) run(name string, body func()) {
	parent := r.t
	parent.Run(name, func(t *testing.T) {
		r.t, r.at = t, ""
		started := time.Now()
		defer func() {
			r.t = parent
			if t.Failed() {
				at := r.at
				if at == "" {
					at = "none of its named assertions (a wait or a read of its own)"
				}
				fmt.Printf("FAIL %s at %s (%ds)\n", name, at, int(time.Since(started).Seconds()))
			}
		}()
		fmt.Printf("== %s\n", name)
		body()
		if !t.Failed() {
			fmt.Printf("ok %s (%ds)\n", name, int(time.Since(started).Seconds()))
		}
	})
}

func (r *heldMergeCloseLive) fails(assertion, format string, args ...any) {
	r.t.Helper()
	r.at = assertion
	r.t.Fatalf(assertion+": "+format, args...)
}

func (r *heldMergeCloseLive) doneStandsItInVerifying() {
	c := r.entry
	r.opensAndMerges(c)
	r.stillHeld("a-held-before-the-done", c)
	r.architectsDone(c)
	got := r.issue(c.key)
	if got.Phase != phase.Verifying || got.Status != "testing" || got.Generation != 1 {
		r.fails("a-verifying", "after its architect's done %s, want verifying at status testing and generation 1", describeChild(c, got))
	}
	if got.CloseWait == nil || got.CloseWait.Since == nil {
		r.fails("a-close-wait", "after its architect's done %s stands in verifying with the stored wait %+v, want its wait, waiting since its merge",
			c.key, got.CloseWait)
	}
	r.note("read back: in the move the done made, %s and its stored wait waits since %s", describeChild(c, got),
		got.CloseWait.Since.UTC().Format(time.RFC3339))
	r.echo(c)
}

func (r *heldMergeCloseLive) passingCheckClosesIt() {
	c := r.closes
	r.opensAndMerges(c)
	r.stillHeld("b-held-before-the-done", c)
	r.architectsDone(c)
	if got := r.issue(c.key); got.Phase != phase.Verifying && got.Phase != phase.Done {
		r.fails("b-moved", "after its architect's done %s, want verifying, or done once its checks closed it", describeChild(c, got))
	}
	var got api.Issue
	var written []string
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
		got, written = r.issue(c.key), r.board.statusWritesOf(c.key)
		return got.Phase == phase.Done && got.Status == record.DoneStatus && len(written) > 0 && written[len(written)-1] == record.DoneStatus
	}) {
		r.fails("b-closed-on-its-checks", "%s within %s of its architect's done, and the board took the status writes %v of it; want done at the status done, the daemon's done the last write",
			describeChild(c, got), heldMergeCloseWait, written)
	}
	r.note("read back: its checks closed it: %s, and the board took the daemon's status writes %v of it", describeChild(c, got), written)
	r.echo(c)
	r.staysFor("b-done-after-the-echoes", c, func(got api.Issue) string {
		if got.Phase == phase.Done && got.Status == record.DoneStatus && got.Generation == 1 {
			return ""
		}
		return describeChild(c, got) + ", want done at the status done and generation 1"
	})
	r.note("read back over %s after the echoes: %s", liveSettle, describeChild(c, r.issue(c.key)))
}

func (r *heldMergeCloseLive) checkWithNoPassKeepsItWaiting() {
	c := r.waits
	r.opensAndMerges(c)
	r.stillHeld("c-held-before-the-done", c)
	r.architectsDone(c)
	if got := r.issue(c.key); got.Phase != phase.Verifying {
		r.fails("c-verifying", "after its architect's done %s, want verifying", describeChild(c, got))
	}
	named := "`" + c.check + "`"
	var uploads []string
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
		uploads = r.board.closeWaitsOf(c.key)
		return len(uploads) > 0 && strings.Contains(uploads[len(uploads)-1], named)
	}) {
		r.fails("c-close-wait-md-names-the-check", "within %s of its architect's done the daemon uploaded %d close-wait.md of %s, the last %q; want one that names %s",
			heldMergeCloseWait, len(uploads), c.key, lastOf(uploads), named)
	}
	r.note("read back: the close-wait.md the daemon uploaded names %s:\n%s", named, uploads[len(uploads)-1])
	waiting := func(got api.Issue) string {
		if got.Phase != phase.Verifying || got.Status != "testing" || got.Generation != 1 {
			return describeChild(c, got) + ", want verifying at status testing and generation 1"
		}
		if r.board.wrote(c.key, record.DoneStatus) {
			return fmt.Sprintf("the board took the status writes %v of %s, want no done while its check has no pass", r.board.statusWritesOf(c.key), c.key)
		}
		return ""
	}
	if why := waiting(r.issue(c.key)); why != "" {
		r.fails("c-stays-in-verifying", "%s", why)
	}
	r.staysFor("c-stays-in-verifying", c, waiting)
	r.note("read back over %s: %s, no done written", liveSettle, describeChild(c, r.issue(c.key)))
	r.echo(c)
}

func (r *heldMergeCloseLive) echoesLeaveItInVerifying() {
	c := r.echoes
	r.opensAndMerges(c)
	r.stillHeld("e-held-before-the-done", c)
	r.architectsDone(c)
	if got := r.issue(c.key); got.Phase != phase.Verifying {
		r.fails("e-verifying", "after its architect's done %s, want verifying", describeChild(c, got))
	}
	if echoed := r.echo(c); len(echoed) == 0 {
		r.fails("e-status-written", "the daemon posted no status for %s after its architect's done, want the move's testing", c.key)
	}
	verifying := func(got api.Issue) string {
		if got.Phase != phase.Verifying || got.Status != "testing" || got.Generation != 1 {
			return describeChild(c, got) + ", want verifying at status testing and generation 1"
		}
		if shown := r.board.statusOf(c.key); shown != "testing" {
			return fmt.Sprintf("Dispatch shows %s at %s, want testing", c.key, shown)
		}
		return ""
	}
	if why := verifying(r.issue(c.key)); why != "" {
		r.fails("e-verifying-after-the-echoes", "after Dispatch's echoes of the daemon's status writes %v, %s", r.board.statusWritesOf(c.key), why)
	}
	r.staysFor("e-verifying-after-the-echoes", c, verifying)
	r.note("read back over %s after the echoes: %s, Dispatch shows %s", liveSettle, describeChild(c, r.issue(c.key)), r.board.statusOf(c.key))
}

func (r *heldMergeCloseLive) refusedWriteStillLeavesItAtTesting() {
	c := r.refused
	r.opensAndMerges(c)
	r.stillHeld("g-held-before-the-done", c)
	r.board.refuseNextStatusWrite(c.key)
	r.note("armed the board to refuse the next status write of %s once, 409 ISSUE_CHANGED", c.key)
	r.architectsDone(c)
	if got := r.issue(c.key); got.Phase != phase.Verifying {
		r.fails("g-verifying", "after its architect's done %s, want verifying", describeChild(c, got))
	}
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool { return r.board.statusWriteRefused(c.key) }) {
		r.fails("g-refusal-made", "within %s of its architect's done the daemon posted no status write of %s for the board to refuse", heldMergeCloseWait, c.key)
	}
	r.note("read back: the board refused the daemon's first status write of %s after the done, 409 ISSUE_CHANGED", c.key)
	r.echo(c)
	if shown := r.board.statusOf(c.key); shown != "testing" {
		r.fails("g-dispatch-shows-testing", "after the daemon's retry and Dispatch's echoes of the status writes %v the board took, Dispatch shows %s at %s, want testing, the status of its move into verifying",
			r.board.statusWritesOf(c.key), c.key, shown)
	}
	if got := r.issue(c.key); got.Phase != phase.Verifying || got.Generation != 1 {
		r.fails("g-verifying-after-the-echoes", "after the daemon's retry and Dispatch's echoes %s, want verifying at generation 1", describeChild(c, got))
	}
	r.note("read back after the retry and the echoes: %s, and Dispatch shows %s at %s", describeChild(c, r.issue(c.key)), c.key, r.board.statusOf(c.key))
}

func (r *heldMergeCloseLive) mergeAloneLeavesItHeld() {
	c := r.alone
	r.opensAndMerges(c)
	held := func(got api.Issue) string {
		if why := heldAsSeeded(c, got); why != "" {
			return why
		}
		if written := r.board.statusWritesOf(c.key); len(written) > 0 {
			return fmt.Sprintf("the board took the status writes %v of %s, want none", written, c.key)
		}
		return ""
	}
	if why := held(r.issue(c.key)); why != "" {
		r.fails("d-stays-held", "after its merge %s", why)
	}
	r.staysFor("d-stays-held", c, held)
	r.note("read back over %s after its merge: %s, and the board took no status write of it", liveSettle, describeChild(c, r.issue(c.key)))
}

func (r *heldMergeCloseLive) doneOnARunningChildIsSetBack() {
	c := r.running
	implementing := func(got api.Issue) string {
		if got.Phase != phase.Implementing || got.Status != "in_progress" || got.Generation != 1 {
			return describeChild(c, got) + ", want implementing at status in_progress and generation 1"
		}
		return ""
	}
	r.opensAndMerges(c)
	if why := implementing(r.issue(c.key)); why != "" {
		r.fails("f-implementing-before-the-done", "after its merge %s", why)
	}
	before := len(r.board.statusWritesOf(c.key))
	r.architectsDone(c)
	var written []string
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
		written = r.board.statusWritesOf(c.key)
		return len(written) > before
	}) || written[before] != "in_progress" {
		r.fails("f-set-back", "within %s of its architect's done the board took the status writes %v of %s, %d of them before the done; want in_progress written back first",
			heldMergeCloseWait, written, c.key, before)
	}
	r.note("read back: the daemon wrote %s's earlier status back over the done: the status writes %v", c.key, written[before:])
	if why := implementing(r.issue(c.key)); why != "" {
		r.fails("f-stays-in-its-phase", "after the set-back %s", why)
	}
	r.echo(c)
	r.staysFor("f-stays-in-its-phase-after-the-echoes", c, implementing)
	r.note("read back over %s after the echoes: %s", liveSettle, describeChild(c, r.issue(c.key)))
}

func (r *heldMergeCloseLive) foldLeavesTheChecksAndParent() {
	ctx := r.t.Context()
	architect := &liveClaimant{liveSession: r.architect}
	architect.startTurn("")
	beforeSlot := r.issue(r.key).Slot
	beforeClaim, found, err := r.st.ClaimOfProject(ctx, r.project, architect.token)
	if err != nil || !found || beforeClaim.Session != architect.session || beforeClaim.State != supervise.StateWorking ||
		beforeClaim.LastTurnStart.IsZero() || beforeSlot == nil {
		r.fails("g-working-parent-before-fold", "parent slot %+v, claim found %t, state %s, session %q, turn started %t, error %v",
			beforeSlot, found, beforeClaim.State, beforeClaim.Session, !beforeClaim.LastTurnStart.IsZero(), err)
	}
	architect.grant()
	for _, c := range []*heldMergeChild{r.folded, r.missedFold} {
		r.requireOpenFoldGrant(c)
		r.requireFoldState(c, c.seq, false)
	}

	liveRaw, liveID := r.commitFold(r.folded)
	r.deliverFold(r.folded, liveRaw, liveID)
	liveClosed := r.requireFoldState(r.folded, r.folded.seq, true)
	r.requireClosedFoldGrant(r.folded)

	retained, found, err := r.st.ClaimOfProject(ctx, r.project, architect.token)
	if err != nil || !found || retained.Session != beforeClaim.Session || retained.Generation != beforeClaim.Generation ||
		retained.State != supervise.StateWorking || !retained.LastTurnStart.Equal(beforeClaim.LastTurnStart) {
		r.fails("g-parent-keeps-its-turn", "claim found %t, state %s, session %q, generation %d, turn start %s, error %v",
			found, retained.State, retained.Session, retained.Generation, retained.LastTurnStart, err)
	}
	r.requireFoldParentSlot(beforeSlot)
	r.note("read back: the delivered fold kept the parent on its original session, turn and slot")

	missedBefore := r.missedFold.seq
	missedRaw, missedID := r.commitFold(r.missedFold)
	architect.endTurn()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(architect.token)+"/stop", nil, true)
	if status != http.StatusOK {
		r.fails("g-release-parent-claim", "stopping %s returned %d %s, want 200", architect.token, status, body)
	}
	stopped, found, err := r.st.ClaimOfProject(ctx, r.project, architect.token)
	if err != nil || !found || stopped.State != supervise.StateQueued || stopped.Locator != nil || len(stopped.CapabilityHash) != 0 {
		r.fails("g-parent-claim-inactive", "claim found %t, state %s, locator %+v, has capability %t, error %v",
			found, stopped.State, stopped.Locator, len(stopped.CapabilityHash) != 0, err)
	}
	status, body = r.d.request(http.MethodPost, "/legion/v1/grants", api.GrantRequest{
		SessionID: architect.session, Secret: architect.secret, Tree: r.key, Issue: r.key,
	}, false)
	var refusal api.Failure
	if err := json.Unmarshal(body, &refusal); status != http.StatusForbidden || err != nil || refusal.Code != "INVALID_SESSION_SECRET" {
		r.fails("g-old-parent-session-refused", "the former session's grant request returned %d, code %q, decode error %v; want 403 INVALID_SESSION_SECRET",
			status, refusal.Code, err)
	}
	boots, _, err := r.st.Boots(ctx, r.cfg.Project)
	if err != nil || boots != 1 {
		r.fails("g-first-boot", "database records %d boots, want one: %v", boots, err)
	}
	r.d.stop()
	r.requireFoldState(r.missedFold, missedBefore, false)
	r.requireOpenFoldGrant(r.missedFold)
	r.board.listing()

	rebindHeldPorts(r.t, &r.cfg)
	r.boot(nil)
	boots, _, err = r.st.Boots(ctx, r.cfg.Project)
	if err != nil || boots != 2 {
		r.fails("g-restarted", "database records %d boots, want two: %v", boots, err)
	}
	r.processed("dispatch", fmt.Sprintf("fold-close:%s:%d", r.missedFold.key, r.missedFold.seq), "the fold recovered at boot from Dispatch")
	r.requireNoFoldDelivery(r.missedFold)
	missedClosed := r.requireFoldState(r.missedFold, r.missedFold.seq, true)
	r.requireClosedFoldGrant(r.missedFold)
	if got := r.requireFoldState(r.folded, r.folded.seq, true); !got.Equal(liveClosed) {
		r.fails("g-delivered-fold-durable", "%s closed at %s before restart and %s on boot", r.folded.key, liveClosed, got)
	}
	r.requireFoldParentSlot(beforeSlot)

	r.deliverFold(r.folded, liveRaw, liveID)
	r.deliverFold(r.missedFold, missedRaw, missedID)
	if got := r.requireFoldState(r.folded, r.folded.seq, true); !got.Equal(liveClosed) {
		r.fails("g-delivered-fold-durable", "%s closed at %s before restart and %s after replay", r.folded.key, liveClosed, got)
	}
	if got := r.requireFoldState(r.missedFold, r.missedFold.seq, true); !got.Equal(missedClosed) {
		r.fails("g-recovered-fold-durable", "%s closed at %s from the boot's read and %s after delivery", r.missedFold.key, missedClosed, got)
	}
	r.requireClosedFoldGrant(r.folded)
	r.requireClosedFoldGrant(r.missedFold)
	r.note("read back: boot recovered the fold without a notification, and replay left both children closed with one custody close each")
}

func (r *heldMergeCloseLive) requireFoldParentSlot(before *api.SlotView) {
	r.t.Helper()
	parent := r.issue(r.key)
	if parent.Phase != phase.Implementing || parent.Status != "in_progress" || parent.Generation != 1 ||
		parent.Slot == nil || parent.Slot.Index != before.Index || !parent.Slot.AdmittedAt.Equal(before.AdmittedAt) {
		r.fails("g-parent-keeps-its-slot", "parent in %s at %s generation %d with slot %+v, want implementing, in_progress, generation 1 and its original slot %+v",
			parent.Phase, parent.Status, parent.Generation, parent.Slot, before)
	}
}

func (r *heldMergeCloseLive) requireOpenFoldGrant(c *heldMergeChild) {
	r.t.Helper()
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
		r.board.mu.Lock()
		defer r.board.mu.Unlock()
		return c.fold.openReads > 0
	}) {
		r.fails("g-daemon-reads-open-grant", "the daemon did not read %s's open task grant", c.key)
	}
	r.board.mu.Lock()
	slot, calls := c.fold.slot, c.fold.closeCalls
	r.board.mu.Unlock()
	team, err := r.st.TaskTeamRun(r.t.Context(), c.key)
	if err != nil || team == "" || slot.TeamRun != team || slot.Attempt == "" || slot.ClosedAt != nil || slot.ReleaseID != "" || calls != 0 {
		r.fails("g-open-owned-grant", "%s has local team %q, grant %+v and %d close requests before its fold: %v", c.key, team, slot, calls, err)
	}
}

func (r *heldMergeCloseLive) requireClosedFoldGrant(c *heldMergeChild) {
	r.t.Helper()
	var slot dispatch.WorkflowTaskSlot
	var closes, opens int
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
		r.board.mu.Lock()
		defer r.board.mu.Unlock()
		slot, closes, opens = c.fold.slot, c.fold.closeCalls, c.fold.openCalls
		return slot.ClosedAt != nil
	}) || closes != 1 || opens != 0 || slot.ClosedAt == nil || slot.ReleaseID == "" || slot.Attempt == "" || slot.TeamRun == "" {
		r.fails("g-one-custody-close", "%s has %d close requests, %d open requests and grant %+v, want one close retaining its attempt and team", c.key, closes, opens, slot)
	}
}

func (r *heldMergeCloseLive) requireFoldExecutionWrite(child *heldMergeChild) {
	r.t.Helper()
	ctx := r.t.Context()
	var writes int
	var pending bool
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
		r.board.mu.Lock()
		writes = child.fold.executionWrites
		r.board.mu.Unlock()
		if writes == 0 {
			return false
		}
		if err := r.st.Pool().QueryRow(ctx, `select exists (select 1 from outbox where issue = $1 and kind = $2)`,
			child.key, string(record.OutboxKindTaskLaunchExecution)).Scan(&pending); err != nil {
			r.fails("g-fold-execution-outbox", "read execution rows for %s: %v", child.key, err)
		}
		return !pending
	}) {
		r.fails("g-fold-execution-acknowledged", "%s had %d observed execution writes and outbox pending = %t, want one acknowledged write",
			child.key, writes, pending)
	}
	r.board.mu.Lock()
	worker, writes, ended := child.fold.worker, child.fold.executionWrites, child.fold.executionEnded
	r.board.mu.Unlock()
	if worker == nil || writes != 1 || ended.IsZero() {
		r.fails("g-one-fold-execution-write", "%s had %d observed execution writes at %s, bound worker = %t",
			child.key, writes, ended, worker != nil)
	}
	launch, measured := r.readFoldWorker(worker)
	if measured == nil || !ended.Equal(*measured) {
		r.fails("g-fold-execution-measured", "%s task %s attempt %s launch %d sent end %s, durable execution end %v",
			child.key, launch.Task, launch.Attempt, launch.Launch, ended, measured)
	}
}

func (r *heldMergeCloseLive) requireFoldState(c *heldMergeChild, seq int64, closed bool) time.Time {
	r.t.Helper()
	ctx := r.t.Context()
	wantPhase, wantStatus, wantTask := phase.Verifying, "testing", record.TaskWaiting
	var wantCloseSeq int64
	if closed {
		var got api.Issue
		if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
			got = r.issue(c.key)
			return got.Phase == phase.Done && got.Status == record.DoneStatus && got.Slot == nil && got.Generation == 1
		}) {
			r.fails("g-native-fold", "%s with slot %v after the committed cancellation", describeChild(c, got), got.Slot)
		}
		wantPhase, wantStatus, wantTask, wantCloseSeq = phase.Done, record.DoneStatus, record.TaskLeft, seq
		r.statusRowsRan(c)
	}
	if written := r.board.statusWritesOf(c.key); len(written) != 0 {
		r.fails("g-no-corrective-status", "%s received status writes %v, want none", c.key, written)
	}
	var closedAt time.Time
	r.write("the durable close state of "+c.key, func(tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, c.key)
		if err != nil || issue == nil {
			return fmt.Errorf("read the child: %v", err)
		}
		if issue.Phase != wantPhase || issue.Status != wantStatus || issue.DispatchStatus != wantStatus ||
			issue.Generation != 1 || issue.LastDispatchSeq != seq || issue.ClosedOnChecksAt != nil || issue.NextChange != 0 {
			return fmt.Errorf("child in %s at %s/%s, generation %d, sequence %d, closed on checks %v, next change %d; want %s at %s/%s, generation 1, sequence %d and neither a check-based close nor a next change",
				issue.Phase, issue.Status, issue.DispatchStatus, issue.Generation, issue.LastDispatchSeq, issue.ClosedOnChecksAt, issue.NextChange,
				wantPhase, wantStatus, wantStatus, seq)
		}
		var wait record.StoredWait
		if err := json.Unmarshal(issue.CloseWait, &wait); err != nil {
			return err
		}
		if (wait.Closed != nil) != closed || wait.ClosedAtSeq != wantCloseSeq || !slices.Equal(wait.Checks, c.fold.checks) {
			return fmt.Errorf("close wait is %+v, want the two unfinished checks unchanged with close sequence %d", wait, wantCloseSeq)
		}
		if wait.Closed != nil {
			closedAt = *wait.Closed
		}
		open, err := r.records.OpenDefects(ctx, tx, c.key)
		if err != nil || len(open) != 1 || open[0].ID != c.fold.defect || open[0].Check != c.fold.checks[0].ID {
			return fmt.Errorf("open defects %+v, %v, want the earlier unfinished defect %d", open, err, c.fold.defect)
		}
		plan, err := r.records.Plan(ctx, tx, c.key, issue.Generation)
		if err != nil || plan == nil {
			return fmt.Errorf("read the child's plan: %v", err)
		}
		task, ok := plan.TaskOf(heldMergeFoldTask)
		merged, mergedOK := plan.TaskOf("merged")
		if !ok || task.State != wantTask || !mergedOK || merged.State != record.TaskDone {
			return fmt.Errorf("child tasks: unfinished %+v, merged %+v; want %s and done respectively", task, merged, wantTask)
		}
		return nil
	})
	return closedAt
}

func (r *heldMergeCloseLive) commitFold(c *heldMergeChild) (json.RawMessage, string) {
	r.t.Helper()
	r.board.mu.Lock()
	defer r.board.mu.Unlock()
	issue := r.board.issues[c.key]
	c.seq = r.board.lastSeq(c.key) + 1
	c.fold.closeSeq = c.seq
	issue.status, issue.rank, issue.seq = record.DoneStatus, heldMergeCloseRank, c.seq
	r.board.issues[c.key] = issue
	actor := map[string]any{"kind": "session", "id": r.architect.session, "proven": true}
	payload := r.board.issueBody(c.key)
	payload["changed"] = []string{"status"}
	payload["close"] = map[string]any{
		"disposition": "cancelled", "folded_into": r.key, "reason": "The parent carries the remaining checks.",
		"actor": actor, "request_id": nil,
	}
	id := r.board.nextEventIDLocked()
	raw, err := json.Marshal(map[string]any{
		"id": id, "issue_key": c.key, "project": r.cfg.Project, "seq": c.seq, "type": "issue.closed",
		"actor": actor, "notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano), "payload": payload,
	})
	if err != nil {
		r.t.Fatalf("encode the committed fold of %s: %v", c.key, err)
	}
	r.board.putEvent(c.key, id, raw)
	return raw, fmt.Sprintf("dispatch-%d", id)
}

func (r *heldMergeCloseLive) deliverFold(c *heldMergeChild, raw json.RawMessage, id string) {
	r.t.Helper()
	r.board.mu.Lock()
	reads := c.fold.reads
	r.board.mu.Unlock()
	subject := "notifications.dispatch.issue." + c.key + ".issue.closed"
	r.publishEnvelope(subject, "dispatch", id, string(raw))
	stream, err := r.js.Stream(r.t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		r.t.Fatalf("read the notification stream: %v", err)
	}
	message, err := stream.GetLastMsgForSubject(r.t.Context(), subject)
	if err != nil {
		r.t.Fatalf("read the notification published on %s: %v", subject, err)
	}
	dispatchHandled(r.t, r.js, r.cfg.Project, message.Sequence)
	for _, entry := range loggedMessages(r.t, r.d.logs.String(), "intake: refused an invalid issue notification") {
		if entry["subject"] == subject && entry["stream_seq"] == float64(message.Sequence) {
			r.fails("g-valid-fold-delivery", "the daemon acknowledged %s as an invalid notification: %+v", id, entry)
		}
	}
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
		r.board.mu.Lock()
		defer r.board.mu.Unlock()
		return c.fold.reads > reads
	}) {
		r.fails("g-fold-workflow-read", "the daemon did not reread %s's workflow after delivery of %s", c.key, id)
	}
}

func (r *heldMergeCloseLive) requireNoFoldDelivery(c *heldMergeChild) {
	r.t.Helper()
	stream, err := r.js.Stream(r.t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		r.t.Fatalf("read the notification stream: %v", err)
	}
	subject := "notifications.dispatch.issue." + c.key + ".issue.closed"
	if msg, err := stream.GetLastMsgForSubject(r.t.Context(), subject); !errors.Is(err, jetstream.ErrMsgNotFound) {
		r.fails("g-no-delivery-before-recovery", "the stream lookup on %s returned message %+v, error %v, want no message", subject, msg, err)
	}
}

func (r *heldMergeCloseLive) opensAndMerges(c *heldMergeChild) {
	r.t.Helper()
	r.publishPull(c, "opened")
	r.awaitPullRequest(c, record.PullRequestOpen)
	r.publishPull(c, "closed")
	r.awaitPullRequest(c, record.PullRequestMerged)
}

func (r *heldMergeCloseLive) publishPull(c *heldMergeChild, action string) {
	r.t.Helper()
	now := time.Now().UTC()
	event := livePullRequestEvent{action: action, number: c.number, issue: c.key, head: c.head, base: r.base, title: c.key, updated: now}
	if action == "closed" {
		event.merge, event.mergedAt = c.merge, now
	}
	eventID := r.publishPullRequest(event, fmt.Sprintf("pr-%d-%s", c.number, action))
	r.processed("github", eventID, fmt.Sprintf("GitHub's %s envelope of %s's pull request #%d", action, c.key, c.number))
	r.note("drove GitHub's %s envelope of %s's pull request #%d, %s into %s at %s", action, c.key, c.number,
		claim.IssueBranch(c.key), r.base, c.head)
}

func (r *heldMergeCloseLive) awaitPullRequest(c *heldMergeChild, state record.PullRequestState) {
	r.t.Helper()
	var got api.Issue
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
		got = r.issue(c.key)
		return got.PullRequest != nil && got.PullRequest.Number == c.number && got.PullRequest.State == string(state)
	}) {
		r.t.Fatalf("GET /legion/v1/state shows %s's pull request as %+v within %s, want #%d %s", c.key, got.PullRequest, heldMergeCloseWait, c.number, state)
	}
	r.note("read back: %s's pull request #%d recorded %s", c.key, c.number, state)
}

func (r *heldMergeCloseLive) stillHeld(assertion string, c *heldMergeChild) {
	r.t.Helper()
	if why := heldAsSeeded(c, r.issue(c.key)); why != "" {
		r.fails(assertion, "after its merge %s", why)
	}
	r.note("read back: its merge moved %s nowhere: %s", c.key, describeChild(c, r.issue(c.key)))
}

func (r *heldMergeCloseLive) architectsDone(c *heldMergeChild) {
	r.t.Helper()
	r.board.place(c.key, record.DoneStatus, r.key, true)
	r.publishIssue(c, record.DoneStatus, map[string]any{"kind": "session", "id": r.architect.session})
}

func (r *heldMergeCloseLive) echo(c *heldMergeChild) []string {
	r.t.Helper()
	var echoed []string
	for range heldMergeCloseEchoRounds {
		r.statusRowsRan(c)
		written := r.board.statusWritesOf(c.key)
		if len(written) == len(echoed) {
			r.note("drove Dispatch's echoes of the daemon's status writes %v of %s, under its session %s", echoed, c.key, dispatch.DaemonSession(c.key))
			return echoed
		}
		for _, status := range written[len(echoed):] {
			r.publishIssue(c, status, map[string]any{"kind": "session", "id": dispatch.DaemonSession(c.key)})
			echoed = append(echoed, status)
		}
	}
	r.t.Fatalf("the daemon's status writes of %s did not settle in %d rounds of echoes: it wrote %v", c.key, heldMergeCloseEchoRounds, r.board.statusWritesOf(c.key))
	return echoed
}

func (r *heldMergeCloseLive) publishIssue(c *heldMergeChild, status string, actor map[string]any) {
	r.t.Helper()
	c.seq++
	kind := "issue.updated"
	if status == record.DoneStatus {
		kind = "issue.closed"
	}
	payload := map[string]any{
		"key": c.key, "status": status, "title": c.key, "parent": r.key, "rank": heldMergeCloseRank,
		"labels": liveDispatchLabels(true), "last_seq": c.seq, "project": r.cfg.Project, "resolved_repo": liveRepo,
		"changed": []string{"status"},
	}
	eventID := r.publishDispatch("notifications.dispatch.issue."+c.key+"."+kind, map[string]any{
		"issue_key": c.key, "project": r.cfg.Project, "seq": c.seq, "type": kind,
		"actor": actor, "notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano), "payload": payload,
	})
	r.processed("dispatch", eventID, fmt.Sprintf("Dispatch's %s event of %s at %s", kind, c.key, status))
	r.note("drove Dispatch's %s envelope of %s: %s under %s, actor %s %s, sequence %d", kind, c.key, status, r.key, actor["kind"], actor["id"], c.seq)
}

func (r *heldMergeCloseLive) processed(source, eventID, what string) {
	r.t.Helper()
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
		var taken bool
		if err := r.st.Pool().QueryRow(context.Background(),
			"select exists(select 1 from processed_events where source = $1 and event_id = $2)", source, eventID).Scan(&taken); err != nil {
			r.t.Fatalf("read the processed event %s: %v", eventID, err)
		}
		return taken
	}) {
		r.t.Fatalf("the daemon did not apply %s (%s event %s) within %s", what, source, eventID, heldMergeCloseWait)
	}
}

func (r *heldMergeCloseLive) statusRowsRan(c *heldMergeChild) {
	r.t.Helper()
	var waiting int
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
		if err := r.st.Pool().QueryRow(context.Background(), "select count(*) from outbox where issue = $1 and kind = $2",
			c.key, string(record.OutboxKindDispatchStatus)).Scan(&waiting); err != nil {
			r.t.Fatalf("read the status rows of %s: %v", c.key, err)
		}
		return waiting == 0
	}) {
		r.t.Fatalf("the daemon's outbox still holds %d status rows of %s after %s", waiting, c.key, heldMergeCloseWait)
	}
}

func (r *heldMergeCloseLive) staysFor(assertion string, c *heldMergeChild, stands func(api.Issue) string) {
	r.t.Helper()
	deadline := time.Now().Add(liveSettle)
	for time.Now().Before(deadline) {
		if why := stands(r.issue(c.key)); why != "" {
			r.fails(assertion, "within %s: %s", liveSettle, why)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func heldAsSeeded(c *heldMergeChild, got api.Issue) string {
	if got.Phase == phase.Held && got.HeldFrom == string(phase.Admitted) && got.HoldReason == string(record.HoldTaskStopped) &&
		got.Status == "todo" && got.Generation == 1 {
		return ""
	}
	return describeChild(c, got) + ", want held from admitted for its stopped task at status todo and generation 1"
}

func describeChild(c *heldMergeChild, got api.Issue) string {
	held := ""
	if got.HeldFrom != "" || got.HoldReason != "" {
		held = fmt.Sprintf(" held from %s for %s,", got.HeldFrom, got.HoldReason)
	}
	return fmt.Sprintf("%s stands in %s,%s at status %s and generation %d", c.key, got.Phase, held, got.Status, got.Generation)
}

func lastOf(texts []string) string {
	if len(texts) == 0 {
		return ""
	}
	return texts[len(texts)-1]
}
