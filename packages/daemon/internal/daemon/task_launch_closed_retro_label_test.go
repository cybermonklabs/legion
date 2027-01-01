package daemon

import (
	"context"
	"encoding/json"
	"errors"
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

func TestALabelRemovedFromAClosedRootSparesItsRunningRetro(t *testing.T) {
	t.Parallel()
	const closedAt, closeEvent, unlabelledAt, labelEvent = pacedLaunchRevision + 1, 12, pacedLaunchRevision + 2, 13
	for name, read := range map[string]func(*pacedLaunchRig) error{
		"read before the close": func(p *pacedLaunchRig) error {
			label := p.w.taskIssues.reconcile(p.ctx, intake.IssueHint{Issue: p.issue, Revision: unlabelledAt, Event: labelEvent, Kind: "issue.updated", Lifecycle: true})
			<-p.applied
			return errors.Join(label, p.w.taskIssues.reconcile(p.ctx, intake.IssueHint{Issue: p.issue, Revision: closedAt, Event: closeEvent, Kind: "issue.closed"}))
		},
		"read from a listing": func(p *pacedLaunchRig) error {
			return p.w.reconcileTaskAdmission(p.ctx, []dispatch.IssueSummary{{Key: p.issue, Title: "Build the fixture", Rank: "A",
				Status: "done", LastSeq: unlabelledAt, ResolvedRepo: pacedLaunchRepo}}, false)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newRetroRig(t, "")
			p.deliverSettled()
			launch, at := p.launch(), time.Now().UTC().Truncate(time.Microsecond)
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
			stored := func(id, seq int64, kind string, actor dispatch.Actor, labels []string, change map[string]any) json.RawMessage {
				payload := map[string]any{"key": p.issue, "status": "done", "title": "Build the fixture", "rank": "A", "labels": labels,
					"resolved_repo": pacedLaunchRepo, "closed_at": at}
				maps.Copy(payload, change)
				raw, err := json.Marshal(map[string]any{"id": id, "seq": seq, "type": kind, "issue_key": p.issue, "project": "LEGION",
					"created_at": at, "actor": actor, "payload": payload})
				if err != nil {
					t.Fatal(err)
				}
				return raw
			}
			p.dispatch.change(func() {
				p.dispatch.Client = &closedRetroBoard{board: p.dispatch, log: []json.RawMessage{
					stored(closeEvent, closedAt, "issue.closed", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession("LEGION")}, []string{"legion"},
						map[string]any{"changed": []string{"status", "closed_at"},
							"close": map[string]string{"disposition": "verified", "request_id": "ebdda92b-6eba-4bfc-b08e-890681975db9"}}),
					stored(labelEvent, unlabelledAt, "issue.updated", dispatch.Actor{Kind: "user", ID: "a-person"}, []string{},
						map[string]any{"changed": []string{"labels"}, "legion_label_change": "removed"}),
				}}
				s := p.dispatch.snapshot
				s.Open, s.Labeled, s.Status, s.Revision = false, false, "done", unlabelledAt
				s.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: launch.Launch, BindingID: launch.BindingID,
					Placement: &report.Placement{}, Session: "ses-retro"}}
			})
			engine := workflow.New(p.w.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
			p.w.admission = admit.New(p.w.records, engine, 1, "LEGION", quietLogger())
			p.w.taskIssues.lifecycleHandlers = admit.Handlers(p.w.records, "LEGION", engine, p.w.admission)
			if err := read(p); err != nil {
				t.Fatal(err)
			}
			if stops, closed := p.stopsOf(launch.Claim), readIssue(t, p.st.Pool(), p.issue); len(stops) != 0 || closed.Status != "done" {
				t.Fatalf("the label removed from the closed root queued %v for its running retro or its pod, and the record is %s; want no stop of either and done", stops, closed.Status)
			}
		})
	}
}
