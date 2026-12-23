package api

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAPassAtAParentPullRequestsHeadStands(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	atParent := fmt.Sprintf("pull request 22415 at %.7s of %s", headCommit, parityParentRepo)

	t.Run("a a stored parent row", func(t *testing.T) {
		t.Parallel()
		pair := newParityPair(t, appKey)
		issue := pair.issue(t, "RPA", parityBeforeMergeCheck)
		learned := pair.clock.now().Add(-time.Hour)
		pair.each(func(stack *parityStack) {
			storeParityParentHead(t, stack.rig.database, 22415, headCommit, issue, learned)
		})
		pair.record(t, issue, "k1", headCommit)
		pair.each(func(stack *parityStack) {
			if repo := storedCommitRepo(t, stack.rig.database, displaymodel.CheckResult{ID: stack.ids[0]}); repo != nil {
				t.Fatalf("the pass at the fork's commit stored commit_repo %q on %s's stack, want none: the commit is the issue's own repository's", *repo, stack.who)
			}
		})

		read := pair.read(t, issue, "the first read")
		standsAtBasis(t, read.writer, "k1", pair.writer.ids[0], atParent)
		if answer := checkOf(t, read.writer, "k1").PassStands.Answer; answer != model.PassStandsYes {
			t.Errorf("the writer's k1 pass_stands answer = %q, want %q", answer, model.PassStandsYes)
		}
		read.callsNone(t)
	})

	t.Run("b a parent's pull request the read learns", func(t *testing.T) {
		t.Parallel()
		pair := newParityPair(t, appKey)
		issue := pair.issue(t, "RPB", parityBeforeMergeCheck)
		pair.record(t, issue, "k1", headCommit)
		pair.github.namesParentPulls(headCommit, parityParentPull(22415, headCommit, issue))

		read := pair.read(t, issue, "the first read")
		standsAtBasis(t, read.writer, "k1", pair.writer.ids[0], atParent)
		if answer := checkOf(t, read.writer, "k1").PassStands.Answer; answer != model.PassStandsYes {
			t.Errorf("the writer's k1 pass_stands answer = %q, want %q", answer, model.PassStandsYes)
		}
		var readVia *string
		if err := pair.writer.rig.database.Pool.QueryRow(context.Background(),
			`select read_via from pull_request_heads where repo = $1 and number = 22415`, parityParentRepo).Scan(&readVia); err != nil {
			t.Fatalf("read the writer's row of %s#22415: %v", parityParentRepo, err)
		}
		if readVia == nil || *readVia != parityRepo {
			t.Fatalf("the writer stored %s#22415 read via %v, want %s", parityParentRepo, readVia, parityRepo)
		}
		read.calls(t, parityPulls, 1)
	})
}

func TestAPassTheReleaseBeforeRecordedAtAParentsHeadDuringTheRollStands(t *testing.T) {
	t.Parallel()
	pair := newParityPair(t, fixtureAppPEM(t))
	issue := pair.issue(t, "RPR", parityBeforeMergeCheck)
	learned := pair.clock.now().Add(-time.Hour)
	atParent := fmt.Sprintf("pull request 22415 at %.7s of %s", headCommit, parityParentRepo)
	pair.each(func(stack *parityStack) {
		storeParityParentHead(t, stack.rig.database, 22415, headCommit, issue, learned)
	})
	pair.record(t, issue, "k1", headCommit)

	before := pair.read(t, issue, "the read before the old pod's row")
	standsAtBasis(t, before.writer, "k1", pair.writer.ids[0], atParent)
	if t.Failed() {
		t.Fatalf("control: the pass this release recorded does not stand at %s", atParent)
	}

	layInTheReleaseBeforesCommitRepo(t, pair)
	after := pair.read(t, issue, "the read after the roll")
	standsAtBasis(t, after.writer, "k1", pair.writer.ids[0], atParent)
	if answer := checkOf(t, after.writer, "k1").PassStands.Answer; answer != model.PassStandsYes {
		t.Errorf("after the roll, the pass the release before recorded: pass_stands answer = %q, want %q", answer, model.PassStandsYes)
	}
	after.callsNone(t)
}

func layInTheReleaseBeforesCommitRepo(t *testing.T, pair *parityPair) {
	t.Helper()
	pair.each(func(stack *parityStack) {
		if _, err := stack.rig.database.Pool.Exec(context.Background(),
			`update check_results set commit_repo = $1 where id = $2::uuid`, parityParentRepo, stack.ids[0]); err != nil {
			t.Fatalf("lay in the release before's commit_repo on %s's stack: %v", stack.who, err)
		}
	})
}

func TestAPassTheReleaseBeforeRecordedAtAParentsHeadThatMovedIsTheForksCommit(t *testing.T) {
	t.Parallel()
	pair := newParityPair(t, fixtureAppPEM(t))
	issue := pair.issue(t, "RPM", parityBeforeMergeCheck)
	learned := pair.clock.now().Add(-time.Hour)
	const movedHead = "5151515151515151515151515151515151515151"
	pair.each(func(stack *parityStack) {
		storeParityParentHead(t, stack.rig.database, 22415, headCommit, issue, learned)
	})
	pair.record(t, issue, "k1", headCommit)
	pair.each(func(stack *parityStack) {
		if _, err := stack.rig.database.Pool.Exec(context.Background(),
			`update pull_request_heads set head_sha = $1 where repo = $2 and number = 22415`, movedHead, parityParentRepo); err != nil {
			t.Fatalf("move the head of %s#22415 on %s's stack: %v", parityParentRepo, stack.who, err)
		}
	})
	otherCommitOfOwn := func(read parityRead, what string) {
		t.Helper()
		stands := standsAt(t, read.writer, "k1", pair.writer.ids[0], what, model.CommitOtherCommit, false)
		if stands.Repo != "" || stands.Reason != "" {
			t.Errorf("%s stands at another commit naming %q for %q, want neither a repository nor a reason", what, stands.Repo, stands.Reason)
		}
	}

	otherCommitOfOwn(pair.read(t, issue, "the read before the old pod's row"), "control: this release's pass")
	if t.Failed() {
		t.Fatal("control: the pass this release recorded does not read as the fork's commit")
	}
	layInTheReleaseBeforesCommitRepo(t, pair)
	after := pair.read(t, issue, "the read after the roll")
	otherCommitOfOwn(after, "the pass the release before recorded")
	after.calls(t, parityInstallation, 0)
}
