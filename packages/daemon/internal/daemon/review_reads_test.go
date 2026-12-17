package daemon

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// reviewReadApp is the review App's bot login in these tests.
const reviewReadApp = "legion-reviewer[bot]"

// listedReview is one review as GitHub's GET /pulls/{number}/reviews lists it: submitted reviews
// carry submitted_at, a pending one (a draft) carries none.
func listedReview(id int64, login, state, commit, submitted string) string {
	return listedReviewWithBody(id, login, state, commit, submitted, fmt.Sprintf("review %d", id))
}

// listedReviewWithBody is listedReview with the review's body.
func listedReviewWithBody(id int64, login, state, commit, submitted, body string) string {
	when := ""
	if submitted != "" {
		when = fmt.Sprintf(`,"submitted_at":%q`, submitted)
	}
	return fmt.Sprintf(`{"id":%d,"user":{"login":%q},"body":%q,"state":%q,"commit_id":%q%s}`, id, login, body, state, commit, when)
}

// A review the review App submitted decides a round only when the Legion footer it was written
// with names the pull request's current head, and only 40 lowercase hexadecimal characters name
// a head (intake.PullRequestReview.LegionHead, workflow's refusesRound). seedCapture's own short
// name for CAPTURE-1's head names no commit, so every test here whose listed review decides
// moves the record to captureHead first (captureHeadAt); pushedHead is the head a push takes the
// branch to, which a force push can take it back from.
const (
	captureHead = "1b9f4c2d8e7a6053f41c2b9d8e7a60534f1c2b9d"
	pushedHead  = "7d3e1a5c9b2f48607e3d1a5c9b2f48607e3d1a5c"
)

// captureHeadAt moves CAPTURE-1's pull request to head, the head its checks settled on with it.
func captureHeadAt(t *testing.T, pool *store.Pool, head string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), "update pull_requests set head_sha = $1, checked_head = $1 where issue = 'CAPTURE-1'", head); err != nil {
		t.Fatalf("move CAPTURE-1's head to %s: %v", head, err)
	}
}

// legionFooter is the footer a Legion role appends to the review it submits: the session that
// wrote it and the head it read.
func legionFooter(session, head string) string {
	return fmt.Sprintf("\n\n<!-- legion: {\"session\":%q,\"phase\":\"review\",\"head\":%q} -->", session, head)
}

// legionEntryFooter is legionFooter naming entry too: the entry of the round the review is of, the
// number the reviewer's task in reviewing ends with (reviewround.EntryLabel), written as the
// reviewer's texts have an agent write it, a quoted number (`"entry":"<n>"`). Only the reviewer's
// own review that names the entry its phases row stands at moves the commit the reviewer read
// (workflow's review); a footer with no entry still decides the round.
func legionEntryFooter(session, head string, entry int64) string {
	return fmt.Sprintf("\n\n<!-- legion: {\"session\":%q,\"phase\":\"review\",\"head\":%q,\"entry\":\"%d\"} -->", session, head, entry)
}

// legionReview is listedReview as the review App's own session submits it: its body carries the
// Legion footer naming head, which is what lets it decide the round.
func legionReview(id int64, state, commit, submitted, head string) string {
	return listedReviewWithBody(id, reviewReadApp, state, commit, submitted, fmt.Sprintf("review %d", id)+legionFooter("ses-reviewer", head))
}

// reviewsStandIn is GitHub's REST API for acme/widgets as the per-issue read reads it: pull
// request 86 on base main, whose rulesets require pr-checks-result and whose branch protection
// requires nothing, whose reviews are what reviews answers when asked (a JSON array), each read
// counted in reads, and on which a-writer has write access and an-outsider read access.
func reviewsStandIn(t *testing.T, reviews func() string, reads *atomic.Int64) *httptest.Server {
	t.Helper()
	return reviewsStandInWith(t, reviews, reads, func() string { return "read" }, &atomic.Int64{})
}

// reviewsStandInWith is reviewsStandIn on which an-outsider's permission is what outsider answers
// when asked, each read of it counted in outsiderReads.
func reviewsStandInWith(t *testing.T, reviews func() string, reads *atomic.Int64, outsider func() string, outsiderReads *atomic.Int64) *httptest.Server {
	t.Helper()
	return githubtest.Serve(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/widgets/pulls/86":
			w.Write([]byte(`{"number":86,"base":{"ref":"main"},"mergeable":true,"mergeable_state":"clean"}`))
		case "/repos/acme/widgets/pulls/86/reviews":
			reads.Add(1)
			w.Write([]byte(reviews()))
		case "/repos/acme/widgets/rules/branches/main":
			w.Write([]byte(`[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"pr-checks-result"}]}}]`))
		case "/repos/acme/widgets/branches/main":
			w.Write([]byte(`{"name":"main","protected":false}`))
		case "/repos/acme/widgets/collaborators/a-writer/permission":
			w.Write([]byte(`{"permission":"write","user":{"login":"a-writer"}}`))
		case "/repos/acme/widgets/collaborators/an-outsider/permission":
			outsiderReads.Add(1)
			w.Write([]byte(`{"permission":"` + outsider() + `","user":{"login":"an-outsider"}}`))
		default:
			http.NotFound(w, r)
		}
	}})
}

// reviewReadRuntime is a workflow runtime over pool whose GitHub reads go to api, with the review
// App's login set on the engine and the runtime as a boot sets both.
func reviewReadRuntime(pool *store.Pool, api string) *workflowRuntime {
	return reviewReadRuntimeLogging(pool, api, quietLogger())
}

// reviewReadRuntimeLogging is reviewReadRuntime whose engine and runtime both log to log.
func reviewReadRuntimeLogging(pool *store.Pool, api string, log *slog.Logger) *workflowRuntime {
	engine := workflow.New(record.NewStore(), workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), ReviewRoundCap: 10, ReviewAppLogin: reviewReadApp}, log)
	return &workflowRuntime{
		pool: pool, records: projectRecords{Store: record.NewStore(), project: "CAPTURE"}, engine: engine, handlers: []intake.Handler{engine},
		tokens: outboxTokens{}, dispatchProject: "CAPTURE", bootID: "test-boot", log: log, githubAPI: api, reviewAppLogin: reviewReadApp, repositories: servedAcme(),
	}
}

// captureReviewClaim is CAPTURE-1's reviewer claim as the daemon names it (claim.NewToken of the
// issue's project, key and role): the claim the daemon starts the reviewer under and records its
// session on, and the claim each of the reviewer's completions carries.
const captureReviewClaim claim.Token = "legion-capture-capture-1-reviewer"

// captureClaim is CAPTURE-1's claim of role by captureReviewClaim's rule: the claim the seeded run of
// the role's step and each later start of it name, so the claim each completion of that step carries.
func captureClaim(t *testing.T, role claim.Role) claim.Token {
	t.Helper()
	return projectTokens(t, "capture")("CAPTURE-1", role)
}

// seedReviewerSession records the reviewer claim of project's issue with session, under the
// reviewer role's own token (claim.NewToken of the project's token), the claim the daemon starts
// the reviewer under where the reviewer's row runs no step of a plan, as each row here does
// (workflow's reviewersClaim), as a registration records it: the session and its transcript. A
// claim already recorded takes the session given, as a registration writes it on the claim the
// outbox made with none; an empty session is that claim before any registration.
func seedReviewerSession(t *testing.T, pool *store.Pool, project, issue, session string) {
	t.Helper()
	projectToken, err := claim.ProjectToken(project)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(projectToken, issue, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	sessionFile := ""
	if session != "" {
		sessionFile = "/sessions/" + session + ".jsonl"
	}
	if _, err := pool.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, $2, $3, $3, 'reviewer', 1, $4, $5, 'working', 0, 0, 0, 0)
		on conflict (token) do update set session = excluded.session, session_file = excluded.session_file`,
		string(token), project, issue, session, sessionFile); err != nil {
		t.Fatalf("seed the reviewer's claim session: %v", err)
	}
}

// completedReviewer is CAPTURE-1's reviewer having completed its round naming handoff record
// handoff, no review recorded as deciding it. Its row names the claim its completion carried, the
// claim the daemon starts the reviewer under (captureReviewClaim).
func completedReviewer(handoff string) record.PhaseRow {
	return record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleReviewer, Claim: captureReviewClaim, HandoffRecord: handoff, HandoffVersion: 1, LastHandoff: handoff,
		Summary: "reviewed", CompletedAt: time.Date(2026, 10, 8, 22, 16, 6, 0, time.UTC)}
}

// reviewerDecision is the state of CAPTURE-1's recorded review decision, "" for none, and the
// task's count of returns to implementing.
func reviewerDecision(t *testing.T, pool *store.Pool) (string, int) {
	t.Helper()
	var state string
	var rounds int
	if err := pool.QueryRow(context.Background(), `select coalesce((select decision->>'state' from phases where issue = 'CAPTURE-1' and role = 'reviewer'), ''),
		(select rounds from plan_tasks where issue = 'CAPTURE-1' and generation = 1 and task = 'default')`).Scan(&state, &rounds); err != nil {
		t.Fatalf("read CAPTURE-1's review decision: %v", err)
	}
	return state, rounds
}

// A review whose pull_request_review webhook never reached the daemon still decides its round: the
// per-issue read reads the pull request's reviews and applies the newest the workflow would let
// decide, as the webhook would have, ordered by when it was submitted rather than where GitHub
// lists it. The reviewer completed its round first, as when a delivery is lost: before the
// pass, the round sits in reviewing with its decision unread on GitHub. The review App's own
// review decides the head its Legion footer names; a person's listed review decides nothing,
// whatever permission GitHub gives the account, since the commit_id the list answers with is
// GitHub's own and moves with the pull request (workflow's refusesRound,
// dispatch://INFRA-1557). A comment, a dismissed review and a pending draft decide nothing, as
// they decide nothing by webhook. A round held from reviewing records the decision for the retry
// to end it on.
func TestAReviewWhoseWebhookNeverArrivedDecidesItsRoundOnTheRead(t *testing.T) {
	t.Parallel()
	const (
		early = "2026-10-08T22:15:40Z"
		late  = "2026-10-08T22:15:52Z"
	)
	for _, tc := range []struct {
		name     string
		held     bool
		reviews  []string
		want     phase.Phase
		decision string
	}{
		{name: "the review App's approval of the green head", reviews: []string{legionReview(5463503611, "APPROVED", captureHead, early, captureHead)},
			want: phase.Accepting, decision: "approved"},
		{name: "the review App's request for changes", reviews: []string{legionReview(5463503611, "CHANGES_REQUESTED", captureHead, early, captureHead)},
			want: phase.Implementing, decision: "changes_requested"},
		{name: "the review App's approval whose footer names another head decides nothing", reviews: []string{legionReview(5463503611, "APPROVED", captureHead, early, pushedHead)},
			want: phase.Reviewing},
		{name: "a writer's approval decides nothing: the list's commit_id is GitHub's", reviews: []string{listedReview(5463503611, "a-writer", "APPROVED", captureHead, early)},
			want: phase.Reviewing},
		{name: "an outsider's approval decides nothing", reviews: []string{listedReview(5463503611, "an-outsider", "APPROVED", captureHead, early)},
			want: phase.Reviewing},
		{name: "a comment, a dismissed approval and a draft decide nothing", reviews: []string{
			legionReview(5463503609, "DISMISSED", captureHead, early, captureHead),
			legionReview(5463503610, "COMMENTED", captureHead, late, captureHead),
			legionReview(5463503611, "PENDING", captureHead, "", captureHead),
		}, want: phase.Reviewing},
		{name: "the newest submitted decides, wherever GitHub lists it", reviews: []string{
			legionReview(5463503610, "CHANGES_REQUESTED", captureHead, late, captureHead),
			legionReview(5463503611, "APPROVED", captureHead, early, captureHead),
		}, want: phase.Implementing, decision: "changes_requested"},
		{name: "held from reviewing", held: true, reviews: []string{legionReview(5463503611, "APPROVED", captureHead, early, captureHead)},
			want: phase.Held, decision: "approved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
			captureHeadAt(t, pool, captureHead)
			seedReviewerSession(t, pool, "CAPTURE", "CAPTURE-1", "ses-reviewer")
			if tc.held {
				holdFromReviewing(t, pool)
			}
			var reads atomic.Int64
			api := reviewsStandIn(t, func() string { return "[" + strings.Join(tc.reviews, ",") + "]" }, &reads).URL
			readCapture(t, reviewReadRuntime(pool, api))
			if got, _ := capturePhase(t, pool); got != tc.want {
				t.Fatalf("after the read the issue is in %s, want %s", got, tc.want)
			}
			if got, _ := reviewerDecision(t, pool); got != tc.decision {
				t.Fatalf("the round's recorded decision = %q, want %q", got, tc.decision)
			}
			if got := reads.Load(); got != 1 {
				t.Fatalf("the read read the pull request's reviews %d times, want once", got)
			}
		})
	}
}

// holdFromReviewing puts CAPTURE-1 in held, held from reviewing.
func holdFromReviewing(t *testing.T, pool *store.Pool) {
	t.Helper()
	records := record.NewStore()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := records.Issue(context.Background(), tx, "CAPTURE-1")
		if err != nil {
			return err
		}
		issue.Hold = &record.Hold{From: phase.Reviewing}
		_, err = seedIssueAt(context.Background(), tx, records, *issue, phase.Held)
		return err
	}); err != nil {
		t.Fatalf("hold CAPTURE-1 from reviewing: %v", err)
	}
}

// The read decodes GitHub's own answer, not just the stand-in's shape:
// testdata/legion-smoke-pull-550-reviews.json is GET /repos/sjawhar/legion-smoke/pulls/550/reviews
// as GitHub answered it, formatted, with the review App's comments and its request for changes at
// an earlier head, two other Apps' comments, and the review App's approval of the head last. That
// answer was captured before a role's Legion footer named the head it read, so every footer in it
// names a session alone: with the pull request's head at the commit GitHub gives that approval,
// the read passes it over, since a review-App review that names no head decides nothing
// (workflow's RefusesRound). The issue stays in reviewing and the reviewer's row records
// nothing, the read applying no review it passes over.
func TestTheReviewsReadDecodesGitHubsOwnAnswer(t *testing.T) {
	t.Parallel()
	const head = "a2cd06879ab30d0e8fbeca82b2970826a2c3b6b3"
	answer, err := os.ReadFile("testdata/legion-smoke-pull-550-reviews.json")
	if err != nil {
		t.Fatal(err)
	}
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
	captureHeadAt(t, pool, head)
	var reads atomic.Int64
	readCapture(t, reviewReadRuntime(pool, reviewsStandIn(t, func() string { return string(answer) }, &reads).URL))
	if got, _ := capturePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the read the issue is in %s, want reviewing: the approval's footer names no head", got)
	}
	var state, refused string
	if err := pool.QueryRow(context.Background(), `select coalesce(decision->>'state', ''), coalesce(decision->>'refused', '')
		from phases where issue = 'CAPTURE-1' and role = 'reviewer'`).Scan(&state, &refused); err != nil {
		t.Fatal(err)
	}
	if state != "" || refused != "" {
		t.Fatalf("the reviewer's row records the decision %q refused as %q, want neither: the read passed the approval over", state, refused)
	}
}

// One review decision delivered both by its webhook and by the read's read of GitHub acts once,
// whichever comes first: the pull request's newest deciding review (record.PullRequest.ReviewSeen)
// orders both copies alike, since both carry GitHub's review id and submission time. The first
// copy ends round 1; the second, arriving while the work is back in implementing, then again once
// round 2 is open and its reviewer has completed, decides nothing and counts no round - the
// webhook's second copy is a new Envoy envelope, as GitHub's redelivery is, so the daemon's
// processed events do not catch it. The read reads the reviews in implementing too, and finds
// nothing newer to apply; round 2's own review, once GitHub lists it, still ends round 2.
func TestAReviewDecisionDeliveredTwiceActsOnce(t *testing.T) {
	t.Parallel()
	round1 := legionReview(11, "CHANGES_REQUESTED", captureHead, "2026-10-08T22:15:40Z", captureHead)
	webhook := intake.PullRequestReview{Repo: "acme/widgets", Number: 86, ID: 11, SubmittedAt: time.Date(2026, 10, 8, 22, 15, 40, 0, time.UTC),
		State: "changes_requested", CommitID: captureHead, HeadSHA: captureHead, Author: reviewReadApp, Body: "review 11" + legionFooter("ses-reviewer", captureHead)}
	for _, readFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("the read first: %t", readFirst), func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			ctx := context.Background()
			seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
			captureHeadAt(t, pool, captureHead)
			seedReviewerSession(t, pool, "CAPTURE", "CAPTURE-1", "ses-reviewer")
			listed := []string{round1}
			var reads atomic.Int64
			w := reviewReadRuntime(pool, reviewsStandIn(t, func() string { return "[" + strings.Join(listed, ",") + "]" }, &reads).URL)
			apply := func(id string, fact intake.Fact) {
				t.Helper()
				if result, err := intake.ApplyFact(ctx, pool, "github", id, fact, w.handlers...); err != nil || result.Refusal != nil || result.Duplicate {
					t.Fatalf("apply %s = %+v, %v", id, result, err)
				}
			}
			deliver := func(first bool, copy string) {
				t.Helper()
				if first == readFirst {
					readCapture(t, w)
					return
				}
				apply("delivery-11-"+copy, webhook)
			}
			expect := func(step string, want phase.Phase, decision string, rounds int) {
				t.Helper()
				gotPhase, _ := capturePhase(t, pool)
				gotDecision, gotRounds := reviewerDecision(t, pool)
				if gotPhase != want || gotDecision != decision || gotRounds != rounds {
					t.Fatalf("after %s the issue is in %s with decision %q and %d rounds, want %s with %q and %d", step, gotPhase, gotDecision, gotRounds, want, decision, rounds)
				}
			}

			deliver(true, "first")
			expect("the first copy", phase.Implementing, "changes_requested", 1)
			readsBefore := reads.Load()
			deliver(false, "while implementing")
			expect("the second copy while implementing", phase.Implementing, "changes_requested", 1)
			if !readFirst && reads.Load() == readsBefore {
				t.Fatalf("the read in implementing read no reviews")
			}

			apply("implementer-round-2", intake.HandoffComplete{Generation: 1, Issue: "CAPTURE-1", Role: claim.RoleImplementer, Claim: captureClaim(t, claim.RoleImplementer), Summary: "fixed", Commit: "round-2", HandoffRecord: "implement-2", HandoffVersion: 2})
			passed, id := testedFact(t, pool, "CAPTURE-1", captureHead, true)
			apply(id, passed)
			apply("tester-round-2", intake.HandoffComplete{Generation: 1, Issue: "CAPTURE-1", Role: claim.RoleTester, Claim: captureClaim(t, claim.RoleTester), Summary: "tested", Commit: captureHead, HandoffRecord: "test-2", HandoffVersion: 2, StatesSerial: new(int64(0))})
			apply("reviewer-round-2", intake.HandoffComplete{Generation: 1, Issue: "CAPTURE-1", Role: claim.RoleReviewer, Claim: captureReviewClaim, Summary: "reviewed", HandoffRecord: "review-2", HandoffVersion: 2})
			expect("round 2's completion", phase.Reviewing, "", 1)
			apply("delivery-11-in-round-2", webhook)
			readCapture(t, w)
			expect("round 1's review delivered again in round 2", phase.Reviewing, "", 1)

			listed = append(listed, legionReview(12, "APPROVED", captureHead, "2026-10-08T23:24:06Z", captureHead))
			readCapture(t, w)
			expect("round 2's own review", phase.Accepting, "approved", 1)
		})
	}
}

// A deciding review submitted while no round is open, whose webhook never arrived, decides no later
// round: the read reads it while the work is in testing, or back in implementing after CI's red
// ended a round inside the two minutes, and the workflow records it as the pull request's newest
// deciding review and decides nothing with it, as it does a webhook's out-of-round review. The
// round that opens afterwards starts with no decision, its reviewer completes before its own review
// arrives, and the round is stuck undecided - told to the architect, no round counted - rather than
// sent back on the earlier request for changes, or ended in retro on the earlier approval of the
// head. A later read finds nothing newer to apply.
func TestADecidingReviewOutsideARoundDecidesNoLaterRound(t *testing.T) {
	t.Parallel()
	const stale = "2026-10-08T22:15:40Z"
	for _, tc := range []struct {
		from   phase.Phase
		status string
		state  string
	}{
		{phase.Testing, "testing", "CHANGES_REQUESTED"},
		{phase.Testing, "testing", "APPROVED"},
		{phase.Implementing, "in_progress", "CHANGES_REQUESTED"},
		{phase.Implementing, "in_progress", "APPROVED"},
	} {
		t.Run(string(tc.from)+" "+tc.state, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			ctx := context.Background()
			seedCapture(t, pool, tc.from, tc.status, record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleReviewer, Claim: captureReviewClaim})
			captureHeadAt(t, pool, captureHead)
			var reads atomic.Int64
			w := reviewReadRuntime(pool, reviewsStandIn(t, func() string {
				return "[" + legionReview(21, tc.state, captureHead, stale, captureHead) + "]"
			}, &reads).URL)
			apply := func(id string, fact intake.Fact) {
				t.Helper()
				if result, err := intake.ApplyFact(ctx, pool, "test", id, fact, w.handlers...); err != nil || result.Refusal != nil || result.Duplicate {
					t.Fatalf("apply %s = %+v, %v", id, result, err)
				}
			}
			expect := func(step string, want phase.Phase) {
				t.Helper()
				gotPhase, _ := capturePhase(t, pool)
				gotDecision, gotRounds := reviewerDecision(t, pool)
				if gotPhase != want || gotDecision != "" || gotRounds != 0 {
					t.Fatalf("after %s the issue is in %s with decision %q and %d rounds, want %s with none and 0", step, gotPhase, gotDecision, gotRounds, want)
				}
			}

			readCapture(t, w)
			expect("the read in "+string(tc.from), tc.from)
			if tc.from == phase.Implementing {
				apply("implementer", intake.HandoffComplete{Generation: 1, Issue: "CAPTURE-1", Role: claim.RoleImplementer, Claim: captureClaim(t, claim.RoleImplementer), Summary: "fixed", Commit: "round-1", HandoffRecord: "implement-1", HandoffVersion: 1})
			}
			passed, id := testedFact(t, pool, "CAPTURE-1", captureHead, true)
			apply(id, passed)
			apply("tester", intake.HandoffComplete{Generation: 1, Issue: "CAPTURE-1", Role: claim.RoleTester, Claim: captureClaim(t, claim.RoleTester), Summary: "tested", Commit: captureHead, HandoffRecord: "test-1", HandoffVersion: 1, StatesSerial: new(int64(0))})
			apply("reviewer", intake.HandoffComplete{Generation: 1, Issue: "CAPTURE-1", Role: claim.RoleReviewer, Claim: captureReviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1})
			readCapture(t, w)
			expect("the reviewer's completion and the next read", phase.Reviewing)
			stuck := noticeReasons(t, pool, "review-stuck")
			if len(stuck) != 1 || !strings.Contains(stuck[0], "with no review that decides it") {
				t.Fatalf("review-stuck notices %q, want one saying no review decides the round", stuck)
			}
			if got := reads.Load(); got != 2 {
				t.Fatalf("the two passes read the reviews %d times, want twice: once in %s, once in reviewing", got, tc.from)
			}
		})
	}
}

// The same holds between two rounds, after the read has already applied a decision: round 1's
// request for changes sends the work back, and while it is in implementing the review App submits
// a request for changes, or an approval of the head, whose webhook never arrives. The read in
// implementing records it and decides nothing. Round 2 opens with no decision and its reviewer
// completes, and the round stays open and undecided with one round counted, rather than going back
// to implementing a second time or on to retro on that review.
func TestADecidingReviewBetweenRoundsDecidesNoLaterRound(t *testing.T) {
	t.Parallel()
	round1 := legionReview(11, "CHANGES_REQUESTED", captureHead, "2026-10-08T22:15:40Z", captureHead)
	for _, state := range []string{"CHANGES_REQUESTED", "APPROVED"} {
		t.Run(state, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			ctx := context.Background()
			seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
			captureHeadAt(t, pool, captureHead)
			seedReviewerSession(t, pool, "CAPTURE", "CAPTURE-1", "ses-reviewer")
			listed := []string{round1}
			var reads atomic.Int64
			w := reviewReadRuntime(pool, reviewsStandIn(t, func() string { return "[" + strings.Join(listed, ",") + "]" }, &reads).URL)
			apply := func(id string, fact intake.Fact) {
				t.Helper()
				if result, err := intake.ApplyFact(ctx, pool, "test", id, fact, w.handlers...); err != nil || result.Refusal != nil || result.Duplicate {
					t.Fatalf("apply %s = %+v, %v", id, result, err)
				}
			}
			expect := func(step string, want phase.Phase, decision string, rounds int) {
				t.Helper()
				gotPhase, _ := capturePhase(t, pool)
				gotDecision, gotRounds := reviewerDecision(t, pool)
				if gotPhase != want || gotDecision != decision || gotRounds != rounds {
					t.Fatalf("after %s the issue is in %s with decision %q and %d rounds, want %s with %q and %d", step, gotPhase, gotDecision, gotRounds, want, decision, rounds)
				}
			}

			readCapture(t, w)
			expect("round 1's review", phase.Implementing, "changes_requested", 1)
			listed = append(listed, legionReview(21, state, captureHead, "2026-10-08T22:40:00Z", captureHead))
			readCapture(t, w)
			expect("the read in implementing", phase.Implementing, "changes_requested", 1)
			apply("implementer-round-2", intake.HandoffComplete{Generation: 1, Issue: "CAPTURE-1", Role: claim.RoleImplementer, Claim: captureClaim(t, claim.RoleImplementer), Summary: "fixed", Commit: "round-2", HandoffRecord: "implement-2", HandoffVersion: 2})
			passed, id := testedFact(t, pool, "CAPTURE-1", captureHead, true)
			apply(id, passed)
			apply("tester-round-2", intake.HandoffComplete{Generation: 1, Issue: "CAPTURE-1", Role: claim.RoleTester, Claim: captureClaim(t, claim.RoleTester), Summary: "tested", Commit: captureHead, HandoffRecord: "test-2", HandoffVersion: 2, StatesSerial: new(int64(0))})
			apply("reviewer-round-2", intake.HandoffComplete{Generation: 1, Issue: "CAPTURE-1", Role: claim.RoleReviewer, Claim: captureReviewClaim, Summary: "reviewed", HandoffRecord: "review-2", HandoffVersion: 2})
			readCapture(t, w)
			expect("round 2's completion and the next read", phase.Reviewing, "", 1)
		})
	}
}

// Within one daemon process the read judges whether a review's author may decide once, as a
// webhook's review is judged once when it is delivered: an outsider's approval of the head is
// refused on the first read, and after GitHub starts giving that account write access - past the
// permission answer's own window - the next read neither asks about it again nor lets the approval
// end the round. Its webhook, judged at delivery, would not have ended it either.
func TestTheReadJudgesEachReviewOnce(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
	var reads, outsiderReads atomic.Int64
	var promoted atomic.Bool
	api := reviewsStandInWith(t, func() string {
		return "[" + listedReview(31, "an-outsider", "APPROVED", "code", "2026-10-08T22:15:40Z") + "]"
	}, &reads, func() string {
		if promoted.Load() {
			return "write"
		}
		return "read"
	}, &outsiderReads).URL
	w := reviewReadRuntime(pool, api)
	w.permissionTTL = time.Nanosecond
	readCapture(t, w)
	if got, _ := capturePhase(t, pool); got != phase.Reviewing || outsiderReads.Load() != 1 {
		t.Fatalf("after the first read the issue is in %s and the outsider's permission was read %d times, want reviewing and once", got, outsiderReads.Load())
	}
	promoted.Store(true)
	time.Sleep(time.Millisecond)
	readCapture(t, w)
	if got, _ := capturePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the account was given write access the issue is in %s, want reviewing: its approval was judged when the account could not write", got)
	}
	if got, _ := reviewerDecision(t, pool); got != "" || outsiderReads.Load() != 1 || reads.Load() != 2 {
		t.Fatalf("the round's decision is %q, the outsider's permission was read %d times and the reviews %d; want none, once and twice", got, outsiderReads.Load(), reads.Load())
	}
}

// What the read keeps a review as refused for is a refusal that stands at every head
// (workflow.RefusedAtEveryHead), not only one for who wrote the review. A person's listed
// approval is refused whatever head the record comes to hold, since the commit_id GitHub lists it
// under is GitHub's own and moves with the pull request (dispatch://INFRA-1557): this process
// judges it once, so the read after it reads the author's write access no more and logs no second
// refusal. A review-App review refused for the head its footer names is judged again on the next
// read, which is what lets it decide the round once that head arrives. Kept by who wrote it
// alone, the person's review would cost a permission read and a warning on every read of the
// issue until a newer review moved the pull request's newest deciding review past it.
func TestTheReadKeepsAReviewRefusedAtEveryHead(t *testing.T) {
	t.Parallel()
	const passedOver = "this read passes over it and reads the review below it"
	for _, tc := range []struct {
		name            string
		listed          string
		permissionReads int64
		refusals        int
		kept            bool
	}{
		{name: "a person's listed approval", listed: listedReview(50, "an-outsider", "APPROVED", captureHead, "2026-10-08T22:15:40Z"),
			permissionReads: 1, refusals: 1, kept: true},
		{name: "the review App's approval of a head the branch has left", listed: legionReview(50, "APPROVED", captureHead, "2026-10-08T22:15:40Z", pushedHead),
			refusals: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
			captureHeadAt(t, pool, captureHead)
			// an-outsider has write access here, so the workflow lets the account decide and
			// refuses its review for the list alone; every read of write access asks GitHub,
			// since only an answer of no write access is kept (reviewPermissionTTL).
			var reads, permissionReads atomic.Int64
			api := reviewsStandInWith(t, func() string { return "[" + tc.listed + "]" }, &reads,
				func() string { return "write" }, &permissionReads).URL
			var logs bytes.Buffer
			w := reviewReadRuntime(pool, api)
			w.log = slog.New(slog.NewJSONHandler(&logs, nil))
			for range 2 {
				readCapture(t, w)
			}
			if got, pr := capturePhase(t, pool); got != phase.Reviewing || pr.ReviewSeen.ID != 0 {
				t.Fatalf("after two reads the issue is in %s with %d as its newest deciding review, want reviewing and none: the read refuses the only review GitHub lists",
					got, pr.ReviewSeen.ID)
			}
			if got, _ := reviewerDecision(t, pool); got != "" {
				t.Fatalf("the round's recorded decision = %q, want none", got)
			}
			if reads.Load() != 2 {
				t.Fatalf("the reviews were read %d times, want twice", reads.Load())
			}
			if got := strings.Count(logs.String(), passedOver); got != tc.refusals {
				t.Fatalf("the two reads logged the refusal %d times, want %d: %s", got, tc.refusals, logs.String())
			}
			if permissionReads.Load() != tc.permissionReads {
				t.Fatalf("the author's write access was read %d times, want %d", permissionReads.Load(), tc.permissionReads)
			}
			if got := w.refusedReviews[50]; got != tc.kept {
				t.Fatalf("the read keeps review 50 as refused: %t, want %t", got, tc.kept)
			}
		})
	}
}

// The controller holds the review App's token too, so its reviews list under the review App's own
// login. The read tells the reviewer's own review from any other review-App session's as the
// webhook's delivery does (workflow.Engine.DecidesRound with the reviewer's recorded session): a
// review-App review whose Legion footer names another session is set aside, judged once and kept as
// refused, and the reviewer's own, though older, decides the round. Without it the read would apply
// the controller's review every two minutes and the workflow set it aside every time.
func TestTheReadSetsAsideAReviewAppReviewFromAnotherSession(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
	captureHeadAt(t, pool, captureHead)
	seedReviewerSession(t, pool, "CAPTURE", "CAPTURE-1", "ses-reviewer")
	body := func(session string) string {
		return "reviewed" + legionFooter(session, captureHead)
	}
	var reads atomic.Int64
	api := reviewsStandIn(t, func() string {
		return "[" + listedReviewWithBody(40, reviewReadApp, "APPROVED", captureHead, "2026-10-08T22:15:40Z", body("ses-reviewer")) + "," +
			listedReviewWithBody(41, reviewReadApp, "CHANGES_REQUESTED", captureHead, "2026-10-08T22:15:52Z", body("ses-controller")) + "]"
	}, &reads).URL
	w := reviewReadRuntime(pool, api)
	readCapture(t, w)
	if got, _ := capturePhase(t, pool); got != phase.Accepting {
		t.Fatalf("after the read the issue is in %s, want accepting: the reviewer's own approval decides, the controller's newer request for changes is set aside", got)
	}
	if got, _ := reviewerDecision(t, pool); got != "approved" {
		t.Fatalf("the round's recorded decision = %q, want approved", got)
	}
	if !w.refusedReviews[41] || w.refusedReviews[40] {
		t.Fatalf("refused reviews = %v, want the controller's review 41 alone", w.refusedReviews)
	}
	readCapture(t, w)
	if got, _ := capturePhase(t, pool); got != phase.Accepting || reads.Load() != 2 {
		t.Fatalf("after the second read the issue is in %s and the reviews were read %d times, want accepting and twice: the set-aside review is not judged again", got, reads.Load())
	}
}

// The workflow's entry writes record.PhaseRow.Claim at each worker's entry, and a row that names
// no claim (as a row written before entries recorded a claim does) reads as the reviewer role's
// own token. The read tells the reviewer's own review from another review-App session's by the
// session the claims record holds for the claim the daemon starts the reviewer under
// (workflow.Engine.ReviewerSession), so the controller's approval it lists is set aside and kept as
// refused, and the round stays undecided, as in a later round.
func TestTheReadSetsAsideAnotherSessionsReviewInTheReviewersFirstRound(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Reviewing, "needs_review", record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleReviewer})
	captureHeadAt(t, pool, captureHead)
	seedReviewerSession(t, pool, "CAPTURE", "CAPTURE-1", "ses-reviewer")
	var reads atomic.Int64
	api := reviewsStandIn(t, func() string {
		return "[" + listedReviewWithBody(41, reviewReadApp, "APPROVED", captureHead, "2026-10-08T22:15:52Z", "ship it"+legionFooter("ses-controller", captureHead)) + "]"
	}, &reads).URL
	w := reviewReadRuntime(pool, api)
	readCapture(t, w)
	if got, _ := capturePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the read the issue is in %s, want reviewing", got)
	}
	if got, _ := reviewerDecision(t, pool); got != "" {
		t.Fatalf("the round's recorded decision = %q, want none: the controller's approval is not the reviewer's review", got)
	}
	if !w.refusedReviews[41] {
		t.Fatalf("refused reviews = %v, want the controller's review 41", w.refusedReviews)
	}
}

// Until the reviewer's agent registers, the claim the daemon starts the reviewer under records no
// session: the outbox makes it with none, and before the outbox takes the start it has no row. A
// review-App review the read lists then decides nothing, whoever submitted it, and the read does
// not keep it as refused (it lasts workflow.RefusedWhileNoSession): the next read, once
// the reviewer's session is recorded, judges it again by that session, and sets aside and keeps one
// naming another session, or applies one naming the reviewer's, which decides the round.
func TestTheReadJudgesAReviewThatWaitedForTheReviewersSessionAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// claim is the reviewer's claim before its agent registers: "empty" with no session, or
		// "absent" with no row.
		claim   string
		session string
		want    phase.Phase
		kept    bool
	}{
		{name: "no session on the reviewer's claim, another session's approval", claim: "empty", session: "ses-controller", want: phase.Reviewing, kept: true},
		{name: "no session on the reviewer's claim, the reviewer's approval", claim: "empty", session: "ses-reviewer", want: phase.Accepting},
		{name: "no claims row for the reviewer, another session's approval", claim: "absent", session: "ses-controller", want: phase.Reviewing, kept: true},
		{name: "no claims row for the reviewer, the reviewer's approval", claim: "absent", session: "ses-reviewer", want: phase.Accepting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			seedCapture(t, pool, phase.Reviewing, "needs_review", record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleReviewer})
			captureHeadAt(t, pool, captureHead)
			if tc.claim == "empty" {
				seedReviewerSession(t, pool, "CAPTURE", "CAPTURE-1", "")
			}
			var reads atomic.Int64
			api := reviewsStandIn(t, func() string {
				return "[" + listedReviewWithBody(41, reviewReadApp, "APPROVED", captureHead, "2026-10-08T22:15:52Z", "ship it"+legionFooter(tc.session, captureHead)) + "]"
			}, &reads).URL
			w := reviewReadRuntime(pool, api)
			readCapture(t, w)
			if got, _ := capturePhase(t, pool); got != phase.Reviewing {
				t.Fatalf("while the reviewer's claim records no session the issue is in %s after the read, want reviewing", got)
			}
			if got, _ := reviewerDecision(t, pool); got != "" {
				t.Fatalf("while the reviewer's claim records no session the round's recorded decision = %q, want none", got)
			}
			if w.refusedReviews[41] {
				t.Fatalf("refused reviews = %v, want review 41 left to be judged again once the reviewer's session is recorded", w.refusedReviews)
			}

			seedReviewerSession(t, pool, "CAPTURE", "CAPTURE-1", "ses-reviewer")
			readCapture(t, w)
			if got, _ := capturePhase(t, pool); got != tc.want {
				t.Fatalf("once the reviewer's session is recorded the issue is in %s after the read, want %s", got, tc.want)
			}
			if got := w.refusedReviews[41]; got != tc.kept {
				t.Fatalf("the read keeps review 41 as refused: %t, want %t", got, tc.kept)
			}
			if reads.Load() != 2 {
				t.Fatalf("the reviews were read %d times, want twice", reads.Load())
			}
		})
	}
}

// The case no clock settles: the branch went from the head the record holds to another and a
// force push put it back, so the head the record holds now is a head it held before the review
// was written. GitHub gives that review the pull request's current commit_id
// (dispatch://INFRA-1557), which is that same head, and the review's own Legion footer names the
// head it really read - the one the force push threw away. The read passes that review over and
// applies nothing, so the issue stays in reviewing and the reviewer's row holds neither a
// decision nor a refusal; an approval whose footer names the head the record holds decides the
// round through the same read, whatever commit_id GitHub lists it under.
func TestAListedApprovalDecidesOnTheHeadItsFooterNamesAcrossAForcePush(t *testing.T) {
	t.Parallel()
	read := time.Date(2026, 10, 26, 20, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		footer   string
		want     phase.Phase
		decision string
		refused  string
	}{
		{name: "the footer names the head the force push threw away", footer: pushedHead, want: phase.Reviewing},
		{name: "the footer names the head the record holds", footer: captureHead, want: phase.Accepting, decision: "approved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
			captureHeadAt(t, pool, pushedHead)
			seedReviewerSession(t, pool, "CAPTURE", "CAPTURE-1", "ses-reviewer")
			// GitHub shows the branch back at captureHead, its activity holding the push that
			// took it to pushedHead and the force push that took it back, so the read follows
			// the move the lost webhooks never brought.
			github := &activityGitHub{}
			github.moved(captureHead, read,
				activityEntry("legion/CAPTURE-1", "force_push", pushedHead, captureHead, implementerLogin, read.Add(-time.Minute)),
				activityEntry("legion/CAPTURE-1", "push", captureHead, pushedHead, implementerLogin, read.Add(-2*time.Minute)))
			// GitHub answers the approval with the pull request's current head as its commit_id,
			// whatever head the review read.
			github.lists("[" + legionReview(51, "APPROVED", captureHead, "2026-10-08T22:15:40Z", tc.footer) + "]")
			readCapture(t, reviewReadRuntime(pool, github.serve(t).URL))
			gotPhase, pr := capturePhase(t, pool)
			if pr.HeadSHA != captureHead {
				t.Fatalf("after the read the record is at %q, want the head the force push put back", pr.HeadSHA)
			}
			if gotPhase != tc.want {
				t.Fatalf("after the read the issue is in %s, want %s", gotPhase, tc.want)
			}
			var state, refused string
			if err := pool.QueryRow(context.Background(), `select coalesce(decision->>'state', ''), coalesce(decision->>'refused', '')
				from phases where issue = 'CAPTURE-1' and role = 'reviewer'`).Scan(&state, &refused); err != nil {
				t.Fatal(err)
			}
			if state != tc.decision || refused != tc.refused {
				t.Fatalf("the reviewer's row records the decision %q refused as %q, want %q and %q", state, refused, tc.decision, tc.refused)
			}
		})
	}
}

// GitHub's list holds every review a pull request has ever had, so the newest deciding review in
// it is often one the round's rule refuses: a person's, whose commit_id GitHub rewrote to the
// current head (dispatch://INFRA-1557), or a review-App review whose footer names a head the
// branch has left. Such a review hides no older one the rule admits - the read passes over it
// and reads the review below it - so the reviewer's own approval of the head still decides the
// round. Read as the newest alone, the round would never be decided by this read or by any read
// after it, the list keeping that newer review for ever.
func TestARefusedListedReviewDoesNotHideTheApprovalBelowIt(t *testing.T) {
	t.Parallel()
	const (
		early = "2026-10-08T22:15:40Z"
		late  = "2026-10-08T22:15:52Z"
	)
	for _, tc := range []struct {
		name   string
		newest string
	}{
		{name: "a person's listed approval", newest: listedReview(61, "a-writer", "APPROVED", captureHead, late)},
		{name: "a person's listed request for changes", newest: listedReview(61, "a-writer", "CHANGES_REQUESTED", captureHead, late)},
		{name: "the review App's approval of a head the branch has left", newest: legionReview(61, "APPROVED", captureHead, late, pushedHead)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
			captureHeadAt(t, pool, captureHead)
			seedReviewerSession(t, pool, "CAPTURE", "CAPTURE-1", "ses-reviewer")
			var reads atomic.Int64
			api := reviewsStandIn(t, func() string {
				return "[" + legionReview(60, "APPROVED", captureHead, early, captureHead) + "," + tc.newest + "]"
			}, &reads).URL
			readCapture(t, reviewReadRuntime(pool, api))
			if got, _ := capturePhase(t, pool); got != phase.Accepting {
				t.Fatalf("after the read the issue is in %s, want accepting: the approval of the head below the refused review decides the round", got)
			}
			if got, _ := reviewerDecision(t, pool); got != "approved" {
				t.Fatalf("the round's recorded decision = %q, want approved", got)
			}
		})
	}
}

// A review-App review the read finds before the head its footer names has reached the record -
// the reviewer approved the head it was given and the daemon's own order put the review ahead of
// the push's synchronize - is refused at the head the record holds and nothing more: the read
// applies no fact for it, so no event id of it is marked applied, the pull request's newest
// deciding review stands where it was, and nothing is recorded on the reviewer's row. Once the
// synchronize has moved the record to the head the footer names, the next read judges the review
// again and it decides the round. Applied at the first head and marked, it would be a review
// nothing ever judged again.
func TestAReviewRefusedForItsHeadDecidesOnceThatHeadArrives(t *testing.T) {
	t.Parallel()
	read := time.Date(2026, 10, 26, 20, 0, 0, 0, time.UTC)
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
	captureHeadAt(t, pool, captureHead)
	seedReviewerSession(t, pool, "CAPTURE", "CAPTURE-1", "ses-reviewer")
	// GitHub shows the branch where the record holds it, and lists the reviewer's approval of
	// the head the push is taking the branch to, under the current head as its commit_id.
	github := &activityGitHub{}
	github.moved(captureHead, read)
	github.lists("[" + legionReview(70, "APPROVED", captureHead, "2026-10-08T22:15:40Z", pushedHead) + "]")
	w := reviewReadRuntime(pool, github.serve(t).URL)
	readCapture(t, w)
	gotPhase, pr := capturePhase(t, pool)
	if gotPhase != phase.Reviewing || pr.ReviewSeen.ID != 0 {
		t.Fatalf("after the read at the head before it the issue is in %s with %d as its newest deciding review, want reviewing and none: the read passed the approval over",
			gotPhase, pr.ReviewSeen.ID)
	}
	var state, refused string
	if err := pool.QueryRow(context.Background(), `select coalesce(decision->>'state', ''), coalesce(decision->>'refused', '')
		from phases where issue = 'CAPTURE-1' and role = 'reviewer'`).Scan(&state, &refused); err != nil {
		t.Fatal(err)
	}
	if state != "" || refused != "" {
		t.Fatalf("the reviewer's row records the decision %q refused as %q, want neither", state, refused)
	}

	// The push's synchronize reaches the daemon and the record stands at the head the approval's
	// footer names, which GitHub shows the branch at too.
	github.moved(pushedHead, read)
	if _, err := intake.ApplyFact(context.Background(), pool, "github", "synchronize-pushed-head",
		intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 86, Branch: "legion/CAPTURE-1", HeadSHA: pushedHead}, w.handlers...); err != nil {
		t.Fatalf("apply the synchronize of the pushed head: %v", err)
	}
	readCapture(t, w)
	if got, _ := capturePhase(t, pool); got != phase.Accepting {
		t.Fatalf("after the head the footer names arrived the issue is in %s, want accepting: the read judges the approval again at the head the record holds now", got)
	}
	if got, _ := reviewerDecision(t, pool); got != "approved" {
		t.Fatalf("the round's recorded decision = %q, want approved", got)
	}
}

// GitHub's rate limit on the reviews read ends the read there, as it ends the read on any of its
// reads: every later read on the implement App's installation meets the same limit, and the panes
// share it. The stand-in answers the first pull request's own read and refuses its reviews read; a
// second open pull request is recorded, and nothing of either is read after the refusal.
func TestARateLimitOnTheReviewsReadEndsTheRead(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if _, err := seedIssueAt(context.Background(), tx, records, record.Issue{Key: "CAPTURE-2", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "CAPTURE-2", Project: "CAPTURE", Title: "second",
			Phase: phase.Reviewing, Generation: 1, Status: "needs_review", Rank: "V"}, phase.Reviewing); err != nil {
			return err
		}
		return records.PutPullRequest(context.Background(), tx, record.PullRequest{State: record.PullRequestOpen, Issue: "CAPTURE-2",
			Repo: "acme/widgets", Number: 87, Branch: "legion/CAPTURE-2", HeadSHA: "second"})
	}); err != nil {
		t.Fatalf("seed a second open pull request: %v", err)
	}
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		switch r.URL.Path {
		case "/repos/acme/widgets/pulls/86", "/repos/acme/widgets/pulls/87":
			w.Write([]byte(`{"base":{"ref":"main"},"mergeable":true}`))
		default:
			w.Header().Set("X-RateLimit-Remaining", "0")
			http.Error(w, `{"message":"API rate limit exceeded"}`, http.StatusForbidden)
		}
	}))
	t.Cleanup(server.Close)
	readCapture(t, reviewReadRuntime(pool, server.URL))
	if len(paths) != 2 || paths[1] != "/repos/acme/widgets/pulls/"+strings.TrimPrefix(paths[0], "/repos/acme/widgets/pulls/")+"/reviews" {
		t.Fatalf("the read read %q, want one pull request and then its reviews, and nothing after the rate limit", paths)
	}
}

// seedReviewBesideFix gives CAPTURE-1 a plan of one task, `implementer reviewer`, standing at its
// review, whose run started at captureHead with the record the reviewer's start keeps
// (workflow's startStep, record.Store.StartRun), and, where fix holds, fix 1 of the task, for a
// check failed at captureHead, running beside that review since after its start, with the review's
// run marked beside it as the fix's start marks it (workflow's tellStepsOfFix,
// record.Store.MarkStepBesideFix). The runs seedCapture opened are ended and its plan deleted
// first, as a new plan's start finds none of them.
func seedReviewBesideFix(t *testing.T, pool *store.Pool, fix bool) {
	t.Helper()
	ctx := context.Background()
	records := record.NewStore()
	const key = "CAPTURE-1"
	started := time.Date(2026, 10, 8, 22, 0, 0, 0, time.UTC)
	projectToken, err := claim.ProjectToken("CAPTURE")
	if err != nil {
		t.Fatal(err)
	}
	reviewer, err := claim.NewToken(projectToken, key, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		open, err := records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, run := range open {
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		if err := records.DeletePlan(ctx, tx, key, 1); err != nil {
			return err
		}
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
			GivenBy: "owner", GivenAt: started}
		tasks := []record.PlanTask{{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Task a.", State: record.TaskWaiting, FixesCI: true}}
		steps := []record.PlanStep{
			{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
			{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "reviewer", Type: "review"}}
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		task, place := storedTaskID(t, tx, records, key, 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: 2}
		if err := records.MoveTask(ctx, tx, task, place, record.TaskRunning); err != nil {
			return err
		}
		head := captureHead
		run, err := records.StartRun(ctx, tx, task, place, record.RunStart{Claim: reviewer, StartedAt: started,
			Record: func(record.StepRef) record.StepRecord {
				return record.StepRecord{Task: "a", Step: 2, Kind: record.PlaceStep, Role: "reviewer", Type: "review", Generation: 1,
					StartedAt: &started, StartCommit: &head}
			}})
		if err != nil {
			return err
		}
		if !fix {
			return nil
		}
		running := record.TaskFix{Issue: key, Generation: 1, Task: "a", Fix: 1, State: record.FixReading, Check: "unit", Head: captureHead, Place: 1}
		if err := records.PutFix(ctx, tx, running); err != nil {
			return err
		}
		at := started.Add(time.Minute)
		running.State, running.Entry, running.StartedAt = record.FixRunning, 2, &at
		if err := records.UpdateFix(ctx, tx, running); err != nil {
			return err
		}
		return records.MarkStepBesideFix(ctx, tx, run.Ref, running.Fix)
	}); err != nil {
		t.Fatalf("seed CAPTURE-1's review step and the fix beside it: %v", err)
	}
}

// A review step that runs beside a fix ends with the review of the commit it started at, also on
// the daemon's read of GitHub's list of the pull request's reviews: the reviewer's listed approval
// whose Legion footer names captureHead, the commit the review step started at, decides its round
// though the fix moved the pull request to pushedHead, since the read judges it by the commit
// workflow.Engine.ReviewBesideFix reads, in the transaction that reads the reviewer's session. The
// control: with no fix beside the review, the same approval is passed over at pushedHead.
func TestAListedReviewOfXDecidesBesideTheFix(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		fix      bool
		decision string
	}{
		{name: "beside the fix", fix: true, decision: "approved"},
		{name: "the control: with no fix beside the review it is passed over", decision: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
			seedReviewBesideFix(t, pool, tc.fix)
			captureHeadAt(t, pool, pushedHead)
			seedReviewerSession(t, pool, "CAPTURE", "CAPTURE-1", "ses-reviewer")
			var reads atomic.Int64
			api := reviewsStandIn(t, func() string {
				return "[" + legionReview(5463503611, "APPROVED", pushedHead, "2026-10-08T22:15:40Z", captureHead) + "]"
			}, &reads).URL
			var logs bytes.Buffer
			readCapture(t, reviewReadRuntimeLogging(pool, api, slog.New(slog.NewTextHandler(&logs, nil))))
			if got := reads.Load(); got != 1 {
				t.Fatalf("the read read the pull request's reviews %d times, want once", got)
			}
			if got, _ := reviewerDecision(t, pool); got != tc.decision {
				t.Fatalf("the round's recorded decision = %q, want %q; the read logged:\n%s", got, tc.decision, logs.String())
			}
			if got, _ := capturePhase(t, pool); (got == phase.Reviewing) == tc.fix {
				t.Fatalf("after the read CAPTURE-1 stands in %s; beside a fix %v, the approval of the commit the review step started at decides it; the read logged:\n%s",
					got, tc.fix, logs.String())
			}
			if refused := "footer names " + captureHead + ", not the head " + pushedHead; !tc.fix && !strings.Contains(logs.String(), refused) {
				t.Fatalf("the read logged:\n%s\nwant the approval passed over as %q", logs.String(), refused)
			}
		})
	}
}

// On a plan of two tasks whose reviewer steps run under two agents that differ (rev-a and rev-b),
// while the reviewer's phases row now names a's rev-a, reviewToApply reads the reviewer's session
// through workflow.Engine.ReviewerSession on the pull request's own task's copy: on task b's pull
// request #87, on the branch b's start gave it, a review-App review carrying rev-b's session
// decides the round and one carrying rev-a's session is refused. The tasks are written waiting and
// given their branches before they move to their reviewer steps, as each start gives a task its
// branch (record's AssignTaskBranch): a gives first and takes the issue's own branch, #86's, and b
// takes legion/CAPTURE-1.b. A task written running with no branch reads as holding the issue's own
// branch, so a branch given beside it is another.
//
// The fault it catches is ReviewerSession passing the bare issue to reviewersClaim rather than the
// task's copy (its control: ReviewerSession passing *recorded instead of s.issue, under which
// rev-b's review is refused and rev-a's review is accepted).
func TestReviewReadReadsThePullRequestsTasksReviewerSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	const key = "CAPTURE-1"
	seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
	projectToken, err := claim.ProjectToken("CAPTURE")
	if err != nil {
		t.Fatal(err)
	}
	revA, err := claim.AgentToken(projectToken, key, "rev-a")
	if err != nil {
		t.Fatal(err)
	}
	revB, err := claim.AgentToken(projectToken, key, "rev-b")
	if err != nil {
		t.Fatal(err)
	}
	architect, err := claim.NewToken(projectToken, key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	givenAt := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	prB := record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "acme/widgets", Number: 87, Base: "main", HeadSHA: captureHead}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		open, err := records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, run := range open {
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		if err := records.DeletePlan(ctx, tx, key, 1); err != nil {
			return err
		}
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
			Source: record.PlanSourceOwner, GivenBy: architect, GivenAt: givenAt}
		tasks := []record.PlanTask{
			{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Do a.", State: record.TaskWaiting},
			{Issue: key, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Do b.", State: record.TaskWaiting},
			{Issue: key, Generation: 1, Task: "c", PlanVersion: 1, BlockText: "Merge.", State: record.TaskWaiting,
				Needs: []string{"a", "b"}},
		}
		steps := []record.PlanStep{
			{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "impl-a"},
			{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "reviewer", Type: "review", Agent: "rev-a"},
			{Issue: key, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "impl-b"},
			{Issue: key, Generation: 1, Task: "b", Position: 2, Role: "reviewer", Type: "review", Agent: "rev-b"},
			{Issue: key, Generation: 1, Task: "c", Position: 1, Role: "implementer", Type: "implementation", Agent: "impl-c"},
		}
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		for _, task := range []string{"a", "b"} {
			branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, key, 1, task))
			if err != nil {
				return err
			}
			if task == "b" {
				prB.Branch = branch
			}
			if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, task), record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning); err != nil {
				return err
			}
		}
		for _, step := range []struct {
			task  string
			token claim.Token
			entry int64
		}{{"b", revB, 2}, {"a", revA, 3}} {
			if _, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, step.task),
				record.TaskPlace{Kind: record.PlaceStep, Position: 2},
				record.RunStart{Claim: step.token, StartedAt: givenAt, Entry: record.RunEntry{Entry: step.entry},
					Record: func(record.StepRef) record.StepRecord {
						return record.StepRecord{Task: step.task, Step: 2, Kind: record.PlaceStep, Role: string(claim.RoleReviewer),
							Agent: string(step.token), Generation: 1, StartedAt: &givenAt}
					}}); err != nil {
				return err
			}
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, StepTask: "b", StepPlace: 2}); err != nil {
			return err
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, StepTask: "a", StepPlace: 2}); err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, prB)
	}); err != nil {
		t.Fatalf("seed two-task plan, phases and task b pull request: %v", err)
	}
	if want := "legion/" + key + ".b"; prB.Branch != want {
		t.Fatalf("task b's start gave it the branch %s, want %s: the premise of b's own pull request", prB.Branch, want)
	}
	for _, row := range []struct {
		token   claim.Token
		session string
	}{{revA, "ses-rev-a"}, {revB, "ses-rev-b"}} {
		if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'CAPTURE', $2, $2, 'reviewer', 1, $3, $4, 'working', 0, 0, 0, 0)
			on conflict (token) do update set session = excluded.session, session_file = excluded.session_file`,
			string(row.token), key, row.session, "/sessions/"+row.session+".jsonl"); err != nil {
			t.Fatalf("seed claim %s: %v", row.token, err)
		}
	}

	w := reviewReadRuntime(pool, "")
	reviewOf := func(id int64, session string) githubReview {
		r := githubReview{ID: id, Body: "ship it" + legionFooter(session, captureHead), State: "APPROVED",
			CommitID: captureHead, SubmittedAt: givenAt.Add(time.Minute)}
		r.User.Login = reviewReadApp
		return r
	}
	if _, ok, err := w.reviewToApply(ctx, githubrest.Client{}, prB, []githubReview{reviewOf(41, "ses-rev-a")}); err != nil || ok {
		t.Fatalf("task a's reviewer session on task b's pull request = (ok=%t, err=%v), want refused (false, nil)", ok, err)
	}
	got, ok, err := w.reviewToApply(ctx, githubrest.Client{}, prB, []githubReview{reviewOf(42, "ses-rev-b")})
	if err != nil || !ok || got.ID != 42 {
		t.Fatalf("task b's reviewer session on task b's pull request = (id=%d, ok=%t, err=%v), want accepted (42, true, nil)", got.ID, ok, err)
	}
}
