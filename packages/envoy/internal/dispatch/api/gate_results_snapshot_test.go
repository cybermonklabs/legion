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

func gateHeadOf(number int) string {
	if number == 70 {
		return headCommit
	}
	return fmt.Sprintf("7%039d", number)
}

var gateTwelveHeads = []int{70, 71, 72, 73, 74, 75, 76, 77, 78, 79, 80, 81}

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

func (r gateRig) listed(numbers ...int) map[int]int {
	counts := make(map[int]int, len(numbers))
	for _, number := range numbers {
		counts[number] = r.github.requests(r.repo, gateHeadOf(number))
	}
	return counts
}

func (r gateRig) listings() int {
	total := 0
	for _, count := range r.listed(gateTwelveHeads...) {
		total += count
	}
	return total
}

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
	recordAssigneeGateAcceptanceOf(t, r, 70, headCommit)
	results, ready := r.readinessAt(t, headCommit, 70)
	if !results.Read || len(results.Failing) != 0 || !ready.Ready {
		t.Fatalf("the passing branchless check of the body claim did not stand: results=%+v readiness=%+v", results, ready)
	}
	if got := r.github.requests(r.repo, headCommit); got != 0 {
		t.Fatalf("the gate listed %d GitHub check runs; want the snapshot's success", got)
	}
}

func TestTheSnapshotsResultIsTheAskedHeadsOwnDerivedResult(t *testing.T) {
	t.Parallel()
	r := newGateRig(t, ciEachHeadVerification)
	evidence := &ciSnapshotEvidence{repo: r.repo, checks: mergebot.SnapshotChecks{Head: headCommit, Successful: []string{mergebot.CIOKCheck, "go-checks"}}}
	body, _, _, err := r.served.readIssueChecks(t.Context(), r.issue, headCommit, evidence, nil, nil)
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

func TestTheGateAnswersAFailedReadOfTheStoredHeadsWithTheHeadsAlone(t *testing.T) {
	t.Parallel()
	r := newGateRig(t, ciEachHeadVerification)
	checks := mergebot.SnapshotChecks{Head: headCommit, Successful: []string{mergebot.CIOKCheck, "go-checks"}}
	if got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70, checks); err != nil || !got.Read || got.CIHeads != 1 {
		t.Fatalf("without a failed read the gate answers %+v (%v); want a read with CIHeads 1", got, err)
	}
	planted := errors.New("the stored heads read failed")
	r.gate.faults = map[string]error{"stored heads": planted}
	got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70, checks)
	if want := (mergebot.IssueResults{CIHeads: 1}); !errors.Is(err, planted) || !reflect.DeepEqual(got, want) {
		t.Errorf("with the stored heads read failed the gate answers %+v (%v); want the planted error with %+v", got, err, want)
	}
}
