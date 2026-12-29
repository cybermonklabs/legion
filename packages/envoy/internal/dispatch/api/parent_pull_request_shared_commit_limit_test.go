// A current pull request and a former parent head at the same commit share one answer.
package api

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestOneSubjectAnswersForBothRowsAtAFormerParentHeadTheForkNowHolds checks that the fork's
// current #60 does not overwrite the answer from the parent's verified fallback at the same SHA.
func TestOneSubjectAnswersForBothRowsAtAFormerParentHeadTheForkNowHolds(t *testing.T) {
	t.Parallel()
	r := newParentFormerRig(t, false)
	id := r.fallbackOf(t, "pn", "written now")
	parentFormerPush(t, r.checkStatesRig, parentFormerParent, r.attributed)
	writeHead(t, r.database, parentFormerFork, 60, eachHeadH1, "open", r.issue)
	check := checkOf(t, readResultsAt(t, r.route, r.issue, eachHeadH1), "pn")
	if stands := check.PassStands; stands.Answer != model.PassStandsYes || !slices.Contains(stands.Results, id) {
		t.Errorf("the named read at %.7s answers %q with results %v, want yes on the fallback %s the parent's record verified",
			eachHeadH1, stands.Answer, stands.Results, id)
	}
}
