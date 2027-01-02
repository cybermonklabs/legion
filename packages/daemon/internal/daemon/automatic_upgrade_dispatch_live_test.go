//go:build e2e

package daemon

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const upgradeTaskName = "implementer"
const upgradeAskQuestion = "May the automatic upgrade proof leave this request open?"
const upgradeBrokerOperator = "kind-proof-operator@example.com"

type upgradeTask struct {
	Task    string `json:"task"`
	Attempt string `json:"attempt"`
	Launch  uint64 `json:"launch"`
	Binding string `json:"binding"`
}

//nolint:paralleltest // It owns the live fixture environment.
func TestAutomaticUpgradeDispatchFixtureLive(t *testing.T) {
	if os.Getenv(rigNATSBinEnv) == "" {
		t.Skip("run the automatic upgrade preflight for its NATS and scratch Dispatch")
	}
	fixtureenv.Live(t)
	work := t.TempDir()
	const host = "127.0.0.1"
	tools := &roleProfileRun{t: t, evidence: work, work: work, host: host, bind: host}
	r := &upgradeRun{t: t, project: "UPGRADE", issue: "UPGRADE-1", generation: 1, host: host}
	r.natsURL = upgradeNATSURL(t, tools.startNATS(), "192.0.2.1")
	r.startDispatch()
}

func upgradeNATSURL(t *testing.T, raw, host string) string {
	t.Helper()
	address, err := url.Parse(raw)
	if err != nil || address.Port() == "" {
		t.Fatalf("read the fixture NATS port from %q: %v", raw, err)
	}
	address.Host = net.JoinHostPort(host, address.Port())
	return address.String()
}

func (r *upgradeRun) dispatchIdentity(environ []string) []string {
	if r.broker.URL == "" {
		return sharedScratchBroker().withDaemonIdentity(environ)
	}
	tokenFile := roleProfileEnv(r.t, "LEGION_E2E_BROKER_EXCHANGE_TOKEN_FILE")
	return issueCreateDaemonIdentity(environ, r.broker.URL, tokenFile)
}

func (r *upgradeRun) startDispatch() {
	t := r.t
	t.Helper()
	env := []string{"DISPATCH_CREATE_HELD_PLAN_FIELDS=on"}
	if r.broker.URL != "" {
		env = append(env, "DISPATCH_AGENT_SECRETS_URL="+r.broker.URL,
			"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="+roleProfileEnv(t, "LEGION_E2E_BROKER_DISPATCH_TOKEN_FILE"))
	}
	board := startScratchDispatchOn(t, scratchDispatchOptions{
		natsURL: upgradeNATSURL(t, r.natsURL, "127.0.0.1"),
		env:     env,
	})
	r.dispatchURL = podURLForward(t, r.host, board.base)
	board.acceptProofsAt(r.dispatchURL)
	if r.broker.URL != "" {
		if _, err := personGet(scratchDispatchClient, board.base, upgradeBrokerOperator, "/api/v1/whoami"); err != nil {
			t.Fatalf("register the Kind test operator in scratch Dispatch: %v", err)
		}
	}
	dispatchCall(t, board.base, http.MethodPost, "/api/v2/projects", map[string]string{"key": r.project, "name": "Automatic upgrade proof"}, nil)
	dispatchCall(t, board.base, http.MethodPatch, "/api/v2/projects/"+r.project, map[string]string{"default_repository": upgradeRepository.String()}, nil)
	var issue scratchIssue
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": r.project, "title": "Automatic upgrade proof", "assignee": "smoke",
	}, &issue)
	if issue.Key != r.issue {
		t.Fatalf("scratch Dispatch created issue %s, want %s", issue.Key, r.issue)
	}
	identity := r.dispatchIdentity(nil)
	cfg := config.Config{Project: r.project, DispatchURL: board.base, DispatchTokenBroker: true}
	transport, err := settledDispatch(t.Context(), cfg, func(key string) string {
		value, _ := envValue(identity, key)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatalf("authorize the scratch daemon's task client: %v", err)
	}
	r.tasks = daemonDispatchClient(cfg, transport, "")
	roles := stepplan.BuiltinRoles()
	selected, err := r.tasks.PutTaskPlan(t.Context(), r.issue, workflow.PlanID(r.issue, r.generation), dispatch.TaskPlanWrite{
		Generation: r.generation, Source: "default", Group: "owner", Tasks: []dispatch.WorkflowTask{
			{ID: upgradeTaskName, Role: upgradeTaskName, Type: string(roles[upgradeTaskName].Type), Agent: upgradeTaskName, Needs: []string{}, Merges: new(false)},
		},
	})
	if err != nil || len(selected.Tasks) != 1 || selected.Tasks[0].Role != upgradeTaskName {
		t.Fatalf("select the implementer's plan in scratch Dispatch: %v, plan %+v", err, selected)
	}
	r.dispatchBase = board.base
}

func (r *upgradeRun) seed(s *upgradeStep) {
	cfg := r.cfg
	records := record.NewStore()
	proof := &liveProof{t: r.t, cfg: cfg, st: r.st, records: records, project: r.ptoken}
	if err := seedTransact(r.t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutStanding(ctx, tx, record.Issue{
			Key: r.issue, Repo: upgradeRepository.String(), DefaultBranch: r.origin.branch, GitHubRepo: upgradeRepository.String(),
			Tree: r.issue, Project: r.project, Title: "Automatic upgrade proof", Generation: r.generation,
			Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", HandedOver: true,
		}, record.PhaseCopy{Phase: phase.Admitted}); err != nil {
			return err
		}
		if _, err := treelifecycle.Open(ctx, tx, r.ptoken, r.issue, treelifecycle.AuthorityWorkflow); err != nil {
			return err
		}
		return proof.admit(ctx, tx, r.issue)
	}); err != nil {
		s.fail("seed the admitted issue before Dispatch makes its task runnable: %v", err)
	}
	dispatchCall(r.t, r.dispatchBase, http.MethodPatch, "/api/v1/issues/"+r.issue,
		map[string]any{"status": "in_progress", "labels": []string{"legion"}}, nil)
}

func (r *upgradeRun) readTask(requireLaunch bool) (upgradeTask, error) {
	ctx, cancel := context.WithTimeout(r.t.Context(), 10*time.Second)
	defer cancel()
	view, err := r.tasks.WorkflowSnapshot(ctx, r.issue)
	if err != nil {
		return upgradeTask{}, err
	}
	for _, attempt := range view.Attempts {
		if !attempt.Current || attempt.Definition.Role != upgradeTaskName || attempt.StartedAt == nil || attempt.Report != nil {
			continue
		}
		task := upgradeTask{Task: attempt.TaskKey, Attempt: attempt.ID}
		if !requireLaunch {
			return task, nil
		}
		local, found, err := r.st.LatestTaskLaunch(ctx, r.issue, attempt.TaskKey, attempt.ID)
		if err != nil {
			return task, err
		}
		for _, launch := range attempt.Launches {
			if found && !launch.Retired && launch.EndedAt == nil && launch.Session == r.session &&
				local.Launch == launch.Number && local.Session == launch.Session && local.BindingID != "" {
				task.Launch, task.Binding = local.Launch, local.BindingID
				return task, nil
			}
		}
		return task, fmt.Errorf("attempt %s has no current confirmed launch in session %s", attempt.ID, r.session)
	}
	return upgradeTask{}, fmt.Errorf("Dispatch has no unfinished started implementer attempt for %s", r.issue)
}

func (r *upgradeRun) readOpenAsk() (dispatch.WorkflowAsk, error) {
	ctx, cancel := context.WithTimeout(r.t.Context(), 10*time.Second)
	defer cancel()
	view, err := r.tasks.WorkflowSnapshot(ctx, r.issue)
	if err != nil {
		return dispatch.WorkflowAsk{}, err
	}
	if view.People != nil {
		for _, ask := range view.People.Asks {
			if ask.Author.Kind == "session" && ask.Author.ID == r.session && ask.State == "open" && ask.Opened != nil &&
				(r.ask == "" || ask.ID == r.ask) {
				return ask, nil
			}
		}
	}
	return dispatch.WorkflowAsk{}, fmt.Errorf("no open request from session %s", r.session)
}

func (r *upgradeRun) startStore() string {
	if r.native != nil {
		return testdb.PlainDatabase(r.t, "automatic_upgrade_daemon")
	}
	return testDSN(r.t)
}

func (r *upgradeRun) recordAsk(s *upgradeStep) {
	s.await(time.Minute, "Dispatch to store the worker's open request", func() (bool, string) {
		ask, err := r.readOpenAsk()
		if err != nil {
			return false, err.Error()
		}
		r.ask, r.askSeq = ask.ID, ask.Opened.Sequence
		return true, ask.ID
	})
	s.await(time.Minute, "the daemon's record of the same open request", func() (bool, string) {
		ask, err := r.rootAsk()
		return err == nil && r.keptAsk(ask), fmt.Sprintf("%+v %v", ask, err)
	})
	r.report.Ask = r.ask
	s.note("Dispatch recorded open request %s from the original session %s at issue revision %d", r.ask, r.session, r.askSeq)
}
