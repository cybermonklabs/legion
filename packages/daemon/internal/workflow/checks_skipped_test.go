package workflow

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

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

// concluded is check with conclusion, as a text names a check that did not pass: GitHub's word
// for its run, or the daemon's conclusion where the run carries none.
func concluded(check, conclusion string) texts.CheckConclusion {
	return texts.CheckConclusion{Check: check, Conclusion: conclusion}
}

// neutralRun is a check run GitHub concluded neutral as intake's decoder reads it from a settlement
// of a listener that groups it by the one table of conclusion classes: its skipped group names it,
// so it has the conclusion skipped, and its check_runs entry carries the word neutral.
func neutralRun(name string, id int64) record.AttemptRun {
	return record.AttemptRun{Name: name, ID: id, Conclusion: record.RunSkipped, GitHubConclusion: "neutral"}
}

// The suites a pull request holds back for the merge queue skip on its head, and the CI message
// names each of them in its list of skipped checks (skipped), never among the checks that passed.
// It counts the checks that passed - build and lint, which GitHub concluded success - and names
// advice, which it concluded neutral, in its own list: a neutral run ran and proved nothing, but
// did not merely skip (dispatch://INFRA-4135 R1, and its plan's forward-merge rule for
// dispatch://INFRA-3686's records). The seven are the ones GitHub concluded skipped at the head
// of a pull request of this repository (`gh api --paginate
// "repos/cybermonklabs/legion/commits/<head>/check-runs?filter=latest&per_page=100"`). The
// settlement is the one the decoder reads from the listener's: the seven in its skipped group,
// and each run with its word.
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
	assertRoleMessages(t, pool, "LEGION-208", tell(t, nil, settledCI{passed: 2, neutral: []string{"advice"},
		skipped: []string{"dispatch-memory", "envoy-go", "envoy-go-docs-finalizers", "envoy-go-race",
			"envoy-go-race-api", "envoy-go-race-docs", "envoy-smoke"}}))
}

// A draft pull request's CI runs almost nothing: at cybermonklabs/legion#4180's head 061ca442
// GitHub's 52 check runs are 46 skipped, 2 failure and 4 success (`gh api --paginate
// "repos/cybermonklabs/legion/commits/061ca442/check-runs?filter=latest&per_page=100"`), and the
// message the daemon sent for that head named the skipped ones succeeded. The CI message names
// the 46 skipped in name order in its list of skipped checks, names CodeQL and ci-ok as not passed
// by GitHub's word, failure, and counts the four Analyze jobs as passed; no check is named
// succeeded.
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
	var runs []record.AttemptRun
	for _, name := range skipped {
		runs = append(runs, skippedRun(name, int64(len(runs)+1)))
	}
	for _, group := range []struct {
		names []string
		word  string
	}{{failed, "failure"}, {succeeded, "success"}} {
		for _, name := range group.names {
			runs = append(runs, wordedRun(name, int64(len(runs)+1), group.word))
		}
	}
	pool := migratedPool(t)
	seedSettlingRound(t, pool)
	applyRefusingNothing(t, pool, mergingEngine(), settledRunsAt("head", 1, runs, failed...))

	assertRoleMessages(t, pool, "LEGION-208", tell(t, nil, settledCI{passed: 4,
		notPassed: []texts.CheckConclusion{concluded("CodeQL", "failure"), concluded("ci-ok", "failure")},
		skipped:   slices.Sorted(slices.Values(skipped))}))
	message := CISettledMessage("LEGION-208", recordedPR(t, pool, "LEGION-208"), phase.Testing)
	if len(message.Skipped) != 46 || len(message.NotPassed) != 2 || message.Passed != 4 {
		t.Errorf("the CI message names %d skipped and %d not passed and counts %d passed, want 46, 2 and 4: %+v",
			len(message.Skipped), len(message.NotPassed), message.Passed, message)
	}
	for _, check := range message.NotPassed {
		if check.Conclusion == string(record.RunSucceeded) || slices.Contains(skipped, check.Check) {
			t.Errorf("the CI message names %+v as not passed, want no check succeeded and no skipped one there", check)
		}
	}
}

// A listener of an earlier release sends neither a skipped group nor a word, and its settlement
// decodes to runs with neither (intake's
// TestDecodeChecksReadsASettlementWithNoSkippedGroupOrConclusionWordAsToday): the CI message is
// the record it was before the daemon read either, each check named by the daemon's conclusion,
// and it names no check skipped.
func TestASettlementWithNoSkippedGroupOrConclusionWordTellsTodaysLine(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedSettlingRound(t, pool)
	applyRefusingNothing(t, pool, mergingEngine(),
		settledRunsAt("head", 1, []record.AttemptRun{{Name: "build", ID: 1}, {Name: "unit", ID: 2}}, "unit"))
	assertRoleMessages(t, pool, "LEGION-208", tell(t, nil, settledCI{passed: 1, notPassed: []texts.CheckConclusion{failed("unit")}}))
}

// The listener as it stands before it carries a word sends the skipped group and no word: the CI
// message names the check the group names skipped and every other one by its group
// (dispatch://INFRA-4135 R1, a listener that sends no conclusion word).
func TestASettlementWithASkippedGroupAndNoWordNamesThoseSkipped(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedSettlingRound(t, pool)
	applyRefusingNothing(t, pool, mergingEngine(), settledRunsAt("head", 1, []record.AttemptRun{
		{Name: "build", ID: 1}, {Name: "envoy-go", ID: 2, Conclusion: record.RunSkipped}, {Name: "unit", ID: 3}}, "unit"))
	assertRoleMessages(t, pool, "LEGION-208", tell(t, nil,
		settledCI{passed: 1, notPassed: []texts.CheckConclusion{failed("unit")}, skipped: []string{"envoy-go"}}))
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
				seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
					Phase: tc.from, Generation: 1, Status: tc.status, Rank: "U"})
				seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
					Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head"})
				seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim"})
				if role := RoleFor(tc.from); role != "" && role != claim.RoleImplementer {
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
			assertRoleMessages(t, pool, "LEGION-208", statusesTold(t, tc.roles, tc.from,
				settledCI{passed: 1, skipped: []string{"dispatch-memory", "envoy-go"}}))
		})
	}
}

// A settlement that changes only what a run is - the same run ids at a newer generation, envoy-go
// reported first with no skipped group and no word and then in the skipped group with the word
// skipped - is a new judgement of the head (classify.JudgementChanged compares runs whole): it is
// recorded, the roles are told the new record, and it moves nothing.
func TestASettlementThatOnlyNamesARunSkippedIsToldAndMovesNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedSettlingRound(t, pool)
	engine := mergingEngine()
	applyRefusingNothing(t, pool, engine, settledRunsAt("head", 1, []record.AttemptRun{{Name: "build", ID: 1}, {Name: "envoy-go", ID: 2}}))
	messages := tell(t, nil, settledCI{passed: 2})
	assertRoleMessages(t, pool, "LEGION-208", messages)

	applyRefusingNothing(t, pool, engine, settledRunsAt("head", 2, []record.AttemptRun{{Name: "build", ID: 1}, skippedRun("envoy-go", 2)}))
	assertRoleMessages(t, pool, "LEGION-208", tell(t, messages, settledCI{passed: 1, skipped: []string{"envoy-go"}}))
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
// after (a), one that changes a conclusion, naming every check that did not pass and every skipped
// one, the skipped ones of (a) included, and counting those that passed; (e) one that adds a new
// run concluded success, one that adds a new run concluded failure, and one that adds a new run
// concluded success beside the three skipped runs of (a); (f) a head's first settlement with
// skipped runs among its checks, of a head that never settled and of a head a push left after a
// settlement of the head before it was told; and one that changes a commit
// status beside new skipped runs. What a newer run of a told check by each word tells, alone or
// beside skipped runs, TestEachChangeOfACheckBesideSkippedRunsTellsAndWakesAsR6Says holds.
//
// Negative control: with a rule that turns away a settlement with any changed run of a check not
// named skipped, (h) is told; with a rule that also lets a run of a check new to the head stand
// beside skipped runs when it is not skipped, (e)'s new run beside the skipped runs is told
// nobody.
func TestASettlementThatOnlyAddsSkippedChecksTellsNobody(t *testing.T) {
	t.Parallel()
	// lanes is the three skipped runs of lanesSkipped as a CI message names them, in name order.
	lanes := slices.Sorted(slices.Values([]string{"approval", laneHold, laneLead}))
	first := []record.AttemptRun{wordedRun("build", 1, "success"), wordedRun("unit", 2, "success")}
	firstSaid := settledCI{passed: 2}
	// titled is first with a pr-title run of id concluded success, as each title or body edit runs
	// it again: a newer run that keeps its word.
	titled := func(id int64) []record.AttemptRun {
		return append(slices.Clone(first), wordedRun("pr-title", id, "success"))
	}
	titledSaid := settledCI{passed: 3}
	// toldAs is a pool whose LEGION-208 settled once at head, with runs, and was told so, as said,
	// with the engine that applied it and the role messages that settlement queued.
	toldAs := func(t *testing.T, runs []record.AttemptRun, said settledCI) (*pgxpool.Pool, *Engine, []roleTold) {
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
	toldOnce := func(t *testing.T) (*pgxpool.Pool, *Engine, []roleTold) {
		t.Helper()
		return toldAs(t, first, firstSaid)
	}
	// skippedOnce is toldOnce with (a) applied after it: a settlement of head, at generation 2, that
	// adds beside first the three skipped runs of a review's Large PR lanes run, ids 3 to 5, and
	// queues no role message.
	skippedOnce := func(t *testing.T) (*pgxpool.Pool, *Engine, []roleTold) {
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
		assertRoleMessages(t, pool, "LEGION-208", tell(t, messages, settledCI{passed: 1,
			notPassed: []texts.CheckConclusion{concluded("unit", "failure")}, skipped: lanes}))
	})

	for _, tc := range []struct {
		name string
		runs []record.AttemptRun
		// failing names the runs the settlement names failed.
		failing []string
		said    settledCI
	}{
		{"(b) a new skipped run beside a told run's new conclusion is told",
			append([]record.AttemptRun{wordedRun("build", 1, "success"), wordedRun("unit", 6, "failure")}, skippedRun(laneLead, 3)), []string{"unit"},
			settledCI{passed: 1, notPassed: []texts.CheckConclusion{concluded("unit", "failure")}, skipped: []string{laneLead}}},
		{"(c) a skipped run that replaces a told run of another conclusion is told",
			[]record.AttemptRun{skippedRun("build", 6), wordedRun("unit", 2, "success")}, nil,
			settledCI{passed: 1, skipped: []string{"build"}}},
		{"(e) a new run concluded success is told",
			append(slices.Clone(first), wordedRun("lint", 3, "success")), nil,
			settledCI{passed: 3}},
		{"(e) a new run concluded failure is told",
			append(slices.Clone(first), wordedRun("lint", 3, "failure")), []string{"lint"},
			settledCI{passed: 2, notPassed: []texts.CheckConclusion{concluded("lint", "failure")}}},
		{"(e) a new run concluded success beside new skipped runs is told",
			append(append(slices.Clone(first), wordedRun("lint", 3, "success")), lanesSkipped(4)...), nil,
			settledCI{passed: 3, skipped: lanes}},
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
		assertRoleMessages(t, pool, "LEGION-208", tell(t, nil, settledCI{skipped: lanes}))
	})

	t.Run("(f) the first settlement of the head a push left is told, whatever the head before said", func(t *testing.T) {
		t.Parallel()
		pool, engine, messages := toldOnce(t)
		applyRefusingNothing(t, pool, engine, syncedTo("next"), settledRunsAt("next", 1,
			append([]record.AttemptRun{wordedRun("build", 11, "success"), wordedRun("unit", 12, "success")}, lanesSkipped(13)...)))
		assertRoleMessages(t, pool, "LEGION-208", tell(t, messages, settledCI{head: "next", passed: 2, skipped: lanes}))
	})

	t.Run("a changed commit status beside new skipped runs is told", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		seedSettlingRound(t, pool)
		engine := mergingEngine()
		applyRefusingNothing(t, pool, engine, naming(settledRunsAt("head", 1, first), status("deploy", "success", 1)))
		messages := tell(t, nil, settledCI{passed: 2, passedStatuses: 1})
		assertRoleMessages(t, pool, "LEGION-208", messages)
		applyRefusingNothing(t, pool, engine,
			naming(settledRunsAt("head", 2, append(slices.Clone(first), lanesSkipped(3)...)), status("deploy", "failure", 2)))
		assertRoleMessages(t, pool, "LEGION-208", tell(t, messages, settledCI{passed: 2, skipped: lanes,
			statuses: []texts.StatusState{red("deploy", "failure")}}))
	})
}

// The notice of a head GitHub will not merge, and the reviewer's message of it, name each check
// run GitHub skipped on the head in their list of skipped checks, and count the head's check runs
// that passed without it, apart from its commit statuses that passed: a required check GitHub
// skipped there never ran, and the architect or the reviewer reading it must not take it for a
// pass (dispatch://INFRA-4135 R1). The head is `behind`, a state the round does not end on.
func TestTheStuckNoticeNamesASkippedCheckSkipped(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedMergeStateRound(t, pool, record.MergeStateBehind)
	apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
	apply("settled", naming(settledRunsAt(headOne, 1, []record.AttemptRun{
		wordedRun("unit tests", 2, "success"), skippedRun("envoy-go", 3), neutralRun("advice", 4)}),
		status("deploy", "success", 1)))
	apply("approve", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headOne,
		HeadSHA: headOne, Author: testReviewApp, Body: reviewBody("ship it", headOne)})
	told := reviewStuckNotices(t, pool)
	if len(told) != 1 || told[0].Head != headOne || told[0].MergeState != string(record.MergeStateBehind) || !slices.Equal(told[0].Skipped, []string{"envoy-go"}) ||
		len(told[0].NotPassed) != 0 || len(told[0].NotPassedStatuses) != 0 || told[0].Passed == nil || *told[0].Passed != 1 ||
		told[0].PassedStatuses != 1 || !slices.Equal(told[0].Neutral, []string{"advice"}) {
		t.Fatalf("review-stuck notices %+v, want one of the behind head %s naming envoy-go skipped, advice neutral, nothing not passed, 1 check and 1 status passed", told, headOne)
	}
	message, found := stuckApprovedRound(t, pool)
	if !found || !slices.Equal(message.Skipped, []string{"envoy-go"}) || len(message.NotPassed) != 0 || len(message.NotPassedStatuses) != 0 ||
		message.Passed != 1 || message.PassedStatuses != 1 || !slices.Equal(message.Neutral, []string{"advice"}) {
		t.Fatalf("the reviewer's approved-round-stuck message %+v (found %t), want envoy-go skipped, advice neutral, nothing not passed, 1 check and 1 status passed", message, found)
	}
}

// A released worker woken by a settlement whose only checks that did not pass are skipped is told
// they were skipped, in name order, in the task's list of skipped checks, and never counts them
// among the checks that passed (dispatch://INFRA-4135 R1). A run is skipped by its conclusion or
// by GitHub's word: the listener as it stands sends a skipped group and no word, which gives runs
// with the skipped conclusion and no word, and a settlement whose skipped group the decoder could
// not read gives runs with the word skipped and no skipped conclusion; the CI message names either
// skipped, and the task names them skipped too. A failed or cancelled check is named with GitHub's
// word for its run, as the CI message names it, beside the skipped checks and the failed
// statuses. A skipped run the settlement names failed or cancelled is that and not skipped, which
// no listener sends. A settlement with no skipped run counts every check GitHub concluded success
// and names a neutral one apart (TestANeutralSkippedRunIsNamedNeutralInTheRolesText); one with no
// word either wakes the worker with the record it gave before.
func TestTheWakeTaskNamesSkippedChecksSkipped(t *testing.T) {
	t.Parallel()
	checks := func(runs []record.AttemptRun, failing, cancelled []string, statuses ...record.CommitStatus) intake.PullRequestChecks {
		fact := settlement("head1", failing...)
		fact.CheckRuns, fact.Cancelled, fact.Statuses = runs, cancelled, statuses
		return fact
	}
	onlySkipped := checks([]record.AttemptRun{wordedRun("build", 1, "success"), skippedRun("envoy-go", 2), skippedRun("envoy-go-race", 3)}, nil, nil)
	for _, shape := range []struct {
		name      string
		fact      intake.PullRequestChecks
		notPassed []texts.CheckConclusion
		skipped   []string
		statuses  []texts.StatusState
		passed    int
	}{
		{"only skipped checks did not pass", onlySkipped, nil, []string{"envoy-go", "envoy-go-race"}, nil, 1},
		{"in name order", checks([]record.AttemptRun{skippedRun("envoy-smoke", 3), skippedRun("dispatch-memory", 2), wordedRun("build", 1, "success")}, nil, nil),
			nil, []string{"dispatch-memory", "envoy-smoke"}, nil, 1},
		{"a skipped group and no word", checks([]record.AttemptRun{{Name: "build", ID: 1}, {Name: "envoy-go", ID: 2, Conclusion: record.RunSkipped}}, nil, nil),
			nil, []string{"envoy-go"}, nil, 1},
		{"a skipped group the decoder could not read", checks([]record.AttemptRun{wordedRun("build", 1, "success"),
			wordedRun("envoy-go", 2, "skipped"), wordedRun("dispatch-memory", 3, "skipped")}, nil, nil),
			nil, []string{"dispatch-memory", "envoy-go"}, nil, 1},
		{"a failed check run", checks([]record.AttemptRun{skippedRun("envoy-go", 2), wordedRun("unit", 3, "failure")}, []string{"unit"}, nil),
			[]texts.CheckConclusion{concluded("unit", "failure")}, []string{"envoy-go"}, nil, 0},
		{"a cancelled check run", checks([]record.AttemptRun{wordedRun("e2e", 1, "cancelled"), skippedRun("envoy-go", 2)}, nil, []string{"e2e"}),
			[]texts.CheckConclusion{concluded("e2e", "cancelled")}, []string{"envoy-go"}, nil, 0},
		{"a failed commit status", checks([]record.AttemptRun{wordedRun("build", 1, "success"), skippedRun("envoy-go", 2)}, nil, nil,
			status("deploy", "success", 1), status("ci", "failure", 1)),
			nil, []string{"envoy-go"}, []texts.StatusState{red("ci", "failure")}, 1},
		{"a skipped run the settlement names failed", checks([]record.AttemptRun{skippedRun("envoy-go", 2)}, []string{"envoy-go"}, nil),
			[]texts.CheckConclusion{failed("envoy-go")}, nil, nil, 0},
		{"a skipped run it names cancelled", checks([]record.AttemptRun{skippedRun("envoy-go", 2)}, nil, []string{"envoy-go"}),
			[]texts.CheckConclusion{concluded("envoy-go", string(record.RunCancelled))}, nil, nil, 0},
		{"a failed run with its word failure", checks([]record.AttemptRun{wordedRun("unit", 1, "failure")}, []string{"unit"}, nil),
			[]texts.CheckConclusion{concluded("unit", "failure")}, nil, nil, 0},
		{"a failed run with its word timed_out", checks([]record.AttemptRun{wordedRun("unit", 1, "timed_out")}, []string{"unit"}, nil),
			[]texts.CheckConclusion{concluded("unit", "timed_out")}, nil, nil, 0},
		{"a cancelled run with its word cancelled", checks([]record.AttemptRun{wordedRun("e2e", 1, "cancelled")}, nil, []string{"e2e"}),
			[]texts.CheckConclusion{concluded("e2e", "cancelled")}, nil, nil, 0},
		{"words and no skipped run", checks([]record.AttemptRun{wordedRun("advice", 1, "neutral"), wordedRun("build", 2, "success")}, nil, nil),
			nil, nil, nil, 1},
		{"no skipped run and no word", settlement("head1"), nil, nil, nil, 1},
	} {
		got := SettlementWake("LEGION-208", phase.Implementing, "sjawhar/legion", shape.fact)
		if !reflect.DeepEqual(got.NotPassed, shape.notPassed) || !reflect.DeepEqual(got.Skipped, shape.skipped) ||
			!reflect.DeepEqual(got.NotPassedStatuses, shape.statuses) || got.Passed == nil || *got.Passed != shape.passed {
			t.Errorf("%s: the settlement's wake = %+v, want the checks %+v not passed, %v skipped, the statuses %+v not passed and %d passed",
				shape.name, got, shape.notPassed, shape.skipped, shape.statuses, shape.passed)
		}
	}
	for _, wake := range []struct {
		name string
		fact intake.PullRequestChecks
		// line is the line of the woken role's task that names its skipped checks, "" for none.
		line string
	}{
		{"the wake on only skipped checks", onlySkipped, "skipped[2]: envoy-go,envoy-go-race"},
		{"the wake on no skipped run and no word", settlement("head1"), ""},
	} {
		t.Run(wake.name, func(t *testing.T) {
			rig := newWakeRig(t)
			rig.apply("settled", wake.fact)
			want := SettlementWake("LEGION-208", phase.Implementing, "sjawhar/legion", wake.fact)
			// The wake brings back a session an idle release stopped (newWakeRig), which its task names.
			want.StoppedBy = StoppedByRelease.word()
			oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks, taskText(want), "passed: 1")
			task := wakeStarts(t, rig.pool)[0].Task
			if named := strings.Contains(task, "skipped"); wake.line == "" && named || wake.line != "" && !strings.Contains(task, wake.line) {
				t.Fatalf("the woken role's task = %q, want its skipped checks named as %q", task, wake.line)
			}
		})
	}
}

// A run GitHub concluded neutral ran and proved nothing, but did not merely skip: the wake, the CI
// message and the settlement name it neutral, in name order, never among the checks that passed or
// the skipped ones, and a record naming no skipped check carries no ran-nothing marker for it.
func TestANeutralSkippedRunIsNamedNeutralInTheRolesText(t *testing.T) {
	t.Parallel()
	checks := func(runs ...record.AttemptRun) intake.PullRequestChecks {
		fact := settlement("head1")
		fact.CheckRuns = runs
		return fact
	}
	for _, tc := range []struct {
		name    string
		fact    intake.PullRequestChecks
		passed  int
		neutral []string
		skipped []string
		marker  string
	}{
		{name: "only a neutral run", fact: checks(neutralRun("advice", 1)), neutral: []string{"advice"}},
		{name: "a neutral run beside a passed one", fact: checks(wordedRun("build", 1, "success"), neutralRun("advice", 2)),
			passed: 1, neutral: []string{"advice"}},
		{name: "a neutral word with no skipped group", fact: checks(wordedRun("advice", 1, "neutral"), wordedRun("build", 2, "success")),
			passed: 1, neutral: []string{"advice"}},
		{name: "neutral runs in name order", fact: checks(neutralRun("zz-advice", 3), neutralRun("advice", 2), wordedRun("build", 1, "success")),
			passed: 1, neutral: []string{"advice", "zz-advice"}},
		{name: "a neutral run beside a skipped one", fact: checks(skippedRun("envoy-go", 1), neutralRun("advice", 2)),
			neutral: []string{"advice"}, skipped: []string{"envoy-go"}, marker: texts.RanNothing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wake := SettlementWake("LEGION-208", phase.Implementing, "sjawhar/legion", tc.fact)
			if wake.Passed == nil || *wake.Passed != tc.passed || !slices.Equal(wake.Neutral, tc.neutral) || !slices.Equal(wake.Skipped, tc.skipped) ||
				wake.EachSkippedCheck != tc.marker || len(wake.NotPassed) != 0 {
				t.Fatalf("the wake = %+v, want %d passed, neutral %v, skipped %v with marker %q and no failed or cancelled run",
					wake, tc.passed, tc.neutral, tc.skipped, tc.marker)
			}
			pr := record.PullRequest{Repo: "sjawhar/legion", Number: 42, HeadSHA: "head1", CheckedHead: "head1", CheckRuns: tc.fact.CheckRuns}
			told := CISettledMessage("LEGION-208", pr, phase.Implementing)
			if told.Passed != tc.passed || !slices.Equal(told.Neutral, tc.neutral) || !slices.Equal(told.Skipped, tc.skipped) ||
				told.EachSkippedCheck != tc.marker || len(told.NotPassed) != 0 {
				t.Fatalf("the CI message = %+v, want %d passed, neutral %v, skipped %v with marker %q and no failed or cancelled run",
					told, tc.passed, tc.neutral, tc.skipped, tc.marker)
			}
			if shown := settledChecks(pr).shown; shown["advice"] != "neutral" {
				t.Fatalf("the settlement names advice %q, want neutral, not skipped", shown["advice"])
			}
		})
	}
}
