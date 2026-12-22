package api

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
// request #70 is open at headCommit, on a server whose GitHub answers check runs from github and
// which reads the listener's CI record github.record, and the merge bot's GateReader on that
// server's Deps.
type gateRig struct {
	handler    http.Handler
	served     *server
	gate       *GateReader
	github     *ciEachHeadGitHub
	issue      string
	repo, base string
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
	options := resultsGitHubOfHeadsOptions(t, repos, github, routes...)
	options.browserPeers = true
	handler, _, _, served := newRegisteredTestServer(t, options)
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
	priority := 1
	own := deliveryrank.Base{Issue: issue, Project: "GATE", Board: "a"}
	pr := mergewindow.PullRequest{Number: number, Head: head, FactsHead: head, ChecksHead: head, HeadRef: "b70", BaseRef: "main",
		Approvals: []mergewindow.Approval{{Reviewer: "alice", Commit: head}}, PassedChecks: []string{mergebot.CIOKCheck}, SuccessfulChecks: []string{mergebot.CIOKCheck, "pr-title", "private-names"},
		Mergeable: mergewindow.MergeableYes, Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: issue,
			Project: "GATE", Priority: &priority, BoardRank: "a", Ranked: deliveryrank.Ranked{Own: own, Effective: own}}}
	return mergebot.Ready(pr, mergewindow.Admission{Number: number, Head: head, Kind: mergewindow.Free}, results, nil, "main", mergewindow.ApprovalCheck{})
}

// TestTheGateAnswerAtAHead reads the gate's answer at a pull request's head and the bot's
// readiness from it (readinessAt). A check that names a branch passes only where a pass of it
// stands at the head: a pass at an older head, a retracted pass and a pass whose check's words
// moved leave the pull request out, and a check CI proves passes on its run at the head. While no
// check of the issue names branches, a check that names no branch and whose answer at the head is
// no result, with no CI side or with a ci-ok run there that proves no check, keeps the pull request
// out of no group (the owner's interim, dispatch://INFRA-7964/ask/391ff4e2-f5a7-436a-9c24-4e4908ffad5d),
// and the gate still fails it. A fail of such a check at the head, a pass and a fail of it there, a
// run of it there that has not finished, a record there that holds no run of its name that counts
// (no run, another App's run alone, a check naming ci-ok with no run of ci-ok), a head with no
// record, which the gate reads record_undecided, a head the gate reads no run at (not_derived_at,
// after a push past the asked head; no_head, an issue with no pull request head) and a read of it
// there that failed still leave the pull request out, as does a fail of another check beside it,
// and so does no result once a check of the issue names branches: at the issue's own head, after
// the one pull request on that check's branch merged. The results route at the head answers no
// pass of each check the gate fails.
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
				r.github.set("acme/widgets", headCommit, completedRun(81, "go-checks", "success"))
				r.github.deliver(t, "acme/widgets", 70, headCommit)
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
				r.github.set("acme/widgets", headCommit, pendingRun(81, "go-checks", "in_progress"))
				r.github.deliver(t, "acme/widgets", 70, headCommit)
			}},
		{name: "a check CI proves that names no branch, whose record at the head holds no run of it", verification: ciEachHeadVerification, head: headCommit,
			want: resultsNotPassed, failing: []string{"c1"},
			arrange: func(t *testing.T, r gateRig) {
				r.github.set("acme/widgets", headCommit, completedRun(81, "lint", "success"))
				r.github.deliver(t, "acme/widgets", 70, headCommit)
			}},
		{name: "a check CI proves that names no branch, whose record at the head holds another App's run of it alone", verification: ciEachHeadVerification, head: headCommit,
			want: resultsNotPassed, failing: []string{"c1"},
			arrange: func(t *testing.T, r gateRig) {
				run := completedRun(81, "go-checks", "success")
				run["app"] = map[string]any{"id": 57789, "slug": "another-app"}
				r.github.set("acme/widgets", headCommit, run)
				r.github.deliver(t, "acme/widgets", 70, headCommit)
			}},
		{name: "a check CI proves that names no branch, at a head with no record", verification: ciEachHeadVerification, head: headCommit,
			want: resultsNotPassed, failing: []string{"c1"}, arrange: func(*testing.T, gateRig) {}},
		{name: "a check CI proves that names no branch, at a head the gate reads no run at, after a push past the asked head", verification: ciEachHeadVerification, head: headCommit,
			want: resultsNotPassed, failing: []string{"c1"},
			arrange: func(t *testing.T, r gateRig) {
				// #70 moved to newHeadCommit after the bot's snapshot at headCommit, so headCommit
				// heads no pull request of the issue, and the gate reads no run there (not_derived_at).
				writeHead(t, r.served.deps.Store, "acme/widgets", 70, newHeadCommit, "open", r.issue)
			}},
		{name: "a check CI proves that names no branch, of an issue the gate reads no head of", verification: ciEachHeadVerification, head: headCommit,
			want: resultsNotPassed, failing: []string{"c1"},
			arrange: func(t *testing.T, r gateRig) {
				// With no link or declaration, the issue holds no head for the gate to read.
				writeHead(t, r.served.deps.Store, "acme/widgets", 70, headCommit, "open", "")
				if _, err := r.served.deps.Store.Pool.Exec(t.Context(), `delete from issue_external_links where issue_key = $1 and url = 'https://github.com/acme/widgets/pull/70'`, r.issue); err != nil {
					t.Fatal(err)
				}
			}},
		// A check naming ci-ok, which only a document from before ci-ok's evidence ended holds
		// (holdCIOKCheck): a passing ci-ok run at the head, which proves no check, keeps no pull
		// request out and gives k1 no pass, and a record that holds no run of ci-ok keeps the pull
		// request out, as any check with no run of its name that counts does.
		{name: "a check naming ci-ok that names no branch, whose passing ci-ok run at the head proves no check", verification: gateCIJobCheck, head: headCommit,
			want: ready, failing: []string{"k1"},
			arrange: func(t *testing.T, r gateRig) {
				r.holdCIOKCheck(t)
				r.github.set("acme/widgets", headCommit, ciOKRunStarted(101, "ci-ok", "success", contracts.CIOKEvidenceEnd.Add(time.Hour)))
				r.github.deliver(t, "acme/widgets", 70, headCommit)
			}},
		{name: "a check naming ci-ok that names no branch, whose record at the head holds no run of ci-ok", verification: gateCIJobCheck, head: headCommit,
			want: resultsNotPassed, failing: []string{"k1"},
			arrange: func(t *testing.T, r gateRig) {
				r.holdCIOKCheck(t)
				r.github.set("acme/widgets", headCommit, ciOKRunStarted(102, "go-checks", "success", contracts.CIOKEvidenceEnd.Add(time.Hour)))
				r.github.deliver(t, "acme/widgets", 70, headCommit)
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
			results, readiness := r.readinessAt(t, row.head, number)
			if readiness != row.want || !results.Read || !slices.Equal(results.Failing, row.failing) {
				t.Fatalf("at #%d's head %s the gate answers %+v and the bot reads %+v; want the results read, failing %v, and %+v",
					number, row.head, results, readiness, row.failing, row.want)
			}
			read := readResultsAt(t, r.handler, r.issue, row.head)
			for _, check := range row.failing {
				if stands := checkOf(t, read, check).PassStands; stands.Answer == model.PassStandsYes {
					t.Errorf("the results route at %s answers %s %+v; want no pass of it, as the gate fails it", row.head, check, stands)
				}
			}
		})
	}
	// The gate's read gives a check that names no branch read_failed at an open pull request's head
	// only where its read of the CI bucket fails, as in TestTheGateReadsTheRecordByTheOneSelection,
	// so this case gives gateResultsOf that answer at the head, as
	// TestTheGateLeavesTheResultsUnreadWhereAReadAtThePullRequestFailed does, and Ready its results.
	t.Run("a check that names no branch, whose read at the head failed", func(t *testing.T) {
		t.Parallel()
		check := displaymodel.CheckBlock{BlockID: "k1", When: docs.CheckWhenBeforeMerge,
			PassStands: displaymodel.CheckPassStands{Answer: model.PassStandsUnknown, Reason: model.PassStandsReasonReadFailed}}
		results, _ := gateResultsOf([]displaymodel.CheckBlock{check}, nil, gateHead{commit: headCommit, repo: "acme/widgets", number: 70})
		want := mergebot.Readiness{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactIssueResults}
		if readiness := botReadiness("GATE-1", headCommit, 70, results); readiness != want || results.Read || !slices.Equal(results.Failing, []string{"k1"}) {
			t.Fatalf("the gate answers %+v and the bot reads %+v; want k1 failing, the results not read, and %+v", results, readiness, want)
		}
	})
	t.Run("a missing issue", func(t *testing.T) {
		t.Parallel()
		r := newGateRig(t, gateCheck)
		if results, err := r.gate.ResultsAt(t.Context(), "GATE-404", headCommit, r.repo, r.base, 70); err == nil {
			t.Fatalf("the gate's answer of an issue that does not exist is %+v; want an error", results)
		}
	})
}

// TestTheGateTakesACIOKAbsentOnlyWhereEachAbsentAnswerIsOne: a check the gate's read answers
// absent at several heads, as at one commit in two repositories, is a ci-ok case for the interim
// only where every one of those answers stood for a ci-ok run that proves no check, in whatever
// order the heads were read.
func TestTheGateTakesACIOKAbsentOnlyWhereEachAbsentAnswerIsOne(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		answers []bool
		want    bool
	}{
		{answers: []bool{true}, want: true},
		{answers: []bool{false}, want: false},
		{answers: []bool{true, true}, want: true},
		{answers: []bool{true, false}, want: false},
		{answers: []bool{false, true}, want: false},
	} {
		var gate ciGate
		for _, ciOK := range row.answers {
			gate.noteAbsent("c1", ciOK)
		}
		if got, noted := gate.ciOKAbsent["c1"]; !noted || got != row.want {
			t.Errorf("after absent answers whose ci-ok cause is %v the gate notes c1 %t (noted %t); want %t", row.answers, got, noted, row.want)
		}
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
		if got, err := r.gate.ResultsAt(t.Context(), r.issue, refused, r.repo, r.base, 70); err == nil {
			t.Errorf("the gate's answer at %q is %+v; want a refusal", refused, got)
		}
	}
}

// TestTheGateAtAHeadReadsTheChecksOfItsBranches holds the gate to the ordinary read's branch
// scope on an issue whose checks name branches: pull request 70 is a part, on p1's branch, and
// pull request 71 is on the whole issue's branch. At the part's head only p1 is required. At the
// whole issue's head, while the part is open, w1 is not yet due, so no pass of it stands, and p1
// is no check of that head. Once the part merges, w1 is due and its pass at the whole issue's head
// stands, and p1, compared with the part's final head, is still no check of that head.
func TestTheGateAtAHeadReadsTheChecksOfItsBranches(t *testing.T) {
	t.Parallel()
	const partBranch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1"
	r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes at its own head.\n:::\n\n"+
		":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes at its head.\n:::\n")
	r.head(t, 70, partBranch, headCommit, nil)
	r.head(t, 71, wholeBranch, newHeadCommit, nil)
	r.pass(t, "p1", headCommit)
	r.pass(t, "w1", newHeadCommit)

	if results, readiness := r.readinessAt(t, headCommit, 70); !readiness.Ready || len(results.Failing) != 0 {
		t.Errorf("at the part's head the gate answers %+v and the bot reads %+v; want only p1 required, and passing", results, readiness)
	}
	if results, _ := r.readinessAt(t, newHeadCommit, 71); !slices.Equal(results.Failing, []string{"w1"}) {
		t.Errorf("at the whole issue's head while the part is open the gate answers %+v; want w1 failing, as not yet due, and p1 not required", results)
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
// on another. Each head's go-checks run passed, the listener's record of each head holds it, and
// p1 passed at #70's head.
func newPartCIGateRig(t *testing.T) gateRig {
	t.Helper()
	return newPartCIGateRigOf(t, false)
}

// newPartCIGateRigOf is newPartCIGateRig, whose record of #70's head holds its go-checks run without
// the facts of the run's suite where gap says so (recordCIRuns), which the selection needs at an
// open pull request's current head.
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
		r.github.set(r.repo, head, run)
		if gap && number == 70 {
			recordCIRuns(t, r.github.record, r.repo, number, head, []map[string]any{run})
			continue
		}
		r.github.deliver(t, r.repo, number, head)
	}
	r.pass(t, "p1", headCommit)
	return r
}

// TestTheGatesBranchReadListsNoCheckRun holds the gate's ordinary read, the read naming no commit
// that places the checks of an issue whose checks name branches, to the listener's record, on the
// part rig (newPartCIGateRig), whose record holds each head's passing run. Asked at #70's head, the
// gate answers no failing check, as for any part, from the record alone: neither the ordinary read
// nor the read at the head lists GitHub's check runs of any head.
func TestTheGatesBranchReadListsNoCheckRun(t *testing.T) {
	t.Parallel()
	r := newPartCIGateRig(t)
	got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70)
	if err != nil || !got.Read || len(got.Failing) != 0 {
		t.Errorf("at the part's head the gate answers %+v (%v); want p1 and c1 passing", got, err)
	}
	listed := map[int]int{}
	for number, head := range gatePartHeads {
		listed[number] = r.github.requests(r.repo, head)
	}
	if want := map[int]int{70: 0, 71: 0, 72: 0}; !maps.Equal(listed, want) {
		t.Errorf("the gate listed GitHub's check runs %v times, by pull request; want %v: the gate reads the record alone", listed, want)
	}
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
		// A blank ci_repo names no repository, so the ordinary read compares the check with every
		// head, and the gate requires it at the other repository's pull request too.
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
			if got, _ := gateResultsOf([]displaymodel.CheckBlock{check}, nil, gateHead{commit: headCommit, repo: "acme/gadgets"}); !slices.Equal(got.Failing, row.want) {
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
			got, _ := gateResultsOf([]displaymodel.CheckBlock{atHead}, []displaymodel.CheckBlock{live},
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
			got, _ := gateResultsOf([]displaymodel.CheckBlock{atHead}, live,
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
			got, _ := gateResultsOf([]displaymodel.CheckBlock{check}, []displaymodel.CheckBlock{live},
				gateHead{commit: headCommit, repo: ownRepo, number: number, issueRepo: row.issueRepo, known: true})
			if !slices.Equal(got.Failing, row.want) {
				t.Errorf("gate answers failing %v, want %v", got.Failing, row.want)
			}
		})
	}
}

func TestTheGateFailsForAStoredSubjectOfAnIssueWithoutARepository(t *testing.T) {
	t.Parallel()
	github := newCIEachHeadGitHub()
	handler, _, served := resultsGitHubServed(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, github.serve)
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
		if err != nil || !slices.Equal(got.Failing, []string{"p1"}) {
			t.Errorf("stored #70, pass=%t: got %+v, error %v; want p1 failing", pass, got, err)
		}
	}
}

// TestTheGateRequiresABranchCheckThatMatchesNoPullRequest is the same rule on a served issue:
// p1 names a branch no pull request is on, so the ordinary read answers it no
// (no_pull_request_on_branches), and at pull request 70's head the gate fails it and the bot
// does not read the pull request as ready.
func TestTheGateRequiresABranchCheckThatMatchesNoPullRequest(t *testing.T) {
	t.Parallel()
	r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\"legion/GATE-1-other\"}\nThe part passes at its own head.\n:::\n")
	r.pass(t, "p1", headCommit)
	if results, readiness := r.readinessAt(t, headCommit, 70); readiness.Ready || !slices.Equal(results.Failing, []string{"p1"}) {
		t.Errorf("at #70's head the gate answers %+v and the bot reads %+v; want p1 failing and the pull request not ready", results, readiness)
	}
}

// TestTheGateLetsAPartMergeBeforeItsSiblingOpens reads an issue of two parts, p1 and p2, where
// only p1's pull request, 70, is open, with p1's pass at its head, and the whole issue's pull
// request 71 is open on the issue's own branch. p2's branch matches no pull request yet, so the
// read places p2 at no head and answers it no. At the part's head p2 is not required, so p1 can
// merge before p2's pull request opens; at the issue's own head p2 fails.
func TestTheGateLetsAPartMergeBeforeItsSiblingOpens(t *testing.T) {
	t.Parallel()
	const p1Branch, p2Branch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1-p2", "legion/GATE-1"
	r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+p1Branch+"\"}\nThe first part passes at its own head.\n:::\n\n"+
		":::check{#p2 surface=\"cli\" run=\"go test ./...\" branches=\""+p2Branch+"\"}\nThe second part passes at its own head.\n:::\n")
	r.head(t, 70, p1Branch, headCommit, nil)
	r.head(t, 71, wholeBranch, newHeadCommit, nil)
	r.pass(t, "p1", headCommit)
	if results, readiness := r.readinessAt(t, headCommit, 70); !readiness.Ready || len(results.Failing) != 0 {
		t.Errorf("at the first part's head, before the second part's pull request opens, the gate answers %+v and the bot reads %+v; want p1 passing, p2 not required, and the pull request ready", results, readiness)
	}
	if results, _ := r.readinessAt(t, newHeadCommit, 71); !slices.Equal(results.Failing, []string{"p2"}) {
		t.Errorf("at the issue's own head the gate answers %+v; want p2 failing, as its branch matches no pull request, and p1 not required", results)
	}
}

// TestTheGateTakesAPartFromABranchCheckOfAnyWhen reads an issue whose only branch check, p1, is
// after_merge, with the part's pull request 70 open on its branch and the whole issue's pull
// request 71 open on the issue's own branch, w1 passing at 71's head. The read makes 70 a part,
// as a check of any when that names its branch does (comparisonReader.isPartHead), so w1 is not
// yet due while 70 is open. At 70's head the gate takes the same part and does not require w1,
// so the part's pull request is ready; at 71's head w1 fails, as not yet due.
func TestTheGateTakesAPartFromABranchCheckOfAnyWhen(t *testing.T) {
	t.Parallel()
	const partBranch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1"
	r := newGateRig(t, ":::check{#p1 when=\"after_merge\" branches=\""+partBranch+"\"}\nThe part's merge carries its commit.\n:::\n\n"+
		":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes at its head.\n:::\n")
	r.head(t, 70, partBranch, headCommit, nil)
	r.head(t, 71, wholeBranch, newHeadCommit, nil)
	r.pass(t, "w1", newHeadCommit)
	if results, readiness := r.readinessAt(t, headCommit, 70); !readiness.Ready || len(results.Failing) != 0 {
		t.Errorf("at the after_merge part's head the gate answers %+v and the bot reads %+v; want w1 not required and the pull request ready", results, readiness)
	}
	if results, _ := r.readinessAt(t, newHeadCommit, 71); !slices.Equal(results.Failing, []string{"w1"}) {
		t.Errorf("at the issue's own head while the part is open the gate answers %+v; want w1 failing, as not yet due", results)
	}
}

// The ordinary read's subjects and part branches must apply to the requested pull request, not
// another pull request that happens to have the same commit.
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
		}{{70, nil}, {71, []string{"w1"}}} {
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
		}{{71, headCommit, []string{"w1"}}, {73, ciEachHeadH3, []string{"p1"}}} {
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
	t.Run("a part's not-yet-due whole issue check at a stale head", func(t *testing.T) {
		r := newGateRig(t, ":::check{#p1 when=\"after_merge\" branches=\""+partBranch+"\"}\nThe part merges.\n:::\n\n"+
			":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes.\n:::\n")
		r.head(t, 70, partBranch, newHeadCommit, nil)
		r.head(t, 71, wholeBranch, ciEachHeadH3, nil)
		// At #70's current head the ordinary read makes it a part, so the not-yet-due w1 is not required.
		if got, err := r.gate.ResultsAt(t.Context(), r.issue, newHeadCommit, r.repo, r.base, 70); err != nil || len(got.Failing) != 0 {
			t.Fatalf("#70 at its current head: got %+v, error %v; want no failures", got, err)
		}
		// At #70's old head the read no longer knows it, so even the part fails w1 closed.
		if got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70); err != nil || !slices.Equal(got.Failing, []string{"w1"}) {
			t.Errorf("#70 at a stale head: got %+v, error %v; want w1 failing", got, err)
		}
	})
}
