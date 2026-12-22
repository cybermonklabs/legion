// gate_results_snapshot_test.go holds the merge bot's results read at a head (GateReader.ResultsAt)
// to its CI evidence: a check CI proves is answered from the window snapshot's checks of the asked
// pull request, which the bot hands the gate, and no check run is listed at GitHub for it. Where the
// snapshot cannot stand in for the listing, the check fails closed. The routes' reads, which no
// snapshot backs, list every head as before.
package api

import (
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// gateHeadOf is the head of pull request number of acme/widgets in the twelve-head rig: #70's is
// headCommit, the head newGateRig stores, and each other's a commit of its own.
func gateHeadOf(number int) string {
	if number == 70 {
		return headCommit
	}
	return fmt.Sprintf("7%039d", number)
}

// gateTwelveHeads are the open pull requests of the twelve-head rig, #70 to #81.
var gateTwelveHeads = []int{70, 71, 72, 73, 74, 75, 76, 77, 78, 79, 80, 81}

// newTwelveHeadGateRig is newGateRig with c1, a check CI proves (ciEachHeadVerification), on an
// issue whose twelve pull requests are open, each at a head of its own whose go-checks run GitHub
// lists as a success: a listing read of the check lists all twelve.
func newTwelveHeadGateRig(t *testing.T) gateRig {
	t.Helper()
	r := newGateRig(t, ciEachHeadVerification)
	for _, number := range gateTwelveHeads {
		if number != 70 {
			r.head(t, number, "legion/work", gateHeadOf(number), nil)
		}
		r.github.set(r.repo, gateHeadOf(number), completedRun(int64(900+number), "go-checks", "success"))
	}
	return r
}

// listed is how many times the rig's GitHub listed the check runs of each of numbers' heads in
// acme/widgets, by number.
func (r gateRig) listed(numbers ...int) map[int]int {
	counts := make(map[int]int, len(numbers))
	for _, number := range numbers {
		counts[number] = r.github.requests(r.repo, gateHeadOf(number))
	}
	return counts
}

// listings is how many listings of the twelve heads the rig's GitHub answered in all.
func (r gateRig) listings() int {
	total := 0
	for _, count := range r.listed(gateTwelveHeads...) {
		total += count
	}
	return total
}

// TestTheGateAnswersCIFromTheSnapshotAndListsNothing reads c1 at three of twelve open heads, each
// with the snapshot's checks of its own pull request. The answer comes from the snapshot: a
// success passes, and a failure or a run still running fails, while GitHub, which lists a success
// at every head, is asked nothing. A read that lists the check's heads lists all twelve each time,
// 36 in all, and answers each row from GitHub's success.
func TestTheGateAnswersCIFromTheSnapshotAndListsNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		checks  func(head string) mergebot.SnapshotChecks
		failing []string
	}{
		{"a success in the snapshot", func(head string) mergebot.SnapshotChecks {
			return mergebot.SnapshotChecks{Head: head, Successful: []string{mergebot.CIOKCheck, "go-checks"}}
		}, nil},
		{"a failure in the snapshot", func(head string) mergebot.SnapshotChecks {
			return mergebot.SnapshotChecks{Head: head, Failed: []string{"go-checks"}, Successful: []string{mergebot.CIOKCheck}}
		}, []string{"c1"}},
		{"a run the snapshot holds running", func(head string) mergebot.SnapshotChecks {
			return mergebot.SnapshotChecks{Head: head, Running: []string{"go-checks"}, Successful: []string{mergebot.CIOKCheck}}
		}, []string{"c1"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newTwelveHeadGateRig(t)
			for _, number := range []int{70, 71, 72} {
				head := gateHeadOf(number)
				got, err := r.gate.ResultsAt(t.Context(), r.issue, head, r.repo, r.base, number, row.checks(head))
				if err != nil || !got.Read || !slices.Equal(got.Failing, row.failing) {
					t.Errorf("#%d at its head: the gate answers %+v (%v); want read, failing %v", number, got, err, row.failing)
				}
			}
			if r.listings() != 0 {
				t.Fatalf("three reads at a head listed GitHub's check runs %v, by pull request; want no listing", r.listed(gateTwelveHeads...))
			}
		})
	}
}

// TestTheGateAnswersAsTheListingDid holds each answer from the snapshot to the answer a listing of
// the same run gave: GitHub serves the run named in each row at #70's head, and the snapshot
// holds that run as the window's view holds it. A run that passed passes; a failed or cancelled
// run, which the view counts failed, a neutral run, which is no strict success, a run still
// running and no run at all fail; and a sibling's failure at its own head does not touch the
// asked head's pass.
func TestTheGateAnswersAsTheListingDid(t *testing.T) {
	t.Parallel()
	running := map[string]any{"id": int64(85), "name": "go-checks", "status": "in_progress", "conclusion": nil, "html_url": ciRunURL(85)}
	for _, row := range []struct {
		name    string
		runs    []map[string]any
		sibling bool
		checks  mergebot.SnapshotChecks
		failing []string
	}{
		{name: "success", runs: []map[string]any{completedRun(81, "go-checks", "success")},
			checks: mergebot.SnapshotChecks{Head: headCommit, Successful: []string{mergebot.CIOKCheck, "go-checks"}}},
		{name: "failure", runs: []map[string]any{completedRun(82, "go-checks", "failure")},
			checks: mergebot.SnapshotChecks{Head: headCommit, Failed: []string{"go-checks"}, Successful: []string{mergebot.CIOKCheck}}, failing: []string{"c1"}},
		{name: "cancelled", runs: []map[string]any{completedRun(83, "go-checks", "cancelled")},
			checks: mergebot.SnapshotChecks{Head: headCommit, Failed: []string{"go-checks"}, Successful: []string{mergebot.CIOKCheck}}, failing: []string{"c1"}},
		{name: "neutral", runs: []map[string]any{completedRun(84, "go-checks", "neutral")},
			checks: mergebot.SnapshotChecks{Head: headCommit, Successful: []string{mergebot.CIOKCheck}}, failing: []string{"c1"}},
		{name: "running", runs: []map[string]any{running},
			checks: mergebot.SnapshotChecks{Head: headCommit, Running: []string{"go-checks"}, Successful: []string{mergebot.CIOKCheck}}, failing: []string{"c1"}},
		{name: "no run of the name",
			checks: mergebot.SnapshotChecks{Head: headCommit, Successful: []string{mergebot.CIOKCheck}}, failing: []string{"c1"}},
		{name: "a sibling failed while the asked head passed", runs: []map[string]any{completedRun(86, "go-checks", "success")}, sibling: true,
			checks: mergebot.SnapshotChecks{Head: headCommit, Successful: []string{mergebot.CIOKCheck, "go-checks"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newGateRig(t, ciEachHeadVerification)
			r.github.set(r.repo, headCommit, row.runs...)
			if row.sibling {
				r.head(t, 71, "legion/work", newHeadCommit, nil)
				r.github.set(r.repo, newHeadCommit, completedRun(87, "go-checks", "failure"))
			}
			got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70, row.checks)
			if err != nil || !got.Read || !slices.Equal(got.Failing, row.failing) {
				t.Fatalf("the gate answers %+v (%v); want read, failing %v, as the listing of the same run answered", got, err, row.failing)
			}
		})
	}
}

func TestTheGateAnswersBranchlessCIForTheExplicitBodyClaim(t *testing.T) {
	t.Parallel()
	r := newGateRig(t, ciEachHeadVerification)
	other := issueInRepository(t, r.handler, "OTHER", r.repo, "The issue named by the branch")
	ctx, pool := t.Context(), r.served.deps.Store.Pool
	const url = "https://github.com/acme/widgets/pull/70"
	if _, err := pool.Exec(ctx, `delete from issue_external_links where issue_key = $1 and url = $2`, r.issue, url); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update pull_request_heads set issue_key = $1, head_ref = $2, checked_at = now() where repo = $3 and number = 70`,
		other.Key, "legion/"+other.Key, r.repo); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
		select repo, number, head_sha, event_at, $2, true
		from pull_request_heads where repo = $1 and number = 70`, r.repo, r.issue); err != nil {
		t.Fatal(err)
	}
	r.evidence = mergebot.SnapshotChecks{Head: headCommit, Successful: []string{mergebot.CIOKCheck, "go-checks"}}
	results, ready := r.readinessAt(t, headCommit, 70)
	if !results.Read || len(results.Failing) != 0 || !ready.Ready {
		t.Fatalf("the passing branchless check of the body claim did not stand: results=%+v readiness=%+v", results, ready)
	}
	if got := r.github.requests(r.repo, headCommit); got != 0 {
		t.Fatalf("the gate listed %d GitHub check runs; want the snapshot's success", got)
	}
}

// TestTheSnapshotsResultIsTheAskedHeadsOwnDerivedResult: the gate's read at #70's head derives
// c1's pass from the snapshot's success. That result names no check run, yet its id is a derived
// result's (ciResultIDPrefix) and the one its `ci` names, so derivedAtAnotherHead counts it at the
// asked head, where c1's pass stands and names it, and reads it as another head's result at a head
// whose own run derived a pass of its own.
func TestTheSnapshotsResultIsTheAskedHeadsOwnDerivedResult(t *testing.T) {
	t.Parallel()
	r := newGateRig(t, ciEachHeadVerification)
	evidence := &ciSnapshotEvidence{repo: r.repo, checks: mergebot.SnapshotChecks{Head: headCommit, Successful: []string{mergebot.CIOKCheck, "go-checks"}}}
	body, _, _, err := r.served.readIssueChecks(t.Context(), r.issue, headCommit, false, evidence, nil, nil)
	if err != nil || len(body.Checks) != 1 || body.Checks[0].CI == nil || len(body.Checks[0].Results) != 1 {
		t.Fatalf("the gate's read at #70's head answers %+v (%v); want c1 with its ci and one derived result", body.Checks, err)
	}
	c1 := body.Checks[0]
	derived := c1.Results[0]
	if !strings.HasPrefix(derived.ID, ciResultIDPrefix) || derived.ID != c1.CI.Result || derived.Verdict != "pass" {
		t.Fatalf("c1's result from the snapshot is %q, a %s, and its ci names %q; want a derived result's id, the one its ci names, of a pass",
			derived.ID, derived.Verdict, c1.CI.Result)
	}
	if derivedAtAnotherHead(derived, c1.CI) {
		t.Errorf("derivedAtAnotherHead reads %q as another head's result at the head that derived it", derived.ID)
	}
	if another := (&model.CheckCI{State: derived.Verdict, Result: ciResultIDPrefix + "81"}); !derivedAtAnotherHead(derived, another) {
		t.Errorf("derivedAtAnotherHead counts %q at a head whose own run derived %q; want it read as another head's result", derived.ID, another.Result)
	}
	if c1.PassStands.Answer != model.PassStandsYes || !slices.Equal(c1.PassStands.Results, []string{derived.ID}) {
		t.Errorf("c1's pass at #70's head is %+v; want yes, naming %q", c1.PassStands, derived.ID)
	}
}

// TestTheGateFailsClosedWhereTheSnapshotCannotStandIn: GitHub lists a go-checks success at #70's
// head in every row, so a listing read passes c1. The snapshot cannot stand in for that listing
// where a commit status shares the check's name, since the view merges the two; where the asked
// commit also heads a pull request of the issue in another repository, whose view the snapshot of
// acme/widgets does not hold; and where the snapshot's checks are of another head. Each fails c1,
// and none lists GitHub.
func TestTheGateFailsClosedWhereTheSnapshotCannotStandIn(t *testing.T) {
	t.Parallel()
	passed := []string{mergebot.CIOKCheck, "go-checks"}
	for _, row := range []struct {
		name   string
		infra  bool
		checks mergebot.SnapshotChecks
	}{
		{name: "a commit status named like the check",
			checks: mergebot.SnapshotChecks{Head: headCommit, Successful: passed, Statuses: []string{"go-checks"}}},
		{name: "the asked commit heads a pull request in another repository", infra: true,
			checks: mergebot.SnapshotChecks{Head: headCommit, Successful: passed}},
		{name: "the snapshot's checks of another head",
			checks: mergebot.SnapshotChecks{Head: newHeadCommit, Successful: passed}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newGateRig(t, ciEachHeadVerification, "acme/infra")
			r.github.set(r.repo, headCommit, completedRun(81, "go-checks", "success"))
			if row.infra {
				writeHead(t, r.served.deps.Store, "acme/infra", 9, headCommit, "merged", r.issue)
				r.github.set("acme/infra", headCommit, completedRun(82, "go-checks", "success"))
			}
			got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70, row.checks)
			if err != nil || !got.Read || !slices.Equal(got.Failing, []string{"c1"}) {
				t.Errorf("the gate answers %+v (%v); want c1 failing", got, err)
			}
			if widgets, infra := r.github.requests(r.repo, headCommit), r.github.requests("acme/infra", headCommit); widgets+infra != 0 {
				t.Errorf("the read listed GitHub's check runs %d times in acme/widgets and %d in acme/infra; want no listing", widgets, infra)
			}
		})
	}
}

// TestTheRoutesReadsStillListEveryHead: the results routes hold no snapshot, so each read of c1
// on the twelve-head rig lists every open head once, whether it names no commit, names #70's
// head, on either version of the route, or names a commit no pull request heads, where c1's `ci`
// is not_derived_at and names each of the twelve heads.
func TestTheRoutesReadsStillListEveryHead(t *testing.T) {
	t.Parallel()
	r := newTwelveHeadGateRig(t)
	for _, row := range []struct{ name, path string }{
		{"v1 naming no commit", "/api/v1/issues/" + r.issue + "/results"},
		{"v1 at #70's head", "/api/v1/issues/" + r.issue + "/results?at=" + headCommit},
		{"v2 at #70's head", "/api/v2/issues/" + r.issue + "/checks?at=" + headCommit},
		{"v1 at a commit no pull request heads", "/api/v1/issues/" + r.issue + "/results?at=" + mergeCommit},
	} {
		before := r.listed(gateTwelveHeads...)
		if response := dispatchRequest(t, r.handler, http.MethodGet, row.path, nil, "alice"); response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", row.name, response.Code, response.Body.String())
		}
		after := r.listed(gateTwelveHeads...)
		for _, number := range gateTwelveHeads {
			if read := after[number] - before[number]; read != 1 {
				t.Errorf("%s listed #%d's head %d times; want once, as each head of the check", row.name, number, read)
			}
		}
	}
	ci := checkOf(t, readResultsAt(t, r.handler, r.issue, mergeCommit), "c1").CI
	if ci == nil || ci.Case != ciCaseNotDerivedAt {
		t.Fatalf("c1's ci at a commit no pull request heads is %+v; want %s", ci, ciCaseNotDerivedAt)
	}
	for _, number := range gateTwelveHeads {
		if named := fmt.Sprintf("at %s, the head of %s#%d", gateHeadOf(number), r.repo, number); !strings.Contains(ci.Detail, named) {
			t.Errorf("c1's ci at a commit no pull request heads says %q; want it to name %q", ci.Detail, named)
		}
	}
}

// TestTheGateReportsTheHeadsItDidNotList: the gate's read at #70's head answers, as CIHeads, the
// twelve heads a listing read of c1 would have listed, though it lists none; on an issue with no
// check CI proves it answers 0.
func TestTheGateReportsTheHeadsItDidNotList(t *testing.T) {
	t.Parallel()
	checks := mergebot.SnapshotChecks{Head: headCommit, Successful: []string{mergebot.CIOKCheck, "go-checks"}}
	for _, row := range []struct {
		name string
		rig  func(t *testing.T) gateRig
		want int
	}{
		{"twelve open heads of a check CI proves", newTwelveHeadGateRig, 12},
		{"no check CI proves", func(t *testing.T) gateRig { return newGateRig(t, gateCheck) }, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := row.rig(t)
			got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70, checks)
			if err != nil || got.CIHeads != row.want {
				t.Fatalf("the gate answers %+v (%v); want CIHeads %d", got, err, row.want)
			}
		})
	}
}

// TestTheGateKeepsTheHeadsItSelectedWhenALaterReadFails: the owner acceptance's carry from a pass
// at #71's head needs a conflict worker and a base head, and the rig gives the gate neither, so the
// read after the gate's read at #70's head fails. The gate answers that error with CIHeads 12, the
// heads its read at head selected, and nothing else: a read that lists check runs had listed them
// before it failed.
func TestTheGateKeepsTheHeadsItSelectedWhenALaterReadFails(t *testing.T) {
	t.Parallel()
	r := newTwelveHeadGateRig(t)
	acceptancePlan(t, r, []string{"implementer", "acceptance:owner"}, 1)
	passOwnerAcceptance(t, r, gateHeadOf(71))
	checks := mergebot.SnapshotChecks{Head: headCommit, Successful: []string{mergebot.CIOKCheck, "go-checks"}}
	got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70, checks)
	if want := (mergebot.IssueResults{CIHeads: 12}); err == nil || !strings.Contains(err.Error(), "read acceptance carry") || !reflect.DeepEqual(got, want) {
		t.Fatalf("the gate answers %+v (%v); want the acceptance carry's error with %+v", got, err, want)
	}
}

// TestTheGateAnswersEachFailedStepOfItsOrdinaryReadWithTheHeadsAlone: on the part rig
// (newPartCIGateRig), whose checks name branches, the gate's read at #70's head selects c1's three
// open heads, and the ordinary read then places the checks. Each step of the ordinary read that can
// fail, failed in turn (GateReader.faults), answers an error that carries the planted one, in the
// step's own words, with CIHeads 3 and nothing else, as the failed carry of the owner's acceptance
// does (TestTheGateKeepsTheHeadsItSelectedWhenALaterReadFails): the read itself, its comparison, the
// resolve of the issue's repository and the issue's attributed heads.
func TestTheGateAnswersEachFailedStepOfItsOrdinaryReadWithTheHeadsAlone(t *testing.T) {
	t.Parallel()
	r := newPartCIGateRig(t)
	checks := mergebot.SnapshotChecks{Head: headCommit, Successful: []string{mergebot.CIOKCheck, "go-checks"}}
	if got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70, checks); err != nil || !got.Read || got.CIHeads != 3 {
		t.Fatalf("with no step failed the gate answers %+v (%v); want a read with CIHeads 3", got, err)
	}
	for _, row := range []struct {
		step string
		// says is what the step's error says: the planted error's words, and the step's own where it
		// has an error of its own.
		says string
	}{
		{step: "ordinary read", says: "the planted failure of the ordinary read"},
		{step: "comparison", says: "read the checks of " + r.issue + ": the ordinary read answered no comparison\nthe planted failure of the comparison"},
		{step: "resolve", says: "read the repository of " + r.issue + ": the resolve did not answer\nthe planted failure of the resolve"},
		{step: "attributed heads", says: "the planted failure of the attributed heads"},
	} {
		planted := errors.New("the planted failure of the " + row.step)
		r.gate.faults = map[string]error{row.step: planted}
		got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70, checks)
		if want := (mergebot.IssueResults{CIHeads: 3}); !errors.Is(err, planted) || err.Error() != row.says || !reflect.DeepEqual(got, want) {
			t.Errorf("with the %s failed the gate answers %+v (%v); want an error that says %q, with %+v", row.step, got, err, row.says, want)
		}
	}
}
