//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func init() {
	controllerInboundScenarios["escalation-custody"] = controllerInboundEscalation
}

func controllerInboundEscalation(t *testing.T) {
	r := prepareControllerInboundRig(t, controllerInboundScript, "ESCALATE", phase.Accepting)
	var child struct{ Key string }
	r.person.request(t, http.MethodPost, "/api/v2/issues", map[string]string{
		"project": r.cfg.Project, "title": "Child needing a remedy", "parent": r.rootIssue,
	}, http.StatusCreated, &child)
	if child.Key == "" || child.Key == r.rootIssue {
		t.Fatalf("Dispatch returned no distinct child: %+v", child)
	}
	r.person.request(t, http.MethodPatch, "/api/v2/issues/"+child.Key, map[string]string{"status": "in_progress"}, http.StatusOK, nil)
	if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, r.records, record.Issue{
			Key: child.Key, Project: r.cfg.Project, Title: "Child needing a remedy", Parent: &r.rootIssue, Tree: r.rootIssue,
			Repo: liveRepo, GitHubRepo: liveRepo, DefaultBranch: "main", Rank: "V", Generation: 1, HandedOver: true,
			Phase: phase.Held, Hold: &record.Hold{From: phase.Implementing}, Status: "in_progress", DispatchStatus: "in_progress",
		}, phase.Held)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	childToken := r.token(child.Key, claim.RoleArchitect)
	if _, err := r.st.AdmitClaim(t.Context(), supervise.Claim{
		Token: childToken, Project: r.project, Tree: r.rootIssue, Issue: child.Key, Role: claim.RoleArchitect, Generation: 1,
		State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)), ServingGeneration: 1,
	}); err != nil {
		t.Fatal(err)
	}
	writePrompt(t, r.cfg, childToken)
	firstMessagePauseRuntime(t, r.rig)
	r.bootControllerInbound()
	childSession := r.inboundRoleSession(childToken)
	r.awaitInboundIdle(childToken)
	parent, controller := r.observe(r.architect), r.observe(r.controller)
	r.await("Dispatch to record immediate parent custody", paneReady, func() bool {
		var set struct{ Holders []dispatch.RoleHolder }
		r.person.request(t, http.MethodGet, "/api/v2/issues/"+r.rootIssue+"/role-holder-session-set", nil, http.StatusOK, &set)
		for _, holder := range set.Holders {
			if holder.Role == "architect" && holder.Session == parent.session && holder.Claim == string(r.architect) {
				return true
			}
		}
		return false
	})

	grant := func() string {
		t.Helper()
		active := r.claim(childToken)
		launch := r.rt.current(childToken)
		if active.Session != childSession || launch == nil || active.SessionFile == "" {
			t.Fatal("the child architect is not the registered fixture session")
		}
		status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
			BootToken: launch.spec.BootToken, SessionID: childSession, OmpSessionFile: active.SessionFile,
			AgentID: childSession, PluginContract: api.DaemonAPIVersion(),
		}, false)
		var registered claim.RegisterResponse
		if err := json.Unmarshal(body, &registered); err != nil || status != http.StatusOK || registered.ClaimToken != childToken || registered.Secret == "" {
			t.Fatalf("read the child architect's registration: HTTP %d, decode error %v", status, err)
		}
		status, body = r.d.request(http.MethodPost, "/legion/v1/grants", api.GrantRequest{
			SessionID: childSession, Secret: registered.Secret, Tree: r.rootIssue, Issue: child.Key,
		}, false)
		var minted api.GrantResponse
		if err := json.Unmarshal(body, &minted); err != nil || status != http.StatusOK || minted.GrantID == "" {
			t.Fatalf("mint the child architect's grant: HTTP %d, decode error %v", status, err)
		}
		return minted.GrantID
	}
	post := func(path string, fields map[string]string) {
		t.Helper()
		fields["grantId"] = grant()
		status, body := r.d.request(http.MethodPost, path, fields, false)
		if status != http.StatusAccepted || strings.TrimSpace(string(body)) != "{}" {
			t.Fatalf("POST %s = %d %s; want HTTP 202 and an empty object", path, status, body)
		}
	}
	marker := "escalation-custody-" + randomSuffix(t)
	address := func(suffix string) {
		t.Helper()
		words := "ordinary addressed message " + marker + "-" + suffix
		r.awaitInboundIdle(r.controller)
		r.agent(childSession).request(t, http.MethodPost, "/api/v2/issues/"+child.Key+"/comments", map[string]any{
			"body": words, "mentions": []map[string]string{{"target": "role:" + string(r.controller)}},
		}, http.StatusCreated, nil)
		controller.await(t, controllerInboundTurnWith(words))
	}
	address("before")

	parentWords := "The parent needs to resolve the shared dependency: " + marker + "-parent"
	held := map[string]string{"issue": child.Key, "decision": "escalate", "to": "parent", "reason": parentWords, "requestId": escalationRequestID}
	post("/legion/v1/phase/retry", held)
	parent.await(t, controllerInboundTurnWith(parentWords))
	post("/legion/v1/phase/retry", held)

	personWords := "A person must decide which deployment may proceed: " + marker + "-person"
	refused, body := r.d.request(http.MethodPost, "/legion/v1/escalations", map[string]string{
		"grantId": grant(), "requestId": escalationRequestID, "to": "person", "reason": personWords,
	}, false)
	if refused != http.StatusBadRequest || !strings.Contains(string(body), "open a Dispatch ask") {
		t.Fatalf("person escalation = HTTP %d %s; want guidance to open a Dispatch ask", refused, body)
	}
	var asks struct {
		Total int
		Items []struct{ ID, Question string }
	}
	askPath := "/api/v2/issues/" + child.Key + "/asks"
	r.person.request(t, http.MethodGet, askPath, nil, http.StatusOK, &asks)
	if asks.Total != 0 || len(asks.Items) != 0 {
		t.Fatalf("daemon refusal left asks on %s: %+v", child.Key, asks)
	}
	r.agent(childSession).request(t, http.MethodPost, askPath, map[string]string{"question": personWords}, http.StatusCreated, nil)
	r.person.request(t, http.MethodGet, askPath, nil, http.StatusOK, &asks)
	if asks.Total != 1 || len(asks.Items) != 1 || !strings.Contains(asks.Items[0].Question, personWords) {
		t.Fatalf("architect-authored Dispatch asks on %s = %+v; want the architect's own question", child.Key, asks)
	}
	address("after")

	countInputs := func(observer controllerInboundObserver, words string) int {
		n := 0
		for _, input := range observer.snapshot(t) {
			if strings.Contains(input.Text, words) {
				n++
			}
		}
		return n
	}
	if n := countInputs(parent, parentWords); n != 1 {
		t.Fatalf("immediate parent's model read %d copies of the held escalation; want one", n)
	}
	if a, b := countInputs(controller, parentWords), countInputs(controller, personWords); a != 0 || b != 0 {
		t.Fatalf("controller's model got %d parent and %d person escalations; want neither", a, b)
	}
	var pending int
	if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from outbox
		where issue = $1 and kind = 'controller_notice' and strpos(payload::text, $2) > 0`, child.Key, marker).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("controller pending escalation notices = %d (%v); want none", pending, err)
	}
	t.Logf("the parent received one escalation; the daemon refused to ask a person; the architect opened its own ask; the controller received both addressed controls and no escalation copy")
}
