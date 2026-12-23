package api

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// gateCheck is k1, a before_merge check, and gateCheckReworded the same check after its words
// moved. gateBranchCheck, gateBranchCheckReworded and gateBranchCICheck are gateCheck,
// gateCheckReworded and ciEachHeadVerification naming gateBranch, the branch a row opens pull
// request #70 on. While no check of an issue names branches, a check that names no branch and has
// no result at the head keeps no pull request out (the owner's interim, gateResultsOf), so a row
// that holds a check to the rule of a pass at the head names a branch.
const (
	gateCheck               = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\nThe gate answers at the pull request's head.\n:::\n"
	gateCheckReworded       = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\nThe gate answers at the pull request's current head alone.\n:::\n"
	gateBranch              = "legion/GATE-1-p1"
	gateBranchCheck         = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" branches=\"" + gateBranch + "\"}\nThe gate answers at the pull request's head.\n:::\n"
	gateBranchCheckReworded = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" branches=\"" + gateBranch + "\"}\nThe gate answers at the pull request's current head alone.\n:::\n"
	gateBranchCICheck       = ":::check{#c1 negative_control=\"A build whose server does not build.\" ci_check=\"go-checks\" branches=\"" + gateBranch + "\"}\n" +
		"The server builds at the head.\n:::\n"
)

// gateCIJobCheck is k1, a check CI proves from the go-checks job, and gateCIOKCheck the same check
// proved from ci-ok's run, as a Verification document written before contracts.CIOKEvidenceEnd
// still holds it (gateRig.holdCIOKCheck).
const (
	gateCIJobCheck = ":::check{#k1 negative_control=\"A build whose server does not build.\" ci_check=\"go-checks\"}\nThe server builds at the head.\n:::\n"
	gateCIOKCheck  = ":::check{#k1 negative_control=\"A build whose server does not build.\" ci_check=\"ci-ok\"}\nThe server builds at the head.\n:::\n"
)

// gateRig is an issue of acme/widgets with the Verification document verification, whose pull
// request #70 is open at headCommit, on a server whose Dispatch CI record github.record writes and
// whose GitHub keeps each request the server sends it in github.counter, and the merge bot's
// GateReader on that server's Deps.
type gateRig struct {
	handler    http.Handler
	served     *server
	gate       *GateReader
	github     *ciEachHeadGitHub
	issue      string
	repo, base string
}

// gitHubRequests is each request the rig's GitHub took, as "<method> <path>", in the order it took
// them.
func (r gateRig) gitHubRequests() []string {
	var all []string
	for _, request := range r.github.counter.Requests() {
		all = append(all, request.Method+" "+request.Path)
	}
	return all
}

// newGateRig is the gate's rig of an issue of acme/widgets whose Verification document is
// verification; the App's installation covers acme/widgets and each of more. Its document service
// admits a browser peer, the one writer that can still give a check a ci_check naming ci-ok
// (holdCIOKCheck).
func newGateRig(t *testing.T, verification string, more ...string) gateRig {
	t.Helper()
	return newGateRigServing(t, verification, nil, more...)
}

// newGateRigServing is newGateRig whose GitHub also answers routes.
func newGateRigServing(t *testing.T, verification string, routes []gitHubRoute, more ...string) gateRig {
	t.Helper()
	github := newCIEachHeadGitHub()
	repos := map[string]bool{"acme/widgets": true}
	for _, repo := range more {
		repos[repo] = true
	}
	options, counter := resultsGitHubCountedOptions(t, repos, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, routes...)
	github.record, github.counter = newCIRecordRig(t), counter
	options.ciRecord = github.record
	options.browserPeers = true
	handler, _, _, served := newRegisteredTestServer(t, options)
	probeGitHubOf(t, served, "acme/widgets")
	issue := issueInRepository(t, handler, "GATE", "acme/widgets", "The gate's answer at a head")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", verification)
	r := gateRig{handler: handler, served: served, gate: NewGateReader(served.deps, nil), github: github, issue: issue.Key, repo: "acme/widgets"}
	r.head(t, 70, "legion/work", headCommit, nil)
	return r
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

// holdCIOKCheck gives k1 of the rig's Verification document, uploaded as gateCIJobCheck, the
// ci_check ci-ok (gateCIOKCheck), as a document that held it before contracts.CIOKEvidenceEnd
// still holds it. No route writes a new ci_check naming ci-ok (docs' ciCheckRuleCIOK), and
// settlement keeps one only where the document's newest version from before then held it (docs'
// ciOKBaseline). So the uploaded version is given that ci_check and dated a day before then, and
// a browser peer writes it into the live document, which the gate reads.
func (r gateRig) holdCIOKCheck(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	artifact, held, err := r.served.verificationDocument(ctx, r.served.deps.Store.Pool, r.issue, "")
	if err != nil || !held {
		t.Fatalf("read the Verification document of %s: held=%t, %v", r.issue, held, err)
	}
	tag, err := r.served.deps.Store.Pool.Exec(ctx, `
		update artifact_versions set markdown = replace(markdown, 'ci_check="go-checks"', 'ci_check="ci-ok"'), created_at = $2
		where artifact_id = $1 and markdown like '%ci_check="go-checks"%'`, artifact.ID, contracts.CIOKEvidenceEnd.Add(-24*time.Hour))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("give the uploaded version k1's ci-ok and date it before ci-ok's evidence ends: %d rows, %v; want 1", tag.RowsAffected(), err)
	}
	documents := r.served.deps.Docs.(*docs.Service)
	writeBrowserDocument(t, documents, artifact.ID, gateCIOKCheck)
	settleIssue(t, documents, r.issue)
	checks, err := r.served.checkBlocksIn(ctx, artifact.ID, nil)
	if err != nil || len(checks) != 1 || checks[0].CICheck != mergebot.CIOKCheck {
		t.Fatalf("the settled Verification document of %s holds %+v (%v); want k1 naming %s", r.issue, checks, err, mergebot.CIOKCheck)
	}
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
	now := time.Now()
	head := delivery.PullRequestHead{Repo: repo, Number: number, HeadRef: branch, HeadSHA: commit, BaseRef: "main",
		IssueKey: &r.issue, AttributionSource: "title", AttributionComplete: true, State: "open",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), CheckedAt: &now}
	if mergedAt != nil {
		head.State, head.MergedAt = "merged", mergedAt
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), r.served.deps.Store.Pool, nil, head); err != nil {
		t.Fatalf("store the head of %s#%d: %v", repo, number, err)
	}
	if _, err := r.served.deps.Store.Pool.Exec(t.Context(), `
		insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url') on conflict do nothing
	`, r.issue, head.URL); err != nil {
		t.Fatalf("link the head of %s#%d: %v", repo, number, err)
	}
}

// readinessAt is the gate's answer for pull request number of the rig's issue at head, and the
// bot's readiness from it (botReadiness).
func (r gateRig) readinessAt(t *testing.T, head string, number int) (mergebot.IssueResults, mergebot.Readiness) {
	t.Helper()
	results, err := r.gate.ResultsAt(t.Context(), r.issue, head, r.repo, r.base, number)
	if err != nil {
		t.Fatalf("the gate's answer of %s at %s: %v", r.issue, head, err)
	}
	return results, botReadiness(r.issue, head, number, results)
}

// botReadiness is Ready's answer from results for pull request number of issue at head, a pull
// request whose every other fact holds: the window frees it, it is approved and mergeable, and
// ci-ok passed at head.
func botReadiness(issue, head string, number int, results mergebot.IssueResults) mergebot.Readiness {
	pr := gatePullRequest(issue, head, number)
	return mergebot.Ready(pr, mergewindow.Admission{Number: number, Head: head, Kind: mergewindow.Free}, results, nil, nil, "main", mergewindow.ApprovalCheck{})
}

func gatePullRequest(issue, head string, number int) mergewindow.PullRequest {
	priority := 1
	own := deliveryrank.Base{Issue: issue, Project: "GATE", Board: "a"}
	return mergewindow.PullRequest{Number: number, Head: head, FactsHead: head, ChecksHead: head, HeadRef: "b70", BaseRef: "main",
		Approvals: []mergewindow.Approval{{Reviewer: "alice", Commit: head}}, PassedChecks: []string{mergebot.CIOKCheck}, SuccessfulChecks: []string{mergebot.CIOKCheck, "pr-title", "private-names"},
		Mergeable: mergewindow.MergeableYes, Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: issue,
			Project: "GATE", Priority: &priority, BoardRank: "a", Ranked: deliveryrank.Ranked{Own: own, Effective: own}}}
}

// TestTheGateAnswerAtAHead reads the gate's answer at a pull request's head and the bot's
// readiness from it (readinessAt). A check that names a branch passes only where a pass of it
// stands at the head: a pass at an older head, a retracted pass and a pass whose check's words
// moved leave the pull request out, and a check CI proves passes on its run at the head. While no
// check of the issue names branches, a check that names no branch and whose answer at the head is
// no result, with no CI side or a CI run absent there, keeps the pull request out of no group (the
// owner's interim, dispatch://INFRA-7964/ask/391ff4e2-f5a7-436a-9c24-4e4908ffad5d), and the gate
// still fails it. A fail of such a check at the head, a pass and a fail of it there, a run of it
// there that has not finished, a head whose CI record the gate cannot decide (record_undecided), a
// name with no run in the head's whole record (absent, but no ci-ok run that proves nothing), a
// head the gate reads no run at (not_derived_at, after a push; no_head, an issue with no pull
// request head) and a read of it there that failed still leave the pull request out, as does a fail of
// another check beside it, and so does no result once a check of the issue names branches: at the
// issue's own head, after the one pull request on that check's branch merged. The results route at
// the head answers no pass of each check the gate fails.
func TestTheGateAnswerAtAHead(t *testing.T) {
	t.Parallel()
	ready, resultsNotPassed := mergebot.Readiness{Ready: true}, mergebot.Readiness{Reason: mergebot.LeftOutIssueResultsNotPassed}
	for _, row := range []struct {
		name, verification, head string
		// number is the pull request the bot asks about, #70 where it is 0.
		number int
		// arrange records the results of the case.
		arrange func(t *testing.T, r gateRig)
		// want is the bot's readiness, and failing the checks the gate's answer fails.
		want    mergebot.Readiness
		failing []string
		// errorNames, where it is set, is the pull request the gate's error names instead of an
		// answer: one the issue holds no head of, which the bot leaves out as facts not read.
		errorNames string
		// stale is the stored and asked heads the gate's answer names, where the bot asks at a
		// head that is not the pull request's stored open head.
		stale *mergebot.StaleHead
	}{
		{name: "a pass at the current head", verification: gateCheck, head: headCommit, want: ready,
			arrange: func(t *testing.T, r gateRig) { r.pass(t, "k1", headCommit) }},
		{name: "a pass at an older head", verification: gateBranchCheck, head: newHeadCommit, want: resultsNotPassed, failing: []string{"k1"},
			arrange: func(t *testing.T, r gateRig) {
				// r.head stores #70 at headCommit, so it comes before the write of the newer head.
				r.head(t, 70, gateBranch, headCommit, nil)
				r.pass(t, "k1", headCommit)
				writeHead(t, r.served.deps.Store, "acme/widgets", 70, newHeadCommit, "open", r.issue)
			}},
		{name: "a retracted pass", verification: gateBranchCheck, head: headCommit, want: resultsNotPassed, failing: []string{"k1"},
			arrange: func(t *testing.T, r gateRig) {
				r.head(t, 70, gateBranch, headCommit, nil)
				id := r.pass(t, "k1", headCommit)
				if response := retractAsPerson(t, r.handler, id, "The run was against the wrong branch."); response.Code != http.StatusCreated {
					t.Fatalf("retract %s: status=%d body=%s", id, response.Code, response.Body.String())
				}
			}},
		{name: "a pass whose check words moved", verification: gateBranchCheck, head: headCommit, want: resultsNotPassed, failing: []string{"k1"},
			arrange: func(t *testing.T, r gateRig) {
				r.head(t, 70, gateBranch, headCommit, nil)
				r.pass(t, "k1", headCommit)
				uploadDocument(t, r.handler, "/api/v1/issues/"+r.issue, "verification.md", gateBranchCheckReworded)
			}},
		{name: "a check CI proves, whose run passed at the head", verification: gateBranchCICheck, head: headCommit, want: ready,
			arrange: func(t *testing.T, r gateRig) {
				r.head(t, 70, gateBranch, headCommit, nil)
				r.github.deliver(t, "acme/widgets", headCommit, completedRun(81, "go-checks", "success"))
			}},
		// Both rows read absent. Only a ci-ok run that proves nothing qualifies for the waiver.
		{name: "a check whose ci_check names ci-ok, whose ci-ok run at the head proves no check", verification: gateCIJobCheck, head: headCommit,
			want: ready, failing: []string{"k1"},
			arrange: func(t *testing.T, r gateRig) {
				r.holdCIOKCheck(t)
				r.github.deliver(t, "acme/widgets", headCommit,
					ciOKRunStarted(83, mergebot.CIOKCheck, "success", contracts.CIOKEvidenceEnd.Add(time.Hour)))
			}},
		{name: "a check whose ci_check names ci-ok, with no ci-ok run at the head", verification: gateCIJobCheck, head: headCommit,
			want: resultsNotPassed, failing: []string{"k1"},
			arrange: func(t *testing.T, r gateRig) {
				r.holdCIOKCheck(t)
				r.github.deliver(t, "acme/widgets", headCommit, completedRun(84, "go-checks", "success"))
			}},
		{name: "a check that names no branch, with no result at the head", verification: gateCheck, head: headCommit,
			want: ready, failing: []string{"k1"}, arrange: func(*testing.T, gateRig) {}},
		{name: "a check that names no branch, whose result at the head is a fail", verification: gateCheck, head: headCommit,
			want: resultsNotPassed, failing: []string{"k1"},
			arrange: func(t *testing.T, r gateRig) {
				if response := recordResult(t, r.handler, r.issue, resultBody("k1", "fail", headCommit, map[string]any{"failed": 1})); response.Code != http.StatusCreated {
					t.Fatalf("record a fail of k1 at %s: status=%d body=%s", headCommit, response.Code, response.Body.String())
				}
			}},
		{name: "a check that names no branch, with a pass and a fail at the head", verification: gateCheck, head: headCommit,
			want: resultsNotPassed, failing: []string{"k1"},
			arrange: func(t *testing.T, r gateRig) {
				r.pass(t, "k1", headCommit)
				if response := recordResult(t, r.handler, r.issue, resultBody("k1", "fail", headCommit, map[string]any{"failed": 1})); response.Code != http.StatusCreated {
					t.Fatalf("record a fail of k1 at %s: status=%d body=%s", headCommit, response.Code, response.Body.String())
				}
			}},
		{name: "a check that names no branch with no result at the head, beside one whose result there is a fail", head: headCommit,
			verification: gateCheck + "\n:::check{#k2 surface=\"cli\" run=\"go test ./...\"}\nThe gate fails at the pull request's head.\n:::\n",
			want:         resultsNotPassed, failing: []string{"k1", "k2"},
			arrange: func(t *testing.T, r gateRig) {
				if response := recordResult(t, r.handler, r.issue, resultBody("k2", "fail", headCommit, map[string]any{"failed": 1})); response.Code != http.StatusCreated {
					t.Fatalf("record a fail of k2 at %s: status=%d body=%s", headCommit, response.Code, response.Body.String())
				}
			}},
		{name: "a check CI proves that names no branch, whose run at the head has not finished", verification: ciEachHeadVerification, head: headCommit,
			want: resultsNotPassed, failing: []string{"c1"},
			arrange: func(t *testing.T, r gateRig) {
				r.github.deliver(t, "acme/widgets", headCommit, pendingRun(81, "go-checks", "in_progress"))
			}},
		// The record of #70's head is whole and holds no go-checks run, only a lint run, so c1's ci
		// case is absent there. Only a ci-ok run that proves no check is a known no result.
		{name: "a check CI proves that names no branch, whose name has no run in the head's whole record", verification: ciEachHeadVerification, head: headCommit,
			want: resultsNotPassed, failing: []string{"c1"},
			arrange: func(t *testing.T, r gateRig) {
				r.github.deliver(t, "acme/widgets", headCommit, completedRun(82, "lint", "success"))
			}},
		// Dispatch's CI record holds no row of #70's head, so the gate cannot decide c1 there
		// (record_undecided).
		{name: "a check CI proves that names no branch, at a head whose CI record the gate cannot decide", verification: ciEachHeadVerification, head: headCommit,
			want: resultsNotPassed, failing: []string{"c1"}, arrange: func(*testing.T, gateRig) {}},
		{name: "a check CI proves that names no branch, at a head the gate reads no run at, after a push", verification: ciEachHeadVerification, head: headCommit,
			want: resultsNotPassed, failing: []string{"c1"}, stale: &mergebot.StaleHead{Stored: newHeadCommit, Asked: headCommit},
			arrange: func(t *testing.T, r gateRig) {
				// #70 moved to newHeadCommit, so headCommit heads no pull request of the issue, and
				// the gate reads no run there (not_derived_at).
				writeHead(t, r.served.deps.Store, "acme/widgets", 70, newHeadCommit, "open", r.issue)
			}},
		{name: "a check that names no branch, with no result at a head that is not the pull request's stored open head", verification: gateCheck, head: headCommit,
			want: resultsNotPassed, failing: []string{"k1"}, stale: &mergebot.StaleHead{Stored: newHeadCommit, Asked: headCommit},
			arrange: func(t *testing.T, r gateRig) {
				// #70 moved to newHeadCommit after the bot read headCommit: a stale head is no missing
				// result, so the gate fails k1 there and the interim waives none of it.
				writeHead(t, r.served.deps.Store, "acme/widgets", 70, newHeadCommit, "open", r.issue)
			}},
		// Under the one applicability rule the gate reads the stored head of the pull request it is
		// asked about, so for #70, which the issue no longer holds, it answers an error naming
		// acme/widgets#70, and the bot leaves #70 out as facts not read: the interim lets no such
		// pull request in.
		{name: "a check CI proves that names no branch, of an issue the gate reads no head of", verification: ciEachHeadVerification, head: headCommit,
			errorNames: "acme/widgets#70",
			arrange: func(t *testing.T, r gateRig) {
				// With no link or declaration, the issue holds no head for the gate to read.
				writeHead(t, r.served.deps.Store, "acme/widgets", 70, headCommit, "open", "")
				if _, err := r.served.deps.Store.Pool.Exec(t.Context(), `delete from issue_external_links where issue_key = $1 and url = 'https://github.com/acme/widgets/pull/70'`, r.issue); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "a check that names no branch, with no result at the issue's own head, after the part on a branch check's branch merged",
			verification: gateBranchCheck + "\n:::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes at its head.\n:::\n",
			head:         newHeadCommit, number: 71, want: resultsNotPassed, failing: []string{"w1"},
			arrange: func(t *testing.T, r gateRig) {
				merged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
				r.head(t, 70, gateBranch, headCommit, &merged)
				r.head(t, 71, "legion/GATE-1", newHeadCommit, nil)
				r.pass(t, "k1", headCommit)
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newGateRig(t, row.verification)
			row.arrange(t, r)
			number := cmp.Or(row.number, 70)
			if row.errorNames != "" {
				if _, err := r.gate.ResultsAt(t.Context(), r.issue, row.head, r.repo, r.base, number); err == nil || !strings.Contains(err.Error(), row.errorNames) {
					t.Fatalf("at #%d's head %s the gate answers error %v; want an error naming %s", number, row.head, err, row.errorNames)
				}
				return
			}
			acceptancePlan(t, r, []string{"implementer"}, 1)
			recordGateDaemonRun(t, r, number, 2, workflowstore.RoleAcceptance, workflowstore.ResultPassed, row.head, at(15))
			results, readiness := r.readinessAt(t, row.head, number)
			if readiness != row.want || !results.Read || !slices.Equal(results.Failing, row.failing) {
				t.Fatalf("at #%d's head %s the gate answers %+v and the bot reads %+v; want the results read, failing %v, and %+v",
					number, row.head, results, readiness, row.failing, row.want)
			}
			if (results.StaleHead == nil) != (row.stale == nil) || results.StaleHead != nil && *results.StaleHead != *row.stale {
				t.Errorf("at #%d's head %s the gate names the stale head %+v; want %+v", number, row.head, results.StaleHead, row.stale)
			}
			read := readResultsAt(t, r.handler, r.issue, row.head)
			for _, check := range row.failing {
				if stands := checkOf(t, read, check).PassStands; stands.Answer == model.PassStandsYes {
					t.Errorf("the results route at %s answers %s %+v; want no pass of it, as the gate fails it", row.head, check, stands)
				}
			}
		})
	}
	// This case gives gateResultsOf a check that names no branch answered read_failed at the head,
	// as TestTheGateLeavesTheResultsUnreadWhereAReadAtThePullRequestFailed does, and Ready its
	// results.
	t.Run("a check that names no branch, whose read at the head failed", func(t *testing.T) {
		t.Parallel()
		check := displaymodel.CheckBlock{BlockID: "k1", When: docs.CheckWhenBeforeMerge,
			PassStands: displaymodel.CheckPassStands{Answer: model.PassStandsUnknown, Reason: model.PassStandsReasonReadFailed}}
		applicable := checkapply.ChecksForPR(checkapply.DocOf(checkapplyChecks([]displaymodel.CheckBlock{check})), "acme/widgets", "legion/GATE-1")
		results, _ := gateResultsOf([]displaymodel.CheckBlock{check}, applicable, true, nil)
		want := mergebot.Readiness{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactIssueResults}
		if readiness := botReadiness("GATE-1", headCommit, 70, results); readiness != want || results.Read || !slices.Equal(results.Failing, []string{"k1"}) {
			t.Fatalf("the gate answers %+v and the bot reads %+v; want k1 failing, the results not read, and %+v", results, readiness, want)
		}
	})
	// A Verification document takes no check whose `ci_repo` breaks the rule (docs' ciRepoRule), so
	// this case gives gateResultsOf the answer of such a check, of a document written before that
	// rule, with no result at the pull request's stored open head, and Ready its results. The
	// interim marks none of it: the one applicability rule holds such a check failed at every pull
	// request until its `ci_repo` is fixed, and the answer names the check and the value.
	t.Run("a check that names no branch, with an unreadable ci_repo and no result at the stored head", func(t *testing.T) {
		t.Parallel()
		check := displaymodel.CheckBlock{BlockID: "k1", When: docs.CheckWhenBeforeMerge, CIRepo: "acme/..",
			PassStands: displaymodel.CheckPassStands{Answer: model.PassStandsNo, Reason: model.PassStandsReasonNoResult}}
		applicable := checkapply.ChecksForPR(checkapply.DocOf(checkapplyChecks([]displaymodel.CheckBlock{check})), "acme/widgets", "legion/GATE-1")
		results, _ := gateResultsOf([]displaymodel.CheckBlock{check}, applicable, true, nil)
		want := mergebot.Readiness{Reason: mergebot.LeftOutIssueResultsNotPassed}
		unreadable := []mergebot.UnreadableCIRepo{{Check: "k1", Value: "acme/.."}}
		if readiness := botReadiness("GATE-1", headCommit, 70, results); readiness != want || !results.Read ||
			!slices.Equal(results.Failing, []string{"k1"}) || len(results.NoBranchNoResult) != 0 || !slices.Equal(results.UnreadableCIRepo, unreadable) {
			t.Fatalf("the gate answers %+v and the bot reads %+v; want k1 failing and not waived, its ci_repo named %v, and %+v",
				results, readiness, unreadable, want)
		}
	})
	t.Run("a missing issue", func(t *testing.T) {
		t.Parallel()
		r := newGateRig(t, gateCheck)
		if results, err := r.gate.ResultsAt(t.Context(), "GATE-404", headCommit, r.repo, r.base, 70); err == nil {
			t.Fatalf("the gate's answer of an issue that does not exist is %+v; want an error", results)
		}
	})
	t.Run("assignee acceptance", testAssigneeAcceptanceAtAHead)
	t.Run("owner acceptance by another project's daemon", testOtherProjectsDaemonAcceptanceAtAHead)
}

func TestTheLegacyWindowDoesNotUseCIOKAsCheckEvidence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		job    string
		failed []string
	}{
		{job: "go-checks"},
		{job: "ci-ok", failed: []string{"k1"}},
	} {
		t.Run(tc.job, func(t *testing.T) {
			t.Parallel()
			const number = 70
			r := newGateRig(t, gateCIJobCheck)
			if tc.job == "ci-ok" {
				r.holdCIOKCheck(t)
			}
			acceptancePlan(t, r, []string{"implementer", "acceptance:owner"}, 1)
			passOwnerAcceptance(t, r, headCommit)

			ctx := t.Context()
			pool := r.served.deps.Store.Pool
			// The legacy settlement records the successful run, but not its start time.
			// Leave the lane controls empty, as they are on first deploy.
			settlement := fmt.Sprintf(`{"kind":"checks","sha":%q,"check_runs":[{"name":%q,"id":81,"conclusion":"success"}]}`, headCommit, tc.job)
			if _, err := pool.Exec(ctx, `insert into pull_request_window_checks (repo, number, head_sha, settlement, failed_checks)
				values ($1, $2, $3, $4, '{}')`, r.repo, number, headCommit, settlement); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha, draft, unread)
				values ($1, $2, $3, false, array['reviews'])
				on conflict (repo, number) do update set unread = excluded.unread`, r.repo, number, headCommit); err != nil {
				t.Fatal(err)
			}
			window, err := delivery.ReadWindow(ctx, pool, r.repo)
			if err != nil {
				t.Fatal(err)
			}
			input := delivery.WindowSnapshotInput(window, r.repo)
			if len(input.PullRequests) != 1 || input.PullRequests[0].Number != number {
				t.Fatalf("window returned %+v; want pull request #%d", input.PullRequests, number)
			}
			checks := input.PullRequests[0].PullRequest
			if checks.EventCIEvidence || checks.ChecksHead != headCommit || !slices.Equal(checks.SuccessfulChecks, []string{tc.job}) {
				t.Fatalf("window checks at %q: event=%t, successful=%v; want legacy at %s with only %s successful",
					checks.ChecksHead, checks.EventCIEvidence, checks.SuccessfulChecks, headCommit, tc.job)
			}

			// Hold rank, approval and mergeability fixed; use the window's actual CI projection.
			pr := gatePullRequest(r.issue, headCommit, number)
			pr.ChecksHead, pr.EventCIEvidence = checks.ChecksHead, checks.EventCIEvidence
			pr.PassedChecks, pr.SuccessfulChecks = checks.PassedChecks, checks.SuccessfulChecks
			pr.FailedChecks, pr.RunningChecks, pr.StatusContexts = checks.FailedChecks, checks.RunningChecks, checks.StatusContexts
			deps := r.served.deps
			deps.StagedCI = true
			gate := NewGateReader(deps, nil)
			var results mergebot.IssueResults
			view := mergebot.View{Bot: &mergebot.Bot{
				Modes: mergebot.Modes{r.repo: mergebot.ModePrint},
				Results: func(ctx context.Context, issue, head, repo, base string, number int) (mergebot.IssueResults, error) {
					var err error
					results, err = gate.ResultsAt(ctx, issue, head, repo, base, number)
					return results, err
				},
			}}
			take, unread := view.WouldTake(ctx, mergewindow.Snapshot{Repo: r.repo, DefaultBranch: "main", PullRequests: []mergewindow.PullRequest{pr}}, pr)
			if !results.Read || !results.AcceptancePassed || unread != "" {
				t.Fatalf("window gate did not read the accepted head: take=%t, unread=%q, results=%+v", take, unread, results)
			}
			if !slices.Equal(results.Failing, tc.failed) {
				t.Fatalf("with only %s successful, the window gate found failing checks %v; want %v", tc.job, results.Failing, tc.failed)
			}
			if tc.job == "go-checks" && !take {
				t.Fatal("the window refused the head with a successful go-checks run")
			}
		})
	}
}

func TestTheGateWaivesAnAbsentCIResultOnlyWhenEveryAbsentAnswerIsNonProvingCIOK(t *testing.T) {
	t.Parallel()
	check := displaymodel.CheckBlock{
		BlockID: "c1", When: docs.CheckWhenBeforeMerge, CICheck: mergebot.CIOKCheck,
		CI:         &model.CheckCI{Case: ciCaseAbsent},
		PassStands: displaymodel.CheckPassStands{Answer: model.PassStandsNo, Reason: model.PassStandsReasonNoResult},
	}
	for _, row := range []struct {
		answers []bool
		waived  bool
	}{
		{[]bool{true, true}, true},
		{[]bool{true, false}, false},
		{[]bool{false, true}, false},
	} {
		gate := &ciGate{}
		for _, nonProving := range row.answers {
			gate.noteAbsent("c1", nonProving)
		}
		results, _ := gateResultsOf([]displaymodel.CheckBlock{check}, []string{"c1"}, true, gate.ciOKAbsent)
		if got := slices.Contains(results.NoBranchNoResult, "c1"); got != row.waived {
			t.Errorf("absent causes %v: waived=%t, want %t", row.answers, got, row.waived)
		}
	}
}

// TestTheGateAnswerAtASHA256Head: the merge bot asks the gate (ResultsAt) at the head GitHub reports
// for an open pull request, 64 lowercase hex digits in a SHA-256 repository, and the gate answers
// it as it answers a 40-digit head: a passing check and acceptance at that head make the pull
// request ready. A head of 63 digits, or an upper-case one, is still refused before any read. It fails
// where the gate's head check takes 40 digits alone, which refuses the SHA-256 head with
// INVALID_QUERY, so the bot could never land a pull request of such a repository.
func TestTheGateAnswerAtASHA256Head(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("c7", 32)
	r := newGateRig(t, gateCheck)
	writeHead(t, r.served.deps.Store, "acme/widgets", 70, head, "open", r.issue)
	r.pass(t, "k1", head)
	acceptancePlan(t, r, []string{"implementer", "acceptance:owner"}, 1)
	passOwnerAcceptance(t, r, head)
	results, readiness := r.readinessAt(t, head, 70)
	if !readiness.Ready || !results.Read || len(results.Failing) != 0 {
		t.Fatalf("at the 64-digit head %s the gate answers %+v and the bot reads %+v; want the pull request ready", head, results, readiness)
	}
	for _, refused := range []string{head[:63], strings.ToUpper(head)} {
		if got, err := r.gate.ResultsAt(t.Context(), r.issue, refused, r.repo, r.base, 70); err == nil {
			t.Errorf("the gate's answer at %q is %+v; want a refusal", refused, got)
		}
	}
}

// Branch placement is independent of whether another pull request is open.
func TestTheGateAtAHeadReadsTheChecksOfItsBranches(t *testing.T) {
	t.Parallel()
	const partBranch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1"
	r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes at its own head.\n:::\n\n"+
		":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes at its head.\n:::\n")
	r.head(t, 70, partBranch, headCommit, nil)
	r.head(t, 71, wholeBranch, newHeadCommit, nil)
	acceptancePlan(t, r, []string{"implementer"}, 1)
	recordGateDaemonRun(t, r, 70, 2, workflowstore.RoleAcceptance, workflowstore.ResultPassed, headCommit, at(15))
	recordGateDaemonRun(t, r, 71, 2, workflowstore.RoleAcceptance, workflowstore.ResultPassed, newHeadCommit, at(15))
	r.pass(t, "p1", headCommit)
	r.pass(t, "w1", newHeadCommit)

	if results, readiness := r.readinessAt(t, headCommit, 70); !readiness.Ready || len(results.Failing) != 0 {
		t.Errorf("at the part's head the gate answers %+v and the bot reads %+v; want only p1 required, and passing", results, readiness)
	}
	if results, _ := r.readinessAt(t, newHeadCommit, 71); len(results.Failing) != 0 {
		t.Errorf("at the unnamed branch's head the gate answers %+v; want w1 passing", results)
	}
	merged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	r.head(t, 70, partBranch, headCommit, &merged)
	if results, readiness := r.readinessAt(t, newHeadCommit, 71); !readiness.Ready || len(results.Failing) != 0 {
		t.Errorf("at the whole issue's head after the part merged the gate answers %+v and the bot reads %+v; want w1 passing and p1 not required", results, readiness)
	}
}

// gatePartHeads are the heads of the part rig's open pull requests (newPartCIGateRig), by number.
var gatePartHeads = map[int]string{70: headCommit, 71: newHeadCommit, 72: ciEachHeadH3}

// newPartCIGateRig is newGateRig with p1 and c1, a check CI proves, both naming the part's branch:
// #70, open on it, is a part and c1's one subject; #71 is open on the whole issue's branch and #72
// on another. Each head's go-checks run passed, Dispatch's CI record of each head holds it, and
// p1 passed at #70's head.
func newPartCIGateRig(t *testing.T) gateRig {
	t.Helper()
	return newPartCIGateRigOf(t, false)
}

// newPartCIGateRigOf is newPartCIGateRig, whose record of #70's head holds its go-checks run without
// the facts of the run's suite where gap says so (deliverCIRunsAlone), a gap of the record that
// touches the run's name.
func newPartCIGateRigOf(t *testing.T, gap bool) gateRig {
	t.Helper()
	const partBranch, wholeBranch, otherBranch = "legion/GATE-1-p1", "legion/GATE-1", "legion/GATE-1-other"
	r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes at its own head.\n:::\n\n"+
		":::check{#c1 negative_control=\"A build whose server does not build.\" ci_check=\"go-checks\" branches=\""+partBranch+"\"}\n"+
		"The part's server builds at its head.\n:::\n")
	r.head(t, 70, partBranch, gatePartHeads[70], nil)
	r.head(t, 71, wholeBranch, gatePartHeads[71], nil)
	r.head(t, 72, otherBranch, gatePartHeads[72], nil)
	for number, head := range gatePartHeads {
		run := completedRun(int64(number), "go-checks", "success")
		if gap && number == 70 {
			deliverCIRunsAlone(t, r.github.record, r.repo, head, []map[string]any{run})
			continue
		}
		r.github.deliver(t, r.repo, head, run)
	}
	r.pass(t, "p1", headCommit)
	return r
}

const gateBranchVerification = ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\"legion/GATE-1-p1\"}\nThe part passes.\n:::\n\n" +
	":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe unnamed branch passes.\n:::\n"

func requireGateFailures(t *testing.T, r gateRig, head string, number int, want []string) {
	t.Helper()
	got, err := r.gate.ResultsAt(t.Context(), r.issue, head, r.repo, r.base, number)
	if err != nil || !got.Read || !slices.Equal(got.Failing, want) {
		t.Fatalf("#%d at %s: got %+v (%v), want read with failing %v", number, head, got, err, want)
	}
}

func TestTheGateRequiresAtEachPullRequestTheChecksThatApplyToItsBranch(t *testing.T) {
	// Not parallel: it compares successive changes to the same stored heads.
	r := newGateRig(t, gateBranchVerification)
	r.head(t, 70, "legion/GATE-1-p1", headCommit, nil)
	r.head(t, 71, "legion/GATE-1", newHeadCommit, nil)
	r.head(t, 72, "legion/GATE-1-other", ciEachHeadH3, nil)
	r.pass(t, "w1", newHeadCommit)
	r.pass(t, "w1", ciEachHeadH3)
	requireGateFailures(t, r, headCommit, 70, []string{"p1"})
	requireGateFailures(t, r, newHeadCommit, 71, nil)
	requireGateFailures(t, r, ciEachHeadH3, 72, nil)
	r.pass(t, "p1", headCommit)
	requireGateFailures(t, r, headCommit, 70, nil)
}

func TestTheGatesAnswerForAPullRequestDoesNotChangeWhenASiblingOpensOrMerges(t *testing.T) {
	// Not parallel: it compares successive changes to the same stored heads.
	r := newGateRig(t, gateBranchVerification)
	if _, err := r.served.deps.Store.Pool.Exec(t.Context(), "delete from pull_request_heads where repo = $1 and number = $2", r.repo, 70); err != nil {
		t.Fatalf("remove initial fixture head: %v", err)
	}
	r.head(t, 71, "legion/GATE-1", newHeadCommit, nil)
	r.pass(t, "w1", newHeadCommit)
	requireGateFailures(t, r, newHeadCommit, 71, nil)
	r.head(t, 70, "legion/GATE-1-p1", headCommit, nil)
	requireGateFailures(t, r, newHeadCommit, 71, nil)
	merged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	r.head(t, 70, "legion/GATE-1-p1", headCommit, &merged)
	requireGateFailures(t, r, newHeadCommit, 71, nil)
	r.head(t, 72, "legion/GATE-1-other", ciEachHeadH3, nil)
	requireGateFailures(t, r, ciEachHeadH3, 72, []string{"w1"})
	requireGateFailures(t, r, newHeadCommit, 71, nil)
}

func TestTheGateAppliesACheckThatNamesNoBranchInFull(t *testing.T) {
	// Not parallel: it compares successive results at the same stored head.
	r := newGateRig(t, gateBranchVerification)
	r.head(t, 70, "legion/GATE-1-p1", headCommit, nil)
	r.head(t, 71, "legion/GATE-1", newHeadCommit, nil)
	requireGateFailures(t, r, headCommit, 70, []string{"p1"})
	requireGateFailures(t, r, newHeadCommit, 71, []string{"w1"})
	response := recordResult(t, r.handler, r.issue, resultBody("w1", "fail", newHeadCommit, map[string]any{"failed": 1}))
	if response.Code != http.StatusCreated {
		t.Fatalf("record failure: status=%d body=%s", response.Code, response.Body.String())
	}
	requireGateFailures(t, r, newHeadCommit, 71, []string{"w1"})
}

// TestTheGateAsksGitHubNothingToPlaceItsChecks: on the part rig (newPartCIGateRig), the gate's
// answer at #70's head sends GitHub no request beyond those the read at that head sends itself,
// and none that lists check runs, pull requests or a comparison: the stored heads place its
// checks, and Dispatch's CI record answers their CI.
func TestTheGateAsksGitHubNothingToPlaceItsChecks(t *testing.T) {
	// Not parallel: it compares the request log across consecutive reads.
	r := newPartCIGateRig(t)
	before := len(r.gitHubRequests())
	claims := &gateOpenHeads{repo: r.repo, number: 70}
	if _, _, err := r.served.readIssueChecks(t.Context(), r.issue, headCommit, &ciGate{}, nil, claims); err != nil {
		t.Fatalf("read at head: %v", err)
	}
	afterHead := r.gitHubRequests()
	got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70)
	if err != nil || !got.Read || len(got.Failing) != 0 {
		t.Fatalf("gate = %+v (%v), want all applicable checks passing", got, err)
	}
	afterGate := r.gitHubRequests()
	baseline := slices.Clone(afterHead[before:])
	for _, request := range afterGate[len(afterHead):] {
		index := slices.Index(baseline, request)
		if index < 0 || strings.Contains(request, "/check-runs") ||
			strings.Contains(request, "/pulls") || strings.Contains(request, "/compare/") {
			t.Errorf("gate made an additional placement request: %s; head read requests: %v", request, afterHead[before:])
			continue
		}
		baseline = append(baseline[:index], baseline[index+1:]...)
	}
	r.github.requireNoCIRead(t, "the read at #70's head and the gate's answer there")
}

func TestTheGateFailsAPullRequestDispatchHoldsNoHeadOf(t *testing.T) {
	t.Parallel()
	for _, verification := range []string{gateCheck, "# Verification\n"} {
		r := newGateRig(t, verification)
		_, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 99)
		if err == nil || !strings.Contains(err.Error(), "acme/widgets#99") {
			t.Errorf("missing #99: error %v, want an error naming acme/widgets#99", err)
		}
	}
}

func TestTheGateUsesTheRequestedRepositoryWhenParentAndForkShareAPullRequestNumber(t *testing.T) {
	t.Parallel()
	const parent = "acme-upstream/widgets"
	const number = 70
	var pulls gatePulls
	r := newGateRigServing(t, "# Verification\n", pulls.routes())
	ctx, pool := t.Context(), r.served.deps.Store.Pool
	branch := "legion/" + r.issue
	if _, err := pool.Exec(ctx, `delete from issue_external_links where issue_key = $1`, r.issue); err != nil {
		t.Fatal(err)
	}
	pulls.set(number, "feat: change the widget", branch, headCommit, r.repo, "Dispatch: "+r.issue, time.Now().Add(-time.Hour))
	r.readClaim(t, number)
	claimed, err := delivery.MergeBotClaimedHeads(ctx, pool, r.repo, r.issue, number, nil)
	if err != nil || len(claimed) != 1 || claimed[0].HeadRef != branch || claimed[0].HeadSHA != headCommit {
		t.Fatalf("the fork's explicit claim = %+v (%v), want an open head on %s at %s", claimed, err, branch, headCommit)
	}
	recordAssigneeGateAcceptanceOf(t, r, number, headCommit)
	requireRefusal := func(when string) {
		t.Helper()
		got, err := r.gate.ResultsAt(ctx, r.issue, headCommit, r.repo, r.base, number)
		if err != nil || !got.Read || !got.AcceptanceRequired || got.AcceptancePassed {
			t.Errorf("%s: gate for %s#%d on %s = %+v (%v), want the assignee acceptance refused", when, r.repo, number, branch, got, err)
		}
	}
	requireRefusal("before the parent is stored")

	// The same commit is also the final head of the parent's pull request, on a non-Legion branch.
	const parentBranch = "widget-fix"
	merged := time.Now()
	if err := delivery.UpsertPullRequestHead(ctx, pool, nil, delivery.PullRequestHead{
		Repo: parent, Number: number, HeadRef: parentBranch, HeadSHA: headCommit, BaseRef: "main",
		State: "merged", MergedAt: &merged, CheckedAt: &merged, ReadVia: r.repo,
		IssueKey: &r.issue, AttributionSource: "title", AttributionComplete: true, Title: r.issue + ": fix the widget",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", parent, number),
	}); err != nil {
		t.Fatal(err)
	}
	requireRefusal("with the same-numbered merged parent attributed via the fork")
	got, err := r.gate.storedGateHead(ctx, r.issue, parent, number, &gateOpenHeads{repo: parent, number: number})
	if err != nil || got.RowRepo() != parent || got.Repo != r.repo || got.Open || got.HeadRef != parentBranch || got.HeadSHA != headCommit {
		t.Errorf("stored head for %s#%d = %+v (%v), want the merged parent row read through %s", parent, number, got, err, r.repo)
	}
}

func TestTheGateFindsTheStoredPullRequestWithoutCase(t *testing.T) {
	t.Parallel()
	r := newGateRig(t, gateCheck)
	r.pass(t, "k1", headCommit)
	want, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70)
	if err != nil || !want.Read || len(want.Failing) != 0 {
		t.Fatalf("#70 as stored, %s: got %+v, error %v; want k1 passing and no error", r.repo, want, err)
	}
	got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, "Acme/Widgets", r.base, 70)
	if err != nil || fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
		t.Errorf("#70 asked as Acme/Widgets: got %+v, error %v; want %+v, the answer for %s, and no error", got, err, want, r.repo)
	}
}

func TestTheGateDecidesEachApplicableCheckByItsAnswerAtTheHead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		answer      displaymodel.CheckPassStands
		applicable  []string
		known, read bool
		failing     []string
	}{
		{"failed read", displaymodel.CheckPassStands{Answer: model.PassStandsUnknown, Reason: model.PassStandsReasonReadFailed}, []string{"c1"}, true, false, []string{"c1"}},
		{"no result", displaymodel.CheckPassStands{Answer: model.PassStandsNo, Reason: model.PassStandsReasonNoResult}, []string{"c1"}, true, true, []string{"c1"}},
		{"pass", displaymodel.CheckPassStands{Answer: model.PassStandsYes}, []string{"c1"}, true, true, nil},
		{"unknown head", displaymodel.CheckPassStands{Answer: model.PassStandsYes}, []string{"c1"}, false, true, []string{"c1"}},
		{"not applicable", displaymodel.CheckPassStands{Answer: model.PassStandsNo}, nil, true, true, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			check := displaymodel.CheckBlock{BlockID: "c1", When: docs.CheckWhenBeforeMerge, PassStands: row.answer}
			got, _ := gateResultsOf([]displaymodel.CheckBlock{check}, row.applicable, row.known, nil)
			if got.Read != row.read || !slices.Equal(got.Failing, row.failing) {
				t.Errorf("gate = %+v, want Read %t and failing %v", got, row.read, row.failing)
			}
		})
	}
}

// TestTheGatesReadListsNoCheckRunOfAnyHead holds the gate's read of an issue whose checks name
// branches to Dispatch's CI record, on the part rig (newPartCIGateRig), whose record holds each
// head's passing run. Asked at #70's head, the gate answers no failing check, from the record
// alone, and asks GitHub for no CI at any head.
func TestTheGatesReadListsNoCheckRunOfAnyHead(t *testing.T) {
	t.Parallel()
	r := newPartCIGateRig(t)
	got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70)
	if err != nil || !got.Read || len(got.Failing) != 0 {
		t.Errorf("at the part's head the gate answers %+v (%v); want p1 and c1 passing", got, err)
	}
	r.github.requireNoCIRead(t, "the gate's read at the part's head")
}

// TestTheGateAtAHeadKeepsEachCheckToItsRepository asks the gate about the issue's pull request 9
// of acme/gadgets, on the issue's own branch, whose head is headCommit, the head of the issue's
// pull request 70 in acme/widgets. p1 names 70's branch, so its subject is acme/widgets#70; c1
// names acme/widgets as its ci_repo, also in the spellings Dispatch reads as acme/widgets (`.git`,
// capitals, spaces). Neither is a check of the acme/gadgets pull request at the same commit. At
// acme/widgets' own head each is required, and fails, since neither has a pass.
func TestTheGateAtAHeadKeepsEachCheckToItsRepository(t *testing.T) {
	t.Parallel()
	const partBranch = "legion/GATE-1-p1"
	ciRepoCheck := func(ciRepo string) string {
		return ":::check{#c1 surface=\"cli\" run=\"go test ./...\" ci_repo=\"" + ciRepo + "\"}\nThe widgets repository passes at its head.\n:::\n"
	}
	for _, row := range []struct {
		name, check, verification string
		other                     []string
	}{
		{name: "a branch check", check: "p1", verification: ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\"" + partBranch + "\"}\nThe part passes at its own head.\n:::\n"},
		{name: "a ci_repo check", check: "c1", verification: ciRepoCheck("acme/widgets")},
		{name: "a ci_repo check spelled with .git", check: "c1", verification: ciRepoCheck("acme/widgets.git")},
		{name: "a ci_repo check spelled in capitals with .GIT", check: "c1", verification: ciRepoCheck("Acme/Widgets.GIT")},
		{name: "a ci_repo check spelled with spaces around it", check: "c1", verification: ciRepoCheck(" acme/widgets ")},
		// A blank ci_repo names no repository, so the check applies to a pull request of every
		// repository, and the gate requires it at the other repository's pull request too.
		{name: "a blank ci_repo", check: "c1", verification: ciRepoCheck(" "), other: []string{"c1"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newGateRig(t, row.verification)
			r.head(t, 70, partBranch, headCommit, nil)
			r.headIn(t, "acme/gadgets", 9, "legion/GATE-1", headCommit, nil)
			own, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70)
			if err != nil || !slices.Equal(own.Failing, []string{row.check}) {
				t.Errorf("at acme/widgets#70's head the gate answers %+v (%v); want %s required and failing", own, err, row.check)
			}
			other, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, "acme/gadgets", r.base, 9)
			if err != nil || !slices.Equal(other.Failing, row.other) {
				t.Errorf("at an acme/gadgets pull request's head, the same commit, the gate answers %+v (%v); want failing %v", other, err, row.other)
			}
		})
	}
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
			applicable := checkapply.ChecksForPR(checkapply.DocOf(checkapplyChecks([]displaymodel.CheckBlock{check})), "acme/gadgets", "legion/work")
			if got, _ := gateResultsOf([]displaymodel.CheckBlock{check}, applicable, true, nil); !slices.Equal(got.Failing, row.want) {
				t.Errorf("at an acme/gadgets pull request, c1 with ci_repo %q and no pass: the gate answers failing %v, want %v", row.ciRepo, got.Failing, row.want)
			}
		})
	}
}

func TestTheGatePlacesAPullRequestOfAnIssueWithoutARepositoryByItsStoredHead(t *testing.T) {
	t.Parallel()
	handler, _, served := resultsGitHubServed(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	issue := createInteractionIssue(t, handler, "NOREPO", "No repository", "A spec\n")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\"part\"}\nThe part passes.\n:::\n")
	r := gateRig{handler: handler, served: served, gate: NewGateReader(served.deps, nil), issue: issue.Key, repo: "acme/widgets"}
	if err := delivery.UpsertPullRequestHead(t.Context(), served.deps.Store.Pool, nil, delivery.PullRequestHead{
		Repo: r.repo, Number: 70, HeadRef: "part", HeadSHA: headCommit, BaseRef: "main",
		IssueKey: &r.issue, AttributionSource: "title", AttributionComplete: true, State: "open",
	}); err != nil {
		t.Fatal(err)
	}
	subjects := checkOf(t, readResults(t, handler, issue.Key), "p1").PassStands.Subjects
	if len(subjects) != 1 || subjects[0].Basis.Repo != "" || subjects[0].Basis.PullRequest == nil ||
		*subjects[0].Basis.PullRequest != 70 || subjects[0].Basis.Commit != headCommit {
		t.Fatalf("ordinary read subjects = %+v; want #70 at the head with no repository", subjects)
	}
	for _, pass := range []bool{false, true} {
		if pass {
			r.pass(t, "p1", headCommit)
			passed := checkOf(t, readResults(t, handler, issue.Key), "p1").PassStands.Subjects
			if len(passed) != 1 || passed[0].Answer != model.PassStandsYes {
				t.Fatalf("after the pass the ordinary read subject = %+v; want #70 reading yes, so the match by commit alone would have passed it", passed)
			}
		}
		got, err := r.gate.ResultsAt(t.Context(), issue.Key, headCommit, r.repo, r.base, 70)
		want := []string{"p1"}
		if pass {
			want = nil
		}
		if err != nil || !slices.Equal(got.Failing, want) {
			t.Errorf("stored #70, pass=%t: got %+v, error %v; want failing %v", pass, got, err, want)
		}
	}
}

func recordAssigneeGateAcceptance(t *testing.T, r gateRig, head string) {
	t.Helper()
	recordAssigneeGateAcceptanceOf(t, r, 70, head)
}

// recordAssigneeGateAcceptanceOf records the issue assignee's passed acceptance of pull request
// number of the rig's repository at head.
func recordAssigneeGateAcceptanceOf(t *testing.T, r gateRig, number int, head string) {
	t.Helper()
	if _, err := r.served.deps.Store.Pool.Exec(t.Context(), `update issues set assignee = 'alice' where key = $1`, r.issue); err != nil {
		t.Fatal(err)
	}
	id := workflowstore.AcceptanceStepID(r.issue, r.repo, number, head)
	resp := dispatchRequest(t, r.handler, http.MethodPut, "/api/v2/issues/"+r.issue+"/steps/"+id, map[string]any{
		"task": "assignee-acceptance", "step": 1, "kind": "step", "role": "acceptance", "generation": 1,
		"result": "passed", "ended_at": at(15), "repo": r.repo, "pull_request": number, "end_commit": head,
	}, "alice")
	if resp.Code != http.StatusOK {
		t.Fatalf("record assignee acceptance of #%d: HTTP %d: %s", number, resp.Code, resp.Body.String())
	}
}

func TestABranchCheckThatMatchesNoPullRequestGatesNone(t *testing.T) {
	t.Parallel()
	r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\"legion/GATE-1-other\"}\nThe part passes at its own head.\n:::\n")
	recordAssigneeGateAcceptance(t, r, headCommit)
	if results, readiness := r.readinessAt(t, headCommit, 70); !readiness.Ready || len(results.Failing) != 0 {
		t.Errorf("at #70's head the gate answers %+v and the bot reads %+v; want no failing check and the pull request ready", results, readiness)
	}
}

func TestTheGateLetsAPartMergeBeforeItsSiblingOpens(t *testing.T) {
	t.Parallel()
	const p1Branch, p2Branch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1-p2", "legion/GATE-1"
	r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+p1Branch+"\"}\nThe first part passes at its own head.\n:::\n\n"+
		":::check{#p2 surface=\"cli\" run=\"go test ./...\" branches=\""+p2Branch+"\"}\nThe second part passes at its own head.\n:::\n")
	r.head(t, 70, p1Branch, headCommit, nil)
	r.head(t, 71, wholeBranch, newHeadCommit, nil)
	r.pass(t, "p1", headCommit)
	recordAssigneeGateAcceptance(t, r, headCommit)
	if results, readiness := r.readinessAt(t, headCommit, 70); !readiness.Ready || len(results.Failing) != 0 {
		t.Errorf("at the first part's head, before the second part's pull request opens, the gate answers %+v and the bot reads %+v; want p1 passing, p2 not required, and the pull request ready", results, readiness)
	}
	if results, _ := r.readinessAt(t, newHeadCommit, 71); len(results.Failing) != 0 {
		t.Errorf("at the unnamed branch's head the gate answers %+v; want no failing checks", results)
	}
}

func TestTheGateTakesAPartFromABranchCheckOfAnyWhen(t *testing.T) {
	t.Parallel()
	const partBranch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1"
	r := newGateRig(t, ":::check{#p1 when=\"after_merge\" branches=\""+partBranch+"\"}\nThe part's merge carries its commit.\n:::\n\n"+
		":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes at its head.\n:::\n")
	r.head(t, 70, partBranch, headCommit, nil)
	r.head(t, 71, wholeBranch, newHeadCommit, nil)
	r.pass(t, "w1", newHeadCommit)
	recordAssigneeGateAcceptance(t, r, headCommit)
	if results, readiness := r.readinessAt(t, headCommit, 70); !readiness.Ready || len(results.Failing) != 0 {
		t.Errorf("at the after_merge part's head the gate answers %+v and the bot reads %+v; want w1 not required and the pull request ready", results, readiness)
	}
	if results, _ := r.readinessAt(t, newHeadCommit, 71); len(results.Failing) != 0 {
		t.Errorf("at the unnamed branch's head the gate answers %+v; want w1 passing", results)
	}
}

// Pull requests at one commit can have different applicable checks.
func TestTheGateDistinguishesPullRequestsAtTheSameCommit(t *testing.T) {
	t.Parallel()
	const partBranch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1"
	t.Run("after merge part shares the whole issue head", func(t *testing.T) {
		r := newGateRig(t, ":::check{#p1 when=\"after_merge\" branches=\""+partBranch+"\"}\nThe part merges.\n:::\n\n"+
			":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes.\n:::\n")
		r.head(t, 70, partBranch, headCommit, nil)
		r.head(t, 71, wholeBranch, headCommit, nil)
		r.pass(t, "w1", headCommit)
		for _, row := range []struct {
			number int
			want   []string
		}{{70, nil}, {71, nil}} {
			got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, row.number)
			if err != nil || !slices.Equal(got.Failing, row.want) {
				t.Errorf("#%d at the shared head: got %+v, error %v; want failing %v", row.number, got, err, row.want)
			}
		}
	})
	t.Run("merged part shares the whole issue head", func(t *testing.T) {
		r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes.\n:::\n\n"+
			":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes.\n:::\n")
		merged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		r.head(t, 70, partBranch, headCommit, &merged)
		r.head(t, 73, partBranch, ciEachHeadH3, nil)
		r.head(t, 71, wholeBranch, headCommit, nil)
		r.pass(t, "w1", headCommit)
		for _, row := range []struct {
			number int
			head   string
			want   []string
		}{{71, headCommit, nil}, {73, ciEachHeadH3, []string{"p1"}}} {
			got, err := r.gate.ResultsAt(t.Context(), r.issue, row.head, r.repo, r.base, row.number)
			if err != nil || !slices.Equal(got.Failing, row.want) {
				t.Errorf("#%d: got %+v, error %v; want failing %v", row.number, got, err, row.want)
			}
		}
	})
	t.Run("branch subject belongs to the other pull request", func(t *testing.T) {
		r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes.\n:::\n")
		r.head(t, 70, partBranch, headCommit, nil)
		r.head(t, 71, wholeBranch, headCommit, nil)
		for _, row := range []struct {
			number int
			want   []string
		}{{70, []string{"p1"}}, {71, nil}} {
			got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, row.number)
			if err != nil || !slices.Equal(got.Failing, row.want) {
				t.Errorf("#%d at the shared head: got %+v, error %v; want failing %v", row.number, got, err, row.want)
			}
		}
	})
}

// The stored head of the requested pull request must still be the head the bot asks about.
func TestTheGateFailsClosedForAnUnknownPullRequestHead(t *testing.T) {
	t.Parallel()
	const partBranch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1"
	for _, row := range []struct {
		name, repo string
		number     int
	}{
		{"another pull request in the same repository", "acme/widgets", 71},
		{"another repository at the old commit", "acme/gadgets", 9},
		{"same number in another repository", "acme/gadgets", 70},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes.\n:::\n")
			r.head(t, 70, partBranch, newHeadCommit, nil)
			r.headIn(t, row.repo, row.number, wholeBranch, headCommit, nil)
			r.pass(t, "p1", headCommit)
			got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70)
			if err != nil || !slices.Equal(got.Failing, []string{"p1"}) {
				t.Errorf("moved #70 at its old head: got %+v, error %v; want p1 failing", got, err)
			}
			current, err := r.gate.ResultsAt(t.Context(), r.issue, newHeadCommit, r.repo, r.base, 70)
			if err != nil || !slices.Equal(current.Failing, []string{"p1"}) {
				t.Errorf("current #70 without a pass: got %+v, error %v; want p1 failing", current, err)
			}
			r.pass(t, "p1", newHeadCommit)
			current, err = r.gate.ResultsAt(t.Context(), r.issue, newHeadCommit, r.repo, r.base, 70)
			if err != nil || len(current.Failing) != 0 {
				t.Errorf("current #70 with a pass: got %+v, error %v; want no failures", current, err)
			}
		})
	}
	t.Run("requested pull request is merged", func(t *testing.T) {
		r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes.\n:::\n")
		merged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		r.head(t, 70, partBranch, headCommit, &merged)
		r.pass(t, "p1", headCommit)
		got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70)
		if err != nil || !slices.Equal(got.Failing, []string{"p1"}) {
			t.Errorf("merged #70 at its final head: got %+v, error %v; want p1 failing", got, err)
		}
	})
	t.Run("a check that names no branch never applies to a pull request on a named branch", func(t *testing.T) {
		r := newGateRig(t, ":::check{#p1 when=\"after_merge\" branches=\""+partBranch+"\"}\nThe part merges.\n:::\n\n"+
			":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes.\n:::\n")
		r.head(t, 70, partBranch, newHeadCommit, nil)
		r.head(t, 71, wholeBranch, ciEachHeadH3, nil)
		if got, err := r.gate.ResultsAt(t.Context(), r.issue, newHeadCommit, r.repo, r.base, 70); err != nil || len(got.Failing) != 0 {
			t.Fatalf("#70 at its current head: got %+v, error %v; want no failures", got, err)
		}
		if got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70); err != nil || len(got.Failing) != 0 {
			t.Errorf("#70 at a stale head: got %+v, error %v; want no failures", got, err)
		}
	})
}
