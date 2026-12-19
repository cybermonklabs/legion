package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// gateCheck is k1, a before_merge check, and gateCheckReworded the same check after its words
// moved.
const (
	gateCheck         = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\nThe gate answers at the pull request's head.\n:::\n"
	gateCheckReworded = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\nThe gate answers at the pull request's current head alone.\n:::\n"
)

// gateRig is an issue of acme/widgets with the Verification document verification, whose pull
// request #70 is open at headCommit, on a server whose GitHub answers check runs from github, and
// the merge bot's GateReader on that server's Deps. evidence is the snapshot's checks readinessAt
// hands the gate, as the bot hands the window's view of the asked pull request.
type gateRig struct {
	handler    http.Handler
	served     *server
	gate       *GateReader
	github     *ciEachHeadGitHub
	issue      string
	repo, base string
	evidence   mergebot.SnapshotChecks
}

// newGateRig is the gate's rig of an issue of acme/widgets whose Verification document is
// verification; the App's installation covers acme/widgets and each of more.
func newGateRig(t *testing.T, verification string, more ...string) gateRig {
	t.Helper()
	github := newCIEachHeadGitHub()
	repos := map[string]bool{"acme/widgets": true}
	for _, repo := range more {
		repos[repo] = true
	}
	handler, database, served := resultsGitHubServed(t, repos, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, github.serve)
	issue := issueInRepository(t, handler, "GATE", "acme/widgets", "The gate's answer at a head")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", verification)
	writeHead(t, database, "acme/widgets", 70, headCommit, "open", issue.Key)
	return gateRig{handler: handler, served: served, gate: NewGateReader(served.deps, nil), github: github, issue: issue.Key, repo: "acme/widgets"}
}

// pass records a pass of check at commit, and answers its id.
func (r gateRig) pass(t *testing.T, check, commit string) string {
	t.Helper()
	response := recordResult(t, r.handler, r.issue, resultBody(check, "pass", commit, nil))
	if response.Code != http.StatusCreated {
		t.Fatalf("record a pass of %s at %s: status=%d body=%s", check, commit, response.Code, response.Body.String())
	}
	return decodeBody[recordedResult](t, response).Result.ID
}

// head stores the pull request number of the rig's repository on branch at commit, attributed to
// the rig's issue: open, or merged at mergedAt.
func (r gateRig) head(t *testing.T, number int, branch, commit string, mergedAt *time.Time) {
	t.Helper()
	r.headIn(t, r.repo, number, branch, commit, mergedAt)
}

// headIn is head for a pull request of repo.
func (r gateRig) headIn(t *testing.T, repo string, number int, branch, commit string, mergedAt *time.Time) {
	t.Helper()
	head := delivery.PullRequestHead{Repo: repo, Number: number, HeadRef: branch, HeadSHA: commit, BaseRef: "main",
		IssueKey: &r.issue, AttributionSource: "title", AttributionComplete: true, State: "open",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)}
	if mergedAt != nil {
		head.State, head.MergedAt = "merged", mergedAt
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), r.served.deps.Store.Pool, nil, head); err != nil {
		t.Fatalf("store the head of %s#%d: %v", repo, number, err)
	}
}

func (r gateRig) readinessAt(t *testing.T, head string, number int) (mergebot.IssueResults, mergebot.Readiness) {
	t.Helper()
	results, err := r.gate.ResultsAt(t.Context(), r.issue, head, r.repo, r.base, number, r.evidence)
	if err != nil {
		t.Fatalf("the gate's answer of %s at %s: %v", r.issue, head, err)
	}
	priority := 1
	own := deliveryrank.Base{Issue: r.issue, Project: "GATE", Board: "a"}
	pr := mergewindow.PullRequest{Number: number, Head: head, FactsHead: head, ChecksHead: head, HeadRef: "b70", BaseRef: "main",
		Approvals: []mergewindow.Approval{{Reviewer: "alice", Commit: head, Proof: mergewindow.Readiness{Ready: true}}}, PassedChecks: []string{mergebot.CIOKCheck}, SuccessfulChecks: []string{mergebot.CIOKCheck, "pr-title", "private-names"},
		Mergeable: mergewindow.MergeableYes, Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: r.issue,
			Project: "GATE", Priority: &priority, BoardRank: "a", Ranked: deliveryrank.Ranked{Own: own, Effective: own}}}
	return results, mergebot.Ready(pr, mergewindow.Admission{Number: number, Head: head, Kind: mergewindow.Free}, results, nil, "main", mergewindow.ApprovalCheck{})
}

func TestTheGateAnswerAtAHead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, verification, head string
		// arrange records the results of the case.
		arrange func(t *testing.T, r gateRig)
		// evidence is the snapshot's checks of the pull request at head (gateRig.evidence).
		evidence mergebot.SnapshotChecks
		ready    bool
	}{
		{name: "a pass at the current head", verification: gateCheck, head: headCommit, ready: true,
			arrange: func(t *testing.T, r gateRig) { r.pass(t, "k1", headCommit) }},
		{name: "a pass at an older head", verification: gateCheck, head: newHeadCommit,
			arrange: func(t *testing.T, r gateRig) {
				r.pass(t, "k1", headCommit)
				writeHead(t, r.served.deps.Store, "acme/widgets", 70, newHeadCommit, "open", r.issue)
			}},
		{name: "a retracted pass", verification: gateCheck, head: headCommit,
			arrange: func(t *testing.T, r gateRig) {
				id := r.pass(t, "k1", headCommit)
				if response := retractAsPerson(t, r.handler, id, "The run was against the wrong branch."); response.Code != http.StatusCreated {
					t.Fatalf("retract %s: status=%d body=%s", id, response.Code, response.Body.String())
				}
			}},
		{name: "a pass whose check words moved", verification: gateCheck, head: headCommit,
			arrange: func(t *testing.T, r gateRig) {
				r.pass(t, "k1", headCommit)
				uploadDocument(t, r.handler, "/api/v1/issues/"+r.issue, "verification.md", gateCheckReworded)
			}},
		{name: "a check CI proves, whose run passed at the head", verification: ciEachHeadVerification, head: headCommit, ready: true,
			evidence: mergebot.SnapshotChecks{Head: headCommit, Successful: []string{mergebot.CIOKCheck, "go-checks"}},
			arrange: func(t *testing.T, r gateRig) {
				r.github.set("acme/widgets", headCommit, completedRun(81, "go-checks", "success"))
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newGateRig(t, row.verification)
			r.evidence = row.evidence
			row.arrange(t, r)
			results, readiness := r.readinessAt(t, row.head, 70)
			if row.ready {
				if !readiness.Ready || !results.Read || len(results.Failing) != 0 {
					t.Fatalf("at %s the gate answers %+v and the bot reads %+v; want the pull request ready", row.head, results, readiness)
				}
				return
			}
			if readiness.Ready || readiness.Reason != mergebot.LeftOutIssueResultsNotPassed || !slices.Equal(results.Failing, []string{"k1"}) {
				t.Fatalf("at %s the gate answers %+v and the bot reads %+v; want k1 failing and the pull request left out for its issue's results",
					row.head, results, readiness)
			}
		})
	}
	t.Run("a missing issue", func(t *testing.T) {
		t.Parallel()
		r := newGateRig(t, gateCheck)
		if results, err := r.gate.ResultsAt(t.Context(), "GATE-404", headCommit, r.repo, r.base, 70, mergebot.SnapshotChecks{}); err == nil {
			t.Fatalf("the gate's answer of an issue that does not exist is %+v; want an error", results)
		}
	})
}

// TestTheGateRequiresACheckWhoseCIRepoIsNoRepositoryAtEveryHead holds the gate closed for a check
// whose ci_repo the rule of ci_repo refuses, which only a browser write can leave until settlement
// removes it: with no pass, it blocks a pull request of every repository, as a check with a blank
// ci_repo does. A valid ci_repo of another repository is the control: no check of that pull
// request.
func TestTheGateRequiresACheckWhoseCIRepoIsNoRepositoryAtEveryHead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		ciRepo string
		want   []string
	}{
		{"acme", []string{"c1"}},
		{"acme/widgets/extra", []string{"c1"}},
		{"acme/..", []string{"c1"}},
		{"acme/widgets", nil},
	} {
		t.Run(row.ciRepo, func(t *testing.T) {
			t.Parallel()
			check := displaymodel.CheckBlock{BlockID: "c1", When: docs.CheckWhenBeforeMerge, CIRepo: row.ciRepo,
				PassStands: displaymodel.CheckPassStands{Answer: model.PassStandsNo}}
			if got := gateResultsOf([]displaymodel.CheckBlock{check}, nil, gateHead{commit: headCommit, repo: "acme/gadgets"}); !slices.Equal(got.Failing, row.want) {
				t.Errorf("at an acme/gadgets pull request, c1 with ci_repo %q and no pass: the gate answers failing %v, want %v", row.ciRepo, got.Failing, row.want)
			}
		})
	}
}

// TestTheGateFailsACheckTheReadCannotPlaceOrConfirm holds the gate to three answers of the
// ordinary read. Where that read could not learn which pull requests carry a result's commit, it
// answers the check unknown for read_failed, and the gate fails it, even where the read at head,
// or the check's subject at head, holds a pass, and answers the results not read: whether the bot
// would take the pull request is not known. Where a check's branches match no pull request, the
// read places it at no head and answers no (no_pull_request_on_branches), and the gate fails it
// at every pull request. Where a push landed after the bot's snapshot, the head it asks about is
// no head the read knows, so a branch check whose subjects are elsewhere is required there and
// fails rather than being skipped. Those two leave the results read. The controls are the branch
// check answered yes at its subject, and one whose subjects are elsewhere asked about at another
// head the read knows.
func TestTheGateFailsACheckTheReadCannotPlaceOrConfirm(t *testing.T) {
	t.Parallel()
	branches := []string{"legion/GATE-1-p1"}
	number := 70
	passingSubject := []model.PassStandsSubject{{Basis: model.CheckBasis{Kind: model.CheckBasisPullRequest, PullRequest: &number, Commit: headCommit}, Answer: model.PassStandsYes}}
	subjectElsewhere := []model.PassStandsSubject{{Basis: model.CheckBasis{Kind: model.CheckBasisPullRequest, PullRequest: &number, Commit: newHeadCommit}, Answer: model.PassStandsYes}}
	for _, row := range []struct {
		name     string
		branches []string
		live     displaymodel.CheckPassStands
		known    bool
		want     []string
		read     bool
	}{
		{"a check of the whole issue the read cannot confirm, passing at head", nil,
			displaymodel.CheckPassStands{Answer: model.PassStandsUnknown, Reason: model.PassStandsReasonReadFailed}, true, []string{"c1"}, false},
		{"a branch check the read cannot confirm, whose subject at head passes", branches,
			displaymodel.CheckPassStands{Answer: model.PassStandsUnknown, Reason: model.PassStandsReasonReadFailed, Subjects: passingSubject}, true, []string{"c1"}, false},
		{"a branch check whose branches match no pull request", branches,
			displaymodel.CheckPassStands{Answer: model.PassStandsNo, Reason: model.ReasonNoPullRequestOnBranches}, true, []string{"c1"}, true},
		{"a branch check whose subject is elsewhere, at a head the read does not know (a push after the snapshot)", branches,
			displaymodel.CheckPassStands{Answer: model.PassStandsYes, Subjects: subjectElsewhere}, false, []string{"c1"}, true},
		{"control: a branch check whose subject is elsewhere, at another head the read knows", branches,
			displaymodel.CheckPassStands{Answer: model.PassStandsYes, Subjects: subjectElsewhere}, true, nil, true},
		{"control: a branch check whose subject at head passes", branches,
			displaymodel.CheckPassStands{Answer: model.PassStandsYes, Subjects: passingSubject}, true, nil, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			atHead := displaymodel.CheckBlock{BlockID: "c1", When: docs.CheckWhenBeforeMerge, Branches: row.branches,
				PassStands: displaymodel.CheckPassStands{Answer: model.PassStandsYes}}
			live := atHead
			live.PassStands = row.live
			widgets := "acme/widgets"
			got := gateResultsOf([]displaymodel.CheckBlock{atHead}, []displaymodel.CheckBlock{live},
				gateHead{commit: headCommit, repo: widgets, number: number, issueRepo: &widgets, known: row.known})
			if !slices.Equal(got.Failing, row.want) {
				t.Errorf("the gate answers failing %v, want %v", got.Failing, row.want)
			}
			if got.Read != row.read {
				t.Errorf("the gate answers the results read %t, want %t", got.Read, row.read)
			}
		})
	}
}

// TestTheGateLeavesTheResultsUnreadWhereAReadAtThePullRequestFailed holds the gate to answer its
// results not read wherever the answer that decides a check is a read that failed: the check read
// at head, where no ordinary read decides it, and the ordinary read's subject at the requested
// pull request and head. Failing still names the check, so the bot's own group leaves the pull
// request out, while the window takes a lower pull request that conflicts with it as not judged
// rather than free. The controls are a check with no result at head, which fails with its results
// read, and two branch checks whose read at head failed but which the ordinary read decides: one
// whose subject at head passes, and one it places at other heads.
func TestTheGateLeavesTheResultsUnreadWhereAReadAtThePullRequestFailed(t *testing.T) {
	t.Parallel()
	branches := []string{"legion/GATE-1-p1"}
	number := 70
	readFailed := displaymodel.CheckPassStands{Answer: model.PassStandsUnknown, Reason: model.PassStandsReasonReadFailed}
	atHeadBasis := model.CheckBasis{Kind: model.CheckBasisPullRequest, PullRequest: &number, Commit: headCommit}
	unreadSubject := displaymodel.CheckPassStands{Answer: model.PassStandsUnknown,
		Subjects: []model.PassStandsSubject{{Basis: atHeadBasis, Answer: model.PassStandsUnknown, Reason: model.PassSubjectReasonReadFailed}}}
	passingSubject := displaymodel.CheckPassStands{Answer: model.PassStandsYes,
		Subjects: []model.PassStandsSubject{{Basis: atHeadBasis, Answer: model.PassStandsYes}}}
	subjectElsewhere := displaymodel.CheckPassStands{Answer: model.PassStandsYes,
		Subjects: []model.PassStandsSubject{{Basis: model.CheckBasis{Kind: model.CheckBasisPullRequest, PullRequest: &number, Commit: newHeadCommit}, Answer: model.PassStandsYes}}}
	for _, row := range []struct {
		name     string
		branches []string
		atHead   displaymodel.CheckPassStands
		live     *displaymodel.CheckPassStands
		want     []string
		read     bool
	}{
		{"a check whose read at head failed, where no check names branches", nil, readFailed, nil, []string{"c1"}, false},
		{"a check of the whole issue whose read at head failed, with no subject at head", nil, readFailed,
			&displaymodel.CheckPassStands{Answer: model.PassStandsYes}, []string{"c1"}, false},
		{"a branch check whose subject at head could not be read", branches, displaymodel.CheckPassStands{Answer: model.PassStandsYes},
			&unreadSubject, []string{"c1"}, false},
		{"a check of the whole issue whose subject at head could not be read", nil, displaymodel.CheckPassStands{Answer: model.PassStandsYes},
			&unreadSubject, []string{"c1"}, false},
		{"control: a check with no result at head", nil, displaymodel.CheckPassStands{Answer: model.PassStandsNo, Reason: model.PassStandsReasonNoResult},
			nil, []string{"c1"}, true},
		{"control: a branch check whose read at head failed, whose subject at head passes", branches, readFailed,
			&passingSubject, nil, true},
		{"control: a branch check whose read at head failed, whose subjects are at other heads", branches, readFailed,
			&subjectElsewhere, nil, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			atHead := displaymodel.CheckBlock{BlockID: "c1", When: docs.CheckWhenBeforeMerge, Branches: row.branches, PassStands: row.atHead}
			var live []displaymodel.CheckBlock
			if row.live != nil {
				current := atHead
				current.PassStands = *row.live
				live = []displaymodel.CheckBlock{current}
			}
			widgets := "acme/widgets"
			got := gateResultsOf([]displaymodel.CheckBlock{atHead}, live,
				gateHead{commit: headCommit, repo: widgets, number: number, issueRepo: &widgets, known: true})
			if !slices.Equal(got.Failing, row.want) {
				t.Errorf("the gate answers failing %v, want %v", got.Failing, row.want)
			}
			if got.Read != row.read {
				t.Errorf("the gate answers the results read %t, want %t", got.Read, row.read)
			}
		})
	}
}

// A subject without a repository cannot be ruled out when the issue itself resolves to none.
func TestTheGateFailsWhenTheSubjectsRepositoryIsUnknown(t *testing.T) {
	t.Parallel()
	number, otherNumber := 70, 71
	ownRepo := "acme/widgets"
	for _, row := range []struct {
		name      string
		branches  []string
		issueRepo *string
		subject   model.CheckBasis
		answer    string
		want      []string
	}{
		{"branch check, unknown repository, failing subject", []string{"part"}, nil, model.CheckBasis{PullRequest: &number, Commit: headCommit}, model.PassStandsNo, []string{"p1"}},
		{"branch check, unknown repository, passing subject", []string{"part"}, nil, model.CheckBasis{PullRequest: &number, Commit: headCommit}, model.PassStandsYes, []string{"p1"}},
		{"branch check, known matching repository", []string{"part"}, &ownRepo, model.CheckBasis{PullRequest: &number, Commit: headCommit}, model.PassStandsNo, []string{"p1"}},
		{"branch check, known matching repository and passing subject", []string{"part"}, &ownRepo, model.CheckBasis{PullRequest: &number, Commit: headCommit}, model.PassStandsYes, nil},
		{"branch check, known other repository", []string{"part"}, nil, model.CheckBasis{Repo: "acme/gadgets", PullRequest: &number, Commit: headCommit}, model.PassStandsNo, nil},
		{"branch check, unknown repository but other number", []string{"part"}, nil, model.CheckBasis{PullRequest: &otherNumber, Commit: headCommit}, model.PassStandsNo, nil},
		{"branch check, unknown repository but other commit", []string{"part"}, nil, model.CheckBasis{PullRequest: &number, Commit: newHeadCommit}, model.PassStandsNo, nil},
		{"whole-issue check, unknown repository, passing subject", nil, nil, model.CheckBasis{PullRequest: &number, Commit: headCommit}, model.PassStandsYes, []string{"p1"}},
		{"whole-issue check, known matching repository and passing subject", nil, &ownRepo, model.CheckBasis{PullRequest: &number, Commit: headCommit}, model.PassStandsYes, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			check := displaymodel.CheckBlock{BlockID: "p1", When: docs.CheckWhenBeforeMerge,
				Branches: row.branches, PassStands: displaymodel.CheckPassStands{Answer: model.PassStandsYes}}
			live := check
			live.PassStands.Subjects = []model.PassStandsSubject{{Basis: row.subject, Answer: row.answer}}
			got := gateResultsOf([]displaymodel.CheckBlock{check}, []displaymodel.CheckBlock{live},
				gateHead{commit: headCommit, repo: ownRepo, number: number, issueRepo: row.issueRepo, known: true})
			if !slices.Equal(got.Failing, row.want) {
				t.Errorf("gate answers failing %v, want %v", got.Failing, row.want)
			}
		})
	}
}

// TestTheGateAnswerAtASHA256Head: the merge bot asks the gate (ResultsAt) at the head GitHub reports
// for an open pull request, 64 lowercase hex digits in a SHA-256 repository, and the gate answers
// it as it answers a 40-digit head: a pass of k1 recorded at that head makes the pull request
// ready. A head of 63 digits, or an upper-case one, is still refused before any read. It fails
// where the gate's head check takes 40 digits alone, which refuses the SHA-256 head with
// INVALID_QUERY, so the bot could never land a pull request of such a repository.
func TestTheGateAnswerAtASHA256Head(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("c7", 32)
	r := newGateRig(t, gateCheck)
	writeHead(t, r.served.deps.Store, "acme/widgets", 70, head, "open", r.issue)
	r.pass(t, "k1", head)
	results, readiness := r.readinessAt(t, head, 70)
	if !readiness.Ready || !results.Read || len(results.Failing) != 0 {
		t.Fatalf("at the 64-digit head %s the gate answers %+v and the bot reads %+v; want the pull request ready", head, results, readiness)
	}
	for _, refused := range []string{head[:63], strings.ToUpper(head)} {
		if got, err := r.gate.ResultsAt(t.Context(), r.issue, refused, r.repo, r.base, 70, mergebot.SnapshotChecks{}); err == nil {
			t.Errorf("the gate's answer at %q is %+v; want a refusal", refused, got)
		}
	}
}
