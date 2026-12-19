package workflow

import (
	"encoding/json"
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

// linkedPullRequest is the pull request acme/other#45 that key links in Dispatch, open at
// head-link on fix/other, a branch of no task: the issue's link, which no task holds
// (record.PullRequest.Task ""), as a pull request an agent opens on a branch of its own naming and
// links to its issue is.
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

// settledRed is a CI settlement of pr at its head, the runs build and unit, unit failing.
func settledRed(pr record.PullRequest) intake.PullRequestChecks {
	return intake.PullRequestChecks{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, Generation: 1, Snapshot: pr.HeadSHA + "-1",
		CheckRuns: []record.AttemptRun{{Name: "build", ID: 1}, {Name: "unit", ID: 1}}, Failing: []string{"unit"}}
}

// ciToldTo is the claim each role message the outbox holds for key goes to that is the CI message
// of pr settled at head, in order; a message of anything else is passed over.
func ciToldTo(t *testing.T, pool *pgxpool.Pool, key string, pr record.PullRequest, head string) []string {
	t.Helper()
	var told []string
	for _, message := range roleMessagesOf(t, pool, key) {
		if strings.Contains(message.Body, "Pull request "+prName(pr.Repo, pr.Number)+": CI settled at "+head) {
			told = append(told, message.Role)
		}
	}
	return told
}

// unnamedLines is each line of logged that says a CI settlement left out a recipient whose claim the
// daemon cannot name (settlementUnnamedLine), as its JSON fields.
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

// A CI settlement of a pull request the issue links, which no task holds, while two tasks of one
// role each run their implementer's step on a claim of its own, is recorded and told to the
// architect and to each task's implementer by name; the implementation agent it names no task for
// is left out with one line that says why, and the fact commits, so its consumer acknowledges it.
// Tasks a and b each implement, on implementer-2 and implementer-3, and c, the task that merges,
// waits for both: the implementer works open runs on two claims, and the link reads on c's scope,
// so the settlement's implementation agent is the implementer of no task the record can name. The
// settlement of a's own pull request after it is told to a's implementer alone.
//
// The fault it catches is a settlement whose whole transaction fails on a recipient it cannot name
// (tellChecks's addressRoles with no unnamable policy): RoleWorker refuses the role whose open runs
// name two claims, the fact rolls back, and its consumer delivers it again at each nak delay until
// it gives it up an hour later, the settlement never recorded (its control: addressRoles with a
// nil policy in tellChecks, under which ApplyFact fails naming both claims).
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
	architect := treeRoleToken(t, root.Key, claim.RoleArchitect)
	implementerA, implementerB := string(agentClaim(t, root.Key, "implementer-2")), string(agentClaim(t, root.Key, "implementer-3"))
	if got, want := ciToldTo(t, pool, root.Key, link, link.HeadSHA), []string{architect, implementerA, implementerB}; !slices.Equal(got, want) {
		t.Fatalf("the settlement of the link was told to %q, want %q: the architect and the implementer of each task by name", got, want)
	}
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
	if got, want := ciToldTo(t, pool, root.Key, own, own.HeadSHA), []string{architect, implementerA}; !slices.Equal(got, want) {
		t.Fatalf("the settlement of a's own pull request was told to %q, want %q: the architect and a's implementer, never b's", got, want)
	}
	if lines := unnamedLines(t, logged); len(lines) != 1 {
		t.Fatalf("after the settlement of a's own pull request the lines that name a recipient left out are %v, want the link's one alone", lines)
	}
}

// A CI settlement of a pull request the issue links, while one task implements and the task that
// merges waits, is told to the architect and to that task's implementer, as before: the role works
// open runs on one claim, so the implementation agent the settlement names no task for is that
// claim (RoleWorker), already told, and no line names a recipient left out. Task a implements on
// implementer-2, and c, which needs a, waits on impl-c.
//
// It is the control of the case above: a recipient the daemon names is told as before, and the
// line is written only for one it cannot name.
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

	mustTake(t, "the settlement of the link", applyFacts(t, pool, engine)("link-settled", settledRed(link)))
	want := []string{treeRoleToken(t, root.Key, claim.RoleArchitect), string(agentClaim(t, root.Key, "implementer-2"))}
	if got := ciToldTo(t, pool, root.Key, link, link.HeadSHA); !slices.Equal(got, want) {
		t.Fatalf("the settlement of the link was told to %q, want %q: the architect and a's implementer, the one claim the implementer works", got, want)
	}
	if lines := unnamedLines(t, logged); len(lines) != 0 {
		t.Fatalf("the lines that name a recipient the settlement left out are %v, want none: every recipient has a claim the daemon names", lines)
	}
}
