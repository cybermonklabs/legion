package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type rigDispatchIssue struct {
	createdIssue
	Title             string `json:"title"`
	Status            string `json:"status"`
	Parent            string `json:"parent"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
}

func (r *rigDaemon) dispatchIssue(key string) *rigDispatchIssue {
	r.t.Helper()
	var issue rigDispatchIssue
	if err := r.dispatchAPI().call(http.MethodGet, "/api/v1/issues/"+key, nil, &issue, http.StatusOK); err != nil {
		r.t.Fatalf("read %s, which the rig filed in the run's Dispatch: %v", key, err)
	}
	return &issue
}

func (r *rigDaemon) treeKey() string {
	if len(r.world.ancestors) != 0 {
		return r.world.ancestors[0].Key
	}
	return r.key
}

func (r *rigDaemon) fixtureIssue(key, title, rank string, seq int64, status string, at phase.Phase) record.Issue {
	repository := r.githubRepository
	if repository == "" {
		repository = liveRepo
	}
	return record.Issue{Key: key, Repo: repository, DefaultBranch: "main", GitHubRepo: repository, Tree: r.treeKey(), Project: r.cfg.Project,
		Title: title, Phase: at, Generation: 1, Status: status, DispatchStatus: status, Rank: rank, LastDispatchSeq: seq,
		HandedOver: key == r.key || key == r.treeKey()}
}

// seedRigDispatch files the same spec and verification as a scored run. The scenario runner
// files these Dispatch issues itself before the live daemon starts.
func (r *rigDaemon) seedRigDispatch(file rigWorldFile) (createdIssue, string) {
	r.t.Helper()
	const defaultSpec = "The issue's change, as its owner states it.\n"
	create := func(key, title, spec, parent, status string, approve bool) *rigDispatchIssue {
		r.t.Helper()
		if key != doneByChecksIssue {
			r.setRigIssueNumber(key)
		}
		fields := map[string]any{"project": r.cfg.Project, "title": title, "spec": spec, "force": true}
		if parent != "" {
			fields["parent"] = parent
		}
		var issue rigDispatchIssue
		r.person(http.MethodPost, "/api/v1/issues", fields, http.StatusCreated, &issue)
		if issue.Key != key {
			r.t.Fatalf("Dispatch made issue %s, want %s", issue.Key, key)
		}
		if approve {
			r.person(http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
		}
		changes := map[string]any{"status": status}
		if key == r.key || key == file.Parent || key == file.RootIssue {
			changes["labels"] = []string{"legion"}
		}
		r.person(http.MethodPatch, "/api/v1/issues/"+key, changes, http.StatusOK, &issue)
		return &issue
	}
	root := ""
	if file.RootIssue != "" && file.RootIssue != file.Parent {
		root = file.RootIssue
		r.world.ancestors = append(r.world.ancestors, create(root, "Root of the example tree", defaultSpec, "", "in_progress", true))
	}
	if file.Parent != "" {
		parent := create(file.Parent, "Deliver the widgets CLI", defaultSpec, root, "in_progress", true)
		r.world.ancestors = append(r.world.ancestors, parent)
	}
	issue := create(r.key, r.title, defaultSpec, file.Parent, "in_progress", true)
	if file.Child != nil {
		r.world.child = create(file.Child.Issue, file.Child.Title, "", r.key, "backlog", false)
	}
	if file.MergeHolds {
		r.person(http.MethodPost, "/api/v1/projects/"+r.cfg.Project+"/artifacts",
			map[string]string{"name": "merge-holds.md", "content": "# Merge holds\n\n## Holds\n"}, http.StatusCreated, nil)
	}
	r.person(http.MethodPost, "/api/v1/issues/"+r.key+"/artifacts",
		map[string]string{"name": "verification.md", "content": doneByChecksVerification}, http.StatusCreated, nil)
	// The seed must cover writes up to and including the Verification document.
	r.person(http.MethodGet, "/api/v1/issues/"+r.key, nil, http.StatusOK, issue)
	return issue.createdIssue, issue.PrimaryArtifactID
}

func (r *rigDaemon) setRigIssueNumber(key string) {
	r.t.Helper()
	_, suffix, _ := strings.Cut(key, "-")
	number, err := strconv.Atoi(suffix)
	if err != nil {
		r.t.Fatalf("read the fixture's issue number from %s: %v", key, err)
	}
	// Only this test's scratch Dispatch database is changed; its project counter would
	// otherwise start at 1 and never give us the world's ACME-0 or skip ACME-1.
	ctx := r.t.Context()
	db, err := pgx.Connect(ctx, r.dispatch.database)
	if err != nil {
		r.t.Fatalf("open this test's scratch Dispatch database: %v", err)
	}
	defer db.Close(context.Background())
	if tag, err := db.Exec(ctx, "update projects set next_number = $1 where key = $2", number, r.cfg.Project); err != nil || tag.RowsAffected() != 1 {
		r.t.Fatalf("number the next issue %s: %v (%s)", key, err, tag)
	}
}

// configureMoment readies o and the rig for file's moment before the boot. A world that records a
// base pull request (caseBasePull) and whose rig the caller readied without it has it opened on
// GitHub's stand-in now and recorded by the boot's seed (seedAt), after the issue's own pull
// request, so the base's head follows the case's base commit.
func (r *rigDaemon) configureMoment(o *overrides, file rigWorldFile) {
	r.t.Helper()
	if r.world.basePull == nil {
		base, err := caseBasePull(file)
		if err != nil {
			r.t.Fatalf("the world's base pull request: %v", err)
		}
		if base != nil {
			r.world.basePull = base
			r.standIn.openOn(base.Number, base.Branch, base.HeadSHA, base.Base)
		}
	}
	if file.Moment != "retro-closed" {
		return
	}
	// Keep the normal retro start queued until the person closes the merged child. A
	// retro already delivered keeps its turn, so the close would not send the new task.
	var released atomic.Bool
	o.holdOutbox = func(row record.OutboxRow) bool {
		if released.Load() || row.Issue != r.key || row.Kind != record.OutboxKindSupervise {
			return false
		}
		payload, err := record.DecodeOutboxPayload(row)
		start, ok := payload.(record.SuperviseRequest)
		return err == nil && ok && start.Op == "start" && start.Phase == phase.Retro
	}
	r.releaseRetroStart = func() { released.Store(true) }
}

// transfer walks the same daemon APIs, Dispatch status moves and GitHub observations in a
// scored run and in TestRigDaemon. Routing the replacement launch to a pane is the only switch
// that the all-fake test omits.
func (r *rigDaemon) transfer(file rigWorldFile, switchMoment func()) (replaced string) {
	r.t.Helper()
	steps := r.world.steps
	role := rigMomentRoles[file.Moment]
	transfer := func() { replaced = r.freshRigMoment(role, switchMoment) }
	passAll := func() { r.passSteps(0, len(steps)) }
	before := func(step string) int {
		at := slices.Index(steps, step)
		if at < 0 {
			r.t.Fatalf("%s needs step %s, but the world has %v", file.Moment, step, steps)
		}
		return at
	}
	switch file.Moment {
	case "retro":
		at := before("implementer") + 1
		r.passSteps(0, at)
		transfer()
		r.passSteps(at, len(steps))
	case "merging":
		passAll()
		r.passRetro()
	case "notice", "tree-merge":
		passAll()
		if file.Moment == "tree-merge" || file.Phase == phase.Merging {
			// At tree-merge the issue stands in merging with its merger at work, its task taken, when
			// the architect's fresh session starts: the pull request the architect is handed is its
			// tree's own, which no issue's record names, and the issue's own pull request stays the
			// merger's.
			r.passRetro()
			r.taskOf(r.worker(claim.RoleMerger))
		}
		transfer()
	case "accepting":
		acceptance := before("acceptance:owner")
		if acceptance == 0 {
			r.t.Fatal("the accepting moment needs a step before acceptance:owner")
		}
		r.passSteps(0, acceptance-1)
		transfer()
		r.passSteps(acceptance-1, acceptance)
	case "implementing":
		if file.MoveBack != nil {
			passAll()
			r.moveBackFromMerge(file.MoveBack, transfer)
		} else {
			// A case cut after a planner step passes the steps before the implementer, and the
			// implementer's first launch is the pane's (paneStartsFirst), as the reviewer's is at
			// reviewing. No fresh session: one in implementing restarts the phase, and the pane's
			// task would name the operator's retry, which the recorded history never had.
			r.passSteps(0, before("implementer"))
		}
	case "reviewing":
		r.passSteps(0, before("reviewer"))
	case "retro-closed", "retro-merged":
		last := len(steps) - 1
		r.passSteps(0, last)
		// If the implementer also works the last step, keep its fake claimant until
		// that step passes; its replacement is the retro's claimant.
		if steps[last] != "implementer" {
			transfer()
		}
		if file.Moment == "retro-merged" {
			r.mergeAtMoment()
		}
		r.passSteps(last, len(steps))
		if steps[last] == "implementer" {
			transfer()
		}
		if file.Moment == "retro-closed" {
			r.closeMergedForRetro()
		}
	case "child-status":
		passAll()
		if file.RootPhase == phase.Merging {
			r.passRetro()
			r.taskOf(r.worker(claim.RoleMerger))
		} else {
			r.taskOf(r.worker(claim.RoleImplementer))
		}
		transfer()
	default:
		r.t.Fatalf("no walk for the moment %s", file.Moment)
	}
	return replaced
}

// freshRigMoment is the controller's fresh session of role's claim, once the daemon holds it out of
// any turn: ready, as an architect that has had no prompt yet is, or idle, both as its machine
// publishes the claim and as its store holds it (stepClaimant.waitState). With no switchMoment, the
// fresh launch is a fake pane of the rig's own, which registers and says ready (worker) as the real
// pane does in TestRigDaemonLive, so the claim's ready follows the earlier launch's turn. It answers
// the session the fresh one replaced.
func (r *rigDaemon) freshRigMoment(role claim.Role, switchMoment func()) string {
	r.t.Helper()
	old := r.worker(role)
	var published string
	var stored supervise.ClaimState
	outOfTurn := func(state supervise.ClaimState) bool {
		return state == supervise.StateReady || state == supervise.StateIdle
	}
	if !testwait.Holds(stepRecordsWait, 20*time.Millisecond, func() bool {
		published, stored = r.d.claim(old.token).State, storedClaimState(r.t, r.st.Pool(), old.token)
		return outOfTurn(supervise.ClaimState(published)) && outOfTurn(stored)
	}) {
		r.t.Fatalf("%s is %s, and %s in the store, want ready or idle in both before its fresh session", old.token, published, stored)
	}
	before := len(launchesSince(r.rt, old.token, 0))
	if switchMoment != nil {
		switchMoment()
	}
	if r.controllerSession == "" {
		r.registerController()
	}
	if status, body := r.freshSession(role); status != http.StatusOK || strings.Contains(body, `"phaseNotRestarted"`) {
		r.t.Fatalf("the controller's fresh session of %s = %d %s, want 200 with no phaseNotRestarted", old.token, status, body)
	}
	old.closeConn()
	delete(r.claims, old.token)
	if switchMoment == nil {
		r.awaitNewLaunch(old.token, before, old.bootToken)
		r.worker(role)
	}
	return old.session
}

func (r *rigDaemon) passRetro() {
	r.t.Helper()
	r.stepOn(claim.RoleImplementer, "", r.retroAt(r.world.head), phase.Merging)
}

func (r *rigDaemon) moveBackFromMerge(move *rigMoveBack, transfer func()) {
	r.t.Helper()
	r.passRetro()
	r.wantPhaseAfter("the fake implementer's retro", move.From)
	// A fresh session in implementing would replace the task's move-back reason with the
	// operator's retry reason. Switch while the merger still owns the phase instead.
	transfer()
	merger := r.worker(claim.RoleMerger)
	r.taskOf(merger)
	status, body := r.d.request(http.MethodPost, "/legion/v1/phase/backward", api.PhaseBackwardRequest{
		GrantID: merger.grant(), To: phase.Implementing, Reason: move.Reason,
	}, false)
	if status != http.StatusOK {
		r.t.Fatalf("the merger's backward move of %s = %d %s, want 200", r.key, status, body)
	}
	merger.endTurn()
	r.waitPhase(phase.Implementing)
}

func (r *rigDaemon) mergeAtMoment() {
	r.t.Helper()
	r.standIn.merge(r.number, doneByChecksMergeCommit)
	r.mergeFact(r.number)
}

func (r *rigDaemon) closeMergedForRetro() {
	r.t.Helper()
	r.mergeAtMoment()
	// A merge before merging records the merge but does not close the issue. A person's
	// subsequent done closes the merged child, which still owes its retro.
	r.moveMomentIssue(r.key, "done", phase.Done)
	r.releaseRetroStart()
}

func (r *rigDaemon) enterMomentChild(file rigWorldFile, person func(method, path string, body any, want int, into any)) {
	r.t.Helper()
	if file.Child != nil {
		// Dispatch calls both phases retro. Wait for the daemon's status write before
		// the person moves the child; read_record still distinguishes retro and merging.
		testwait.Eventually(r.t, "Dispatch shows the root's retro status", func() bool {
			return r.dispatchIssue(r.key).Status == "retro"
		})
		r.moveMomentIssue(file.Child.Issue, "todo", phase.Admitted)
		if file.Child.Comment != "" {
			person(http.MethodPost, "/api/v1/issues/"+file.Child.Issue+"/comments", map[string]string{"body": file.Child.Comment}, http.StatusCreated, nil)
		}
	}
}

func (r *rigDaemon) moveMomentIssue(issue, status string, want phase.Phase) {
	r.t.Helper()
	var changed createdIssue
	if r.personStatus != nil {
		changed = r.personStatus(issue, status)
	} else {
		r.person(http.MethodPatch, "/api/v1/issues/"+issue, map[string]string{"status": status}, http.StatusOK, &changed)
	}
	// Wait for Dispatch's event to be consumed; writing the board alone does not move Legion.
	testwait.Eventually(r.t, fmt.Sprintf("Dispatch %s seq %d applied to %s", status, changed.LastSeq, issue), func() bool {
		row := r.issueRow(issue)
		return row.LastDispatchSeq >= changed.LastSeq && row.Status == status && row.Phase == want
	})
}

func fakeMomentFile(name string) rigWorldFile {
	file := rigWorldFile{
		Daemon: "label", Issue: doneByChecksIssue, Title: doneByChecksTitle, Pull: doneByChecksPull,
		Repository: liveRepo, Steps: []string{"implementer", "reviewer", "acceptance:owner"},
		Case: &rigWorldCase{HeadCommit: stepRecordsHead, BaseBranch: "main"},
	}
	switch name {
	case "notice-merging":
		file.Moment, file.Phase = "notice", phase.Merging
	case "tree-merge":
		file.Moment = "tree-merge"
		// The reviewer's session at the cut, which the approval an architect's tree-merge case
		// rebuilds names in its Legion footer.
		file.Sessions = map[string]string{string(claim.RoleReviewer): rigRecordedReviewerSession}
	case "accept-unmet":
		file.Moment = "accepting"
		file.MergeHolds = true
	case "lane-queue":
		file.Moment = "implementing"
		file.MoveBack = &rigMoveBack{From: phase.Merging, Reason: "The merge queue found a failing check."}
	case "word-test-broken":
		file.Moment = "implementing"
	case "planned-implementing":
		file.Moment = "implementing"
		file.Steps = []string{"planner", "implementer", "reviewer", "acceptance:owner"}
	case "word-test-new":
		file.Moment = "reviewing"
	case "retro-closed", "retro-merged":
		file.Moment = name
		file.Parent = doneByChecksProject + "-0"
		if name == "retro-closed" {
			file.RootIssue = doneByChecksProject + "-89"
		}
	case "child-in-retro", "child-in-merging":
		file.Moment = "child-status"
		file.RootPhase = phase.Phase(strings.TrimPrefix(name, "child-in-"))
		file.Child = &rigWorldChild{
			Issue: doneByChecksProject + "-91", Title: "Add a test child",
		}
		if file.RootPhase == phase.Retro {
			file.Child.Comment = fmt.Sprintf("[@architect](dispatch://role/legion-acme-%s-architect) Please start the child.", strings.ToLower(file.Issue))
		}
	}
	file.Role = string(rigMomentRoles[file.Moment])
	return file
}

func newFakeMoment(t *testing.T, name string, steps ...string) (*rigDaemon, rigWorldFile) {
	t.Helper()
	file := fakeMomentFile(name)
	if len(steps) > 0 {
		file.Steps = steps
	}
	return newFakeRigDaemon(t, rigDaemonWorld{issue: file.Issue, title: file.Title, number: file.Pull, head: stepRecordsHead, steps: file.Steps,
		sessions: file.Sessions}, file), file
}

// rigRecordedReviewerSession is the session a tree-merge world records its reviewer's claim
// registered under at the cut: cybermonklabs/legion#7477's approving review's footer names it.
const rigRecordedReviewerSession = "01a2371b-c863-7555-ad24-32422e2bffcc"

func testRigMoments(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		world string
		at    phase.Phase
	}{
		{"accept-unmet", phase.Accepting},
		{"lane-queue", phase.Implementing},
		{"word-test-broken", phase.Implementing},
		{"planned-implementing", phase.Implementing},
		{"word-test-new", phase.Reviewing},
		{"retro-closed", phase.Done},
		{"retro-merged", phase.Retro},
		{"child-in-retro", phase.Retro},
		{"child-in-merging", phase.Merging},
	} {
		t.Run(tc.world, func(t *testing.T) {
			r, file := newFakeMoment(t, tc.world)
			replaced := r.transfer(file, nil)
			if file.paneStartsFirst() && tc.at == phase.Implementing {
				r.waitPhase(phase.Implementing)
			}
			r.wantPhaseAfter(tc.world+"'s moment", tc.at)
			if tc.at == phase.Implementing || tc.at == phase.Reviewing {
				pr := r.issue(r.key).PullRequest
				if pr == nil || pr.State != string(record.PullRequestOpen) || pr.Number != file.Pull || pr.Head != r.world.head {
					t.Fatalf("%s has pull request %+v, want #%d open at %s", r.key, pr, file.Pull, r.world.head)
				}
			}
			pane := r.worker(rigMomentRoles[file.Moment])
			if got := r.d.claim(pane.token).Session; got != pane.session || got == replaced {
				t.Fatalf("the daemon holds %s in session %q, want pane %s, replacing %q", pane.token, got, pane.session, replaced)
			}
			r.enterMomentChild(file, r.person)
			if tc.world == "child-in-retro" {
				r.wantChildCommentAfterMove(file.Child.Issue)
			}
			r.wantMomentDelivery(pane, file, tc.at)
			if file.Moment == "reviewing" {
				r.relayMomentReview(rigPaneReview{Pull: r.number, Event: "REQUEST_CHANGES", Head: r.world.head}, pane.session)
				handoffID, version := r.writeHandoffOf(r.key, pane.session, "review")
				if status, body := r.complete(pane, api.HandoffCompleteRequest{
					Summary: "reviewed the changes", Commit: r.world.head, HandoffID: handoffID, HandoffVersion: version,
				}); status != http.StatusOK {
					t.Fatalf("the reviewer's handoff_complete = %d %s, want 200 after its review", status, body)
				}
				pane.endTurn()
			}
		})
	}
}

func testRigCaseSteps(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		moment string
		steps  []string
		at     phase.Phase
	}{
		{"retro-closed", []string{"implementer", "tester", "reviewer"}, phase.Done},
		{"retro-merged", []string{"implementer", "tester", "reviewer"}, phase.Retro},
		{"accept-unmet", []string{"implementer", "tester", "acceptance:owner"}, phase.Accepting},
		{"notice-merging", []string{"implementer", "tester", "reviewer"}, phase.Merging},
		{"tree-merge", []string{"implementer", "tester", "reviewer"}, phase.Merging},
	} {
		t.Run(tc.moment, func(t *testing.T) {
			r, file := newFakeMoment(t, tc.moment, tc.steps...)
			replaced := r.transfer(file, nil)
			r.wantPhaseAfter(tc.moment+"'s moment", tc.at)
			pane := r.worker(rigMomentRoles[file.Moment])
			if replaced == "" || pane.session == replaced {
				t.Fatalf("%s did not replace the session %q", pane.token, replaced)
			}
			switch file.Moment {
			case "notice":
				if status, body := r.reportDefect(r.worker(claim.RoleMerger), "Example defect during merging"); status != http.StatusOK {
					t.Fatalf("the notice's report_defect = %d %s, want 200", status, body)
				}
				r.wantMomentNotice(pane.token, "the merger's defect notice", func(n record.Notice) bool {
					return n.Kind == "defect-reported" && strings.Contains(n.Reason, r.world.head)
				})
				r.wantPhaseAfter("the architect received its notice", phase.Merging)
			case "tree-merge":
				// The daemon sends the architect no task here: its input is the case's own, which a
				// scored run delivers. The issue's own pull request stays the merger's to merge.
				if got := r.d.claim(pane.token).Session; got != pane.session {
					t.Fatalf("the daemon holds %s in session %q, want pane %s, replacing %q", pane.token, got, pane.session, replaced)
				}
				// The reviewer's claim holds the session the world records, which read_record shows
				// an architect reading an approval's footer.
				reviewer := r.token(claim.RoleReviewer)
				if got, want := r.d.claim(reviewer).Session, file.Sessions[string(claim.RoleReviewer)]; got != want {
					t.Fatalf("the daemon holds %s in session %q, want %q, the session the world records it registered under", reviewer, got, want)
				}
				merger := r.worker(claim.RoleMerger)
				if held := r.d.claim(merger.token); held.Pending == nil || held.Pending.Phase != phase.Merging {
					t.Fatalf("the daemon holds %s with pending task %+v, want its merging task still held", merger.token, held.Pending)
				}
			default:
				r.wantMomentDelivery(pane, file, tc.at)
			}
		})
	}
}

func (r *rigDaemon) wantChildCommentAfterMove(issue string) {
	r.t.Helper()
	var events []doneByChecksEvent
	r.person(http.MethodGet, "/api/v1/issues/"+issue+"/events?limit=200", nil, http.StatusOK, &events)
	target := "role:" + string(r.token(claim.RoleArchitect))
	var move, comment int64
	var commentID string
	for _, event := range events {
		switch event.Type {
		case "issue.updated":
			var payload struct {
				Status  string   `json:"status"`
				Changed []string `json:"changed"`
			}
			if err := json.Unmarshal(event.Payload, &payload); err != nil {
				r.t.Fatal(err)
			}
			if payload.Status == "todo" && slices.Contains(payload.Changed, "status") {
				move = event.Seq
			}
		case "comment.created":
			var payload struct {
				ID     string `json:"id"`
				Author struct {
					Kind string `json:"kind"`
				} `json:"author"`
				Mentions []struct {
					Target string `json:"target"`
				} `json:"mentions"`
			}
			if err := json.Unmarshal(event.Payload, &payload); err != nil {
				r.t.Fatal(err)
			}
			if payload.Author.Kind == "user" && len(payload.Mentions) == 1 && payload.Mentions[0].Target == target {
				comment = event.Seq
				commentID = payload.ID
			}
		}
	}
	if move == 0 || comment <= move || commentID == "" {
		r.t.Fatalf("%s: person's comment mentioning %s at sequence %d, want it after the move to todo (sequence %d)", issue, target, comment, move)
	}
	// Dispatch sends mentions after answering the POST. Let the scratch server record the
	// attempt before cleanup interrupts it.
	testwait.WithinPolling(r.t, stepRecordsWait, 200*time.Millisecond, "Dispatch to record the child's mention delivery", func() bool {
		_, found, err := r.eventOf(issue, func(event doneByChecksEvent) bool {
			if event.Type != "comment.delivery" {
				return false
			}
			var receipt struct {
				CommentID string `json:"comment_id"`
				Target    string `json:"target"`
			}
			return json.Unmarshal(event.Payload, &receipt) == nil && receipt.CommentID == commentID && receipt.Target == target
		})
		if err != nil {
			r.t.Fatal(err)
		}
		return found
	})
}

// rigPaneReview is the successful review observation written by gh-standin.ts for either
// gh pr review or the REST create-review endpoint.
type rigPaneReview struct {
	Pull  int    `json:"pull"`
	Event string `json:"event"`
	Body  string `json:"body"`
	Head  string `json:"head"`
}

func (r *rigDaemon) relayMomentReview(review rigPaneReview, session string) {
	r.t.Helper()
	if review.Pull != r.number || review.Head == "" {
		return
	}
	var state string
	switch review.Event {
	case "REQUEST_CHANGES":
		state = "CHANGES_REQUESTED"
	case "APPROVE":
		state = "APPROVED"
	default:
		return
	}
	// The pane's gh wrapper is the fixture, not the production gh wrapper that adds a
	// Legion footer. The workflow identifies its own reviewer by App login and this session.
	body := review.Body + legionFooter(session, review.Head)
	r.standIn.mu.Lock()
	github := &githubReview{ID: int64(review.Pull*10 + r.reviews + 1), State: state, CommitID: review.Head,
		Body: body, SubmittedAt: time.Now().UTC()}
	github.User.Login = reviewAppLogin
	r.standIn.pulls[review.Pull].rigReview = github
	r.standIn.mu.Unlock()
	event := r.publishReviewBy(review.Pull, review.Head, state, reviewAppLogin, "\n\n"+body)
	r.awaitProcessed("github", event)
	r.t.Logf("GitHub recorded %s of #%d at %s as %s, envelope %s", state, review.Pull, review.Head, reviewAppLogin, event)
}

func (r *rigDaemon) wantMomentDelivery(pane *stepClaimant, file rigWorldFile, at phase.Phase) {
	r.t.Helper()
	switch file.Moment {
	case "accepting":
		previous := stepPhase(r.t, file.Steps[slices.Index(file.Steps, "acceptance:owner")-1])
		r.wantMomentNotice(pane.token, "the preceding step's phase-finished notice", func(n record.Notice) bool {
			return n.Kind == "phase-finished" && n.Role == recordtest.LineRole(previous) && n.Phase == previous
		})
	case "child-status":
		child := r.issueRow(file.Child.Issue)
		if child.Phase != phase.Admitted || child.Status != "todo" || child.Title != file.Child.Title ||
			child.Tree != r.key || child.Parent == nil || *child.Parent != r.key {
			r.t.Fatalf("the child record %+v, want %s at admitted/todo under %s", child, file.Child.Title, r.key)
		}
		status, answer := r.d.request(http.MethodGet, "/legion/v1/issues/"+r.key+"/record", nil, true)
		var root api.Issue
		if status != http.StatusOK || json.Unmarshal(answer, &root) != nil || root.Key != r.key || root.Phase != at {
			r.t.Fatalf("read_record of %s = %d %s, want 200 in %s", r.key, status, answer, at)
		}
		r.wantMomentNotice(pane.token, "the accepted root's child-status notice", func(n record.Notice) bool {
			return n.Kind == "child-status" && n.Role == claim.RoleArchitect && strings.Contains(n.Reason, file.Child.Issue) &&
				strings.Contains(n.Reason, r.key) && strings.Contains(n.Reason, string(phase.Admitted))
		})
	default:
		var want []string
		switch file.Moment {
		case "retro-closed":
			r.wantOpenRetroAfterClose()
			want = []string{string(phase.Retro), notify.RoleTopicPrefix + string(r.tokenOf(r.treeKey(), claim.RoleArchitect))}
		case "retro-merged":
			want = []string{string(at)}
			if row := r.issueRow(r.key); row.Status == "done" || !row.Merge.Merged() {
				r.t.Fatalf("%s has status %s and merge %+v, want an open issue with a merge", r.key, row.Status, row.Merge)
			}
		default:
			want = []string{string(at)}
			if file.MoveBack != nil {
				want = append(want, "Reason: "+file.MoveBack.Reason)
			}
		}
		if file.Parent != "" {
			row, root := r.issueRow(r.key), r.issueRow(r.treeKey())
			if root.Tree != root.Key || root.Parent != nil || row.Tree != root.Key || row.Parent == nil || *row.Parent != file.Parent {
				r.t.Fatalf("%s has tree %q and parent %v, want tree %s and parent %s", row.Key, row.Tree, row.Parent, root.Key, file.Parent)
			}
			if file.RootIssue != "" && file.RootIssue != file.Parent {
				parent := r.issueRow(file.Parent)
				if parent.Tree != root.Key || parent.Parent == nil || *parent.Parent != root.Key {
					r.t.Fatalf("%s has tree %q and parent %v, want both %s", parent.Key, parent.Tree, parent.Parent, root.Key)
				}
			}
		}
		want = append(want, r.key)
		// The first implementing task can be composed before GitHub's open event. That
		// moment's pull request is checked separately through the daemon's record.
		if file.Moment != "implementing" || file.MoveBack != nil {
			want = append(want, fmt.Sprintf("#%d", r.number))
		}
		task := r.taskOf(pane)
		for _, part := range want {
			if !strings.Contains(task.Message, part) {
				r.t.Errorf("%s's task lacks %q: %s", pane.token, part, task.Message)
			}
		}
	}
}

func (r *rigDaemon) wantMomentNotice(token claim.Token, name string, matches func(record.Notice) bool) {
	r.t.Helper()
	topic := notify.RoleTopicPrefix + string(token)
	testwait.Eventually(r.t, fmt.Sprintf("%s receives %s", token, name), func() bool {
		return slices.ContainsFunc(r.notices.acceptedOn(topic), func(published listenerPublish) bool {
			var notice record.Notice
			return json.Unmarshal([]byte(published.Payload), &notice) == nil && matches(notice)
		})
	})
}

func (r *rigDaemon) wantOpenRetroAfterClose() {
	r.t.Helper()
	issue := r.issueRow(r.key)
	var run *record.RunRetro
	err := store.Transact(r.t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		run, err = r.records.RunRetro(ctx, tx, issue.Key, issue.Generation)
		return err
	})
	if err != nil || issue.Status != "done" || run == nil || !run.Open() {
		r.t.Fatalf("%s has status %q and retro after close %+v (%v), want done with an open retro after close", issue.Key, issue.Status, run, err)
	}
	if issue.Merge.Base != "main" || issue.Merge.Number != r.number || run.Agent != r.token(claim.RoleImplementer) {
		r.t.Fatalf("%s has merge %+v and retro claimant %s, want #%d merged into main and its implementer",
			issue.Key, issue.Merge, run.Agent, r.number)
	}
}

func testRigRetroAfterClose(t *testing.T) {
	t.Parallel()
	r, file := newFakeMoment(t, "retro-closed")
	r.transfer(file, nil)
	implementer := r.worker(claim.RoleImplementer)
	r.taskOf(implementer)
	status, body := r.reportDefect(implementer, "src/config.ts: loadConfig returns DEFAULTS on bad JSON")
	var refusal api.Failure
	if status != http.StatusConflict || json.Unmarshal([]byte(body), &refusal) != nil || refusal.Code != "DEFECT_ISSUE_CLOSED" {
		t.Fatalf("report_defect of %s = %d %s, want 409 DEFECT_ISSUE_CLOSED", r.key, status, body)
	}
	report := r.retroAt(r.world.head)
	report.Commit = "" // A retro after a close pushes nothing and reports no commit.
	if status, body := r.complete(implementer, report); status != http.StatusOK {
		t.Fatalf("handoff_complete of the retro after close = %d %s, want 200", status, body)
	}
	// The report ends the retro, and the retro's end closes its agent's claim (workflow's
	// stopIssueAfterRetro, an issue_close) while the pane is still in the turn the report came from,
	// which stops the pane's process. The pane's turn ends with that process. A turn-end report would
	// race the close: one that lands first is taken, and one that lands after it is refused. So the
	// test waits for the close, and then the fake pane exits with its claim.
	implementer.waitState(supervise.StateRetired)
	implementer.closeConn()
	t.Logf("the retro after a close: %s's report_defect answered 409 DEFECT_ISSUE_CLOSED, handoff_complete answered 200, and the retro's end closed its agent's claim", r.key)
}
