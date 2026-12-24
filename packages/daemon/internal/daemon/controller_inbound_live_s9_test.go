//go:build e2e

package daemon

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func init() {
	controllerInboundScenarios["s9"] = controllerInboundS9
}

func controllerInboundS9(t *testing.T) {
	r := prepareControllerInboundRig(t, controllerInboundScript, "INBOUNDS", nil, phase.Accepting)
	var child struct{ Key string }
	r.person.request(t, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": r.cfg.Project, "title": "Child with two historical holds", "parent": r.rootIssue,
	}, http.StatusCreated, &child)
	r.person.request(t, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]string{"status": "in_progress"}, http.StatusOK, nil)
	marker := "s9-" + randomSuffix(t)
	words := "Please resolve the parent's dependency: " + marker
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, r.records, record.Issue{
			Key: child.Key, Project: r.cfg.Project, Title: "Child with two historical holds", Parent: &r.rootIssue, Tree: r.rootIssue,
			Repo: liveRepo, GitHubRepo: liveRepo, DefaultBranch: "main", Rank: "V", Generation: 1, HandedOver: true,
			Phase: phase.Held, Hold: &record.Hold{From: phase.Implementing, Reason: record.HoldEscalated}, Status: "in_progress", DispatchStatus: "in_progress",
		}, phase.Held)
		if err != nil {
			return err
		}
		for _, copy := range []record.ControllerNotice{
			{Kind: "held", Role: claim.RoleImplementer, Phase: phase.Implementing, Failure: &record.NoticeFailure{Cause: "died", Detail: "the worker's session exited " + marker}},
			{Kind: "held", Phase: phase.Implementing, Reason: string(record.HoldEscalated), Escalation: words},
		} {
			row := datedOutboxRow(t, child.Key, copy, now.Add(-time.Minute))
			if err := r.records.Enqueue(ctx, tx, row); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	firstMessagePauseRuntime(t, r.rig)
	r.bootControllerInbound()
	controller, parent := r.observe(r.controller), r.observe(r.architect)
	parent.await(t, func(input controllerInboundInput) bool {
		return input.Card && input.StartedTurn && strings.Contains(input.Text, words)
	})
	r.s7DrainNotices(child.Key, "held")
	r.s7DrainNotices(child.Key, string(record.ParentEscalationNotice))
	r.s7Barrier(controller, marker+"-after")
	r.s7AssertControllerQuiet(controller, "held", child.Key)
	if got := len(r.noticesFor(parent.session, string(record.ParentEscalationNotice))); got != 1 {
		t.Fatalf("parent architect received %d escalation notices; want one for the marked hold", got)
	}
	if got := len(r.noticesFor(parent.session, "held")); got != 0 {
		t.Fatalf("parent architect received %d held notices; want none from the failed-claim copy", got)
	}
	t.Logf("settled two historical holds for %s: one escalation to %s, no hold or escalation copy to the controller", child.Key, parent.session)
}
