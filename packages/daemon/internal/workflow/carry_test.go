package workflow

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

// testerPassAt is LEGION-208's tester row as its pass at commit leaves it.
func testerPassAt(commit string) record.PhaseRow {
	return record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: "test-claim", HandoffCommit: commit,
		HandoffRecord: "test-1", HandoffVersion: 1, Summary: "tested"}
}

// reviewedRow is LEGION-208's reviewer row as the reviewer's approve of headOne left it when it
// ended the round under reviewClaim.
func reviewedRow() record.PhaseRow {
	return record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, HandoffCommit: headOne,
		HandoffRecord: "review-1", HandoffVersion: 1, Summary: "reviewed", CompletedAt: time.Date(2026, 9, 22, 23, 0, 0, 0, time.UTC),
		Decision: &record.ReviewDecision{State: "approved", Body: "reviewed", Head: headOne}}
}

// seedPastReview seeds LEGION-208 standing in at past its review: the tester passed headOne, the
// reviewer's approve of headOne ended the round, and a push since moved pull request #42 to
// headTwo. The step records name each review step's agent: the reviewer's step, passed, under
// reviewClaim, and the owner's acceptance under architectClaim, passed past accepting with its
// sign-off's approve of headOne recorded, and running in accepting.
func seedPastReview(t *testing.T, at phase.Phase, status string) *pgxpool.Pool {
	t.Helper()
	pool := seedPastReviewUnrecorded(t, at, status)
	seedStepAgent(t, pool, reviewerStep, reviewClaim, true)
	accepted := at != phase.Accepting
	seedStepAgent(t, pool, acceptanceStep, architectClaim, accepted)
	if accepted {
		seedRecord(t, pool, func(tx pgx.Tx) error {
			_, err := store.RecordVerdictTx(t.Context(), tx, store.Verdict{Repository: ghrepo.MustParse("sjawhar/legion"), Number: 42, Head: headOne,
				Issue: "LEGION-208", Task: defaultTask, Step: acceptanceStep, Verdict: store.VerdictApprove, Session: string(architectClaim),
				RecordedAt: time.Date(2026, 9, 22, 23, 30, 0, 0, time.UTC)})
			return err
		})
	}
	return pool
}

// seedPastReviewUnrecorded is seedPastReview with no step record of either review step: the
// record of a review that ran under the release before the daemon recorded each step's start.
func seedPastReviewUnrecorded(t *testing.T, at phase.Phase, status string) *pgxpool.Pool {
	t.Helper()
	pool := migratedPool(t)
	standsIn(t, pool, at, status)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", Base: "main", HeadSHA: headTwo, Failing: []string{}})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim"})
	seedPhase(t, pool, testerPassAt(headOne))
	seedPhase(t, pool, reviewedRow())
	seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
	return pool
}

// pastReviewVerdict is the recorded reviewer's verdict past review at commit, as the review-verdict
// route queues it (api's reviewVerdict).
func pastReviewVerdict(verdict, commit string) intake.ReviewVerdict {
	return intake.ReviewVerdict{Issue: "LEGION-208", Claim: reviewClaim, Verdict: verdict, Commit: commit, Summary: "read the push"}
}

// ownerVerdict is the owner's verdict past review at commit, from the architect that ran its
// acceptance, as the review-verdict route queues it.
func ownerVerdict(verdict, commit string) intake.ReviewVerdict {
	return intake.ReviewVerdict{Issue: "LEGION-208", Claim: architectClaim, Verdict: verdict, Commit: commit, Summary: "read the push as the owner"}
}

// writingEngine is testEngine with a writer of legion-verdict that keeps the head of each write the
// engine asks for (Config.WriteVerdict), once the fact's transaction commits.
func writingEngine(asked *[]string) *Engine {
	engine := testEngine(config.DesignGateRootIssues, nil)
	engine.cfg.WriteVerdict = func(_, _ string, _ int, head string) { *asked = append(*asked, head) }
	return engine
}

// A reviewer whose step started before the daemon recorded each step's start is still at work
// when the release that takes a review step's verdict from its step record deploys, so its step
// has no record. Where no start recorded the agent of the reviewer's step, the issue's reviewer
// claim, the claim that step's role runs under, is that step's agent: its verdict past review is
// taken and recorded as that step's, and any other claim's is still refused.
func TestAReviewerStepNoStartRecordedTakesTheReviewersClaim(t *testing.T) {
	t.Parallel()
	pool := seedPastReviewUnrecorded(t, phase.Retro, "retro")
	var asked []string
	engine := writingEngine(&asked)
	refusedFact := pastReviewVerdict("approve", headTwo)
	refusedFact.Claim = "legion-legion-legion-208-implementer"
	if result := applyFacts(t, pool, engine)("implementer", refusedFact); refusalCode(result) != "VERDICT_CALLER_FORBIDDEN" {
		t.Fatalf("the implementer's verdict = %+v, want VERDICT_CALLER_FORBIDDEN", result.Refusal)
	}
	applyRefusingNothing(t, pool, engine, pastReviewVerdict("approve", headTwo))
	given, found := stepVerdictOf(t, pool, headTwo, reviewerStep)
	if !found || given.Verdict != store.VerdictApprove || given.Session != string(reviewClaim) {
		t.Fatalf("the verdict of the reviewer's step at %s = %+v (found %t), want the reviewer's approve under %s", headTwo, given, found, reviewClaim)
	}
	if !slices.Equal(asked, []string{headTwo}) {
		t.Fatalf("the engine asked for writes on %v, want one on %s", asked, headTwo)
	}
}

// An acceptance whose start recorded no agent - a run opened where the daemon knew no owner of the
// issue, as a record moved into accepting can leave one - is still taken from its owner: the
// owner's sign_off is judged by the owner rule (ArchitectRequest), not by the step's record, so the
// architect that owns the issue signs it off and it moves to retro.
func TestAnAcceptanceNoStartRecordedTakesItsOwnersSignOff(t *testing.T) {
	t.Parallel()
	pool := seedPastReviewUnrecorded(t, phase.Accepting, "needs_review")
	seedStepAgent(t, pool, acceptanceStep, "", false)
	engine := testEngine(config.DesignGateRootIssues, nil)
	applyRefusingNothing(t, pool, engine, rootsSignOff(t, pool, engine, "LEGION-208"))
	if got := issuePhase(t, pool); got != phase.Retro {
		t.Fatalf("after the owner's sign-off the issue is in %s, want retro", got)
	}
}

// The review-verdict route queues one intake.ReviewVerdict (api's reviewVerdict), and Engine.Apply
// applies it: the verdict of the reviewer's step at the call's head, and the write of
// legion-verdict asked at that head on the fact's commit. Without its case in Engine.apply's
// switch, the fact falls to the default, which records nothing.
func TestReviewVerdictFactIsRouted(t *testing.T) {
	t.Parallel()
	pool := seedPastReview(t, phase.Retro, "retro")
	var asked []string
	applyRefusingNothing(t, pool, writingEngine(&asked), pastReviewVerdict("approve", headTwo))
	given, found := stepVerdictOf(t, pool, headTwo, reviewerStep)
	if !found || given.Verdict != store.VerdictApprove || given.Task != defaultTask || given.Session != string(reviewClaim) {
		t.Fatalf("the verdict of the reviewer's step at %s = %+v (found %t), want the reviewer's approve", headTwo, given, found)
	}
	if !slices.Equal(asked, []string{headTwo}) {
		t.Fatalf("the engine asked for writes on %v, want one on %s", asked, headTwo)
	}
}

// The clear of a generation deletes the step verdicts of each issue it covers, so the verdict of
// the head an open pull request stands at may have changed, and the clear asks, on its commit, for
// the write of legion-verdict there (askVerdictWrite), the clear of one issue and of a tree alike:
// a success the last run's approves wrote turns to failure without waiting for the next fact. A
// pull request that is not open merges nothing, and the clear asks for no write on it.
func TestAClearOfAGenerationAsksForTheWriteAtItsOpenPullRequestsHead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		clear func(ctx context.Context, tx pgx.Tx, engine *Engine) error
	}{
		{name: "the clear of one issue", clear: func(ctx context.Context, tx pgx.Tx, engine *Engine) error {
			issue, err := engine.store.Issue(ctx, tx, "LEGION-208")
			if err != nil {
				return err
			}
			return engine.ClearGeneration(ctx, tx, *issue, engine.now())
		}},
		{name: "the clear of a tree", clear: func(ctx context.Context, tx pgx.Tx, engine *Engine) error {
			return engine.ClearTreeGeneration(ctx, tx, "LEGION-208", engine.now())
		}},
	} {
		for _, open := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, the pull request open %t", tc.name, open), func(t *testing.T) {
				t.Parallel()
				pool := seedPastReview(t, phase.Retro, "retro")
				if !open {
					seedPR(t, pool, record.PullRequest{State: record.PullRequestClosed, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42,
						Branch: "legion/LEGION-208", Base: "main", HeadSHA: headTwo, Failing: []string{}})
				}
				var asked []string
				engine := writingEngine(&asked)
				factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error { return tc.clear(ctx, tx, engine) })
				if given, found := stepVerdictOf(t, pool, headOne, acceptanceStep); found {
					t.Fatalf("after the clear the store holds the owner's verdict %+v, want none", given)
				}
				want := []string{headTwo}
				if !open {
					want = nil
				}
				if !slices.Equal(asked, want) {
					t.Fatalf("the clear asked for writes on %v, want %v", asked, want)
				}
			})
		}
	}
}

// handoffFields is what of a phase row a completion writes and a verdict past review does not.
func handoffFields(row record.PhaseRow) []any {
	return []any{row.Claim, row.HandoffCommit, row.HandoffRecord, row.HandoffVersion, row.Summary, row.CompletedAt.UTC()}
}

// Past review, the verdict of the agent of a review step of the task that has passed,
// at the current head, is that step's verdict there, and it writes no handoff, leaves the round's
// decision as the reviewer's completion left it and moves no phase. Each asks for the write of
// legion-verdict at that head in its own pass. In accepting the owner's acceptance is the step that
// runs, which review_verdict refuses, so the owner's verdict is sent here in retro and merging.
func TestAReviewVerdictPastReviewMovesNoPhase(t *testing.T) {
	t.Parallel()
	for _, stand := range []struct {
		at     phase.Phase
		status string
	}{{phase.Accepting, "needs_review"}, {phase.Retro, "retro"}, {phase.Merging, "retro"}} {
		for _, tc := range []struct {
			name string
			fact intake.ReviewVerdict
			step int
			by   claim.Token
		}{
			{name: "the reviewer's approve", fact: pastReviewVerdict("approve", headTwo), step: reviewerStep, by: reviewClaim},
			{name: "the reviewer's changes", fact: pastReviewVerdict("changes", headTwo), step: reviewerStep, by: reviewClaim},
			{name: "the owner's approve", fact: ownerVerdict("approve", headTwo), step: acceptanceStep, by: architectClaim},
			{name: "the owner's changes", fact: ownerVerdict("changes", headTwo), step: acceptanceStep, by: architectClaim},
		} {
			if stand.at == phase.Accepting && tc.by == architectClaim {
				continue
			}
			t.Run(string(stand.at)+", "+tc.name, func(t *testing.T) {
				pool := seedPastReview(t, stand.at, stand.status)
				var asked []string
				applyRefusingNothing(t, pool, writingEngine(&asked), tc.fact)
				if state, head := storedDecision(t, pool); state != "approved" || head != headOne {
					t.Fatalf("the round's decision = %q at %q, want the completion's approve at %s as it stood", state, head, headOne)
				}
				if got, want := handoffFields(reviewerRow(t, pool)), handoffFields(reviewedRow()); !slices.Equal(got, want) {
					t.Fatalf("the reviewer's handoff = %v, want it as its completion left it, %v: the verdict writes no handoff", got, want)
				}
				if given, found := stepVerdictOf(t, pool, headTwo, tc.step); !found || string(given.Verdict) != tc.fact.Verdict || given.Session != string(tc.by) {
					t.Fatalf("the verdict of step %d at %s = %+v (found %t), want %s's %s", tc.step, headTwo, given, found, tc.by, tc.fact.Verdict)
				}
				if !slices.Equal(asked, []string{headTwo}) {
					t.Fatalf("the engine asked for writes on %v, want one on %s", asked, headTwo)
				}
				if got := issuePhase(t, pool); got != stand.at {
					t.Fatalf("after the verdict the issue is in %s, want %s: a verdict past review moves no phase", got, stand.at)
				}
			})
		}
	}
}

// The route reads the record before the fact's transaction, and takes the call's caller, its
// issue's place and its head only here, under the fact's lock: a claim the record names the agent
// of no review step the issue has reached, an issue not past its review, and a head the pull
// request has moved off are refused, and a lingering tree records nothing. Each refusal records
// nothing and asks for no write.
func TestAReviewVerdictTheRecordNoLongerTakesIsRefused(t *testing.T) {
	t.Parallel()
	withClaim := func(fact intake.ReviewVerdict, by claim.Token) intake.ReviewVerdict {
		fact.Claim = by
		return fact
	}
	for _, tc := range []struct {
		name   string
		seed   func(t *testing.T, pool *pgxpool.Pool)
		fact   intake.ReviewVerdict
		status int
		code   string
	}{
		{name: "a head the pull request has moved off", fact: pastReviewVerdict("approve", headOne), status: 409, code: "VERDICT_HEAD_NOT_CURRENT"},
		{name: "another reviewer claim", fact: withClaim(pastReviewVerdict("approve", headTwo), "legion-legion-legion-209-reviewer"),
			status: 403, code: "VERDICT_CALLER_FORBIDDEN"},
		{name: "the implementer's claim", fact: withClaim(pastReviewVerdict("approve", headTwo), "legion-legion-legion-208-implementer"),
			status: 403, code: "VERDICT_CALLER_FORBIDDEN"},
		{name: "the tester's claim", fact: withClaim(pastReviewVerdict("approve", headTwo), "legion-legion-legion-208-tester"),
			status: 403, code: "VERDICT_CALLER_FORBIDDEN"},
		{name: "an issue sent back to testing", seed: func(t *testing.T, pool *pgxpool.Pool) { standsIn(t, pool, phase.Testing, "testing") },
			fact: pastReviewVerdict("approve", headTwo), status: 409, code: "VERDICT_NOT_PAST_REVIEW"},
		{name: "a lingering tree", seed: func(t *testing.T, pool *pgxpool.Pool) {
			until := time.Date(2026, 9, 24, 0, 0, 0, 0, time.UTC)
			seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Retro, Generation: 1, Status: "retro", Rank: "U", LingerUntil: &until})
		}, fact: pastReviewVerdict("approve", headTwo), status: 409, code: "TREE_LINGERING"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := seedPastReview(t, phase.Retro, "retro")
			if tc.seed != nil {
				tc.seed(t, pool)
			}
			var asked []string
			result := applyFacts(t, pool, writingEngine(&asked))("verdict", tc.fact)
			if result.Refusal == nil || result.Refusal.Code != tc.code || result.Refusal.Status != tc.status ||
				!strings.Contains(result.Refusal.Message, "nothing was recorded") && !strings.Contains(result.Refusal.Message, "changed nothing") {
				t.Fatalf("the verdict was answered %+v, want %d %s saying nothing was recorded", result.Refusal, tc.status, tc.code)
			}
			for _, step := range []int{reviewerStep, acceptanceStep} {
				given, found := stepVerdictOf(t, pool, tc.fact.Commit, step)
				// The seed holds the owner's sign-off approve at headOne and nothing else at either
				// head, so the reviewer's step holds none at either head, and the owner's holds that
				// approve alone.
				if seeded := tc.fact.Commit == headOne && step == acceptanceStep; seeded && (!found || given.Session != string(architectClaim) || given.Verdict != store.VerdictApprove) ||
					!seeded && found {
					t.Fatalf("the store holds the verdict %+v (found %t) of step %d at %s, want only what the seed holds: the refusal records nothing", given, found, step, tc.fact.Commit)
				}
			}
			if len(asked) != 0 {
				t.Fatalf("the engine asked for writes on %v, want none", asked)
			}
		})
	}
}

// The summary an agent sends with its verdict past review is recorded with that verdict, in the
// line the workflow logs on the fact's commit: nothing else of the daemon reads it, so the reader
// of why a head's verdict changed finds it there.
func TestAReviewVerdictsSummaryIsLoggedWithIt(t *testing.T) {
	t.Parallel()
	pool := seedPastReview(t, phase.Retro, "retro")
	logs := &testlog.Buffer{}
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(logs, nil)))
	applyRefusingNothing(t, pool, engine, pastReviewVerdict("approve", headTwo))
	if text := logs.String(); !strings.Contains(text, "recorded a review step's verdict past review") || !strings.Contains(text, `summary="read the push"`) {
		t.Fatalf("log = %q, want the line of the recorded verdict carrying its summary", text)
	}
}

// askedOfReviewSteps is the payload of each outbox row of LEGION-208 addressed to the agent of one
// of its review steps, the reviewer or the architect, in the order the rows were queued.
func askedOfReviewSteps(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload::text from outbox where issue = 'LEGION-208'
		and payload->>'role' in ('reviewer', 'architect') order by id`)
	if err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	asks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	return asks
}

// The daemon asks no agent for its verdict at a push past review. A push that moves the head
// while the issue stands past its review - in accepting, retro or merging, with or without a merge
// forward - queues nothing to the reviewer or the architect, asks for no write of legion-verdict on
// the new head, and records no verdict there: the agent of a review step that has passed sends its
// verdict with review_verdict at a head it chooses to read. The control is an ask of the review
// steps at such a push: the queued message to either of them fails the case.
func TestAPushPastReviewAsksNoReviewStep(t *testing.T) {
	t.Parallel()
	push := intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Base: "main", Before: headTwo, HeadSHA: headThree}
	for _, tc := range []struct {
		name    string
		at      phase.Phase
		status  string
		forward bool
	}{
		{name: "a push in accepting", at: phase.Accepting, status: "needs_review"},
		{name: "a push in retro", at: phase.Retro, status: "retro"},
		{name: "a push in merging", at: phase.Merging, status: "retro"},
		{name: "a merge forward's landing in retro", at: phase.Retro, status: "retro", forward: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := seedPastReview(t, tc.at, tc.status)
			if tc.forward {
				seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42,
					Branch: "legion/LEGION-208", Base: "main", HeadSHA: headTwo, Failing: []string{},
					MergeForward: &record.MergeForward{Head: headTwo, Base: "main", Phase: tc.at, Why: record.ConflictMergeNext,
						AskedAt: time.Date(2026, 9, 22, 23, 40, 0, 0, time.UTC)}})
			}
			before := askedOfReviewSteps(t, pool)
			var asked []string
			applyRefusingNothing(t, pool, writingEngine(&asked), push)
			if got := recordedPR(t, pool, "LEGION-208"); got.HeadSHA != headThree {
				t.Fatalf("the pull request's head after the push = %s, want %s: this case proves nothing", got.HeadSHA, headThree)
			}
			if after := askedOfReviewSteps(t, pool); len(after) != len(before) {
				t.Fatalf("the push in %s queued %q to the review steps' agents, want nothing: no agent is asked for a verdict past review",
					tc.at, after[len(before):])
			}
			if slices.Contains(asked, headThree) {
				t.Fatalf("the push asked for writes of legion-verdict on %v, want none on the new head %s", asked, headThree)
			}
			for _, step := range []int{reviewerStep, acceptanceStep} {
				if given, found := stepVerdictOf(t, pool, headThree, step); found {
					t.Fatalf("the store holds %+v of step %d at %s, want no verdict at the new head", given, step, headThree)
				}
			}
		})
	}
}
