package api

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testrank"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// statusRoot and statusChild are the live tree and the running child these tests move.
const (
	statusRoot  = "LEGION-208"
	statusChild = "LEGION-209"
)

// statusHarness is a live tree with one running child, served by the normal fact chain.
func statusHarness(t *testing.T, configure ...func(*Options)) (*harness, []intake.Handler, *statusRecorder) {
	t.Helper()
	h := newHarness(t)
	records := record.NewStore()
	handlers, engine := statusHandlers(records)
	statuses := &statusRecorder{}
	opts := Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, DispatchProject: testDispatchProject,
		OperatorToken: testOperatorToken, Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: records,
		Handlers: handlers, Completions: workflowCompletions(h, records, engine), Dispatch: statuses, PrepareRepository: testRepositories.prepare,
		Log: slog.New(slog.NewTextHandler(h.serverLog, nil)),
	}
	for _, change := range configure {
		change(&opts)
	}
	h.serveWith(opts)
	root := statusRoot
	h.recordIssue(record.Issue{Key: statusRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: statusRoot,
		Project: testDispatchProject, Title: statusRoot, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "A", HandedOver: true, LastDispatchSeq: 3})
	h.recordIssue(record.Issue{Key: statusChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: statusRoot, Parent: &root,
		Project: testDispatchProject, Title: "the child", Phase: phase.Planning, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "B", LastDispatchSeq: 4})
	approved := 1
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutSlot(context.Background(), tx, record.Slot{Issue: statusRoot, Index: 0, AdmittedAt: time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)}); err != nil {
			return err
		}
		return records.PutGate(context.Background(), tx, record.DesignGate{Issue: statusRoot, ArtifactID: "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26", LatestVersion: 1, ApprovedVersion: &approved})
	}); err != nil {
		t.Fatalf("seed the live tree: %v", err)
	}
	h.openTree(t, testDispatchProject, statusRoot)
	statuses.issues = map[string]dispatch.Issue{
		statusRoot:  {Key: statusRoot, ResolvedRepo: "acme/widgets", Title: statusRoot, Status: "in_progress", Rank: "A", Labels: []string{"legion"}, HandedOver: true, LastSeq: 3},
		statusChild: {Key: statusChild, ResolvedRepo: "acme/widgets", Title: "the child", Status: "in_progress", Parent: &root, Rank: "B", LastSeq: 4},
	}
	return h, handlers, statuses
}

// statusHandlers is the handler chain statusHarness serves (daemon/workflow.go): the blockers
// mirror, the workflow engine and admission, all over records, with an admission cap of 2, the
// engine and admission logging nowhere; and the engine, which the server's completion runner reuses.
func statusHandlers(records record.Store) ([]intake.Handler, *workflow.Engine) {
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := workflow.New(records, workflow.Config{Project: testDispatchProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quiet, workflowtest.Core)
	return []intake.Handler{blockers.NewMirror(records, testDispatchProject), engine, admit.New(records, engine, 2, testDispatchProject, quiet)}, engine
}

func outboxRows(t *testing.T, h *harness, issue string) map[string]int {
	t.Helper()
	rows := map[string]int{}
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		found, err := tx.Query(ctx, `select kind, count(*) from outbox where issue = $1 group by kind`, issue)
		if err != nil {
			return err
		}
		defer found.Close()
		for found.Next() {
			var kind string
			var count int
			if err := found.Scan(&kind, &count); err != nil {
				return err
			}
			rows[kind] = count
		}
		return found.Err()
	}); err != nil {
		t.Fatalf("read the outbox rows of %s: %v", issue, err)
	}
	return rows
}

func dispatchStatusMove(t *testing.T, h *harness, handlers []intake.Handler, statuses *statusRecorder, key, status string) {
	t.Helper()
	shown := statuses.issues[key]
	shown.Status, shown.LastSeq = status, shown.LastSeq+1
	statuses.issues[key] = shown
	fact := intake.ObservedIssue(shown)
	fact.Observed, fact.Type = false, "issue.updated"
	fact.PersonActor = "owner"
	fact.StatusChanged, fact.StatusMoveSeq = true, shown.LastSeq
	fact, err := testRepositories.prepare(t.Context(), fact)
	if err != nil {
		t.Fatalf("prepare %s at %s: %v", key, status, err)
	}
	applyStatusMove(t, h, handlers, fmt.Sprintf("%s-%d", key, shown.LastSeq), fact)
}

func applyStatusMove(t *testing.T, h *harness, handlers []intake.Handler, id string, fact intake.DispatchIssue) {
	t.Helper()
	if _, err := intake.ApplyFact(t.Context(), h.store.Pool(), "dispatch", id, fact, handlers...); err != nil {
		t.Fatalf("apply %s: %v", id, err)
	}
	settleOwedPasses(t, h.store.Pool(), handlers...)
	testrank.Drain(t, h.store.Pool(), handlers...)
}

// The daemon's guidance and the Legion tool's guidance describe the same Dispatch operation.
func TestTheChildStatusRuleGolden(t *testing.T) {
	golden(t, "child-status-rule.json", map[string]string{"rule": record.ChildStatusRule, "notTakenYet": record.StatusNotTakenYet})
}

// Both the route and the workflow refuse to close a child as a root, and say who closes a child,
// with no word of how to start one.
func TestTheRootRequiredRefusalNamesTheStatusWrite(t *testing.T) {
	h, handlers, _ := statusHarness(t)
	architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
	for _, tc := range []struct {
		name string
		text func(t *testing.T) string
	}{
		{"the API", func(t *testing.T) string {
			return refused(t, h.request(http.MethodPost, "/legion/v1/roots/close", map[string]any{
				"grantId": architect.grant(t), "issue": statusChild, "reason": "moot",
			}, nil), http.StatusForbidden, "ROOT_REQUIRED")
		}},
		{"the workflow", func(t *testing.T) string {
			result, err := intake.ApplyFact(context.Background(), h.store.Pool(), "api", "close-a-child", intake.CloseRoot{Issue: statusChild, Reason: "moot"}, handlers...)
			if err != nil || result.Refusal == nil || result.Refusal.Code != "ROOT_REQUIRED" {
				t.Fatalf("the close fact of %s = %+v, %v; want ROOT_REQUIRED", statusChild, result.Refusal, err)
			}
			return result.Refusal.Message
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := tc.text(t)
			if !strings.Contains(text, record.ChildCloseRule) || strings.Contains(text, record.ChildStatusRule) {
				t.Errorf("ROOT_REQUIRED from %s says %q, want who closes a child (record.ChildCloseRule) and not how to start one", tc.name, text)
			}
		})
	}
}
