package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	failureHeldIssue      = "LEGION-220"
	failureLingeringIssue = "LEGION-221"
	failureRetryRoot      = "LEGION-222"
	failureStatusRoot     = "LEGION-225"
)

func failedWorker(t *testing.T, h *harness, issue, session string) supervise.Claim {
	t.Helper()
	token, _ := h.launch(issue, claim.RoleImplementer)
	h.ready(token, session, 1)
	refused := fake.SpawnResult{Err: errors.New("the runtime refused the relaunch")}
	h.runtime.ScriptResume(refused, refused)
	machine, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatalf("no machine for %s", token)
	}
	gone := runtime.Observation{Locator: *machine.Claim().Locator, Kind: runtime.Gone}
	if err := machine.Handle(h.ctx, supervise.RuntimeObservation{Observation: gone}); err == nil {
		t.Fatalf("the relaunches of %s the runtime refused answered no error", token)
	}
	failed := h.stored(token)
	if failed.State != supervise.StateFailed {
		t.Fatalf("%s is %s, want it failed: the rows below read the record its failure wrote", token, failed.State)
	}
	return failed
}

func retiredAfterFailure(t *testing.T, h *harness, issue, session string) supervise.Claim {
	t.Helper()
	failed := failedWorker(t, h, issue, session)
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(failed.Token)+"/stop", nil); recorder.Code != http.StatusOK {
		t.Fatalf("stop %s = %d, want 200; body %s", failed.Token, recorder.Code, recorder.Body)
	}
	retired := h.stored(failed.Token)
	if retired.State != supervise.StateRetired {
		t.Fatalf("the stopped %s is %s, want it retired", failed.Token, retired.State)
	}
	return retired
}

func failureRecordSettings(t *testing.T, limits supervise.Limits) Settings {
	t.Helper()
	path := filepath.Join(t.TempDir(), "legion.yaml")
	file := fmt.Sprintf("project: LEGION\nstate_dir: /var/lib/legion\nadmission_cap: 2\n"+
		"postgres_dsn: postgres://legion@127.0.0.1:5432/legion\n"+
		"launch_failure_limit: %d\nprompt_failure_limit: %d\nprompt_retire_limit: %d\n",
		limits.LaunchFailures, limits.PromptFailures, limits.PromptRetires)
	if err := os.WriteFile(path, []byte(file), 0o600); err != nil {
		t.Fatalf("write legion.yaml: %v", err)
	}
	cfg, err := config.Load(path, func(string) string { return "" })
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	return SettingsOf(cfg)
}

func failureRecordState(t *testing.T, failed, retired supervise.Claim, limits supervise.Limits) State {
	t.Helper()
	return State{
		Daemon:    DaemonInfo{Project: "LEGION", SchemaVersion: 3},
		Admission: Admission{Cap: 2, Active: []string{failureHeldIssue}, Waiting: []string{}, Trees: []string{failureHeldIssue}},
		Issues: map[string]Issue{
			failureHeldIssue: {
				Key:        failureHeldIssue,
				Generation: 1,
				Phase:      phase.Held,
				Status:     "in_progress",
				Tree:       failureHeldIssue,
				Repo:       "acme/widgets",
				HoldReason: string(record.HoldEscalated),
				HeldFrom:   string(phase.Implementing),
				Workers: map[claim.Role]PhaseView{
					claim.RoleImplementer: {Claim: ClaimView{
						Session: failed.Session,
						State:   string(failed.State),
						Failure: FailureViewOf(failed),
					}},
				},
			},
			failureLingeringIssue: {
				Key:        failureLingeringIssue,
				Generation: 1,
				Phase:      phase.Held,
				Status:     "in_progress",
				Tree:       failureLingeringIssue,
				Repo:       "acme/widgets",
				HeldFrom:   string(phase.Implementing),
				Workers: map[claim.Role]PhaseView{
					claim.RoleImplementer: {Claim: ClaimView{
						Session: retired.Session,
						State:   string(retired.State),
						Failure: FailureViewOf(retired),
					}},
				},
			},
		},
		PendingStatusWrites: []PendingStatusWrite{},
		Settings:            failureRecordSettings(t, limits),
	}
}

type servedFailureState struct {
	Issues map[string]struct {
		HoldReason string `json:"holdReason"`
		HeldFrom   string `json:"heldFrom"`
		Workers    map[string]struct {
			Claim struct {
				State   string            `json:"state"`
				Failure *ClaimFailureView `json:"failure"`
			} `json:"claim"`
		} `json:"workers"`
	} `json:"issues"`
	Settings struct {
		LaunchFailureLimit int `json:"launch_failure_limit"`
		PromptFailureLimit int `json:"prompt_failure_limit"`
		PromptRetireLimit  int `json:"prompt_retire_limit"`
	} `json:"settings"`
}

func decodeFailureState(t *testing.T, body []byte) servedFailureState {
	t.Helper()
	var served servedFailureState
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	return served
}

func heldForRetry(t *testing.T, h *harness, issue string) {
	t.Helper()
	root := failureRetryRoot
	h.recordIssue(record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: root, Parent: &root, Project: testProject, Title: issue, Phase: phase.Held,
		Hold: &record.Hold{From: phase.Implementing}, Generation: 1, Status: "in_progress", Rank: "V"})
}

func startedTask(t *testing.T, h *harness, issue string, role claim.Role) string {
	t.Helper()
	var task string
	if err := h.store.Pool().QueryRow(h.ctx, `select coalesce(max(payload->>'task'), '') from outbox
		where kind = 'supervise' and payload->>'op' = 'start' and issue = $1 and payload->>'role' = $2`,
		issue, string(role)).Scan(&task); err != nil {
		t.Fatalf("read the %s's start of %s: %v", role, issue, err)
	}
	return task
}

// A claim the daemon holds a cause for says why beside the sentence it already kept, on every
// surface an agent reads, and a held issue says which phase its hold took it out of
// (dispatch://INFRA-3083). This is the one test of that record over the routes: the rows below
// read `GET /legion/v1/state`, the operator's claim list, the architect's retry, which carries
// why the release was made, and the status route, whose todo on a held root releases it with a
// reason of the daemon's own, so a build that serves the record on one surface and not another
// fails here rather than passing on the surface its author happened to read.
//
// The record is driven through the supervision's own terminal path rather than written by hand:
// a view built from a claim no failure wrote would pass whatever the daemon records.
func TestTheFailureRecordOverTheRoutes(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	limits := h.supervisor.deps.Limits
	failed := failedWorker(t, h, failureHeldIssue, "ses_implementer_220")
	retired := retiredAfterFailure(t, h, failureLingeringIssue, "ses_implementer_221")
	if _, err := h.store.Pool().Exec(h.ctx, `insert into issues
		(key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, linger_until)
		values ($1, $1, $2, 'lingering', 'done', 1, 'done', '1', 0, now() + interval '1 hour')`,
		failureLingeringIssue, testDispatchProject); err != nil {
		t.Fatal(err)
	}
	state := failureRecordState(t, failed, retired, limits)

	t.Run("GET /legion/v1/state", func(t *testing.T) {
		body := stateFrom(t, state, statePodAddr+":41000", podClaims(recordFieldsContract))
		served := decodeFailureState(t, body)

		held := served.Issues[failureHeldIssue]
		if held.HeldFrom != string(phase.Implementing) || held.HoldReason != string(record.HoldEscalated) {
			t.Errorf("%s is held from %q for %q, want held from %s for %s",
				failureHeldIssue, held.HeldFrom, held.HoldReason, phase.Implementing, record.HoldEscalated)
		}
		failure := held.Workers[string(claim.RoleImplementer)].Claim.Failure
		if failure == nil {
			t.Fatalf("%s's failed implementer carries no failure record: %s", failureHeldIssue, body)
		}
		if failure.Cause != supervise.CauseDied {
			t.Errorf("the cause served is %q, want %q: the process died and the relaunches the runtime refused spent the budget",
				failure.Cause, supervise.CauseDied)
		}
		if failure.Detail != failed.Failure || failure.Detail == "" {
			t.Errorf("the sentence served is %q, want the one the supervision wrote, %q", failure.Detail, failed.Failure)
		}
		if failure.At == nil || !failure.At.Equal(failed.FailedAt) || failed.FailedAt.IsZero() {
			t.Errorf("the moment served is %v, want the one the claim carries, %s", failure.At, failed.FailedAt)
		}
		wantAttempts := BudgetsViewOf(failed.Budgets)
		if failure.Attempts != wantAttempts {
			t.Errorf("the counts served are %+v, want the four the claim failed with, %+v", failure.Attempts, wantAttempts)
		}
		if failure.Attempts.LaunchFailures != limits.LaunchFailures {
			t.Errorf("the claim failed on %d launch failures, want the limit %d: the counts are read against the limits in `settings`",
				failure.Attempts.LaunchFailures, limits.LaunchFailures)
		}
		if served.Settings.LaunchFailureLimit != limits.LaunchFailures ||
			served.Settings.PromptFailureLimit != limits.PromptFailures ||
			served.Settings.PromptRetireLimit != limits.PromptRetires {
			t.Errorf("the limits served are %+v, want the ones the supervision failed the claim against, %+v",
				served.Settings, limits)
		}

		lingering := served.Issues[failureLingeringIssue]
		if lingering.HeldFrom != string(phase.Implementing) || lingering.HoldReason != "" {
			t.Errorf("the root of the lingering tree is held from %q for %q, want held from %s for no reason served",
				lingering.HeldFrom, lingering.HoldReason, phase.Implementing)
		}
		retiredView := lingering.Workers[string(claim.RoleImplementer)].Claim
		if retiredView.State != string(supervise.StateRetired) {
			t.Fatalf("the lingering tree's implementer is %q, want it retired", retiredView.State)
		}
		kept := retiredView.Failure
		if want := FailureViewOf(retired); kept == nil || kept.Cause != want.Cause || kept.Detail != want.Detail ||
			kept.Attempts != want.Attempts || kept.At == nil || !kept.At.Equal(*want.At) {
			t.Errorf("the retired claim carries %+v, want the record its failure wrote, %+v", kept, want)
		}
	})

	t.Run("GET /legion/v1/state, a pod one contract behind", func(t *testing.T) {
		body := stateFrom(t, state, statePodAddr+":41000", podClaims(recordFieldsContract-1))
		if bytes.Contains(body, []byte(`"failure"`)) || bytes.Contains(body, []byte(`"heldFrom"`)) {
			t.Fatalf("the body served to a pod one contract behind carries a key its plugin does not name: %s", body)
		}
		served := decodeFailureState(t, body)
		for key, issue := range served.Issues {
			if issue.HeldFrom != "" {
				t.Errorf("%s is served held from %q to a pod one contract behind", key, issue.HeldFrom)
			}
			for role, worker := range issue.Workers {
				if worker.Claim.Failure != nil {
					t.Errorf("%s's %s is served the failure record %+v to a pod one contract behind",
						key, role, worker.Claim.Failure)
				}
			}
		}
		if got := served.Issues[failureHeldIssue].HoldReason; got != string(record.HoldEscalated) {
			t.Errorf("the hold reason served to a pod one contract behind is %q, want %s: the strip takes the two keys of this contract and nothing else",
				got, record.HoldEscalated)
		}
	})

	t.Run("GET /legion/v1/operator/claims", func(t *testing.T) {
		recorder := h.operator(http.MethodGet, "/legion/v1/operator/claims", nil)
		if recorder.Code != http.StatusOK {
			t.Fatalf("list the claims = %d, want 200; body %s", recorder.Code, recorder.Body)
		}
		var list OperatorClaims
		if err := json.Unmarshal(recorder.Body.Bytes(), &list); err != nil {
			t.Fatalf("decode the listing %s: %v", recorder.Body, err)
		}
		listed := make(map[claim.Token]OperatorClaim, len(list.Claims))
		for _, c := range list.Claims {
			listed[c.Token] = c
		}
		for _, held := range []supervise.Claim{failed, retired} {
			got, ok := listed[held.Token]
			if !ok {
				t.Fatalf("the listing carries no %s: %s", held.Token, recorder.Body)
			}
			want := FailureViewOf(held)
			if got.Failure == nil || got.Failure.Cause != want.Cause || got.Failure.Detail != want.Detail ||
				got.Failure.Attempts != want.Attempts || got.Failure.At == nil || !got.Failure.At.Equal(*want.At) {
				t.Errorf("%s is listed with %+v, want the record its failure wrote, %+v", held.Token, got.Failure, want)
			}
			if got.Failure != nil && got.Failure.Attempts != got.Budgets {
				t.Errorf("%s is listed with the counts %+v beside the budgets %+v, want the record's counts to be the budgets it failed with",
					held.Token, got.Failure.Attempts, got.Budgets)
			}
		}
	})

	t.Run("POST /legion/v1/phase/retry", func(t *testing.T) {
		retries, _, _ := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
			Steps: config.DesignGateRootIssues.Steps()})
		retries.recordIssue(record.Issue{Key: failureRetryRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Tree: failureRetryRoot, Project: testProject, Title: failureRetryRoot, Phase: phase.Planning,
			Generation: 1, Status: "in_progress", Rank: "U"})
		architect := newLiveClaim(t, retries, failureRetryRoot, claim.RoleArchitect)
		for _, tc := range []struct {
			name, issue, reason, want string
		}{
			{name: "with a reason", issue: "LEGION-223", reason: "the node its pod ran on was drained",
				want: "Reason: the node its pod ran on was drained."},
			{name: "with none", issue: "LEGION-224", want: "Reason: retry held phase."},
		} {
			t.Run(tc.name, func(t *testing.T) {
				heldForRetry(t, retries, tc.issue)
				body := map[string]any{"grantId": architect.grant(t), "issue": tc.issue, "decision": "retry"}
				if tc.reason != "" {
					body["reason"] = tc.reason
				}
				if got := retries.request(http.MethodPost, "/legion/v1/phase/retry", body, nil); got.Code != http.StatusOK {
					t.Fatalf("retry %s = %d, want 200; body %s", tc.issue, got.Code, got.Body)
				}
				task := startedTask(t, retries, tc.issue, claim.RoleImplementer)
				if task == "" {
					t.Fatalf("the retry of %s started no implementer, so nothing carries its reason", tc.issue)
				}
				if !strings.Contains(task, tc.want) {
					t.Errorf("the restarted implementer of %s is told %q, want it to carry %q", tc.issue, task, tc.want)
				}
				if !strings.Contains(task, "Phase: "+string(phase.Implementing)+".") {
					t.Errorf("the restarted implementer of %s is told %q, want the phase the hold took it out of", tc.issue, task)
				}
			})
		}
	})

	t.Run("POST /legion/v1/issues/status", func(t *testing.T) {
		statuses, _, _ := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
			Steps: config.DesignGateRootIssues.Steps()})
		statuses.recordIssue(record.Issue{Key: failureStatusRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Tree: failureStatusRoot, Project: testProject, Title: failureStatusRoot, Phase: phase.Held,
			Hold: &record.Hold{From: phase.Implementing}, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
			Rank: "U", HandedOver: true, LastDispatchSeq: 4})
		statuses.handoffs.issues = map[string]dispatch.Issue{failureStatusRoot: {Key: failureStatusRoot, ResolvedRepo: "acme/widgets",
			Title: failureStatusRoot, Status: "in_progress", Rank: "U", HandedOver: true, LastSeq: 4}}
		grant := controllerGrant(t, statuses)

		got := statuses.request(http.MethodPost, "/legion/v1/issues/status",
			IssueStatusRequest{GrantID: grant.GrantID, Issue: failureStatusRoot, Status: "todo", ExpectedSequence: 4}, nil)
		if got.Code != http.StatusOK {
			t.Fatalf("set %s to todo = %d, want 200; body %s", failureStatusRoot, got.Code, got.Body)
		}
		released := recordedChild(t, statuses, failureStatusRoot)
		if released == nil || released.Phase != phase.Implementing || released.Hold != nil {
			t.Fatalf("the held root once the status route answered = %#v, want it back in implementing with its hold cleared", released)
		}
		task := startedTask(t, statuses, failureStatusRoot, claim.RoleImplementer)
		if task == "" {
			t.Fatalf("the todo on %s started no implementer, so nothing carries the reason for its release", failureStatusRoot)
		}
		if want := "Reason: the issue was set to todo while its phase was held."; !strings.Contains(task, want) {
			t.Errorf("the restarted implementer of %s is told %q, want it to carry the daemon's own reason %q", failureStatusRoot, task, want)
		}
		if !strings.Contains(task, "Phase: "+string(phase.Implementing)+".") {
			t.Errorf("the restarted implementer of %s is told %q, want the phase the hold took it out of", failureStatusRoot, task)
		}
	})
}

// The record is keyed on the cause and the sentence together, for a state a rollback can leave
// behind: the release before this one clears `failure` at every launch and names
// `failure_cause` and `failed_at` in no statement, so a claim that release relaunched reads
// with a cause, a moment and no sentence. Serving that would tell every agent surface that a
// claim which is working now failed. Nothing correct is lost by the second key, because every
// site that fails a claim writes a sentence with the cause and the migration backfills only
// where one stands.
func TestAClaimWithACauseAndNoSentenceCarriesNoRecord(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 9, 22, 8, 47, 3, 0, time.UTC)
	relaunched := supervise.Claim{Token: "legion-legion-220-implementer", State: supervise.StateWorking,
		FailureCause: supervise.CauseDied, FailedAt: at, Budgets: supervise.Budgets{Deaths: 1}}
	if view := FailureViewOf(relaunched); view != nil {
		t.Errorf("a claim an older daemon relaunched carries %+v, want no record: the sentence its failure wrote is gone", view)
	}
	failed := relaunched
	failed.State, failed.Failure = supervise.StateFailed, "the process died with its task outstanding"
	view := FailureViewOf(failed)
	if view == nil || view.Cause != supervise.CauseDied || view.Detail != failed.Failure || view.At == nil || !view.At.Equal(at) {
		t.Errorf("the same claim with its sentence carries %+v, want the cause, the sentence and the moment it failed at", view)
	}
}
