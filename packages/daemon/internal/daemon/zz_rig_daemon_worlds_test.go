package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestAFreshSessionMovesAClaimToItsNewSession(t *testing.T) {
	t.Parallel()
	testRigTransfer(t)
}

func TestAStackedMergeIsRecordedAcrossARedeliveryAndARestart(t *testing.T) {
	t.Parallel()
	testRigStackedMerge(t)
}

func TestAStackedMergeBeforeMergingIsRecordedAsTheIssuesOwn(t *testing.T) {
	t.Parallel()
	testRigStackedMergeBeforeMerging(t)
}

func TestAReplacedArchitectInAcceptingGetsTheReviewersNotice(t *testing.T) {
	t.Parallel()
	testRigMoment(t, "accept-unmet", phase.Accepting)
}

func TestAReplacedImplementerInImplementingGetsItsTask(t *testing.T) {
	t.Parallel()
	testRigMoment(t, "word-test-broken", phase.Implementing)
}

func TestAReplacedImplementerAfterAPlannerGetsItsTask(t *testing.T) {
	t.Parallel()
	testRigMoment(t, "planned-implementing", phase.Implementing)
}

func TestAReplacedReviewerGetsItsTaskAndPostsItsReview(t *testing.T) {
	t.Parallel()
	testRigMoment(t, "word-test-new", phase.Reviewing)
}

func TestAReplacedImplementerOfAClosedIssueGetsItsRetro(t *testing.T) {
	t.Parallel()
	testRigMoment(t, "retro-closed", phase.Done)
}

func TestAReplacedImplementerOfAMergedIssueGetsItsRetro(t *testing.T) {
	t.Parallel()
	testRigMoment(t, "retro-merged", phase.Retro)
}

func TestAReplacedArchitectInRetroGetsItsChildsStartNotice(t *testing.T) {
	t.Parallel()
	testRigMoment(t, "child-in-retro", phase.Retro)
}

func TestAReplacedArchitectInMergingGetsItsChildsStartNotice(t *testing.T) {
	t.Parallel()
	testRigMoment(t, "child-in-merging", phase.Merging)
}

func TestAReplacedImplementerOfAClosedIssueGetsItsRetroOnStepsWithATester(t *testing.T) {
	t.Parallel()
	testRigCaseStep(t, "retro-closed", []string{"implementer", "tester", "reviewer"}, phase.Done)
}

func TestAReplacedImplementerOfAMergedIssueGetsItsRetroOnStepsWithATester(t *testing.T) {
	t.Parallel()
	testRigCaseStep(t, "retro-merged", []string{"implementer", "tester", "reviewer"}, phase.Retro)
}

func TestAReplacedArchitectInAcceptingGetsTheTestersNotice(t *testing.T) {
	t.Parallel()
	testRigCaseStep(t, "accept-unmet", []string{"implementer", "tester", "acceptance:owner"}, phase.Accepting)
}

func TestAReplacedArchitectInMergingGetsTheMergersDefectNotice(t *testing.T) {
	t.Parallel()
	testRigCaseStep(t, "notice-merging", []string{"implementer", "tester", "reviewer"}, phase.Merging)
}

func TestARetroAfterACloseRefusesADefectAndRetiresItsAgent(t *testing.T) {
	t.Parallel()
	testRigRetroAfterClose(t)
}
