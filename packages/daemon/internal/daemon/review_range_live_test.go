//go:build e2e

// The live proof's driver for the commit a later review round is told: the task the daemon prompts
// the reviewer with in its second review round holds ` Last reviewed commit: <sha>.`, the head the
// reviewer's own deciding review of the first round read (record.PhaseRow.ReviewedHead, which
// workflow's review writes and workflow's namingTheReviewRound names), and the task of the first
// round names `none` in that sentence. scripts/e2e/review-range.sh builds this driver with `-tags
// e2e` and owns the nats-server and the PostgreSQL it runs against.
//
// The rig is the handoff records proof's (startOnDispatch, in handoff_records_live_test.go): the
// real Dispatch server of the checkout on a database of its own, the whole daemon booted with
// dispatch_url at it, each role's completion carrying its report, which the daemon writes as the
// handoff under the session its claim registered, and each claim driven over the daemon's worker
// stream as its pane's shim drives it (handoffClaimant), the task it is prompted with read as the
// shim reads it. The reviewer submits its review through the daemon's review submission route with
// a grant of its claim, as its submit_review does (daemon.submitReview), before it completes: the
// daemon posts it as the review App to GitHub's stand-in at the head the record holds and records
// it under the reviewer's claim, the claim's session, that head and the entry the claim served,
// which is what makes it the reviewer's own review (workflow's byReviewer). A review the review App
// posted that the daemon holds no record of, as another Legion role posting under the same login
// would, is set aside and records none (publishReviewAs). The implementer's push and GitHub's
// synchronize move that head before the second round (publishPushOf, publishSynchronizeOf), so the
// commit the second round is told is not the head it reviews, and the daemon starts the reviewer
// again at that head before its round-2 task (roundTwo, relaunchClaimant). GitHub's REST API is
// reviewRangeGitHub; no agent runs. The
// three issues and their pull requests are seeded in testing through the store (seedIssues), each
// with its tester's launch for the boot to relaunch.
//
// Each check reads the reviewer's task of its round, and first holds that it is that task: it says
// `Phase: reviewing.` and names the tester's handoff of that round by its version. Without that, a
// check of a task naming no commit would pass on a task of another round.
package daemon

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

type reviewRangeLive struct {
	*handoffRecordsLive
	pulls                  *reviewRangeGitHub
	walked, control, other *reviewRangeIssue
	seq, reviewID          int64
}

type reviewRangeIssue struct {
	key, name        string
	number           int
	first, second    string
	tester, reviewer *handoffClaimant
	task             string
}

// TestReviewRangeLive drives the proof's four checks against one booted daemon and one Dispatch.
//
//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
func TestReviewRangeLive(t *testing.T) {
	fixtureenv.Live(t)
	r := newReviewRangeLive(t)
	r.step("round-1-names-no-commit", r.roundOneNamesNoCommit)
	r.step("round-2-names-the-commit-of-round-1", r.roundTwoNamesTheCommitOfRoundOne)
	r.step("control-no-record-no-commit", r.controlNoRecordNoCommit)
	r.step("other-session-records-no-commit", r.otherSessionRecordsNoCommit)
}

func newReviewRangeLive(t *testing.T) *reviewRangeLive {
	t.Helper()
	r, issues := startReviewRange(t, "scripts/e2e/review-range.sh", "RR", "Review range live proof",
		reviewRangeTitled{"walked", "a later review round names the commit the round before it read"},
		reviewRangeTitled{"control", "the control whose record loses that commit between its rounds"},
		reviewRangeTitled{"other", "another session's verdict leaves no reviewed head behind"})
	r.walked, r.control, r.other = issues[0], issues[1], issues[2]
	return r
}

type reviewRangeTitled struct {
	name, title string
}

func startReviewRange(t *testing.T, script, prefix, name string, titled ...reviewRangeTitled) (*reviewRangeLive, []*reviewRangeIssue) {
	t.Helper()
	r := &reviewRangeLive{handoffRecordsLive: startOnDispatch(t, script, prefix, name)}
	number, err := strconv.ParseInt(randomSuffix(t)[:6], 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	issues := make([]*reviewRangeIssue, len(titled))
	seeds := make([]dispatchSeed, len(titled))
	for i, issue := range titled {
		issues[i] = r.newIssue(issue.name, issue.title, int(number)+i+1)
		seeds[i] = dispatchSeed{key: issues[i].key, phase: phase.Testing, role: claim.RoleTester, pr: issues[i].number, head: issues[i].first}
	}
	r.pulls = newReviewRangeGitHub(t, issues...)
	r.github = r.pulls.url
	r.seedIssues(seeds)
	r.boot()
	return r, issues
}

func (r *reviewRangeLive) newIssue(name, title string, number int) *reviewRangeIssue {
	key := r.createIssue(title, "in_progress", []string{"legion"})
	return &reviewRangeIssue{key: key, name: name, number: number,
		first: headCommit(key, "review round 1"), second: headCommit(key, "review round 2")}
}

func (r *reviewRangeLive) roundOneNamesNoCommit() {
	task := r.roundOne(r.walked)
	r.namesNoCommit("the reviewer's task of round 1", task)
	r.note("the task ends ` %s: none.`", reviewround.CommitLabel)
}

func (r *reviewRangeLive) namesNoCommit(what, task string) {
	r.t.Helper()
	want := reviewround.RoundSentence("")
	if !strings.HasSuffix(task, want) || strings.Count(task, reviewround.CommitLabel) != 1 {
		r.t.Fatalf("%s = %q, want it to end with %q and to name %q once: its record holds no reviewed commit", what, task, want, reviewround.CommitLabel)
	}
}

func (r *reviewRangeLive) roundTwoNamesTheCommitOfRoundOne() {
	issue := r.walked
	r.requestChanges(issue)
	task := r.roundTwo(issue, issue.second)
	want := " " + reviewround.CommitLabel + ": " + issue.first + "."
	if !strings.Contains(task, want) {
		r.t.Fatalf("the reviewer's task of round 2 = %q, want it to hold %q, the head its review of round 1 read", task, want)
	}
	r.note("the task holds %q, the head round 1's review read, while the pull request is at %s", want, issue.second)
}

func (r *reviewRangeLive) controlNoRecordNoCommit() {
	issue := r.control
	task := r.roundOne(issue)
	r.namesNoCommit("the control's reviewer task of round 1", task)
	r.requestChanges(issue)
	if got := r.reviewedHead(issue.key); got != issue.first {
		r.t.Fatalf("phases.reviewed_head of %s's reviewer before the clear = %q, want %s, the head its review of round 1 read", issue.key, got, issue.first)
	}
	tag, err := r.st.Pool().Exec(context.Background(), "update phases set reviewed_head = '', reviewed_heads = '{}'::jsonb where issue = $1 and role = $2", issue.key, string(claim.RoleReviewer))
	if err != nil || tag.RowsAffected() != 1 {
		r.t.Fatalf("clear phases.reviewed_head of %s's reviewer = %v rows, %v; want 1 row and no error", issue.key, tag.RowsAffected(), err)
	}
	if got := r.reviewedHead(issue.key); got != "" {
		r.t.Fatalf("phases.reviewed_head of %s's reviewer after the clear = %q, want \"\"", issue.key, got)
	}
	r.note("cleared phases.reviewed_head of %s's reviewer; it now reads \"\"", issue.key)
	task = r.roundTwo(issue, issue.second)
	r.namesNoCommit("the control's reviewer task of round 2", task)
	r.note("the task ends ` %s: none.`", reviewround.CommitLabel)
}

func (r *reviewRangeLive) otherSessionRecordsNoCommit() {
	issue := r.other
	task := r.roundOne(issue)
	r.namesNoCommit("the other issue's reviewer task of round 1", task)
	r.seq++
	r.reviewID++
	r.publishReviewAs(issue.number, "changes_requested", issue.first, r.seq, r.reviewID)
	r.note("published a review App REQUEST_CHANGES of #%d at head %s that the daemon holds no record of", issue.number, issue.first)
	if got := r.issue(issue.key).Phase; got != phase.Reviewing {
		r.t.Fatalf("%s after a review the daemon holds no record of is in %s, want reviewing: it is nobody's review, so it decides nothing", issue.key, got)
	}
	r.note("read back: %s is still in reviewing after the review the daemon holds no record of", issue.key)
	if got := r.reviewedHead(issue.key); got != "" {
		r.t.Fatalf("phases.reviewed_head of %s's reviewer after a review the daemon holds no record of = %q, want \"\"", issue.key, got)
	}
	r.note("phases.reviewed_head of %s's reviewer reads \"\" after the review the daemon holds no record of", issue.key)
}

func (r *reviewRangeLive) roundOne(issue *reviewRangeIssue) string {
	issue.tester = r.claimant(claim.RoleTester, issue.key, "ses_"+issue.name+"_tester")
	issue.tester.awaitPrompt("Phase: testing.", "Resume the existing phase work.")
	test := r.pass(issue, 1)
	issue.reviewer = r.claimant(claim.RoleReviewer, issue.key, "ses_"+issue.name+"_reviewer")
	issue.task = issue.reviewer.awaitPrompt("Phase: reviewing.", handoffLine(issue.key, "test", test.Version)).Message
	r.note("round 1: the reviewer's shim was prompted: %q", issue.task)
	return issue.task
}

func (r *reviewRangeLive) requestChanges(issue *reviewRangeIssue) {
	submitted := r.d.submitReview(api.ReviewSubmitRequest{GrantID: issue.reviewer.grant(), Event: record.ReviewRequestChanges,
		Body: "Changes needed at " + issue.first + "."})
	if submitted.Head != issue.first {
		r.t.Fatalf("the daemon posted %s's request for changes at %s, want %s", issue.key, submitted.Head, issue.first)
	}
	r.note("the reviewer submitted its REQUEST_CHANGES of #%d through the daemon: review %d at head %s", issue.number, submitted.ReviewID, submitted.Head)
	r.waitPhase(issue.key, phase.Implementing)
	recorded := r.issue(issue.key).SubmittedReviews
	if len(recorded) == 0 || recorded[0].ReviewID != submitted.ReviewID || recorded[0].Event != record.ReviewRequestChanges ||
		recorded[0].Claim != string(issue.reviewer.token) || recorded[0].Session != issue.reviewer.session || recorded[0].Head != issue.first {
		r.t.Fatalf("%s's submittedReviews = %+v, want review %d first: request_changes by %s as session %s at %s",
			issue.key, recorded, submitted.ReviewID, issue.reviewer.token, issue.reviewer.session, issue.first)
	}
	r.note("read back: %s is back in implementing; its submittedReviews names review %d of claim %s, session %s, at %s, entry %d; phases.reviewed_head of its reviewer is %q",
		issue.key, recorded[0].ReviewID, recorded[0].Claim, recorded[0].Session, recorded[0].Head, recorded[0].Entry, r.reviewedHead(issue.key))
	issue.reviewer.endTurn()
}

func (r *reviewRangeLive) roundTwo(issue *reviewRangeIssue, head string) string {
	t := r.t
	moved := head != issue.first
	implementer := r.claimant(claim.RoleImplementer, issue.key, "ses_"+issue.name+"_implementer")
	implementer.awaitPrompt("Phase: implementing.")
	if moved {
		r.pulls.head(issue.key, head)
		r.publishPushOf(issue.key, issue.first, head)
		r.publishSynchronizeOf(issue.number, issue.key, head, "main", "the pull request of "+issue.key, time.Now())
		if got := r.pullRequestHead(issue.key); got != head {
			t.Fatalf("the head the record holds for %s after the push = %q, want %s", issue.key, got, head)
		}
		r.note("published the implementer's push of %s onto %s and GitHub's synchronize; the record holds the pull request at %s", head, issue.first, head)
	}
	report := string(r.smallBody(issue.key, "implement", "round 2"))
	status, failure := implementer.complete(api.HandoffCompleteRequest{Summary: "implemented round 2", Commit: head, Report: report})
	if status != http.StatusOK {
		t.Fatalf("the implementer's completion of round 2 at %s = %d %+v, want 200", head, status, failure)
	}
	implement := r.recorded(issue.key, "implement", 1, implementer.session, report)
	implementer.endTurn()
	r.waitPhase(issue.key, phase.Testing)
	if got := r.pullRequestHead(issue.key); got != head {
		t.Fatalf("the head the record holds for %s in round 2 = %q, want %s", issue.key, got, head)
	}
	r.note("the implementer completed at %s with its report, which the daemon wrote as implement version %d; read back: %s is in testing, its pull request at %s",
		head, implement.Version, issue.key, head)
	issue.tester.awaitPrompt("Phase: testing.", handoffLine(issue.key, "implement", implement.Version))
	test := r.pass(issue, 2)
	if moved {
		issue.reviewer = r.relaunchClaimant(issue.reviewer)
		r.note("round 2: %s's reviewer is ready after relaunch at generation %d", issue.key, issue.reviewer.generation)
	}
	issue.task = issue.reviewer.awaitPrompt("Phase: reviewing.", handoffLine(issue.key, "test", test.Version)).Message
	r.note("round 2: the reviewer's shim of generation %d was prompted: %q", issue.reviewer.generation, issue.task)
	return issue.task
}

func (r *reviewRangeLive) pass(issue *reviewRangeIssue, round int) handoffRecord {
	t := r.t
	t.Helper()
	report := string(r.smallBody(issue.key, "test", fmt.Sprintf("round %d passes", round)))
	status, failure := issue.tester.complete(api.HandoffCompleteRequest{Summary: "tested", Verdict: "pass", Report: report})
	if status != http.StatusOK {
		t.Fatalf("the tester's passing completion of round %d = %d %+v, want 200", round, status, failure)
	}
	test := r.recorded(issue.key, "test", round, issue.tester.session, report)
	issue.tester.endTurn()
	r.waitPhase(issue.key, phase.Reviewing)
	r.note("round %d: the tester passed with its report, which the daemon wrote as test version %d; read back: %s is in reviewing", round, test.Version, issue.key)
	return test
}

func (r *reviewRangeLive) reviewedHead(key string) string {
	r.t.Helper()
	var head string
	if err := r.st.Pool().QueryRow(context.Background(), "select reviewed_head from phases where issue = $1 and role = $2", key, string(claim.RoleReviewer)).Scan(&head); err != nil {
		r.t.Fatalf("read phases.reviewed_head of %s's reviewer: %v", key, err)
	}
	return head
}

func (r *reviewRangeLive) pullRequestHead(key string) string {
	r.t.Helper()
	var head string
	if err := r.st.Pool().QueryRow(context.Background(), "select head_sha from pull_requests where issue = $1", key).Scan(&head); err != nil {
		r.t.Fatalf("read the head of %s's pull request: %v", key, err)
	}
	return head
}

type reviewRangeGitHub struct {
	url     string
	reviews githubReviews
	mu      sync.Mutex
	pulls   map[string]*reviewRangePull
}

type reviewRangePull struct {
	number     int
	head, base string
}

func newReviewRangeGitHub(t *testing.T, issues ...*reviewRangeIssue) *reviewRangeGitHub {
	t.Helper()
	g := &reviewRangeGitHub{pulls: map[string]*reviewRangePull{}}
	for _, issue := range issues {
		g.pulls[claim.IssueBranch(issue.key)] = &reviewRangePull{number: issue.number, head: issue.first, base: headCommit(issue.key, "review base")}
	}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: g.ServeHTTP})
	return g
}

func (g *reviewRangeGitHub) head(key, sha string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls[claim.IssueBranch(key)].head = sha
}

func (g *reviewRangeGitHub) base(key string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.pulls[claim.IssueBranch(key)].base
}

func (g *reviewRangeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if g.reviews.serve(w, r) {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	rest, isRepository := strings.CutPrefix(r.URL.Path, "/repos/")
	switch parts := strings.Split(rest, "/"); {
	case r.Method == http.MethodGet && isRepository && len(parts) == 2:
		_, _ = io.WriteString(w, `{"full_name":"`+parts[0]+"/"+parts[1]+`","default_branch":"main"}`)
	case r.Method == http.MethodGet && isRepository && len(parts) == 3 && parts[2] == "pulls":
		_, branch, _ := strings.Cut(r.URL.Query().Get("head"), ":")
		pull, open := g.pulls[branch]
		if !open {
			_, _ = io.WriteString(w, `[]`)
			return
		}
		repo := parts[0] + "/" + parts[1]
		_, _ = fmt.Fprintf(w, `[{"number":%d,"state":"open","head":{"ref":%q,"sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":%q}},"updated_at":"2026-10-28T00:00:00Z"}]`,
			pull.number, branch, pull.head, repo, repo)
	case r.Method == http.MethodGet && isRepository && len(parts) == 4 && parts[2] == "pulls":
		for branch, pull := range g.pulls {
			if strconv.Itoa(pull.number) == parts[3] {
				writeOpenPull(w, parts[0]+"/"+parts[1], pull.number, branch, pull.head, pull.base)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	default:
		if answerRoleFileRead(w, r) {
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}
}
