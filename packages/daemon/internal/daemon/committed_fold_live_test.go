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

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	heldMergeCloseBase      = "main"
	heldMergeCloseHead      = "hmc-root"
	heldMergeCloseArchitect = "ses_architect"
	heldMergeCloseRank      = "U"
	heldMergeCloseWait      = time.Minute
	heldMergeClosePoll      = 50 * time.Millisecond
)

// heldMergeCloseLive is the committed fold's live rig. It keeps the names of the file it came
// from, the integrated base's (275c9ba9) held_merge_close_live_test.go, since the fold's expiry and
// process proofs beside it use them. That file's TestHeldMergeCloseLive is not carried: the
// all-tree deleted it at 62e009d7 ("the live proofs whose scenario runs through a deleted path"),
// with its script scripts/e2e/held-merge-close.sh, once every path it drove was gone: GitHub's pull
// request events (4e533335 deleted the GitHub intake consumer), the Verifying close wait
// (db942625), and the daemon's own status writes, testing and set-backs (3a52a42e: Dispatch's
// verified close is the only status writer, and an issue leaves on Dispatch's issue.closed).
type heldMergeCloseLive struct {
	liveIssueProof
	architect          *liveSession
	folded, missedFold *heldMergeChild
	at                 string
}

type heldMergeChild struct {
	key         string
	number      int
	head, merge string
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

	// movedBefore is the child's issues.moved_at at the last read before its fold applied.
	movedBefore time.Time
}

const heldMergeFoldTask = "a"

//nolint:paralleltest // The live proof owns the fixture's NATS stream and daemon log.
func TestCommittedFoldLeavesTheChecksAndTheParentLive(t *testing.T) {
	r := newHeldMergeCloseLive(t)
	r.run("g-the-committed-fold-leaves-the-checks-and-the-parents-session-in-place", r.foldLeavesTheChecksAndParent)
}

func newHeldMergeCloseLive(t *testing.T) *heldMergeCloseLive {
	t.Helper()
	r := prepareHeldMergeCloseLive(t, true)
	r.bootWithArchitect(nil)
	return r
}

// prepareHeldMergeCloseLive seeds the root and its two verifying children that fold into it.
// nativeFold is the fold expiry proof's argument: false seeded TestHeldMergeCloseLive's held
// children, which went with that test, so only true is served.
func prepareHeldMergeCloseLive(t *testing.T, nativeFold bool) *heldMergeCloseLive {
	t.Helper()
	if !nativeFold {
		t.Fatal("the held-merge children went with TestHeldMergeCloseLive, which the all-tree deleted at 62e009d7; only the committed fold is seeded")
	}
	r := &heldMergeCloseLive{liveIssueProof: newLiveIssueProof(t, "scripts/e2e/lib/live-daemon-proof.sh", heldMergeCloseBase,
		"the root its verifying children fold into")}
	child := func(n int, scenario string) *heldMergeChild {
		return &heldMergeChild{key: fmt.Sprintf("%s-%d", r.cfg.Project, n), number: r.number + n - 1,
			head: "hmc-" + scenario + "-head", merge: "hmc-" + scenario + "-merge", seq: 1}
	}
	r.folded, r.missedFold = child(9, "fold"), child(10, "missed-fold")
	project := r.cfg.Projects[r.cfg.Project]
	project.ProductionCheck = ""
	r.cfg.Projects[r.cfg.Project] = project
	r.serveGitHub(&liveGitHub{sha: heldMergeCloseHead})
	r.seedGatedRoot(heldMergeCloseHead, 0)
	r.seedVerifyingFold(r.folded)
	r.seedVerifyingFold(r.missedFold)
	r.serveFoldWorkflows()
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
		path := "/api/internal/issues/" + key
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
		case child != nil && req.Method == http.MethodPost && req.URL.Path == path+"/tasks/"+heldMergeFoldTask+"/release":
			r.releaseFoldGrant(t, w, req, child)
		case req.Method == http.MethodPost && key != "" && strings.HasPrefix(req.URL.Path, path+"/runs/") &&
			strings.HasSuffix(req.URL.Path, "/end"):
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

func (r *heldMergeCloseLive) releaseFoldGrant(t *testing.T, w http.ResponseWriter, req *http.Request, c *heldMergeChild) {
	t.Helper()
	var release report.TaskReleaseInput
	if err := json.NewDecoder(req.Body).Decode(&release); err != nil {
		t.Errorf("decode the daemon's release of %s's task grant: %v", c.key, err)
		http.Error(w, "invalid release body", http.StatusBadRequest)
		return
	}
	if release.State != "closed" {
		r.board.mu.Lock()
		c.fold.openCalls++
		r.board.mu.Unlock()
		t.Errorf("the daemon tried to bring %s's task custody to the state %q", c.key, release.State)
		http.Error(w, "a folded issue must keep its grant closed", http.StatusConflict)
		return
	}
	input := dispatch.TaskReleaseClose{TeamRun: release.TeamRun, Attempt: release.Attempt, ReleaseID: release.ReleaseID}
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
	State     string    `json:"state"`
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
	if err := decoder.Decode(new(struct{})); !errors.Is(err, io.EOF) || end.State != "stopped" || end.EndedAt.IsZero() {
		t.Errorf("execution write to %s has the state %q, the end %v and trailing body error %v", req.URL.Path, end.State, end.EndedAt, err)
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
	wantPath := fmt.Sprintf("/api/internal/issues/%s/runs/%s/launches/%d/end", launch.Issue, launch.Attempt, launch.Launch)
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

// requireFoldState reads c's record before (closed false) or after (closed true) its fold at seq,
// and returns the time the record moved c at the fold (zero before it).
//
// The fold wrote its close on c's stored wait: Closed, and ClosedAtSeq as the fold's sequence
// (leaveCancelledChild, b73c02b3). The all-tree's merge 2e86ef42 dropped that write, as the
// combined tree had deleted the stored wait's writers with the Verifying close wait (db942625), so
// nothing writes Closed, and ClosedAtSeq's only writer is admission's stampMovePastQueuedClose, for
// a move past a queued close request, which a fold does not make. So the stored wait must keep the
// two unfinished checks and no close on both sides of the fold, the fold's sequence is required as
// c's Dispatch sequence, and the close time is c's issues.moved_at, which only MarkIssueMoved
// advances: the fold's application moves it past every reading before the fold, and a replay or a
// boot that c's sequence fences must not move it again.
func (r *heldMergeCloseLive) requireFoldState(c *heldMergeChild, seq int64, closed bool) time.Time {
	r.t.Helper()
	ctx := r.t.Context()
	wantPhase, wantStatus, wantTask := phase.Verifying, "testing", record.TaskWaiting
	if closed {
		var got api.Issue
		if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, r.d.stateMeets(func(s api.State) bool {
			issue, ok := s.Issues[c.key]
			if !ok {
				r.t.Fatalf("the state records no issue %s", c.key)
			}
			got = issue
			return got.Phase == phase.Done && got.Status == record.DoneStatus && got.Slot == nil && got.Generation == 1
		})) {
			r.fails("g-native-fold", "%s with slot %v after the committed cancellation", describeChild(c, got), got.Slot)
		}
		wantPhase, wantStatus, wantTask = phase.Done, record.DoneStatus, record.TaskLeft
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
		if wait.Closed != nil || wait.ClosedAtSeq != 0 || !slices.Equal(wait.Checks, c.fold.checks) {
			return fmt.Errorf("close wait is %+v, want the two unfinished checks unchanged and no close: the fold leaves the stored wait as it stood", wait)
		}
		switch {
		case closed && !issue.MovedAt.After(c.fold.movedBefore):
			return fmt.Errorf("the record moved the child at %s, want after %s, its last reading before the fold: the fold's application moves it",
				issue.MovedAt, c.fold.movedBefore)
		case closed:
			closedAt = issue.MovedAt
		case issue.MovedAt.After(c.fold.movedBefore):
			c.fold.movedBefore = issue.MovedAt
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

func describeChild(c *heldMergeChild, got api.Issue) string {
	held := ""
	if got.HeldFrom != "" || got.HoldReason != "" {
		held = fmt.Sprintf(" held from %s for %s,", got.HeldFrom, got.HoldReason)
	}
	return fmt.Sprintf("%s stands in %s,%s at status %s and generation %d", c.key, got.Phase, held, got.Status, got.Generation)
}
