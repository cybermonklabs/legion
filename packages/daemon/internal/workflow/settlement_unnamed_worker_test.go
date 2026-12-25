package workflow

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

func linkedPullRequest(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) record.PullRequest {
	t.Helper()
	link := record.PullRequestLink{Repo: "acme/other", Number: 45}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return engine.store.ReplacePullRequestLinks(t.Context(), tx, key, []record.PullRequestLink{link})
	})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: link.Repo, Number: link.Number,
		Branch: "fix/other", Base: "main", HeadSHA: "head-link", Failing: []string{}})
	linked := storedPullRequest(t, pool, link.Repo, link.Number)
	if linked == nil || !linked.Linked || linked.Task != "" {
		t.Fatalf("UNKNOWN: %s#%d is %+v, want the issue's link, no task's: the case's premise", link.Repo, link.Number, linked)
	}
	return *linked
}

func settledRed(pr record.PullRequest) intake.PullRequestChecks {
	return intake.PullRequestChecks{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, Generation: 1, Snapshot: pr.HeadSHA + "-1",
		CheckRuns: []record.AttemptRun{{Name: "build", ID: 1}, {Name: "unit", ID: 1}}, Failing: []string{"unit"}}
}

func unnamedLines(t *testing.T, logged *testlog.Buffer) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(logged.String()), "\n") {
		var fields map[string]any
		if json.Unmarshal([]byte(line), &fields) != nil || fields["msg"] != settlementUnnamedLine {
			continue
		}
		lines = append(lines, fields)
	}
	return lines
}

func TestASettlementOfALinkWhileTwoTasksImplementIsRecordedAndToldToEachTasksImplementer(t *testing.T) {
	t.Parallel()
	engine, root, pool := aheadOfB(t)
	logged := &testlog.Buffer{}
	engine.log = slog.New(slog.NewJSONHandler(logged, nil))
	link := linkedPullRequest(t, pool, engine, root.Key)
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing {
		t.Fatalf("UNKNOWN: %s stands in %s, want implementing, where a and b stand: the case's premise", root.Key, issue.Phase)
	}
	apply := applyFacts(t, pool, engine)

	mustTake(t, "the settlement of the link", apply("link-settled", settledRed(link)))
	if got := storedPullRequest(t, pool, link.Repo, link.Number); got == nil || got.CheckedHead != link.HeadSHA || !slices.Equal(got.Failing, []string{"unit"}) {
		t.Fatalf("the link after its settlement is %+v, want it settled at %s with unit failing", got, link.HeadSHA)
	}
	assertRoleMessages(t, pool, root.Key, nil)
	mustTake(t, "Dispatch's settlement of the link", apply("link-dispatch", failedDispatchCheck(root.Key, link.Repo, link.HeadSHA, "unit")))
	architect := treeRoleToken(t, root.Key, claim.RoleArchitect)
	implementerA, implementerB := string(agentClaim(t, root.Key, "implementer-2")), string(agentClaim(t, root.Key, "implementer-3"))
	assertDispatchNoticeRecipients(t, roleMessagesOf(t, pool, root.Key), fmt.Sprintf("%s#%d", link.Repo, link.Number), link.HeadSHA, "unit",
		architect, implementerA, implementerB)
	lines := unnamedLines(t, logged)
	if len(lines) != 1 {
		t.Fatalf("the lines that name a recipient the settlement left out are %v, want one", lines)
	}
	why, _ := lines[0]["error"].(string)
	if lines[0]["role"] != string(claim.RoleImplementer) || lines[0]["pullRequest"] != float64(link.Number) ||
		lines[0]["repo"] != link.Repo || lines[0]["head"] != link.HeadSHA || !strings.Contains(why, "works open runs on 2 claims") {
		t.Fatalf("the line that names the recipient left out is %v, want it to name the implementer, %s#%d at %s and the two claims the role works",
			lines[0], link.Repo, link.Number, link.HeadSHA)
	}

	own := pullRequestsOf(t, pool, root.Key)[44]
	mustTake(t, "the settlement of a's own pull request", apply("a-settled", settledRed(own)))
	mustTake(t, "Dispatch's settlement of a's own pull request", apply("a-dispatch", failedDispatchCheck(root.Key, own.Repo, own.HeadSHA, "unit")))
	messages := roleMessagesOf(t, pool, root.Key)
	if len(messages) < 3 {
		t.Fatalf("the first settlement's three messages are missing: %+v", messages)
	}
	assertDispatchNoticeRecipients(t, messages[3:], fmt.Sprintf("%s#%d", own.Repo, own.Number), own.HeadSHA, "unit", architect, implementerA)
	if lines := unnamedLines(t, logged); len(lines) != 1 {
		t.Fatalf("after the settlement of a's own pull request the lines that name a recipient left out are %v, want the link's one alone", lines)
	}
}

func TestASettlementOfALinkWhileOneTaskImplementsIsToldAsBefore(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a"}, state: record.TaskWaiting})
	engine := returnEngine()
	logged := &testlog.Buffer{}
	engine.log = slog.New(slog.NewJSONHandler(logged, nil))
	link := linkedPullRequest(t, pool, engine, root.Key)

	apply := applyFacts(t, pool, engine)
	mustTake(t, "Dispatch's settlement of the link", apply("link-dispatch", failedDispatchCheck(root.Key, link.Repo, link.HeadSHA, "unit")))
	assertDispatchNoticeRecipients(t, roleMessagesOf(t, pool, root.Key), fmt.Sprintf("%s#%d", link.Repo, link.Number), link.HeadSHA, "unit",
		treeRoleToken(t, root.Key, claim.RoleArchitect), string(agentClaim(t, root.Key, "implementer-2")))
	if lines := unnamedLines(t, logged); len(lines) != 0 {
		t.Fatalf("the lines that name a recipient the settlement left out are %v, want none: every recipient has a claim the daemon names", lines)
	}
}
