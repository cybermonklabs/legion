//go:build e2e

package daemon

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func init() {
	controllerInboundScenarios["s9"] = controllerInboundS9
}

func controllerInboundS9(t *testing.T) {
	r := prepareControllerInboundRig(t, controllerInboundScript, "INBOUNDE", nil, phase.Accepting)
	var child struct{ Key string }
	r.person.request(t, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": r.cfg.Project, "title": "Child with a blocked hold", "parent": r.rootIssue,
	}, http.StatusCreated, &child)
	r.person.request(t, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]string{"status": "in_progress"}, http.StatusOK, nil)
	if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, r.records, record.Issue{
			Key: child.Key, Project: r.cfg.Project, Title: "Child with a blocked hold", Parent: &r.rootIssue, Tree: r.rootIssue,
			Repo: liveRepo, GitHubRepo: liveRepo, DefaultBranch: "main", Rank: "V", Generation: 1, HandedOver: true,
			Phase: phase.Held, Hold: &record.Hold{From: phase.Implementing}, Status: "in_progress", DispatchStatus: "in_progress",
		}, phase.Held)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	firstMessagePauseRuntime(t, r.rig)
	var apply func(context.Context, string, string, intake.Fact) (intake.Result, error)
	r.opts.supervising = func(_ *supervisor, take func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		apply = take
	}
	r.bootControllerInbound()
	if apply == nil {
		t.Fatal("boot did not expose the daemon's fact handler")
	}

	controller, parent := r.observe(r.controller), r.observe(r.architect)
	marker := "s9-" + randomSuffix(t)
	r.s7Barrier(controller, marker+"-before")
	words := "Please resolve the parent's dependency: " + marker
	result, err := apply(t.Context(), "api", marker, intake.RetryOrEscalate{
		Issue: child.Key, By: r.token(child.Key, claim.RoleArchitect), Decision: intake.EscalateDecision,
		To: intake.EscalationParent, Reason: words,
	})
	if err != nil || result.Refusal != nil {
		t.Fatalf("the child architect's escalation was refused: %+v, %v", result.Refusal, err)
	}
	r.await("the parent architect to receive the escalation", paneReady, func() bool {
		return len(r.noticesFor(parent.session, string(record.ParentEscalationNotice))) != 0
	})
	notices := r.noticesFor(parent.session, string(record.ParentEscalationNotice))
	if len(notices) != 1 {
		t.Fatalf("the parent architect received %d escalations, want one", len(notices))
	}
	event := s7NoticeEvent(t, notices[0])
	parent.await(t, func(input controllerInboundInput) bool {
		return input.EventID == event && input.Card && input.StartedTurn && strings.Contains(input.Text, words)
	})
	r.s7DrainNotices(child.Key, "held")
	r.s7Barrier(controller, marker+"-after")
	r.s7AssertControllerQuiet(controller, "held", child.Key)
	t.Logf("s9: parent architect %s took the escalation for %s; checked controller session %s", parent.session, child.Key, controller.session)
}
