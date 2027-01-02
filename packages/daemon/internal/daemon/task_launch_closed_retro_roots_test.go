package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type closedRetroBoard2 struct {
	dispatch.Client
	board  *pacedLaunchDispatch
	log    []json.RawMessage
	parent *string
}

func (b *closedRetroBoard2) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}

func (b *closedRetroBoard2) ListChildren(context.Context, string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}

func (b *closedRetroBoard2) IssueEvent(_ context.Context, _ string, id int64) (json.RawMessage, bool, error) {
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

func (b *closedRetroBoard2) IssueRow(ctx context.Context, issue string) (dispatch.Issue, error) {
	shown, err := b.board.WorkflowSnapshot(ctx, issue)
	if err != nil {
		return dispatch.Issue{}, err
	}
	return dispatch.Issue{Key: shown.Issue, Project: shown.Project, Parent: b.parent, Title: "Build the fixture", Status: shown.Status, Rank: "A",
		HandedOver: shown.Labeled, LastSeq: shown.Revision, ResolvedRepo: pacedLaunchRepo}, nil
}

func (b *closedRetroBoard2) EventsPage(_ context.Context, issue string, after int64) (dispatch.EventPage, error) {
	return storedEventsPage(issue, after, b.log)
}

func (b *closedRetroBoard2) EventsAfter(ctx context.Context, issue string, after int64) ([]json.RawMessage, error) {
	page, err := b.EventsPage(ctx, issue, after)
	return page.Events, err
}

type retroRead struct {
	kind string
	back int64
}

func TestARemovedLabelReadBeforeTheCloseSparesTheRetroOfEachRoot(t *testing.T) {
	t.Parallel()
	label, closing, listing := retroRead{kind: "issue.updated"}, retroRead{kind: "issue.closed", back: 1}, retroRead{kind: "listing"}
	for _, root := range []string{"free", "linked", "bound"} {
		for _, twice := range []bool{false, true} {
			for shape := range 4 {
				lifecycle, proven := shape%2 == 1, shape < 2
				for order, reads := range map[string][]retroRead{
					"close then label": {closing, label},
					"label then close": {label, closing},
					"a listing":        {listing},
				} {
					t.Run(fmt.Sprintf("%s, closed twice %t, proven %t, lifecycle %t, %s", root, twice, proven, lifecycle, order), func(t *testing.T) {
						t.Parallel()
						p := newRetroRig(t, "")
						exec := func(statement string, args ...any) {
							if _, err := p.st.Pool().Exec(p.ctx, statement, args...); err != nil {
								t.Fatal(err)
							}
						}
						var parent *string
						if root != "free" {
							parent = new(closedRetroRoot)
							p.asChildOf(closedRetroRoot)
							exec(`update issues set tree = key where key = $1`, p.issue)
							if root == "linked" {
								p.dispatch.change(func() { p.dispatch.snapshot.Parent = nil })
							}
						}
						p.deliverSettled()
						launch := p.launch()
						exec(`update claims set state = 'idle', session = 'ses-retro' where token = $1`, launch.Claim)
						exec(`update task_agent_launches set session = 'ses-retro', process_locator = (select locator from claims where token = $1)
							where claim_token = $1`, launch.Claim)
						exec(`update issues set repo = $2, github_repo = $2, default_branch = 'main', dispatch_status = 'in_progress', handed_over = true where key = $1`, p.issue, pacedLaunchRepo)
						at := time.Now().UTC().Truncate(time.Microsecond)
						board := &closedRetroBoard2{board: p.dispatch, parent: parent}
						person, daemon := dispatch.Actor{Kind: "user", ID: "a-person"}, dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession("LEGION")}
						seq := int64(pacedLaunchRevision)
						store := func(kind string, actor dispatch.Actor, change map[string]any) {
							seq++
							payload := map[string]any{"key": p.issue, "status": "done", "title": "Build the fixture", "rank": "A", "labels": []string{"legion"},
								"parent": parent, "resolved_repo": pacedLaunchRepo, "closed_at": at.Add(time.Duration(seq) * time.Second)}
							maps.Copy(payload, change)
							raw, err := json.Marshal(map[string]any{"id": seq + 5, "seq": seq, "type": kind, "issue_key": p.issue, "project": "LEGION",
								"created_at": at, "actor": actor, "payload": payload})
							if err != nil {
								t.Fatal(err)
							}
							board.log = append(board.log, raw)
						}
						closes := func(proven bool) {
							if !proven {
								store("issue.closed", person, map[string]any{"changed": []string{"status", "closed_at"},
									"close": map[string]string{"disposition": "ordinary", "request_id": "ebdda92b-6eba-4bfc-b08e-890681975db9"}})
								return
							}
							store("issue.closed", daemon, map[string]any{"changed": []string{"status", "closed_at"},
								"close": map[string]string{"disposition": "verified", "request_id": "ebdda92b-6eba-4bfc-b08e-890681975db9"}})
						}
						closes(twice || proven)
						var earlier int64
						if twice {
							earlier = seq
							store("issue.updated", person, map[string]any{"changed": []string{"status", "closed_at"}, "status": "todo", "closed_at": nil})
							closes(proven)
						}
						closedAt := seq
						store("issue.updated", person, map[string]any{"changed": []string{"labels"}, "labels": []string{}, "legion_label_change": "removed"})
						p.dispatch.change(func() {
							p.dispatch.Client = board
							s := p.dispatch.snapshot
							s.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: launch.Launch, BindingID: launch.BindingID,
								Placement: &report.Placement{}, Session: "ses-retro"}}
							s.Open, s.Labeled, s.Status, s.Revision = false, false, "done", seq
							s.People = &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{Value: "done", IssueRevision: seq,
								Changed: &dispatch.WorkflowPeopleSource{EventID: closedAt + 5, Sequence: closedAt, At: at, Actor: daemon}}}
							if lifecycle {
								removed := &report.TaskLifecycleEvent{ID: seq + 5, Seq: seq, Cause: "label_removed", By: p.issue, BySeq: seq,
									Status: "done", Actor: report.TaskLifecycleActor{Kind: "user", ID: "a-person"}}
								if parent != nil {
									removed.Parent = *parent
								}
								s.Lifecycle = &report.TaskLifecycle{Last: removed, Holding: removed, HoldSeq: seq, CloseSeq: closedAt,
									Readmission: &report.TaskReadmission{Close: &report.TaskLifecycleEventRef{ID: closedAt + 5, Seq: closedAt}, CloseWasRoot: root != "bound",
										PreviousRootCloseSeq: earlier, RootStartFenceSeq: seq}}
								if !proven {
									s.Lifecycle.Readmission.Close, s.Lifecycle.Readmission.CloseWasRoot, s.Lifecycle.Readmission.PreviousRootCloseSeq = nil, false, 0
									if twice {
										s.Lifecycle.Readmission.Close = &report.TaskLifecycleEventRef{ID: earlier + 5, Seq: earlier}
										s.Lifecycle.Readmission.CloseWasRoot = root != "bound"
									}
								}
							}
						})
						engine := workflow.New(p.w.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
						p.w.admission = admit.New(p.w.records, engine, 1, "LEGION", quietLogger())
						p.w.taskIssues.lifecycleHandlers = admit.Handlers(p.w.records, "LEGION", engine, p.w.admission)
						var failed []string
						for _, read := range reads {
							var err error
							if read.kind == "listing" {
								err = p.w.reconcileTaskAdmission(p.ctx, []dispatch.IssueSummary{{Key: p.issue, Parent: parent, Title: "Build the fixture", Rank: "A",
									Status: "done", LastSeq: seq, ResolvedRepo: pacedLaunchRepo}}, false)
							} else {
								at := seq - read.back
								err = p.w.taskIssues.reconcile(p.ctx, intake.IssueHint{Issue: p.issue, Revision: at, Event: at + 5, Kind: read.kind, Lifecycle: read.back == 0})
							}
							if err != nil {
								failed = append(failed, err.Error())
							}
							select {
							case <-p.applied:
							default:
							}
						}
						shown, stops := readIssue(t, p.st.Pool(), p.issue), p.stopsOf(launch.Claim)
						checked := shown.ClosedOnChecksAt != nil
						if len(stops) != 0 {
							t.Errorf("LOST %v: %s, by %q, proven %t, taken %d of %d, failed %v", stops, shown.Status, shown.StoppedBy, checked, shown.LastDispatchSeq, seq, failed)
							return
						}
						t.Logf("kept: %s, by %q, proven %t, taken %d of %d, failed %v", shown.Status, shown.StoppedBy, checked, shown.LastDispatchSeq, seq, failed)
					})
				}
			}
		}
	}
}
