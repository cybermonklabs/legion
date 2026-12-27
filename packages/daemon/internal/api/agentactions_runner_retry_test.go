package api

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func runnerExitRetryClaim(t *testing.T, h *harness, state supervise.ClaimState, role claim.Role) claim.Token {
	t.Helper()
	var token claim.Token
	if role == claim.RoleImplementer {
		token = stoppedWaitingImplementer(t, h)
	} else {
		token, _ = h.launchIn("LEGION-208", "LEGION-209", role)
		h.ready(token, "ses_child_architect", 1)
		workingIssue(t, h, phase.Admitted)
		if r := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil); r.Code != http.StatusOK {
			t.Fatalf("stop the architect = %d; want 200, body %s", r.Code, r.Body)
		}
	}
	if state == supervise.StateFailed {
		c := h.stored(token)
		c.State, c.Failure, c.FailureCause, c.FailedAt = state, "fixture launch failed", supervise.CauseDied, time.Now()
		if err := h.store.PutClaim(h.ctx, c); err != nil {
			t.Fatal(err)
		}
		h.supervisor.restart(t, token)
	}
	if c := h.stored(token); c.State != state || c.Session == "" || c.Locator != nil {
		t.Fatalf("retry fixture is %+v; want %s on a kept session with no process", c, state)
	}
	reserveRunnerExitForAction(t, h, token)
	return token
}

func TestTheControllersExplicitRetryClearsRunnerExitForFailedAndRetiredClaims(t *testing.T) {
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleImplementer} {
		for _, scenario := range []struct {
			name   string
			state  supervise.ClaimState
			retain bool
		}{
			{"control retaining the durable fence", supervise.StateFailed, true},
			{"failed", supervise.StateFailed, false},
			{"retired", supervise.StateRetired, false},
		} {
			t.Run(string(role)+"/"+scenario.name, func(t *testing.T) {
				h, records := freshSessionWorkflow(t)
				setRunnerExitActionStore(h, scenario.retain, false)
				token := runnerExitRetryClaim(t, h, scenario.state, role)
				session := h.stored(token).Session
				startsBefore := len(h.runtime.CallsOf("Resume"))
				if role == claim.RoleImplementer {
					_, facts := freshSessionLine(t, h, records)
					if _, owes := facts.Owed["LEGION-209"]; owes {
						t.Fatal("the phase already owed a start, so this fixture cannot detect its restart")
					}
				}
				r := askAgentAction(t, h, "/legion/v1/agents/retry", "LEGION-209", role)
				after := startEnded(h, token)
				check := func() error {
					pending, err := h.store.RunnerWritePending(h.ctx, token)
					if err != nil {
						return err
					}
					if pending {
						return errors.New("controller retry left the runner exit fenced")
					}
					if r.Code != http.StatusAccepted || after.Session != session {
						return fmt.Errorf("controller retry = %d, %s on %q; want 202 and session %q: %s",
							r.Code, after.State, after.Session, session, r.Body)
					}
					starts := len(h.runtime.CallsOf("Resume")) - startsBefore
					if role == claim.RoleArchitect {
						if starts != 1 || after.State != supervise.StateLaunching {
							return fmt.Errorf("architect retry = %d resumes, %s; want one machine resume", starts, after.State)
						}
					} else {
						_, facts := freshSessionLine(t, h, records)
						owed, owes := facts.Owed["LEGION-209"]
						if starts != 0 || !owes || owed.Role != role || owed.Phase != phase.Implementing {
							return fmt.Errorf("phase retry = %d immediate resumes, owed start %+v; want the workflow's implementing start, not an immediate resume", starts, owed)
						}
					}
					return nil
				}
				err := check()
				if scenario.retain {
					if err == nil || err.Error() != "controller retry left the runner exit fenced" {
						t.Fatalf("retained fence control = %v; want the shared durable clearance assertion to fail", err)
					}
				} else if err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestAutomaticAndOperatorRetriesDoNotClearRunnerExit(t *testing.T) {
	for _, scenario := range []struct {
		name      string
		automatic bool
		clear     bool
	}{
		{"control clears only on an automatic launch check", true, true},
		{"automatic", true, false},
		{"operator", false, false},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			h, _ := freshSessionWorkflow(t)
			setRunnerExitActionStore(h, false, scenario.clear)
			token := runnerExitRetryClaim(t, h, supervise.StateFailed, claim.RoleArchitect)
			startsBefore := len(h.runtime.CallsOf("Resume"))
			if scenario.automatic {
				m, _ := h.supervisor.Machine(token)
				err := m.Handle(h.ctx, supervise.RequestRetry{Claim: token})
				if scenario.clear {
					if err != nil {
						t.Fatalf("automatic bypass did not reach the runtime: %v", err)
					}
				} else if err == nil || !strings.Contains(err.Error(), "the fixture's runner exit is unconfirmed") {
					t.Fatalf("automatic retry = %v; want its real launch check to refuse the pending fence", err)
				}
			} else {
				r := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", nil)
				if r.Code != http.StatusInternalServerError || !strings.Contains(r.Body.String(), "the fixture's runner exit is unconfirmed") {
					t.Fatalf("operator retry = %d %s; want the pending fence refusal", r.Code, r.Body)
				}
			}
			startEnded(h, token)
			pending, err := h.store.RunnerWritePending(h.ctx, token)
			if err != nil {
				t.Fatal(err)
			}
			starts := len(h.runtime.CallsOf("Resume")) - startsBefore
			stayedFenced := pending && starts == 0
			if scenario.clear {
				if stayedFenced || pending || starts != 1 {
					t.Fatalf("automatic bypass control = pending %t, %d resumes; want the fence assertion to fail against one live resume", pending, starts)
				}
			} else if !stayedFenced {
				t.Fatalf("unauthorized retry = pending %t, %d resumes; want the fence intact and no resume", pending, starts)
			}
		})
	}
}
