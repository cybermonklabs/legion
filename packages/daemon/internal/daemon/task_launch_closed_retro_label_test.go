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
	board  *pacedLaunchDispatch
	log    []json.RawMessage
	parent *string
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
	return dispatch.Issue{Key: shown.Issue, Project: shown.Project, Parent: b.parent, Title: "Build the fixture", Status: shown.Status, Rank: "A",
		HandedOver: shown.Labeled, LastSeq: shown.Revision, ResolvedRepo: pacedLaunchRepo}, nil
}

func (b *closedRetroBoard) EventsPage(_ context.Context, issue string, after int64) (dispatch.EventPage, error) {
	return storedEventsPage(issue, after, b.log)
}

func (b *closedRetroBoard) EventsAfter(ctx context.Context, issue string, after int64) ([]json.RawMessage, error) {
	page, err := b.EventsPage(ctx, issue, after)
	return page.Events, err
}

func TestACloseReadLateSparesTheRunningRetroOfItsRoot(t *testing.T) {
	t.Parallel()
	label := func(p *pacedLaunchRig, _ *string) error {
		return p.w.taskIssues.reconcile(p.ctx, intake.IssueHint{Issue: p.issue, Revision: pacedLaunchRevision + 2, Event: 13, Kind: "issue.updated", Lifecycle: true})
	}
	for name, tc := range map[string]struct {
		linked, bound, reopened, byPerson bool
		read                              func(*pacedLaunchRig, *string) error
	}{
		"linked, its label removed after the close": {linked: true, read: label},
		"bound, its label removed after the close": {linked: true, bound: true, read: func(p *pacedLaunchRig, parent *string) error {
			return p.w.reconcileTaskAdmission(p.ctx, []dispatch.IssueSummary{{Key: p.issue, Parent: parent, Title: "Build the fixture", Rank: "A",
				Status: "done", LastSeq: pacedLaunchRevision + 2, ResolvedRepo: pacedLaunchRepo}}, false)
		}},
		"with no parent, set to todo by a session after the close":              {reopened: true, read: label},
		"with no parent, closed by a person, its label removed after the close": {byPerson: true, read: label},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newRetroRig(t, "")
			exec := func(statement string, args ...any) {
				if _, err := p.st.Pool().Exec(p.ctx, statement, args...); err != nil {
					t.Fatal(err)
				}
			}
			var parent *string
			if tc.linked {
				parent = new(closedRetroRoot)
				p.asChildOf(closedRetroRoot)
				exec(`update issues set tree = key where key = $1`, p.issue)
			}
			p.deliverSettled()
			launch, at := p.launch(), time.Now().UTC().Truncate(time.Microsecond)
			exec(`update claims set state = 'idle', session = 'ses-retro' where token = $1`, launch.Claim)
			exec(`update task_agent_launches set session = 'ses-retro', process_locator = (select locator from claims where token = $1)
				where claim_token = $1`, launch.Claim)
			exec(`update issues set repo = $2, github_repo = $2, default_branch = 'main', dispatch_status = 'in_progress', handed_over = true where key = $1`,
				p.issue, pacedLaunchRepo)
			stored := func(past int64, kind string, actor dispatch.Actor, change map[string]any) json.RawMessage {
				payload := map[string]any{"key": p.issue, "status": "done", "title": "Build the fixture", "rank": "A", "labels": []string{"legion"},
					"parent": parent, "resolved_repo": pacedLaunchRepo, "closed_at": at}
				maps.Copy(payload, change)
				raw, err := json.Marshal(map[string]any{"id": 11 + past, "seq": pacedLaunchRevision + past, "type": kind, "issue_key": p.issue,
					"project": "LEGION", "created_at": at, "actor": actor, "payload": payload})
				if err != nil {
					t.Fatal(err)
				}
				return raw
			}
			moved := stored(2, "issue.updated", dispatch.Actor{Kind: "user", ID: "a-person"},
				map[string]any{"changed": []string{"labels"}, "labels": []string{}, "legion_label_change": "removed"})
			if tc.reopened {
				moved = stored(2, "issue.updated", dispatch.Actor{Kind: "session", ID: "ses-other"},
					map[string]any{"changed": []string{"status", "closed_at"}, "status": "todo", "closed_at": nil})
			}
			closer, disposition := dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession("LEGION")}, "verified"
			if tc.byPerson {
				closer, disposition = dispatch.Actor{Kind: "user", ID: "a-person"}, "ordinary"
			}
			p.dispatch.change(func() {
				p.dispatch.Client = &closedRetroBoard{board: p.dispatch, parent: parent, log: []json.RawMessage{
					stored(1, "issue.closed", closer, map[string]any{"changed": []string{"status", "closed_at"},
						"close": map[string]string{"disposition": disposition, "request_id": "ebdda92b-6eba-4bfc-b08e-890681975db9"}}), moved}}
				s := p.dispatch.snapshot
				s.Open, s.Labeled, s.Status, s.Revision = false, false, "done", pacedLaunchRevision+2
				if tc.reopened {
					s.Open, s.Labeled, s.Status = true, true, "todo"
				}
				if !tc.bound {
					s.Parent = nil
				}
				s.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: launch.Launch, BindingID: launch.BindingID,
					Placement: &report.Placement{}, Session: "ses-retro"}}
			})
			engine := workflow.New(p.w.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
			p.w.admission = admit.New(p.w.records, engine, 1, "LEGION", quietLogger())
			p.w.taskIssues.lifecycleHandlers = admit.Handlers(p.w.records, "LEGION", engine, p.w.admission)
			if err := tc.read(p, parent); err != nil && !errors.Is(err, intake.ErrTaskReopenNotAdmitted) {
				t.Fatal(err)
			}
			if stops, closed := p.stopsOf(launch.Claim), readIssue(t, p.st.Pool(), p.issue); len(stops) != 0 || closed.Status != "done" {
				t.Fatalf("the close read late queued %v for the running retro or its pod, and left the root %s; want no stop of either and done", stops, closed.Status)
			}
		})
	}
}
