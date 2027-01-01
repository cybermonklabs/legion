package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type closedRetroBoard struct {
	dispatch.Client
	board *pacedLaunchDispatch
	log   []json.RawMessage
}

func (b *closedRetroBoard) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}

func (b *closedRetroBoard) ListChildren(context.Context, string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}

func (b *closedRetroBoard) IssueEvent(_ context.Context, _ string, id int64) (json.RawMessage, bool, error) {
	for _, raw := range b.log {
		var event struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal(raw, &event); err != nil || event.ID == id {
			return raw, err == nil, err
		}
	}
	return nil, false, nil
}

func (b *closedRetroBoard) IssueRow(ctx context.Context, issue string) (dispatch.Issue, error) {
	shown, err := b.board.WorkflowSnapshot(ctx, issue)
	if err != nil {
		return dispatch.Issue{}, err
	}
	return dispatch.Issue{Key: shown.Issue, Project: shown.Project, Title: "Build the fixture", Status: shown.Status, Rank: "A",
		HandedOver: shown.Labeled, LastSeq: shown.Revision, ResolvedRepo: pacedLaunchRepo}, nil
}

func (b *closedRetroBoard) EventsPage(_ context.Context, issue string, after int64) (dispatch.EventPage, error) {
	return storedEventsPage(issue, after, b.log)
}

func (b *closedRetroBoard) EventsAfter(ctx context.Context, issue string, after int64) ([]json.RawMessage, error) {
	page, err := b.EventsPage(ctx, issue, after)
	return page.Events, err
}

func TestARemovedLabelReadBeforeTheCloseSparesTheRetro(t *testing.T) {
	t.Parallel()
	const closedAt, closeEvent, labelEvent = pacedLaunchRevision + 1, 12, 13
	const unlabelledAt = closedAt + 1
	closeHint := intake.IssueHint{Issue: custodyTestIssue, Revision: closedAt, Event: closeEvent, Kind: "issue.closed"}
	labelHint := intake.IssueHint{Issue: custodyTestIssue, Revision: unlabelledAt, Event: labelEvent, Kind: "issue.updated", Lifecycle: true}
	read := intake.IssueHint{Issue: custodyTestIssue, Revision: unlabelledAt, Reload: true}
	listing := intake.IssueHint{}
	for name, hints := range map[string][]intake.IssueHint{
		"the close, then the label":                   {closeHint, labelHint},
		"the label, then the close":                   {labelHint, closeHint},
		"a read of the current facts":                 {read},
		"a read of the current facts, then both late": {read, closeHint, labelHint},
		"a listing":                 {listing},
		"a listing, then both late": {listing, closeHint, labelHint},
		"a listing, then the label, then the close":         {listing, labelHint, closeHint},
		"the label, then a read of the current facts alone": {labelHint, read},
	} {
		for shows, lifecycle := range map[string]bool{"no lifecycle in the read": false, "the lifecycle in the read": true} {
			t.Run(name+", "+shows, func(t *testing.T) {
				t.Parallel()
				p := newRetroRig(t, "")
				p.deliverSettled()
				launch := p.launch()
				for statement, args := range map[string][]any{
					`update claims set state = 'idle', session = 'ses-retro' where token = $1`: {launch.Claim},
					`update task_agent_launches set session = 'ses-retro', process_locator = (select locator from claims where token = $1)
						where claim_token = $1`: {launch.Claim},
					`update issues set repo = $2, github_repo = $2, default_branch = 'main', dispatch_status = 'in_progress' where key = $1`: {p.issue, pacedLaunchRepo},
				} {
					if _, err := p.st.Pool().Exec(p.ctx, statement, args...); err != nil {
						t.Fatal(err)
					}
				}
				at := time.Now().UTC().Truncate(time.Microsecond)
				stored := func(id, seq int64, kind string, actor dispatch.Actor, change map[string]any) json.RawMessage {
					payload := map[string]any{"key": p.issue, "status": "done", "title": "Build the fixture", "rank": "A", "labels": []string{"legion"},
						"resolved_repo": pacedLaunchRepo, "closed_at": at}
					for field, value := range change {
						payload[field] = value
					}
					raw, err := json.Marshal(map[string]any{"id": id, "seq": seq, "type": kind, "issue_key": p.issue, "project": "LEGION",
						"created_at": at, "actor": actor, "payload": payload})
					if err != nil {
						t.Fatal(err)
					}
					return raw
				}
				person, daemon := dispatch.Actor{Kind: "user", ID: "a-person"}, dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession("LEGION")}
				board := &closedRetroBoard{board: p.dispatch, log: []json.RawMessage{
					stored(closeEvent, closedAt, "issue.closed", daemon, map[string]any{"changed": []string{"status", "closed_at"},
						"close": map[string]string{"disposition": "verified", "request_id": "ebdda92b-6eba-4bfc-b08e-890681975db9"}}),
					stored(labelEvent, unlabelledAt, "issue.updated", person, map[string]any{"changed": []string{"labels"}, "labels": []string{},
						"legion_label_change": "removed"}),
				}}
				p.dispatch.change(func() {
					p.dispatch.Client = board
					s := p.dispatch.snapshot
					s.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: launch.Launch, BindingID: launch.BindingID,
						Placement: &report.Placement{}, Session: "ses-retro"}}
					s.Open, s.Labeled, s.Status, s.Revision = false, false, "done", unlabelledAt
					s.People = &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{Value: "done", IssueRevision: unlabelledAt,
						Changed: &dispatch.WorkflowPeopleSource{EventID: closeEvent, Sequence: closedAt, At: at, Actor: daemon}}}
					if lifecycle {
						removed := &report.TaskLifecycleEvent{ID: labelEvent, Seq: unlabelledAt, Cause: "label_removed", By: p.issue, BySeq: unlabelledAt,
							Status: "done", Actor: report.TaskLifecycleActor{Kind: "user", ID: "a-person"}}
						s.Lifecycle = &report.TaskLifecycle{Last: removed, Holding: removed, HoldSeq: unlabelledAt, CloseSeq: closedAt,
							Readmission: &report.TaskReadmission{Close: &report.TaskLifecycleEventRef{ID: closeEvent, Seq: closedAt}, CloseWasRoot: true,
								RootStartFenceSeq: unlabelledAt}}
					}
				})
				engine := workflow.New(p.w.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
				p.w.admission = admit.New(p.w.records, engine, 1, "LEGION", quietLogger())
				p.w.taskIssues.lifecycleHandlers = admit.Handlers(p.w.records, "LEGION", engine, p.w.admission)
				var failed []string
				for _, hint := range hints {
					var err error
					if hint.Issue == "" {
						err = p.w.reconcileTaskAdmission(p.ctx, []dispatch.IssueSummary{{Key: p.issue, Title: "Build the fixture", Rank: "A",
							Status: "done", LastSeq: unlabelledAt, ResolvedRepo: pacedLaunchRepo}}, false)
					} else {
						err = p.w.taskIssues.reconcile(p.ctx, hint)
					}
					if err != nil {
						failed = append(failed, err.Error())
					}
					select {
					case <-p.applied:
					default:
					}
				}
				shown := readIssue(t, p.st.Pool(), p.issue)
				stops := p.stopsOf(launch.Claim)
				worker, found, err := p.st.ReadClaim(p.ctx, launch.Claim)
				if err != nil || !found {
					t.Fatalf("read the retro's claim: found %t, %v", found, err)
				}
				state := "the record: " + shown.Status + ", stopped by " + shown.StoppedBy
				if shown.ClosedOnChecksAt != nil {
					state += ", closed on its checks"
				}
				if len(stops) != 0 || worker.Session != "ses-retro" || shown.Status != "done" || len(failed) != 0 {
					t.Errorf("the retro was sent %v, its session is %q; %s, last taken %d; failed %v", stops, worker.Session, state, shown.LastDispatchSeq, failed)
				} else {
					t.Logf("the retro keeps its worker and its pod; %s, last taken %d", state, shown.LastDispatchSeq)
				}
			})
		}
	}
}
