package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core/taskgraph"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// approvalPlanBoard is the Dispatch of a running issue whose source or verification a person
// approves. It serves the issue's workflow, the approval event and the approved document, and it
// records each plan version the daemon writes and each task the daemon takes.
type approvalPlanBoard struct {
	*readyWorkerDispatch
	snapshot  *dispatch.WorkflowSnapshot
	events    map[int64]json.RawMessage
	artifacts []dispatch.Artifact
	blocks    []dispatch.DocumentBlock
	plans     []string
	takes     []string
}

func (b *approvalPlanBoard) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	if issue != b.snapshot.Issue {
		return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound, Message: "the test board shows only " + b.snapshot.Issue}
	}
	return *b.snapshot, nil
}

func (b *approvalPlanBoard) PutTaskPlan(_ context.Context, issue, id string, write dispatch.TaskPlanWrite) (dispatch.WorkflowPlan, error) {
	b.plans = append(b.plans, fmt.Sprintf("%s plan %s generation %d from %q with %d tasks", issue, id, write.Generation, write.Source, len(write.Tasks)))
	return dispatch.WorkflowPlan{ID: id, Generation: int64(write.Generation), Source: write.Source, Tasks: write.Tasks}, nil
}

func (b *approvalPlanBoard) TakeTask(_ context.Context, issue, task string, _ dispatch.TaskTake) (dispatch.TaskGrant, error) {
	b.takes = append(b.takes, issue+" task "+task)
	return dispatch.TaskGrant{}, &dispatch.Error{Status: http.StatusConflict, Message: "the test board grants no task"}
}

func (b *approvalPlanBoard) OutsideTaskGrants(context.Context, string) ([]dispatch.OutsideTaskGrant, error) {
	return nil, nil
}

func (b *approvalPlanBoard) IssueEvent(_ context.Context, _ string, id int64) (json.RawMessage, bool, error) {
	raw, found := b.events[id]
	return raw, found, nil
}

func (b *approvalPlanBoard) EventsPage(_ context.Context, issue string, after int64) (dispatch.EventPage, error) {
	return storedEventsPage(issue, after, slices.Collect(maps.Values(b.events)))
}

func (b *approvalPlanBoard) EventsAfter(ctx context.Context, issue string, after int64) ([]json.RawMessage, error) {
	page, err := b.EventsPage(ctx, issue, after)
	return page.Events, err
}

func (b *approvalPlanBoard) ParkedLabelled(context.Context, string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}

func (b *approvalPlanBoard) Artifacts(context.Context, string) ([]dispatch.Artifact, error) {
	return b.artifacts, nil
}

func (b *approvalPlanBoard) VersionBlocks(context.Context, string, int) ([]dispatch.DocumentBlock, error) {
	return b.blocks, nil
}

// A person approves a version of the issue's source that changes a requirement the running tester
// serves, or a version of its verification that changes a check, while the issue's owner plan is
// selected and two of its tasks run. The daemon reads the approval event and Dispatch's workflow
// after it through the issue worker, as it does in production. It registers no plan version,
// relays none to Dispatch and asks no plan task for one, and the running tester keeps its launch,
// its process and the task it was given. The control is the same pass over the workflow with no
// selected plan: the daemon then registers the default plan, so the board sees a plan write.
func TestAnApprovalWhileTasksRunRegistersAsksAndRelaysNoPlanVersion(t *testing.T) {
	t.Parallel()
	const person, spec, verification = "alice", "spec", "verification"
	for _, tc := range []struct {
		name     string
		artifact string
		approved int
	}{
		{name: "a source version that changes a requirement the tester serves", artifact: spec, approved: 4},
		{name: "a verification version that changes a check", artifact: verification, approved: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTaskReadyWorkerRig(t)
			ctx := t.Context()
			key := rig.issue.Key
			team := rig.slot.TeamRun
			requirement := "dispatch://" + key + "/spec#b-limit"
			planDocument, planVersion := "plan", 3
			tester := rig.current().Definition
			build := dispatch.WorkflowTask{ID: "build", Role: "implementer", Agent: "implementer", Repository: rig.issue.Repo, Merges: new(false)}
			rig.slot.ID, rig.slot.Role, rig.slot.Serves = tester.ID, tester.Role, &requirement
			buildAttempt := dispatch.WorkflowAttempt{ID: "4f6c2a9e-1b3d-4e58-9a07-c2d8e1f5b643", TaskKey: build.ID, TeamRun: team, Current: true,
				Definition: build, Launches: []dispatch.WorkflowLaunch{{Number: 1, Session: "ses-builder",
					Placement: &rig.client.placement}}}
			rig.snapshot.Labeled, rig.snapshot.Status, rig.snapshot.Revision = true, "in_progress", 7
			rig.snapshot.Repository = &rig.issue.Repo
			rig.snapshot.Admission = dispatch.WorkflowAdmission{Eligible: true}
			rig.snapshot.Plan = &dispatch.WorkflowPlan{ID: "selected", Generation: 1, Source: "owner", ArtifactID: &planDocument,
				Version: &planVersion, Tasks: []dispatch.WorkflowTask{tester, build}}
			rig.snapshot.Tasks = []dispatch.WorkflowTaskSlot{rig.slot,
				{ID: build.ID, Key: build.ID, Role: build.Role, Serves: new("dispatch://" + key + "/spec#b-order"), TeamRun: team,
					Attempt: buildAttempt.ID, ReadinessRevision: 5}}
			rig.snapshot.Attempts = append(rig.snapshot.Attempts, buildAttempt)
			rig.snapshot.Approval = dispatch.WorkflowApprovalBasis{Required: true, Approved: true, Revision: 7, Cited: []dispatch.WorkflowApprovalInput{
				{ArtifactID: spec, Name: "spec", Version: 2, Approved: true}, {ArtifactID: verification, Name: "verification", Version: 2, Approved: true}}}

			approval := issueEvent(key, 8, "artifact.approved", dispatch.Actor{Kind: "user", ID: person},
				map[string]any{"artifact_id": tc.artifact, "version": tc.approved, "kind": "person"})
			board := &approvalPlanBoard{readyWorkerDispatch: rig.client, snapshot: &rig.snapshot,
				events: map[int64]json.RawMessage{1008: approval},
				artifacts: []dispatch.Artifact{{ID: spec, Kind: "doc", Primary: true, Role: "spec", LatestVersion: 4},
					{ID: verification, Kind: "doc", Role: dispatch.ArtifactRoleVerification, LatestVersion: 3}},
				blocks: []dispatch.DocumentBlock{{ID: "limit-check", Type: record.CheckBlockType, Attributes: map[string]string{"run": "go test ./..."}}}}
			rig.tasks.dispatch, rig.tasks.records, rig.tasks.log = board, rig.records, quietLogger()
			rig.tasks.engine, rig.tasks.handlers = rig.engine, []intake.Handler{rig.engine}
			defaults := []taskgraph.Role{{Name: "implementer", Type: "implementation"}, {Name: "reviewer", Type: "review"}}
			queue, err := newTaskIssueQueue(rig.tasks, board, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
				return rig.tasks.applyTaskSnapshot(ctx, snapshot, board, defaults)
			})
			if err != nil {
				t.Fatal(err)
			}
			life, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			queue.life = life
			rig.tasks.taskIssues = queue
			pass := func(stage string, hint intake.IssueHint) {
				t.Helper()
				if err := queue.reconcile(ctx, hint); err != nil {
					t.Fatalf("%s: %v", stage, err)
				}
				rig.follow()
				testwait.Returns(t, "the tester's machine's decisions in flight to end", rig.machine.Wait)
			}
			storedPlans := func() (rows int) {
				t.Helper()
				if err := rig.pool.QueryRow(ctx, `select count(*) from issue_plans where issue = $1`, key).Scan(&rows); err != nil {
					t.Fatalf("count the plans the daemon holds of %s: %v", key, err)
				}
				return rows
			}

			if _, err := rig.pool.Exec(ctx, `update issues set last_dispatch_seq = 7 where key = $1`, key); err != nil {
				t.Fatalf("record that the daemon read %s through revision 7: %v", key, err)
			}
			pass("read the running issue before the approval", intake.IssueHint{Issue: key, Reload: true})
			if len(board.plans) != 0 || len(board.takes) != 0 {
				t.Fatalf("premise: before the approval the daemon wrote plans %v and took tasks %v, want neither while the owner plan is selected",
					board.plans, board.takes)
			}
			working, prompts, starts, outbox, held := rig.latest(), len(rig.conn.Prompts()), rig.starts(), rig.outboxText(), storedPlans()
			if working.Launch != 1 || working.EndedAt != nil || working.ProcessGeneration == 0 {
				t.Fatalf("premise: the tester's launch is %+v, want launch 1 running before the approval", working)
			}

			version := tc.approved
			for i := range rig.snapshot.Approval.Cited {
				if rig.snapshot.Approval.Cited[i].ArtifactID == tc.artifact {
					rig.snapshot.Approval.Cited[i].Version = version
				}
			}
			rig.snapshot.Revision, rig.snapshot.Approval.Revision = 8, 8
			pass("read the approval", intake.IssueHint{Issue: key, Revision: 8, Event: 1008, Kind: "artifact.approved"})

			if len(board.plans) != 0 {
				t.Fatalf("after the person approved version %d of %s the daemon wrote plan versions %v to Dispatch, want none: the approval alone asks for no plan version",
					version, tc.artifact, board.plans)
			}
			if len(board.takes) != 0 {
				t.Fatalf("after the approval the daemon took tasks %v, want none: no task is asked for a plan version", board.takes)
			}
			if got := storedPlans(); got != held {
				t.Fatalf("after the approval the daemon holds %d plans of %s, want the %d it held before: it registers no plan version", got, key, held)
			}
			if l := rig.latest(); l.Launch != working.Launch || l.BindingID != working.BindingID || l.EndedAt != nil ||
				l.ProcessGeneration != working.ProcessGeneration || rig.starts() != starts {
				t.Fatalf("after the approval the tester's latest launch is %+v after %d more starts, want launch %d under binding %s still running and no start",
					l, rig.starts()-starts, working.Launch, working.BindingID)
			}
			if pending := rig.claim().Pending; pending == nil || pending.ID != working.BindingID {
				t.Fatalf("after the approval the tester holds %+v, want the task of launch %d as it was given", pending, working.Launch)
			}
			if got := len(rig.conn.Prompts()); got != prompts {
				t.Fatalf("the approval sent %d prompts, want none: %+v", got-prompts, rig.conn.Prompts()[prompts:])
			}
			if got := rig.outboxText(); got != outbox {
				t.Fatalf("the approval queued outbox rows %s, want those before it, %s, alone", got, outbox)
			}

			rig.snapshot.Plan = nil
			pass("control: read the issue with no selected plan", intake.IssueHint{Issue: key, Reload: true})
			if len(board.plans) != 1 || !strings.Contains(board.plans[0], `from "default"`) {
				t.Fatalf("control: with no selected plan the daemon wrote plans %v, want the default plan once: the board must see a plan write", board.plans)
			}
		})
	}
}
