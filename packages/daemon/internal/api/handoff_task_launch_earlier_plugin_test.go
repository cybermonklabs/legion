package api

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// An agent whose plugin is below the dispatch-run-reports entry gets no report binding and
// completes through the daemon's existing route (contract_20261224210131_dispatch-run-reports.go:4).
// R20 (spec.md:173) keeps earlier plugins working through rollout. Where the daemon cannot relaunch
// a process onto the current plugin (daemon_configuration.go:303), such an agent can hold a task
// launch. So its completion is accepted, and its report reaches Dispatch under that launch.
func TestAnEarlierPluginsCompletionOnATaskLaunchReachesDispatch(t *testing.T) {
	t.Parallel()
	const key, attempt = "LEGION-208", "5d0f6a43-1f0e-4c43-9a59-3f3c3f1e2d10"
	reports := &taskLaunchReports{}
	h := newHarnessUnrelaunchable(t)
	records := record.NewStore()
	engine := handoffEngine()
	reports.statusRecorder = &statusRecorder{}
	h.handoffs = reports.statusRecorder
	github := newHandoffGitHub(t)
	opts := Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: records,
		Handlers: []intake.Handler{engine}, Dispatch: reports, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Tokens: handoffTokens{}, GitHubAPI: github.url, Completions: workflowCompletions(h, records, engine),
	}
	h.completions = opts.Completions
	h.handler = NewServer("127.0.0.1", 8437, opts).Handler
	seedIssueAt(t, h, key, phase.Implementing)
	token, boot := h.launchIn(key, key, claim.RoleImplementer)
	session := "ses_implementer_" + key
	earlier := DaemonAPIDispatchRunReports() - 1
	registration := h.registerContract(boot, session, earlier, false)
	worker := liveClaim{h: h, token: token, session: session, secret: registration.Secret, tree: key, issue: key}
	working(t, h, token, key)
	held := h.stored(token)
	if held.PluginContract != earlier || held.Generation == 0 {
		t.Fatalf("the worker holds plugin contract %d at process generation %d, want %d and a process", held.PluginContract, held.Generation, earlier)
	}
	binding := seedTaskLaunch(t, h, key, attempt, token, session, held.Generation)

	answer := h.complete(HandoffCompleteRequest{GrantID: worker.grant(t), Summary: "implemented", Commit: headSHA,
		Report: worker.report("implement", 1)})
	if answer.Code != http.StatusOK {
		t.Fatalf("the earlier plugin's completion of its task launch = %d %s, want 200", answer.Code, answer.Body)
	}
	submitted := reports.taken()
	if len(submitted) != 1 {
		t.Fatalf("Dispatch received %d run reports, want the one completion: %+v", len(submitted), submitted)
	}
	got := submitted[0]
	if got.issue != key || got.run != attempt || got.write.Launch != 1 || got.write.BindingID != binding ||
		got.write.Session != session || got.write.Summary != "implemented" || got.write.Commit != headSHA {
		t.Fatalf("Dispatch received %+v, want %s's attempt %s, launch 1, binding %s, session %s with the completion's facts",
			got, key, attempt, binding, session)
	}
	assertNoStagedHandoff(t, h, key)
}

func seedTaskLaunch(t *testing.T, h *harness, issue, attempt string, token claim.Token, session string, generation uint64) string {
	t.Helper()
	var binding string
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into task_issue_custody (issue) values ($1) on conflict (issue) do nothing`, issue); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `insert into task_agent_launches (issue, task_key, team_run, attempt, launch, claim_token, session, process_generation)
			select $1, 'work', team_run, $2::uuid, 1, $3, $4, $5 from task_issue_custody where issue = $1
			returning binding_id::text`, issue, attempt, string(token), session, int64(generation)).Scan(&binding)
	}); err != nil {
		t.Fatalf("bind %s to a task launch of %s: %v", token, issue, err)
	}
	return binding
}

type taskLaunchSubmission struct {
	issue, run string
	write      report.Submission
}

// taskLaunchReports is Dispatch's run report surface beside the recorder the harness gives.
type taskLaunchReports struct {
	*statusRecorder
	mu        sync.Mutex
	submitted []taskLaunchSubmission
}

var errUnexpectedRunReportCall = errors.New("unexpected run report call")

func (d *taskLaunchReports) taken() []taskLaunchSubmission {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]taskLaunchSubmission(nil), d.submitted...)
}

func (d *taskLaunchReports) SubmitRunReport(_ context.Context, issue, run string, write report.Submission) (report.Receipt, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.submitted = append(d.submitted, taskLaunchSubmission{issue: issue, run: run, write: write})
	return report.Receipt{ID: "7a1c2f0e-1d7b-4a43-8b1e-0d9b6d3f4c21", Issue: issue, Run: run, Launch: write.Launch,
		Session: write.Session, Status: "accepted", Facts: write.Facts}, nil
}

func (d *taskLaunchReports) BindReportLaunch(context.Context, string, string, uint64, report.Binding) error {
	return errUnexpectedRunReportCall
}

func (d *taskLaunchReports) RetireReportLaunch(context.Context, string, string, uint64) (report.Retirement, error) {
	return report.Retirement{}, errUnexpectedRunReportCall
}

func (d *taskLaunchReports) CancelReportLaunch(context.Context, string, string, uint64) error {
	return errUnexpectedRunReportCall
}

func (d *taskLaunchReports) RunReport(context.Context, string, string) (report.Receipt, error) {
	return report.Receipt{}, errUnexpectedRunReportCall
}

func (d *taskLaunchReports) RunReportReceipt(context.Context, string, string, string) (report.Receipt, error) {
	return report.Receipt{}, errUnexpectedRunReportCall
}

func (d *taskLaunchReports) ApplyRunReport(context.Context, string, string, string) error {
	return errUnexpectedRunReportCall
}

func (d *taskLaunchReports) ReturnRunReport(context.Context, string, string, string, string) error {
	return errUnexpectedRunReportCall
}
