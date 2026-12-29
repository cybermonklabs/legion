// A commit that is both the former head of a parent's pull request and the head of another
// repository's current pull request has one subject in this branch's reads, keyed by the commit's
// repository, where main had two, one for each row. This file holds what this branch answers there,
// so the difference from main is a test and not a surprise; it is this branch's answer alone and is
// kept out of the main-compatible file (parent_pull_request_former_fallback_test.go).
package api

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestOneSubjectAnswersForBothRowsAtAFormerParentHeadTheForkNowHolds: the installed parent's #70
// moves from eachHeadH1 to eachHeadH2 and the fork opens its own #60 at eachHeadH1, below the
// parent's number. The results route's read naming eachHeadH1 holds one subject there, the fork's
// #60, and that subject carries the answer of the row whose record verified the tester's CI-absent
// pass of pn: the parent's. The pass therefore stands (review of 0b0561a4, blocker 2).
//
// Limit, named: main holds two subjects at that commit, the parent's former head with the verified
// fallback and the fork's own #60 with its own record's answer. This branch holds one, keyed by the
// commit's repository, and it carries the parent row's answer, so the fork's own record does not
// answer at that commit while a fallback of the check is verified in the parent's.
//
// Mutants: the bridged row loses its own record to the lowest-numbered current row
// (M-FormerRowMaskedByCurrent), or its answer is written before the current row's and lost
// (M-FallbackRowAnswerOverwritten).
func TestOneSubjectAnswersForBothRowsAtAFormerParentHeadTheForkNowHolds(t *testing.T) {
	t.Parallel()
	r := newParentFormerRig(t, false)
	id := r.fallbackOf(t, "pn", "written now")
	parentFormerPush(t, r.checkStatesRig, parentFormerParent, r.attributed)
	writeHead(t, r.database, parentFormerFork, 60, eachHeadH1, "open", r.issue)
	check := checkOf(t, readResultsAt(t, r.route, r.issue, eachHeadH1), "pn")
	var at []model.PassStandsSubject
	for _, subject := range check.PassStands.Subjects {
		if subject.Basis.Commit == eachHeadH1 {
			at = append(at, subject)
		}
	}
	if len(at) != 1 {
		t.Fatalf("the read at %.7s holds %d subjects of pn there (%+v), want the fork's #60 alone: main holds the parent's former head beside it",
			eachHeadH1, len(at), at)
	}
	number := 0
	if at[0].Basis.PullRequest != nil {
		number = *at[0].Basis.PullRequest
	}
	if !strings.EqualFold(at[0].Basis.Repo, parentFormerFork) || number != 60 {
		t.Errorf("the one subject at %.7s is %s#%d, want the fork's %s#60", eachHeadH1, at[0].Basis.Repo, number, parentFormerFork)
	}
	if at[0].Answer != model.PassStandsYes || !slices.Contains(at[0].Results, id) {
		t.Errorf("the one subject at %.7s answers %q with results %v, want yes on the fallback %s the parent's record verified",
			eachHeadH1, at[0].Answer, at[0].Results, id)
	}
}
