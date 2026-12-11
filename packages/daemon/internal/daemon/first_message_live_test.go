//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestFirstMessageStartsFutureRolesLive drives a real daemon, listener, Dispatch and OMP sessions.
func TestFirstMessageStartsFutureRolesLive(t *testing.T) {
	issuer, identity := firstMessageIdentity(t)
	listener := testbuild.EnvoyBinary(t, "./cmd/listener")
	r := startRig(t, rigOptions{
		script: "scripts/e2e/first-message-start.sh", model: rigModelStandin, dispatch: true,
		listenerBinary: listener, dispatchTokenFile: identity,
		listenerEnv: []string{"ENVOY_OIDC_ISSUER=" + issuer, "ENVOY_OIDC_AUDIENCE=" + firstMessageAudience,
			"ENVOY_OIDC_ACCOUNTS=" + firstMessageDispatchPrincipal, "ENVOY_DISPATCH_PRINCIPAL=" + firstMessageDispatchPrincipal},
	})
	issue := createScratchDispatchIssue(t, r.scratch.base, "legion")
	implementer := r.token(issue, claim.RoleImplementer)
	tester := r.token(issue, claim.RoleTester)
	reviewer := r.token(issue, claim.RoleReviewer)
	r.seed(rigSeed{issue: issue, phase: phase.Implementing, role: claim.RoleImplementer, task: "Implement the issue."})
	seedFirstMessagePlan(t, r, issue, implementer)
	assertNoFirstMessageClaim(t, r, tester)
	assertNoFirstMessageClaim(t, r, reviewer)
	r.boot()
	r.awaitReady(implementer)
	assertNoFirstMessageClaim(t, r, tester)
	assertNoFirstMessageClaim(t, r, reviewer)

	r.step("a-retained-envoy-message-starts-the-future-tester", func() {
		r.front.blockRole(tester)
		text := "FIRST-ENVOY-INPUT-" + issue
		rigPublishKept(t, r.front.url, r.listenerToken, tester, "first-envoy-"+issue, text)
		rigPublishKept(t, r.front.url, r.listenerToken, tester, "first-envoy-"+issue, text)
		firstMessageAwaitBlockedStart(t, r, tester)
		r.front.unblockRole(tester)
		firstMessageAwaitInput(t, r, tester, text)
		assertOneFirstMessageProcess(t, r, tester)
	})
	r.step("a-real-dispatch-mention-starts-the-future-reviewer", func() {
		r.front.blockRole(reviewer)
		text := "FIRST-DISPATCH-INPUT-" + issue
		postFirstMessageComment(t, r.scratch.base, issue, reviewer, text)
		firstMessageAwaitBlockedStart(t, r, reviewer)
		r.front.unblockRole(reviewer)
		firstMessageAwaitInput(t, r, reviewer, text)
		assertOneFirstMessageProcess(t, r, reviewer)
	})
}

func seedFirstMessagePlan(t *testing.T, r *rig, issue string, owner claim.Token) {
	t.Helper()
	now := time.Now().UTC()
	steps := []record.PlanStep{
		{Role: "implementer", Type: "implementer", Agent: "implementer"},
		{Role: "tester", Type: "tester", Agent: "tester"},
		{Role: "reviewer", Type: "reviewer", Agent: "reviewer"},
	}
	steps, err := record.NameAgents(nil, steps, false)
	if err != nil {
		t.Fatalf("name the task's workers: %v", err)
	}
	version := record.PlanVersion{Issue: issue, Generation: 1, Version: 1, Body: "First-message task.", GivenBy: owner, CreatedAt: now, UpdatedAt: now,
		Tasks: []record.PlanTask{{ID: "p", Title: "Prove the first message", State: record.TaskRunning,
			Place: record.TaskPlace{Kind: plan.PlaceStep, Position: 1}, Steps: steps}}}
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.records.PutPlan(ctx, tx, version)
		return err
	}); err != nil {
		t.Fatalf("store the task's steps: %v", err)
	}
}

func assertNoFirstMessageClaim(t *testing.T, r *rig, token claim.Token) {
	t.Helper()
	if _, found, err := r.st.ClaimOfProject(testwait.Context(t), "LEGION", token); err != nil || found {
		t.Fatalf("claim %s before a message: found=%t error=%v, want absent", token, found, err)
	}
	if pane := r.rt.current(token); pane != nil {
		t.Fatalf("process for %s before a message: pid %d", token, pane.pid)
	}
}

func firstMessageAwaitBlockedStart(t *testing.T, r *rig, token claim.Token) {
	t.Helper()
	r.await("taskless worker to reach its held role registration", 3*time.Minute, func() (bool, string) {
		view, found := r.heldClaim(token)
		pane := r.rt.current(token)
		if !found || pane == nil || !r.front.refusedRole(token) {
			return false, fmt.Sprintf("claim=%t process=%t role-held=%t", found, pane != nil, r.front.refusedRole(token))
		}
		if view.Pending != nil {
			t.Fatalf("%s received phase work before its first message: %+v", token, view.Pending)
		}
		return true, ""
	})
}

func firstMessageAwaitInput(t *testing.T, r *rig, token claim.Token, text string) {
	t.Helper()
	r.await("the original first message in the worker's transcript", 3*time.Minute, func() (bool, string) {
		view, found := r.heldClaim(token)
		if !found || view.SessionFile == "" {
			return false, "the worker has not recorded its session file"
		}
		body, err := os.ReadFile(view.SessionFile)
		if err != nil {
			return false, err.Error()
		}
		first, found := firstMessageWorkInput(body)
		if !found {
			return false, "the session has not recorded a work input"
		}
		if !strings.Contains(first, text) {
			t.Fatalf("the first work input of %s was %q, want the message %q", token, first, text)
		}
		return true, ""
	})
}

func firstMessageWorkInput(body []byte) (string, bool) {
	for _, line := range bytes.Split(body, []byte("\n")) {
		var entry struct {
			Type       string          `json:"type"`
			CustomType string          `json:"customType"`
			Content    json.RawMessage `json:"content"`
			Message    *struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &entry) != nil {
			continue
		}
		if entry.Type == "custom_message" && entry.CustomType == "envoy-message" {
			return sessionsText(entry.Content), true
		}
		if entry.Type == "message" && entry.Message != nil && entry.Message.Role == "user" {
			return sessionsText(entry.Message.Content), true
		}
	}
	return "", false
}

func assertOneFirstMessageProcess(t *testing.T, r *rig, token claim.Token) {
	t.Helper()
	r.rt.mu.Lock()
	defer r.rt.mu.Unlock()
	count := 0
	for _, pane := range r.rt.started {
		if pane.spec.Claim == token {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("%s started %d processes, want one", token, count)
	}
}

func postFirstMessageComment(t *testing.T, base, issue string, role claim.Token, text string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"body": text, "mentions": []map[string]any{{"target": "role:" + string(role)}}})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, base+"/api/v1/issues/"+issue+"/comments", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Dispatch-User", "smoke")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post the role mention: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		data, _ := io.ReadAll(res.Body)
		t.Fatalf("post the role mention = %d %s, want 201", res.StatusCode, data)
	}
}
