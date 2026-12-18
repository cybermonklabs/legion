package api

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A pass recorded at a fork's commit, the head of a pull request of the fork's parent, stands at
// that pull request, which the basis names by its own repository: Dispatch keeps the parent's pull
// request under the parent (acme-upstream/widgets) and reads its head as the commit of the fork it
// was learned through (read_via, acme/widgets), the repository the issue resolves to and the one a
// result recorded with no commit repository is taken to be of. The writer and the read-only caller
// answer alike, whether the row is stored (a) or the read learns it from GitHub's answer for the
// fork's commit (b), where the writer stores it and the read-only caller lays it on its own read.
//
// Mutants: the attributed arm reads the row's own repository (the head is then the parent's and the
// pass stands at nothing); the basis ignores the pull request's own repository (it names none); the
// read-only caller's answers carry no read_via (its basis is the parent's commit, and the two forms
// differ).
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
		// From here GitHub names the parent's pull request for the fork's commit, and no event
		// tells Dispatch of it.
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
