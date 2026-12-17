package workflow

import (
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// skippedSaid is the sentence each text the roles read of a head's CI says once where it names a
// check skipped (dispatch://INFRA-4135 R1), spelled out here so a change to it fails these tests.
const skippedSaid = "a skipped check ran nothing on this head"

// skippedRun is a check run as intake's decoder reads it from a settlement whose skipped group
// names it and whose check_runs entry carries GitHub's word for it (decodeChecks): skipped, the
// one conclusion the decoder puts on a run, with the word skipped.
func skippedRun(name string, id int64) record.AttemptRun {
	return record.AttemptRun{Name: name, ID: id, Conclusion: record.RunSkipped, GitHubConclusion: "skipped"}
}

// wordedRun is a check run as intake's decoder reads it from a settlement whose skipped group does
// not name it: GitHub's word for it and no conclusion, which classify then takes from the failed
// and cancelled groups (stampedRuns).
func wordedRun(name string, id int64, word string) record.AttemptRun {
	return record.AttemptRun{Name: name, ID: id, GitHubConclusion: word}
}

// neutralRun is a check run GitHub concluded neutral as intake's decoder reads it from a settlement
// of a listener that groups it by the one table of conclusion classes: its skipped group names it,
// so it has the conclusion skipped, and its check_runs entry carries the word neutral.
func neutralRun(name string, id int64) record.AttemptRun {
	return record.AttemptRun{Name: name, ID: id, Conclusion: record.RunSkipped, GitHubConclusion: "neutral"}
}

// The suites a pull request holds back for the merge queue skip on its head, and the CI message
// names each of them skipped, by the word GitHub gave it, beside the checks that ran, each by its
// own word, and says once, after the checks, that a skipped check ran nothing on this head
// (dispatch://INFRA-4135 R1). The seven are the ones GitHub concluded skipped at
// cybermonklabs/legion#3981's head fb63391ff0d3 (`gh api --paginate
// "repos/cybermonklabs/legion/commits/fb63391ff0d3/check-runs?filter=latest&per_page=100"`),
// beside build and lint, which GitHub concluded success, and advice, which it concluded neutral.
// The settlement is the one the decoder reads from a listener of an earlier release, which grouped
// a neutral run passed: the seven in its skipped group, advice in none, and each run with its word.
// The listener now groups advice skipped too, which the CI message names neutral all the same
// (TestANeutralSkippedRunIsNamedNeutralInTheRolesText).
func TestASettlementNamesAHeldBackSuiteSkipped(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedSettlingRound(t, pool)
	applyRefusingNothing(t, pool, mergingEngine(), settledRunsAt("head", 1, []record.AttemptRun{
		wordedRun("advice", 1, "neutral"),
		wordedRun("build", 2, "success"),
		skippedRun("dispatch-memory", 3),
		skippedRun("envoy-go", 4),
		skippedRun("envoy-go-docs-finalizers", 5),
		skippedRun("envoy-go-race", 6),
		skippedRun("envoy-go-race-api", 7),
		skippedRun("envoy-go-race-docs", 8),
		skippedRun("envoy-smoke", 9),
		wordedRun("lint", 10, "success"),
	}))
	assertRoleMessages(t, pool, "LEGION-208", tell(t, nil, `CI settled at head: "advice" neutral, "build" success, `+
		`"dispatch-memory" skipped, "envoy-go" skipped, "envoy-go-docs-finalizers" skipped, "envoy-go-race" skipped, `+
		`"envoy-go-race-api" skipped, "envoy-go-race-docs" skipped, "envoy-smoke" skipped, "lint" success; `+skippedSaid))
}

// A draft pull request's CI runs almost nothing: at cybermonklabs/legion#4180's head 061ca442
// GitHub's 52 check runs are 46 skipped, 2 failure and 4 success (`gh api --paginate
// "repos/cybermonklabs/legion/commits/061ca442/check-runs?filter=latest&per_page=100"`), and the
// message the daemon sent for that head named the skipped ones succeeded. The CI message names each
// of the 52 by its word, in name order - the 46 skipped, CodeQL and ci-ok failure, the four Analyze
// jobs success - and says once that a skipped check ran nothing on this head.
func TestASettlementShapedAs4180NamesFortySixChecksSkipped(t *testing.T) {
	t.Parallel()
	skipped := []string{"airlock-lean", "broker-client", "broker-multiprocess", "browser-image", "cancel-started", "changes",
		"ci-filters", "ci-images", "claude-envoy", "conflicts-script", "contracts", "daemon-go", "dispatch-browser",
		"dispatch-memory", "dispatch-multiprocess", "dispatch-two-builds", "dispatch-ui", "docs", "envoy-client",
		"envoy-e2e-local", "envoy-go", "envoy-go-checks", "envoy-go-docs-finalizers", "envoy-go-race", "envoy-go-race-api",
		"envoy-go-race-docs", "envoy-infra-go", "envoy-session-stall", "envoy-smoke", "lint", "listener-server-change",
		"pi-envoy", "pi-legion", "pi-shared", "plugin-pack", "pr-title", "private-names-port", "proof-sdk-offline",
		"sessions-script", "test", "test-fixtures", "text-checks", "tool-fallback", "tool-fallback-arm", "typecheck",
		"worker-image"}
	failed := []string{"CodeQL", "ci-ok"}
	succeeded := []string{"Analyze (actions)", "Analyze (go)", "Analyze (javascript-typescript)", "Analyze (python)"}
	if len(skipped) != 46 || len(failed) != 2 || len(succeeded) != 4 {
		t.Fatalf("the head's runs are %d skipped, %d failure and %d success, want 46, 2 and 4", len(skipped), len(failed), len(succeeded))
	}
	// The settlement as the decoder reads it: the skipped group's runs skipped with their word,
	// every other run with its word alone, and the failed group in Failing.
	words := make(map[string]string, 52)
	var runs []record.AttemptRun
	for _, name := range skipped {
		runs = append(runs, skippedRun(name, int64(len(runs)+1)))
		words[name] = "skipped"
	}
	for _, group := range []struct {
		names []string
		word  string
	}{{failed, "failure"}, {succeeded, "success"}} {
		for _, name := range group.names {
			runs = append(runs, wordedRun(name, int64(len(runs)+1), group.word))
			words[name] = group.word
		}
	}
	pool := migratedPool(t)
	seedSettlingRound(t, pool)
	applyRefusingNothing(t, pool, mergingEngine(), settledRunsAt("head", 1, runs, failed...))

	names := slices.Sorted(maps.Keys(words))
	named := make([]string, len(names))
	for i, name := range names {
		named[i] = strconv.Quote(name) + " " + words[name]
	}
	want := "CI settled at head: " + strings.Join(named, ", ") + "; " + skippedSaid
	assertRoleMessages(t, pool, "LEGION-208", tell(t, nil, want))
	line := settledChecks(recordedPR(t, pool, "LEGION-208"))
	for _, count := range []struct {
		said string
		want int
	}{{`" skipped`, 46}, {`" failure`, 2}, {`" success`, 4}, {`" succeeded`, 0}, {skippedSaid, 1}} {
		if got := strings.Count(line, count.said); got != count.want {
			t.Errorf("the CI line says %q %d times, want %d: %q", count.said, got, count.want, line)
		}
	}
}

// A listener of an earlier release sends neither a skipped group nor a word, and its settlement
// decodes to runs with neither (intake's
// TestDecodeChecksReadsASettlementWithNoSkippedGroupOrConclusionWordAsToday): the CI message reads
// word for word as it did before the daemon read either, and says nothing of a skipped check.
func TestASettlementWithNoSkippedGroupOrConclusionWordTellsTodaysLine(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedSettlingRound(t, pool)
	applyRefusingNothing(t, pool, mergingEngine(),
		settledRunsAt("head", 1, []record.AttemptRun{{Name: "build", ID: 1}, {Name: "unit", ID: 2}}, "unit"))
	assertRoleMessages(t, pool, "LEGION-208", tell(t, nil, `CI settled at head: "build" succeeded, "unit" failed`))
}

// The listener as it stands before it carries a word sends the skipped group and no word: the CI
// message names the check the group names skipped and every other one by its group, and says once
// that a skipped check ran nothing on this head (dispatch://INFRA-4135 R1, a listener that sends
// no conclusion word).
func TestASettlementWithASkippedGroupAndNoWordNamesThoseSkipped(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedSettlingRound(t, pool)
	applyRefusingNothing(t, pool, mergingEngine(), settledRunsAt("head", 1, []record.AttemptRun{
		{Name: "build", ID: 1}, {Name: "envoy-go", ID: 2, Conclusion: record.RunSkipped}, {Name: "unit", ID: 3}}, "unit"))
	assertRoleMessages(t, pool, "LEGION-208", tell(t, nil,
		`CI settled at head: "build" succeeded, "envoy-go" skipped, "unit" failed; `+skippedSaid))
}

// settledOutcome is what a settlement of LEGION-208's head left beside what the CI message says:
// the issue's phase, the implementer's pass, every outbox row but the role messages (the notices,
// the supervise rows, the Dispatch statuses), each as its kind and payload in the order queued,
// and the role topic of each role message, in order.
type settledOutcome struct {
	phase  phase.Phase
	pass   int
	outbox []string
	told   []string
}

// outcomeOf reads the settledOutcome pool holds.
func outcomeOf(t *testing.T, pool *pgxpool.Pool) settledOutcome {
	t.Helper()
	outcome := settledOutcome{phase: issuePhase(t, pool), pass: implementerPass(t, pool), told: roleMessageTokens(t, pool)}
	rows, err := pool.Query(t.Context(), "select kind || ' ' || payload::text from outbox where kind <> 'role_message' order by id")
	if err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatalf("scan an outbox row: %v", err)
		}
		outcome.outbox = append(outcome.outbox, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the outbox: %v", err)
	}
	return outcome
}

// A settlement whose only checks that did not pass are skipped leaves what the same settlement
// with those runs succeeded leaves, in every phase TestASettlementMovesNothingAndTellsTheThreeRoles
// covers: a skipped run decides as a succeeded one (dispatch://INFRA-4135 R2), and only the CI
// message, which names the skipped checks skipped, differs. After either the issue is in the
// phase it was in, the implementer's pass and every outbox row but the role messages - the
// notices, the supervise rows, the Dispatch statuses - are the same, and the same roles are told.
func TestAHeadWhoseOnlyNonSuccessRunsAreSkippedMovesNoIssueSkipped(t *testing.T) {
	t.Parallel()
	skipped := []record.AttemptRun{wordedRun("build", 1, "success"), skippedRun("dispatch-memory", 2), skippedRun("envoy-go", 3)}
	succeeded := []record.AttemptRun{wordedRun("build", 1, "success"), wordedRun("dispatch-memory", 2, "success"), wordedRun("envoy-go", 3, "success")}
	for _, tc := range []struct {
		from   phase.Phase
		status string
		// roles are the roles told, in the order tellChecks addresses them.
		roles []claim.Role
	}{
		{phase.Admitted, "in_progress", []claim.Role{claim.RoleArchitect, claim.RoleImplementer}},
		{phase.Implementing, "in_progress", []claim.Role{claim.RoleArchitect, claim.RoleImplementer}},
		{phase.Testing, "testing", []claim.Role{claim.RoleArchitect, claim.RoleTester, claim.RoleImplementer}},
		{phase.Reviewing, "needs_review", []claim.Role{claim.RoleArchitect, claim.RoleReviewer, claim.RoleImplementer}},
		{phase.Accepting, "needs_review", []claim.Role{claim.RoleArchitect, claim.RoleImplementer}},
		{phase.Retro, "retro", []claim.Role{claim.RoleArchitect, claim.RoleImplementer}},
		// In merging the implementer is not told (cybermonklabs/legion#4979).
		{phase.Merging, "retro", []claim.Role{claim.RoleArchitect, claim.RoleMerger}},
	} {
		t.Run(string(tc.from), func(t *testing.T) {
			settle := func(runs []record.AttemptRun) (*pgxpool.Pool, settledOutcome) {
				pool := migratedPool(t)
				seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
					Phase: tc.from, Generation: 1, Status: tc.status, Rank: "U"}, tc.from)
				seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
					Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head"})
				seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim"})
				role := recordtest.LineRole(tc.from)
				if tc.from == phase.Admitted {
					role = claim.RoleArchitect
				}
				if role != "" && role != claim.RoleImplementer {
					seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: role, Claim: claim.Token(string(role) + "-claim")})
				}
				applyRefusingNothing(t, pool, mergingEngine(), settledRunsAt("head", 1, runs))
				return pool, outcomeOf(t, pool)
			}
			pool, got := settle(skipped)
			_, want := settle(succeeded)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("a settlement with skipped runs left %+v, want what the same runs succeeded leave: %+v", got, want)
			}
			if got.phase != tc.from {
				t.Fatalf("after the settlement the issue is in %s, want it left in %s", got.phase, tc.from)
			}
			told := make([]record.RoleMessage, 0, len(tc.roles))
			for _, role := range tc.roles {
				told = append(told, record.RoleMessage{Role: roleToken(t, role),
					Body: toldBody(`CI settled at head: "build" success, "dispatch-memory" skipped, "envoy-go" skipped; ` + skippedSaid)})
			}
			assertRoleMessages(t, pool, "LEGION-208", told)
		})
	}
}

// A settlement that changes only what a run is - the same run ids at a newer generation, envoy-go
// reported first with no skipped group and no word and then in the skipped group with the word
// skipped - is a new judgement of the head (classify.JudgementChanged compares runs whole): it is
// recorded, the roles are told the new line, and it moves nothing.
func TestASettlementThatOnlyNamesARunSkippedIsToldAndMovesNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedSettlingRound(t, pool)
	engine := mergingEngine()
	applyRefusingNothing(t, pool, engine, settledRunsAt("head", 1, []record.AttemptRun{{Name: "build", ID: 1}, {Name: "envoy-go", ID: 2}}))
	messages := tell(t, nil, `CI settled at head: "build" succeeded, "envoy-go" succeeded`)
	assertRoleMessages(t, pool, "LEGION-208", messages)

	applyRefusingNothing(t, pool, engine, settledRunsAt("head", 2, []record.AttemptRun{{Name: "build", ID: 1}, skippedRun("envoy-go", 2)}))
	assertRoleMessages(t, pool, "LEGION-208", tell(t, messages, `CI settled at head: "build" succeeded, "envoy-go" skipped; `+skippedSaid))
	if got := issuePhase(t, pool); got != phase.Testing {
		t.Fatalf("after the settlement the issue is in %s, want it left in testing", got)
	}
	if got := noticeKinds(t, pool, "LEGION-208"); len(got) != 0 {
		t.Fatalf("the architect was told %v, want nothing but the role messages", got)
	}
	assertOutboxCount(t, pool, "supervise", 0)
	assertOutboxCount(t, pool, "dispatch_status", 0)
	if pass := implementerPass(t, pool); pass != 0 {
		t.Fatalf("pass = %d, want none counted: nothing went back", pass)
	}
	pr := recordedPR(t, pool, "LEGION-208")
	runs := []record.AttemptRun{{Name: "build", ID: 1, Head: "head", Conclusion: record.RunSucceeded},
		{Name: "envoy-go", ID: 2, Head: "head", Conclusion: record.RunSkipped, GitHubConclusion: "skipped"}}
	if pr.Generation != 2 || !reflect.DeepEqual(pr.CheckRuns, runs) || len(pr.Failing) != 0 || len(pr.Cancelled) != 0 {
		t.Fatalf("the pull request keeps generation %d, runs %+v, failing %v, cancelled %v; want generation 2, %+v, and no name red",
			pr.Generation, pr.CheckRuns, pr.Failing, pr.Cancelled, runs)
	}
}

// laneHold is the name of the check run that the hold job, ci-ok, of the Large PR lanes workflow
// left where it skipped; #8936 deleted that workflow, and these recorded runs stay as an example
// of a review run whose jobs all skip. GitHub leaves a skipped job's name unevaluated and posts
// the text inside the delimiters of the job's name expression (the name: line of that workflow's
// ci-ok job): on the head dce35fe6 of scratch pull request cybermonklabs/legion#5990, the skipped
// review run 46121655040 left check run 140907301818 under this name.
const laneHold = `github.event.review.state == 'approved' && !github.event.pull_request.draft && contains(github.event.pull_request.labels.*.name, 'large-pr') && (contains(fromJSON('["OWNER","MEMBER","COLLABORATOR"]'), github.event.review.author_association) || github.event.review.user.type == 'Bot') && 'ci-ok' || 'large-pr-lanes (not run)'`

// laneLead is the name of the check run that the Large PR lanes workflow's lead job left where it
// skipped, as laneHold is the hold's: the text inside the delimiters of the job's name expression
// (the name: line of that deleted workflow's lead job). The same review run 46121655040 left check
// run 140907302233 under this name.
const laneLead = `github.event.review.state == 'approved' && !github.event.pull_request.draft && contains(github.event.pull_request.labels.*.name, 'large-pr') && (contains(fromJSON('["OWNER","MEMBER","COLLABORATOR"]'), github.event.review.author_association) || github.event.review.user.type == 'Bot') && 'lead' || 'large-pr-lanes lead (not run)'`

// laneLabel is the name of the check run that the Large PR label workflow's job, which #8936 also
// deleted, left where it skipped, as laneHold is the hold's: the text inside the delimiters of the
// job's name expression (the name: of that workflow's label job), whose lines GitHub joins with a
// space, as it folds a `>-` scalar. The job skipped at every title or body edit, so the first edit
// of a labelled pull request, whose push ran the job under the name label, left a run under this
// name new to the head: on scratch pull request cybermonklabs/legion#5990 the edit's run
// 46120721451 left check run 140904411739 under it.
const laneLabel = `(github.event.action != 'edited' || github.event.changes.base) && (github.event.pull_request.changed_files >= 100 || github.event.pull_request.additions >= 5000 || github.event.pull_request.deletions >= 5000 || contains(github.event.pull_request.labels.*.name, 'large-pr')) && 'label' || 'large-pr-label (not run)'`

// lanesSkipped is the three check runs a Large PR lanes run left skipped on the head of a review
// that was no trusted approval of a large pull request, as the decoder reads them: lead's under
// laneLead, approval, and the hold's under laneHold, numbered from id. None of them is named lead
// or ci-ok: review run 46121655040 left these three names and no other.
func lanesSkipped(id int64) []record.AttemptRun {
	return []record.AttemptRun{skippedRun(laneLead, id), skippedRun("approval", id+1), skippedRun(laneHold, id+2)}
}

// Until #8936 deleted the Large PR workflows, every review of a pull request in
// cybermonklabs/legion started a Large PR lanes run, and on every review but a trusted approval of
// a large pull request its three jobs skipped: at a head's first review each was a check name new
// to the head, and at each later review, and each reply to a review thread, a newer run of the
// same name, so the head settled again (dispatch://INFRA-6293 R6). Every title or body edit ran
// pr-title again (.github/workflows/pr-title.yaml) and skipped the Large PR label job, so the head
// settled again with a newer pr-title run that stayed success beside the label job's skipped run.
// Any workflow whose jobs skip on such an event does the same, and these recorded runs stand for
// them. A settlement of the head whose only change since the one standing is such skipped runs,
// beside newer runs of checks that keep the word success, tells no role, and is recorded, so the
// next settlement told names those checks with the rest:
//
//   - (a) one that adds approval and the hold's and lead's runs under their name texts (laneHold,
//     laneLead), each new to the head and skipped;
//   - (g) after (a), one that names the same three under newer run ids;
//   - (h) after a settlement told with a pr-title run concluded success, one that adds the label
//     job's skipped run under its name text (laneLabel), a name new to the head, beside a newer
//     pr-title run that stays success, as the first title or body edit of a labelled pull request
//     leaves.
//
// Nor is (i) one told whose only change is a newer run of a told check that keeps its word, with
// no skipped run among its changes: its line is the one told already.
//
// Each of these is told to every role: (b) a settlement that adds a skipped run and changes a told
// run's conclusion; (c) one in which a skipped run replaces a told run of another conclusion; (d)
// after (a), one that changes a conclusion, naming every check, the skipped ones included; (e) one
// that adds a new run concluded success, one that adds a new run concluded failure, and one that
// adds a new run concluded success beside the three skipped runs of (a); (f) a head's first
// settlement with skipped runs among its checks, of a head that never settled and of a head a
// push left after a settlement of the head before it was told; and one that changes a commit
// status beside new skipped runs. What a newer run of a told check by each word tells, alone or
// beside skipped runs, TestEachChangeOfACheckBesideSkippedRunsTellsAndWakesAsR6Says holds.
//
// Negative control: with a rule that turns away a settlement with any changed run of a check not
// named skipped, (h) is told; with a rule that also lets a run of a check new to the head stand
// beside skipped runs when it is not skipped, (e)'s new run beside the skipped runs is told
// nobody.
func TestASettlementThatOnlyAddsSkippedChecksTellsNobody(t *testing.T) {
	t.Parallel()
	hold := strconv.Quote(laneHold)
	lead := strconv.Quote(laneLead)
	first := []record.AttemptRun{wordedRun("build", 1, "success"), wordedRun("unit", 2, "success")}
	const firstSaid = `CI settled at head: "build" success, "unit" success`
	// titled is first with a pr-title run of id concluded success, as each title or body edit runs
	// it again: a newer run that keeps its word.
	titled := func(id int64) []record.AttemptRun {
		return append(slices.Clone(first), wordedRun("pr-title", id, "success"))
	}
	const titledSaid = `CI settled at head: "build" success, "pr-title" success, "unit" success`
	// toldAs is a pool whose LEGION-208 settled once at head, with runs, and was told so, in said,
	// with the engine that applied it and the role messages that settlement queued.
	toldAs := func(t *testing.T, runs []record.AttemptRun, said string) (*pgxpool.Pool, *Engine, []record.RoleMessage) {
		t.Helper()
		pool := migratedPool(t)
		seedSettlingRound(t, pool)
		engine := mergingEngine()
		applyRefusingNothing(t, pool, engine, settledRunsAt("head", 1, runs))
		messages := tell(t, nil, said)
		assertRoleMessages(t, pool, "LEGION-208", messages)
		return pool, engine, messages
	}
	// toldOnce is toldAs of first.
	toldOnce := func(t *testing.T) (*pgxpool.Pool, *Engine, []record.RoleMessage) {
		t.Helper()
		return toldAs(t, first, firstSaid)
	}
	// skippedOnce is toldOnce with (a) applied after it: a settlement of head, at generation 2, that
	// adds beside first the three skipped runs of a review's Large PR lanes run, ids 3 to 5, and
	// queues no role message.
	skippedOnce := func(t *testing.T) (*pgxpool.Pool, *Engine, []record.RoleMessage) {
		t.Helper()
		pool, engine, messages := toldOnce(t)
		applyRefusingNothing(t, pool, engine, settledRunsAt("head", 2, append(slices.Clone(first), lanesSkipped(3)...)))
		assertRoleMessages(t, pool, "LEGION-208", messages)
		return pool, engine, messages
	}
	// recordedRuns is the fence the record keeps after a settlement of first and lanesSkipped(id).
	recordedRuns := func(id int64) []record.AttemptRun {
		return []record.AttemptRun{
			{Name: "approval", ID: id + 1, Head: "head", Conclusion: record.RunSkipped, GitHubConclusion: "skipped"},
			{Name: "build", ID: 1, Head: "head", Conclusion: record.RunSucceeded, GitHubConclusion: "success"},
			{Name: laneHold, ID: id + 2, Head: "head", Conclusion: record.RunSkipped, GitHubConclusion: "skipped"},
			{Name: laneLead, ID: id, Head: "head", Conclusion: record.RunSkipped, GitHubConclusion: "skipped"},
			{Name: "unit", ID: 2, Head: "head", Conclusion: record.RunSucceeded, GitHubConclusion: "success"},
		}
	}
	assertRecorded := func(t *testing.T, pool *pgxpool.Pool, generation int64, runs []record.AttemptRun) {
		t.Helper()
		pr := recordedPR(t, pool, "LEGION-208")
		if pr.CheckedHead != "head" || pr.Generation != generation || !reflect.DeepEqual(pr.CheckRuns, runs) {
			t.Fatalf("the pull request keeps checked head %q, generation %d, runs %+v; want head, generation %d and %+v",
				pr.CheckedHead, pr.Generation, pr.CheckRuns, generation, runs)
		}
	}

	t.Run("(a) new skipped runs alone tell nobody, and are recorded", func(t *testing.T) {
		t.Parallel()
		pool, _, _ := skippedOnce(t)
		assertRecorded(t, pool, 2, recordedRuns(3))
	})

	t.Run("(g) after (a), the same skipped names under newer run ids tell nobody, and are recorded", func(t *testing.T) {
		t.Parallel()
		pool, engine, messages := skippedOnce(t)
		applyRefusingNothing(t, pool, engine, settledRunsAt("head", 3, append(slices.Clone(first), lanesSkipped(6)...)))
		assertRoleMessages(t, pool, "LEGION-208", messages)
		assertRecorded(t, pool, 3, recordedRuns(6))
	})

	t.Run("(h) the label job's skipped run beside a newer pr-title run that stays success tells nobody, and is recorded", func(t *testing.T) {
		t.Parallel()
		pool, engine, messages := toldAs(t, titled(3), titledSaid)
		applyRefusingNothing(t, pool, engine, settledRunsAt("head", 2, append(titled(4), skippedRun(laneLabel, 5))))
		assertRoleMessages(t, pool, "LEGION-208", messages)
		assertRecorded(t, pool, 2, []record.AttemptRun{
			{Name: laneLabel, ID: 5, Head: "head", Conclusion: record.RunSkipped, GitHubConclusion: "skipped"},
			{Name: "build", ID: 1, Head: "head", Conclusion: record.RunSucceeded, GitHubConclusion: "success"},
			{Name: "pr-title", ID: 4, Head: "head", Conclusion: record.RunSucceeded, GitHubConclusion: "success"},
			{Name: "unit", ID: 2, Head: "head", Conclusion: record.RunSucceeded, GitHubConclusion: "success"},
		})
	})

	t.Run("(i) a newer run of a told check that keeps its word, with no skipped run, tells nobody", func(t *testing.T) {
		t.Parallel()
		pool, engine, messages := toldAs(t, titled(3), titledSaid)
		applyRefusingNothing(t, pool, engine, settledRunsAt("head", 2, titled(4)))
		assertRoleMessages(t, pool, "LEGION-208", messages)
	})

	t.Run("(d) after (a), a changed conclusion is told, naming every check", func(t *testing.T) {
		t.Parallel()
		pool, engine, messages := skippedOnce(t)
		applyRefusingNothing(t, pool, engine, settledRunsAt("head", 3,
			append([]record.AttemptRun{wordedRun("build", 1, "success"), wordedRun("unit", 9, "failure")}, lanesSkipped(3)...), "unit"))
		assertRoleMessages(t, pool, "LEGION-208", tell(t, messages, `CI settled at head: "approval" skipped, "build" success, `+hold+
			` skipped, `+lead+` skipped, "unit" failure; `+skippedSaid))
	})

	for _, tc := range []struct {
		name string
		runs []record.AttemptRun
		// failing names the runs the settlement names failed.
		failing []string
		said    string
	}{
		{"(b) a new skipped run beside a told run's new conclusion is told",
			append([]record.AttemptRun{wordedRun("build", 1, "success"), wordedRun("unit", 6, "failure")}, skippedRun(laneLead, 3)), []string{"unit"},
			`CI settled at head: "build" success, ` + lead + ` skipped, "unit" failure; ` + skippedSaid},
		{"(c) a skipped run that replaces a told run of another conclusion is told",
			[]record.AttemptRun{skippedRun("build", 6), wordedRun("unit", 2, "success")}, nil,
			`CI settled at head: "build" skipped, "unit" success; ` + skippedSaid},
		{"(e) a new run concluded success is told",
			append(slices.Clone(first), wordedRun("lint", 3, "success")), nil,
			`CI settled at head: "build" success, "lint" success, "unit" success`},
		{"(e) a new run concluded failure is told",
			append(slices.Clone(first), wordedRun("lint", 3, "failure")), []string{"lint"},
			`CI settled at head: "build" success, "lint" failure, "unit" success`},
		{"(e) a new run concluded success beside new skipped runs is told",
			append(append(slices.Clone(first), wordedRun("lint", 3, "success")), lanesSkipped(4)...), nil,
			`CI settled at head: "approval" skipped, "build" success, ` + hold + ` skipped, ` + lead + ` skipped, "lint" success, "unit" success; ` + skippedSaid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine, messages := toldOnce(t)
			applyRefusingNothing(t, pool, engine, settledRunsAt("head", 2, tc.runs, tc.failing...))
			assertRoleMessages(t, pool, "LEGION-208", tell(t, messages, tc.said))
		})
	}

	t.Run("(f) a head's first settlement with skipped runs is told", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		seedSettlingRound(t, pool)
		applyRefusingNothing(t, pool, mergingEngine(), settledRunsAt("head", 1, lanesSkipped(1)))
		assertRoleMessages(t, pool, "LEGION-208", tell(t, nil,
			`CI settled at head: "approval" skipped, `+hold+` skipped, `+lead+` skipped; `+skippedSaid))
	})

	t.Run("(f) the first settlement of the head a push left is told, whatever the head before said", func(t *testing.T) {
		t.Parallel()
		pool, engine, messages := toldOnce(t)
		applyRefusingNothing(t, pool, engine, syncedTo("next"), settledRunsAt("next", 1,
			append([]record.AttemptRun{wordedRun("build", 11, "success"), wordedRun("unit", 12, "success")}, lanesSkipped(13)...)))
		assertRoleMessages(t, pool, "LEGION-208", tell(t, messages, `CI settled at next: "approval" skipped, "build" success, `+hold+
			` skipped, `+lead+` skipped, "unit" success; `+skippedSaid))
	})

	t.Run("a changed commit status beside new skipped runs is told", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		seedSettlingRound(t, pool)
		engine := mergingEngine()
		applyRefusingNothing(t, pool, engine, naming(settledRunsAt("head", 1, first), status("deploy", "success", 1)))
		messages := tell(t, nil, firstSaid+`; commit statuses: "deploy" success`)
		assertRoleMessages(t, pool, "LEGION-208", messages)
		applyRefusingNothing(t, pool, engine,
			naming(settledRunsAt("head", 2, append(slices.Clone(first), lanesSkipped(3)...)), status("deploy", "failure", 2)))
		assertRoleMessages(t, pool, "LEGION-208", tell(t, messages, `CI settled at head: "approval" skipped, "build" success, `+hold+
			` skipped, `+lead+` skipped, "unit" success; commit statuses: "deploy" failure; `+skippedSaid))
	})
}

// The notice of a head GitHub will not merge names each check run GitHub reported on the head by
// the word GitHub gave it, a skipped one skipped, and says once, after the commit statuses, that a
// skipped check ran nothing on this head: a required check GitHub skipped there never ran, and
// the architect reading the notice must not take it for a pass (dispatch://INFRA-4135 R1). The
// head is `behind`, a state the round does not end on.
func TestTheStuckNoticeNamesASkippedCheckSkipped(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedMergeStateRound(t, pool, record.MergeStateBehind)
	apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
	apply("settled", naming(settledRunsAt(headOne, 1, []record.AttemptRun{wordedRun("unit tests", 2, "success"), skippedRun("envoy-go", 3)}),
		status("deploy", "success", 1)))
	apply("approve", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headOne,
		HeadSHA: headOne, Author: testReviewApp, Body: reviewBody("ship it", headOne)})
	told := reviewStuckNotices(t, pool)
	want := "GitHub reported on head " + headOne + `: "envoy-go" skipped, "unit tests" success; commit statuses: "deploy" success; ` +
		skippedSaid + ". The issue waits in reviewing"
	if len(told) != 1 || !strings.Contains(told[0].Reason, want) {
		t.Fatalf("review-stuck notices %+v, want one reading %q", told, want)
	}
	if said := strings.Count(told[0].Reason, skippedSaid); said != 1 {
		t.Fatalf("the notice says %q %d times, want once: %q", skippedSaid, said, told[0].Reason)
	}
}

<<<<<<< ours
// A released worker woken by a settlement whose only checks that did not pass are skipped is told
// they were skipped, each name quoted, in name order, and that a skipped check ran nothing on this
// head, and never that the head passed every check (dispatch://INFRA-4135 R1). A run is skipped by
// its conclusion or by GitHub's word: the listener as it stands sends a skipped group and no word,
// which gives runs with the skipped conclusion and no word, and a settlement whose skipped group
// the decoder could not read gives runs with the word skipped and no skipped conclusion; the CI
// message names either skipped, and the task names them skipped too. With a check failed or
// cancelled, or a failed commit status, the skipped checks follow the failed or cancelled ones,
// which stay unquoted, and come before the statuses. A skipped run the settlement names failed or
// cancelled is that and not skipped, which no listener sends, and a run it names failed or
// cancelled with its own word (failure, timed_out or cancelled) is named failed or cancelled, as
// before. A settlement with no skipped run gives the text it gave before, whatever other word
// GitHub gave each run; one with no word either wakes the worker with the task it gave before,
// word for word.
func TestTheWakeTaskNamesSkippedChecksSkipped(t *testing.T) {
	t.Parallel()
	woken := "Your issue's pod had been released while it was idle, and this wake brought it back. " +
		WorkspaceAfterRelease + " Your session is as you left it. " +
		"The wake is a CI settlement on your pull request's head: "
	checks := func(runs []record.AttemptRun, failing, cancelled []string, statuses ...record.CommitStatus) intake.PullRequestChecks {
		fact := settlement("head1", failing...)
		fact.CheckRuns, fact.Cancelled, fact.Statuses = runs, cancelled, statuses
		return fact
	}
	onlySkipped := checks([]record.AttemptRun{wordedRun("build", 1, "success"), skippedRun("envoy-go", 2), skippedRun("envoy-go-race", 3)}, nil, nil)
	const onlySkippedDetail = `head1 had no failed or cancelled check; skipped "envoy-go", "envoy-go-race": ` + skippedSaid
	for _, shape := range []struct {
		name   string
		fact   intake.PullRequestChecks
		detail string
	}{
		{"only skipped checks did not pass", onlySkipped, onlySkippedDetail},
		{"in name order", checks([]record.AttemptRun{skippedRun("envoy-smoke", 3), skippedRun("dispatch-memory", 2), wordedRun("build", 1, "success")}, nil, nil),
			`head1 had no failed or cancelled check; skipped "dispatch-memory", "envoy-smoke": ` + skippedSaid},
		{"a skipped group and no word", checks([]record.AttemptRun{{Name: "build", ID: 1}, {Name: "envoy-go", ID: 2, Conclusion: record.RunSkipped}}, nil, nil),
			`head1 had no failed or cancelled check; skipped "envoy-go": ` + skippedSaid},
		{"a skipped group the decoder could not read", checks([]record.AttemptRun{wordedRun("build", 1, "success"),
			wordedRun("envoy-go", 2, "skipped"), wordedRun("dispatch-memory", 3, "skipped")}, nil, nil),
			`head1 had no failed or cancelled check; skipped "dispatch-memory", "envoy-go": ` + skippedSaid},
		{"a failed check run", checks([]record.AttemptRun{skippedRun("envoy-go", 2), wordedRun("unit", 3, "failure")}, []string{"unit"}, nil),
			`head1 failed unit; skipped "envoy-go": ` + skippedSaid},
		{"a cancelled check run", checks([]record.AttemptRun{wordedRun("e2e", 1, "cancelled"), skippedRun("envoy-go", 2)}, nil, []string{"e2e"}),
			`head1 had e2e cancelled; skipped "envoy-go": ` + skippedSaid},
		{"a failed commit status", checks([]record.AttemptRun{wordedRun("build", 1, "success"), skippedRun("envoy-go", 2)}, nil, nil,
			status("deploy", "success", 1), status("ci", "failure", 1)),
			`head1 had no failed or cancelled check; skipped "envoy-go": ` + skippedSaid + "; failed commit status ci"},
	} {
		got := settlementDetail(shape.fact)
		if got != shape.detail {
			t.Errorf("%s: settlementDetail = %q, want %q", shape.name, got, shape.detail)
		}
		if strings.Contains(got, "passed every check") || strings.Count(got, skippedSaid) != 1 {
			t.Errorf("%s: settlementDetail = %q, want %q once and no %q", shape.name, got, skippedSaid, "passed every check")
		}
	}
	for _, today := range []struct {
		name   string
		fact   intake.PullRequestChecks
		detail string
	}{
		{"a skipped run the settlement names failed", checks([]record.AttemptRun{skippedRun("envoy-go", 2)}, []string{"envoy-go"}, nil), "head1 failed envoy-go"},
		{"a skipped run it names cancelled", checks([]record.AttemptRun{skippedRun("envoy-go", 2)}, nil, []string{"envoy-go"}), "head1 had envoy-go cancelled"},
		{"a failed run with its word failure", checks([]record.AttemptRun{wordedRun("unit", 1, "failure")}, []string{"unit"}, nil), "head1 failed unit"},
		{"a failed run with its word timed_out", checks([]record.AttemptRun{wordedRun("unit", 1, "timed_out")}, []string{"unit"}, nil), "head1 failed unit"},
		{"a cancelled run with its word cancelled", checks([]record.AttemptRun{wordedRun("e2e", 1, "cancelled")}, nil, []string{"e2e"}), "head1 had e2e cancelled"},
		{"words and no skipped run", checks([]record.AttemptRun{wordedRun("advice", 1, "neutral"), wordedRun("build", 2, "success")}, nil, nil),
			"head1 passed every check"},
		{"no skipped run and no word", settlement("head1"), "head1 passed every check"},
	} {
		if got := settlementDetail(today.fact); got != today.detail {
			t.Errorf("%s: settlementDetail = %q, want today's %q", today.name, got, today.detail)
		}
	}
	t.Run("the wake on only skipped checks", func(t *testing.T) {
		rig := newWakeRig(t)
		rig.apply("settled", onlySkipped)
		oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks, woken+onlySkippedDetail)
		if task := wakeStarts(t, rig.pool)[0].Task; strings.Contains(task, "passed every check") {
			t.Fatalf("the woken role's task = %q, want no %q: a skipped check ran nothing", task, "passed every check")
		}
	})
	t.Run("the wake on no skipped run and no word", func(t *testing.T) {
		rig := newWakeRig(t)
		rig.apply("settled", settlement("head1"))
		oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks)
		// The task opens with today's text of what the settlement came to, and its list names no
		// check skipped, so it says nothing a skipped check would.
		task := wakeStarts(t, rig.pool)[0].Task
		if today := strings.TrimSuffix(WakeTask(pods.WakeChecks, "head1 passed every check", StoppedByRelease), "."); !strings.HasPrefix(task, today) || strings.Contains(task, skippedRanNothing) {
			t.Fatalf("the woken role's task = %q, want it to open with today's %q and say nothing of a skipped check", task, today)
		}
	})
}

// TestANeutralSkippedRunIsNamedNeutralInTheRolesText holds the texts the roles read of a head's CI
||||||| base
// A released worker woken by a settlement whose only checks that did not pass are skipped is told
// they were skipped, each name quoted, in name order, and that a skipped check ran nothing on this
// head, and never that the head passed every check (dispatch://INFRA-4135 R1). A run is skipped by
// its conclusion or by GitHub's word: the listener as it stands sends a skipped group and no word,
// which gives runs with the skipped conclusion and no word, and a settlement whose skipped group
// the decoder could not read gives runs with the word skipped and no skipped conclusion; the CI
// message names either skipped, and the task names them skipped too. With a check failed or
// cancelled, or a failed commit status, the skipped checks follow the failed or cancelled ones,
// which stay unquoted, and come before the statuses. A skipped run the settlement names failed or
// cancelled is that and not skipped, which no listener sends, and a run it names failed or
// cancelled with its own word (failure, timed_out or cancelled) is named failed or cancelled, as
// before. A settlement with no skipped run gives the text it gave before, whatever other word
// GitHub gave each run; one with no word either wakes the worker with the task it gave before,
// word for word.
func TestTheWakeTaskNamesSkippedChecksSkipped(t *testing.T) {
	t.Parallel()
	woken := "Your issue's pod had been released while it was idle, and this wake brought it back. " +
		WorkspaceAfterRelease + " Your session is as you left it. " +
		"The wake is a CI settlement on your pull request's head: "
	checks := func(runs []record.AttemptRun, failing, cancelled []string, statuses ...record.CommitStatus) intake.PullRequestChecks {
		fact := settlement("head1", failing...)
		fact.CheckRuns, fact.Cancelled, fact.Statuses = runs, cancelled, statuses
		return fact
	}
	onlySkipped := checks([]record.AttemptRun{wordedRun("build", 1, "success"), skippedRun("envoy-go", 2), skippedRun("envoy-go-race", 3)}, nil, nil)
	const onlySkippedDetail = `head1 had no failed or cancelled check; skipped "envoy-go", "envoy-go-race": ` + skippedSaid
	for _, shape := range []struct {
		name   string
		fact   intake.PullRequestChecks
		detail string
	}{
		{"only skipped checks did not pass", onlySkipped, onlySkippedDetail},
		{"in name order", checks([]record.AttemptRun{skippedRun("envoy-smoke", 3), skippedRun("dispatch-memory", 2), wordedRun("build", 1, "success")}, nil, nil),
			`head1 had no failed or cancelled check; skipped "dispatch-memory", "envoy-smoke": ` + skippedSaid},
		{"a skipped group and no word", checks([]record.AttemptRun{{Name: "build", ID: 1}, {Name: "envoy-go", ID: 2, Conclusion: record.RunSkipped}}, nil, nil),
			`head1 had no failed or cancelled check; skipped "envoy-go": ` + skippedSaid},
		{"a skipped group the decoder could not read", checks([]record.AttemptRun{wordedRun("build", 1, "success"),
			wordedRun("envoy-go", 2, "skipped"), wordedRun("dispatch-memory", 3, "skipped")}, nil, nil),
			`head1 had no failed or cancelled check; skipped "dispatch-memory", "envoy-go": ` + skippedSaid},
		{"a failed check run", checks([]record.AttemptRun{skippedRun("envoy-go", 2), wordedRun("unit", 3, "failure")}, []string{"unit"}, nil),
			`head1 failed unit; skipped "envoy-go": ` + skippedSaid},
		{"a cancelled check run", checks([]record.AttemptRun{wordedRun("e2e", 1, "cancelled"), skippedRun("envoy-go", 2)}, nil, []string{"e2e"}),
			`head1 had e2e cancelled; skipped "envoy-go": ` + skippedSaid},
		{"a failed commit status", checks([]record.AttemptRun{wordedRun("build", 1, "success"), skippedRun("envoy-go", 2)}, nil, nil,
			status("deploy", "success", 1), status("ci", "failure", 1)),
			`head1 had no failed or cancelled check; skipped "envoy-go": ` + skippedSaid + "; failed commit status ci"},
	} {
		got := settlementDetail(shape.fact)
		if got != shape.detail {
			t.Errorf("%s: settlementDetail = %q, want %q", shape.name, got, shape.detail)
		}
		if strings.Contains(got, "passed every check") || strings.Count(got, skippedSaid) != 1 {
			t.Errorf("%s: settlementDetail = %q, want %q once and no %q", shape.name, got, skippedSaid, "passed every check")
		}
	}
	for _, today := range []struct {
		name   string
		fact   intake.PullRequestChecks
		detail string
	}{
		{"a skipped run the settlement names failed", checks([]record.AttemptRun{skippedRun("envoy-go", 2)}, []string{"envoy-go"}, nil), "head1 failed envoy-go"},
		{"a skipped run it names cancelled", checks([]record.AttemptRun{skippedRun("envoy-go", 2)}, nil, []string{"envoy-go"}), "head1 had envoy-go cancelled"},
		{"a failed run with its word failure", checks([]record.AttemptRun{wordedRun("unit", 1, "failure")}, []string{"unit"}, nil), "head1 failed unit"},
		{"a failed run with its word timed_out", checks([]record.AttemptRun{wordedRun("unit", 1, "timed_out")}, []string{"unit"}, nil), "head1 failed unit"},
		{"a cancelled run with its word cancelled", checks([]record.AttemptRun{wordedRun("e2e", 1, "cancelled")}, nil, []string{"e2e"}), "head1 had e2e cancelled"},
		{"words and no skipped run", checks([]record.AttemptRun{wordedRun("advice", 1, "neutral"), wordedRun("build", 2, "success")}, nil, nil),
			"head1 passed every check"},
		{"no skipped run and no word", settlement("head1"), "head1 passed every check"},
	} {
		if got := settlementDetail(today.fact); got != today.detail {
			t.Errorf("%s: settlementDetail = %q, want today's %q", today.name, got, today.detail)
		}
	}
	t.Run("the wake on only skipped checks", func(t *testing.T) {
		rig := newWakeRig(t)
		rig.apply("settled", onlySkipped)
		oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks, woken+onlySkippedDetail)
		if task := wakeStarts(t, rig.pool)[0].Task; strings.Contains(task, "passed every check") {
			t.Fatalf("the woken role's task = %q, want no %q: a skipped check ran nothing", task, "passed every check")
		}
	})
	t.Run("the wake on no skipped run and no word", func(t *testing.T) {
		rig := newWakeRig(t)
		rig.apply("settled", settlement("head1"))
		oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks)
		want := woken + "head1 passed every check. Read the checks before you decide anything."
		if task := wakeStarts(t, rig.pool)[0].Task; task != want {
			t.Fatalf("the woken role's task = %q, want today's %q", task, want)
		}
	})
}

// TestANeutralSkippedRunIsNamedNeutralInTheRolesText holds the texts the roles read of a head's CI
=======
// TestANeutralSkippedRunIsNamedNeutralInTheRolesText holds the CI message the roles read of a head
>>>>>>> theirs
// to naming a neutral run neutral: the listener groups a run GitHub concluded neutral skipped, by
// the one table of conclusion classes, so the decoder gives it the conclusion skipped beside its
// word neutral. The run ran, so the message names it by its word and says nothing of it that it ran
// nothing. The decision is unchanged: a skipped run decides as a succeeded one
// (TestASkippedRunDecidesAsASucceededOne).
func TestANeutralSkippedRunIsNamedNeutralInTheRolesText(t *testing.T) {
	t.Parallel()
	build := wordedRun("build", 1, "success")
	build.Conclusion = record.RunSucceeded // the fence stamps the stored run before the text reads it
	line := settledChecks(record.PullRequest{CheckedHead: "head1", CheckRuns: []record.AttemptRun{build, neutralRun("advice", 2)}})
	if want := `CI settled at head1: "advice" neutral, "build" success`; line != want {
		t.Errorf("settledChecks = %q, want %q: the run is named by its word and the line says nothing of skipped checks", line, want)
	}
}
