//go:build e2e

package daemon

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func TestTheControllerPodsDispatchCommandLeavesAStoppedLegionRootStopped(t *testing.T) {
	t.Parallel()
	r := newDispatchBrokerRig(t, 15*time.Minute)
	ctx := t.Context()
	root := r.createIssue(rigP, "The Legion root a person stopped", "")
	path := "/api/v1/issues/" + root
	r.call(http.MethodPatch, path, true, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, http.StatusOK, nil)
	r.call(http.MethodPatch, path, true, map[string]any{"status": "backlog"}, http.StatusOK, nil)
	status := func() string {
		t.Helper()
		return scratchIssueOf(t, r.dispatch.base, root).Status
	}

	controller := r.registeredRole("controller")
	subject, _ := r.daemonSubject()
	daemon, _ := r.daemonClient(subject)
	published, err := daemon.PutProjectController(ctx, rigP, dispatch.ProjectControllerPublication{
		Session: &controller.session, StatusSession: &controller.session, Revision: 1,
	})
	if err != nil || published.StatusSession == nil || *published.StatusSession != controller.session {
		t.Fatalf("the daemon's publication of %s as the controller of %s: %+v, %v", controller.session, rigP, published, err)
	}

	env := r.environment(controller, "")
	t.Logf("the controller's session %s runs the dispatch command with %v", controller.session, dispatchNames(env))
	write := r.commandWrite(controller, env, "resume the stopped root", "issue-update", "--issue", root, "--status", "todo")
	mutations := write.mutations()
	if len(mutations) != 1 || (mutations[0].Route != path && !strings.HasPrefix(mutations[0].Route, path+"/")) || mutations[0].Scheme != "DPoP" {
		t.Fatalf("the controller's move of %s: %s, requests %+v, want one broker-authenticated write to the root", root, write.outcome, mutations)
	}
	sent := mutations[0]
	token := r.introspect(sent.Token)
	t.Logf("the dispatch command's token proves session %q with scope %q", token.Session, token.Scope)
	if token.Session != controller.session {
		t.Errorf("the dispatch command sent a token of session %q, want the controller's own %s", token.Session, controller.session)
	}
	t.Logf("the controller's move: %s; %s %s answered %d %s", write.outcome, sent.Method, sent.Route, sent.Status, sent.Code)
	if write.ok || sent.Status != http.StatusForbidden || sent.Code != "STATUS_WRITE_NOT_PERMITTED" ||
		!strings.Contains(write.outcome, "a stopped Legion root resumes only on a person's own move") {
		t.Errorf("the controller's move of the stopped root %s: %s, HTTP %d %s; want 403 STATUS_WRITE_NOT_PERMITTED for a stopped root", root, write.outcome, sent.Status, sent.Code)
	}
	if got := status(); got != "backlog" {
		t.Fatalf("the root is %s after the controller's move, want backlog", got)
	}

	r.call(http.MethodPatch, path, true, map[string]any{"status": "todo"}, http.StatusOK, nil)
	if got := status(); got != "todo" {
		t.Fatalf("the root is %s after the person's move, want todo", got)
	}
}
