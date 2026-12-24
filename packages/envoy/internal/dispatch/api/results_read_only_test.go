package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// TestAReadOnlyResultsReadAnswersAsAWriterInEveryState is the results row's state table (plan
// D26): GET /api/v1/issues/{key}/results read by a read-only token in each state, each read
// compared with its oracle, the writer's own read of the same identity at that step. The oracle
// runs on a stack of its own, built by running every step the read-only stack ran before that
// read, at the same moments and on the same stand-in GitHub script (parityPair.read): the claims,
// settles, holds and cache entries a state needs are made on it as on the read-only stack, by the
// writer's own paths, and never set by hand. Each read asserts that the two answer one body and
// make the same GitHub calls, and that the read-only read left its stack's rows, events and
// in-process state as it found them; each row asserts what the oracle answers, which the table's
// last column says. Row 20 holds that a writer's read after a read-only read is the writer's read
// with none before it.
//
// Each row starts from fresh stacks of its own, on a clock, a caller and stand-in GitHubs of its
// own, and makes, itself, every step its state names, so no row reads what another row left and the
// rows run beside each other, as row 20's five states do.
// If this test fails because it is brittle, delete it.
func TestAReadOnlyResultsReadAnswersAsAWriterInEveryState(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)

	t.Run("1 the result's commit is the head of a pull request Dispatch stores", func(t *testing.T) {
		t.Parallel()
		pair := newParityPair(t, appKey)
		issue := pair.issue(t, "ROA", parityBeforeMergeCheck)
		learned := pair.clock.now().Add(-time.Hour)
		pair.each(func(stack *parityStack) {
			storeParityHead(t, stack.rig.database, 41, headCommit, issue, learned)
		})
		pair.record(t, issue, "k1", headCommit)

		read := pair.read(t, issue, "the first read")
		stands := standsAt(t, read.writer, "k1", pair.writer.ids[0], "the writer's result at a stored head", model.CommitAtBasis, false)
		if stands.Basis == nil || stands.Basis.PullRequest == nil || *stands.Basis.PullRequest != 41 {
			t.Errorf("the writer stands the result at %+v, want pull request 41", stands.Basis)
		}
		read.callsNone(t)
	})

	pushed := func(t *testing.T) (*parityPair, string) {
		t.Helper()
		pair := newParityPair(t, appKey)
		issue := pair.issue(t, "ROB", siblingChecks)
		pair.record(t, issue, "k1", behindHeadCommit)
		pair.record(t, issue, "k3", headCommit)
		return pair, issue
	}
	opens := func(pair *parityPair, issue string) {
		pair.github.answersPulls(func(string) string { return parityOpenPull(61, headCommit, issue) })
	}
	pushedPast := func(t *testing.T) (*parityPair, string) {
		t.Helper()
		pair, issue := pushed(t)
		opens(pair, issue)
		return pair, issue
	}
	atPull61 := fmt.Sprintf("pull request 61 at %.7s", headCommit)
	fromPull61 := func(t *testing.T, pair *parityPair, read parityRead) {
		t.Helper()
		for _, check := range []string{"k1", "k3"} {
			if bases := parityBases(checkOf(t, read.writer, check)); !slices.Equal(bases, []string{atPull61}) {
				t.Errorf("the writer's %s compared with %v, want %s alone", check, bases, atPull61)
			}
		}
		standsAt(t, read.writer, "k1", pair.writer.ids[0], "the writer's result at the commit the push left behind", model.CommitOtherCommit, false)
		standsAtBasis(t, read.writer, "k3", pair.writer.ids[1], atPull61)
	}

	t.Run("2 a result at a commit no stored pull request heads, beside the issue's head no stored row holds", func(t *testing.T) {
		t.Parallel()
		pair, issue := pushedPast(t)
		read := pair.read(t, issue, "the first read")
		fromPull61(t, pair, read)
		read.calls(t, parityPulls, 2)
	})

	t.Run("3 as row 2, read again", func(t *testing.T) {
		t.Parallel()
		pair, issue := pushedPast(t)
		pair.read(t, issue, "the first read")
		pair.clock.advance(time.Minute)
		second := pair.read(t, issue, "the second read")
		fromPull61(t, pair, second)
		second.calls(t, parityPulls, 2)
		if bases := checkOf(t, second.writer, "k3").ComparedWith; len(bases) != 1 || bases[0].LearnedAt == nil ||
			bases[0].LearnedAt.Kind != model.BasisLearnedReadAt || !bases[0].LearnedAt.At.Equal(pair.clock.now()) {
			t.Errorf("the writer's k3 compared with %+v, want pull request 61 alone, read at the second read, %s", bases, pair.clock.now())
		}
	})

	t.Run("4 a writer's claim for the commit stands", func(t *testing.T) {
		t.Parallel()
		pair, issue := pushed(t)
		claimed := pair.writersRead(t, issue, "the writer's read that claims both commits")
		claimed.calls(t, parityPulls, 2)
		opens(pair, issue)
		pair.clock.advance(time.Minute)

		read := pair.read(t, issue, "the read inside the writer's claim")
		for index, check := range []string{"k1", "k3"} {
			standsAt(t, read.writer, check, pair.writer.ids[index], "the writer's result of "+check, model.CommitOtherCommit, false)
			if compared := checkOf(t, read.writer, check); compared.ComparedNothing != model.ReasonNoPullRequestOrBranch {
				t.Errorf("the writer's check %s compared with %v (%q), want nothing, %q",
					check, parityBases(compared), compared.ComparedNothing, model.ReasonNoPullRequestOrBranch)
			}
		}
		read.callsNone(t)
	})

	t.Run("5 a writer's settle for the commit stands", func(t *testing.T) {
		t.Parallel()
		if delivery.CommitPullReadStaleAfter != delivery.BranchCommitStaleAfter {
			t.Fatalf("delivery.CommitPullReadStaleAfter is %v and delivery.BranchCommitStaleAfter is %v: this row reads at the first and holds the default-branch read to the second, so it cannot stand while they differ",
				delivery.CommitPullReadStaleAfter, delivery.BranchCommitStaleAfter)
		}
		pair, issue := pushedPast(t)
		settled := pair.writersRead(t, issue, "the writer's read that settles behindHeadCommit")
		settled.calls(t, parityPulls, 2)
		pair.clock.advance(delivery.CommitPullReadStaleAfter)

		read := pair.read(t, issue, "the read inside the writer's settle")
		fromPull61(t, pair, read)
		if want := map[string]int{parityRepository: 1}; !maps.Equal(read.writerCalls, want) {
			t.Errorf("the writer's read made the GitHub calls %v, want %v", read.writerCalls, want)
		}
	})

	t.Run("6 an after_merge check whose commit a stored row places on the default branch", func(t *testing.T) {
		t.Parallel()
		pair := newParityPair(t, appKey)
		issue := pair.issue(t, "ROC", parityAfterMergeCheck)
		pair.each(func(stack *parityStack) { recordMerge(t, stack.rig.database, parityRepo, 51, issue, "main") })
		pair.github.answersCompare(func(base, head string) (int, string) {
			switch {
			case base == "main" && head == integrationCommit:
				return http.StatusOK, "behind"
			case base == integrationCommit && head == baseMergeCommit:
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		})
		pair.record(t, issue, "m1", integrationCommit)
		stored := pair.writersRead(t, issue, "the writer's read that stores the yes")
		stored.calls(t, parityCompare, 2)
		pair.clock.advance(time.Minute)

		read := pair.read(t, issue, "the read of the stored yes")
		standsAtBranch(t, read.writer, "m1", pair.writer.ids[0], "main")
		read.callsNone(t)
	})

	t.Run("7 an after_merge check does not compare against a deleted side branch", func(t *testing.T) {
		t.Parallel()
		pair := newParityPair(t, appKey)
		issue := pair.issue(t, "ROD", parityAfterMergeCheck)
		pair.each(func(stack *parityStack) { recordMerge(t, stack.rig.database, parityRepo, 52, issue, "integration/x") })
		pair.github.answersCompare(func(base, head string) (int, string) {
			if base == "integration/x" {
				return http.StatusNotFound, ""
			}
			return http.StatusOK, "diverged"
		})
		pair.record(t, issue, "m1", strayCommit)
		pair.record(t, issue, "m1", integrationCommit)
		read := pair.read(t, issue, "the read after a side-only merge")
		comparedNothing(t, read.writer, "m1", model.ReasonNotMerged, model.PassStandsNo)
		for _, id := range pair.writer.ids {
			standsAt(t, read.writer, "m1", id, "a result with no default-branch merge", model.CommitOtherCommit, false)
		}
		read.calls(t, parityCompare, 0)
	})

	t.Run("8 a default_branch check whose repository's own read is unreadable", func(t *testing.T) {
		t.Parallel()
		pair := newParityPair(t, appKey)
		issue := pair.issue(t, "ROE", parityDefaultBranchCheck)
		pair.record(t, issue, "d1", mergeCommit)
		pair.github.loseRepository()

		read := pair.read(t, issue, "the first read")
		stands := standsAt(t, read.writer, "d1", pair.writer.ids[0], "the writer's result", model.CommitUnknown, false)
		if stands.Reason != model.ReasonRepositoryUnreadable {
			t.Errorf("the writer's result is unknown for %q, want %q", stands.Reason, model.ReasonRepositoryUnreadable)
		}
		read.calls(t, parityCompare, 0)
	})

	refusedUnseen := func(t *testing.T) (*parityPair, string) {
		t.Helper()
		pair := newParityPair(t, appKey)
		issue := pair.issue(t, "ROF", parityDefaultBranchCheck)
		pair.github.answersCompare(func(string, string) (int, string) { return http.StatusNotFound, "" })
		pair.record(t, issue, "d1", mergeCommit)
		return pair, issue
	}

	t.Run("9 a default_branch check, nothing stored, the compare read refused as unseen", func(t *testing.T) {
		t.Parallel()
		pair, issue := refusedUnseen(t)
		read := pair.read(t, issue, "the first read")
		stands := standsAt(t, read.writer, "d1", pair.writer.ids[0], "the writer's result", model.CommitUnknown, false)
		if stands.Reason != model.ReasonReadFailed {
			t.Errorf("the writer's result is unknown for %q, want %q", stands.Reason, model.ReasonReadFailed)
		}
		read.calls(t, parityCompare, 1)
	})

	t.Run("10 a default_branch check, nothing stored, the compare read fails", func(t *testing.T) {
		t.Parallel()
		pair := newParityPair(t, appKey)
		issue := pair.issue(t, "ROG", parityDefaultBranchCheck)
		pair.github.answersCompare(func(string, string) (int, string) { return http.StatusBadGateway, "" })
		pair.record(t, issue, "d1", mergeCommit)
		read := pair.read(t, issue, "the first read")
		stands := standsAt(t, read.writer, "d1", pair.writer.ids[0], "the writer's result", model.CommitUnknown, false)
		if stands.Reason != model.ReasonReadFailed {
			t.Errorf("the writer's result is unknown for %q, want %q", stands.Reason, model.ReasonReadFailed)
		}
		read.calls(t, parityCompare, 1)
	})

	t.Run("11 a default_branch check whose stored row says no, inside the window", func(t *testing.T) {
		t.Parallel()
		pair := newParityPair(t, appKey)
		issue := pair.issue(t, "ROH", parityDefaultBranchCheck)
		pair.record(t, issue, "d1", strayCommit)
		stored := pair.writersRead(t, issue, "the writer's read that stores the no")
		stored.calls(t, parityCompare, 1)
		pair.clock.advance(time.Minute)

		read := pair.read(t, issue, "the read of the stored no")
		standsAt(t, read.writer, "d1", pair.writer.ids[0], "the writer's result off the trunk", model.CommitOtherCommit, false)
		read.callsNone(t)
	})

	lapsedCache := func(t *testing.T) (*parityPair, string) {
		t.Helper()
		pair := newParityPair(t, appKey)
		issue := pair.issue(t, "ROI", parityDefaultBranchCheck)
		pair.github.answersCompare(func(base, head string) (int, string) {
			if base == "main" && head == mergeCommit {
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		})
		put := pair.writersRead(t, issue, "the writer's read that puts the default-branch cache entry")
		put.calls(t, parityRepository, 1)
		pair.record(t, issue, "d1", mergeCommit)
		pair.clock.advance(delivery.BranchCommitStaleAfter)
		return pair, issue
	}

	t.Run("12 a default_branch check whose default-branch cache entry has lapsed", func(t *testing.T) {
		t.Parallel()
		pair, issue := lapsedCache(t)
		read := pair.read(t, issue, "the read past the cache entry")
		standsAtBranch(t, read.writer, "d1", pair.writer.ids[0], "main")
		read.calls(t, parityRepository, 1)
		read.calls(t, parityCompare, 1)
	})

	onDefaultBranch := func(t *testing.T, unseen bool) (*parityPair, string) {
		t.Helper()
		pair := newParityPair(t, appKey)
		issue := pair.issue(t, "ROJ", parityAfterMergeCheck)
		pair.each(func(stack *parityStack) {
			recordMerge(t, stack.rig.database, parityRepo, 53, issue, "main")
			if _, err := stack.rig.database.Pool.Exec(context.Background(),
				`update branch_commits set checked_at = $1 where on_branch`, pair.clock.now()); err != nil {
				t.Fatalf("set the merge commit's branch answer to the row's clock: %v", err)
			}
			if _, err := stack.rig.database.Pool.Exec(context.Background(),
				`update pull_request_heads set closed_at = $1 where repo = $2 and number = 53`, pair.clock.now(), parityRepo); err != nil {
				t.Fatalf("set the merged pull request's close to the row's clock: %v", err)
			}
		})
		pair.github.answersCompare(func(base, head string) (int, string) {
			if base == "main" && unseen {
				return http.StatusNotFound, ""
			}
			return http.StatusOK, "diverged"
		})
		pair.record(t, issue, "m1", strayCommit)
		pair.record(t, issue, "m1", integrationCommit)
		return pair, issue
	}

	t.Run("13 two results on the default branch, both compare reads refused", func(t *testing.T) {
		t.Parallel()
		pair, issue := onDefaultBranch(t, true)

		read := pair.read(t, issue, "the first read")
		for index := range 2 {
			name := fmt.Sprintf("the writer's result %d", index)
			stands := standsAt(t, read.writer, "m1", pair.writer.ids[index], name, model.CommitUnknown, false)
			if stands.Reason != model.ReasonReadFailed {
				t.Errorf("%s is unknown for %q, want %q", name, stands.Reason, model.ReasonReadFailed)
			}
		}
		read.calls(t, parityCompare, 2)
	})

	mergedIntoMain := func(t *testing.T, lapsed bool) (*parityPair, string) {
		t.Helper()
		pair := newParityPair(t, appKey)
		issue := pair.issue(t, "ROK", parityAfterMergeCheck)
		pair.each(func(stack *parityStack) { recordMerge(t, stack.rig.database, parityRepo, 54, issue, "main") })
		pair.github.answersCompare(func(base, head string) (int, string) {
			switch {
			case base == "main" && head == mergeCommit:
				return http.StatusOK, "behind"
			case base == mergeCommit && head == baseMergeCommit:
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		})
		if lapsed {
			put := pair.writersRead(t, issue, "the writer's read that puts the default-branch cache entry")
			put.calls(t, parityRepository, 1)
		}
		pair.record(t, issue, "m1", strayCommit)
		pair.record(t, issue, "m1", mergeCommit)
		if lapsed {
			pair.clock.advance(delivery.BranchCommitStaleAfter)
		}
		return pair, issue
	}
	fromMain := func(t *testing.T, pair *parityPair, read parityRead) {
		t.Helper()
		standsAtBranch(t, read.writer, "m1", pair.writer.ids[1], "main")
		standsAt(t, read.writer, "m1", pair.writer.ids[0], "the writer's result off the trunk", model.CommitOtherCommit, false)
		read.calls(t, parityRepository, 1)
		read.calls(t, parityCompare, 3)
	}

	t.Run("14 an after_merge walk naming the default branch, its cache entry lapsed", func(t *testing.T) {
		t.Parallel()
		pair, issue := mergedIntoMain(t, true)
		fromMain(t, pair, pair.read(t, issue, "the read past the cache entry"))
	})

	t.Run("15 an after_merge walk naming the default branch, no cache entry at all", func(t *testing.T) {
		t.Parallel()
		pair, issue := mergedIntoMain(t, false)
		fromMain(t, pair, pair.read(t, issue, "the first read"))
	})

	t.Run("16 a check CI proves: the first read derives it at the head that read's read-through learns", func(t *testing.T) {
		t.Parallel()
		pair, issue, atHead := ciCheckAtLearnedHead(t, appKey, "ROL")

		first := pair.read(t, issue, "the first read")
		standsAtBasis(t, first.writer, "k1", pair.writer.ids[0], atHead)
		derived := checkOf(t, first.writer, "c1")
		assertCI(t, derived, ciCheckRun, model.CIStatePass, "success",
			ciVerdictLineOf("c1", ciCheckRun, model.CIStatePass, headCommit))
		assertDerived(t, derived, 11, ciCheckRun, "success", model.CIStatePass, headCommit)
		first.calls(t, parityPulls, 1)
		requireNoCIReadOfGitHub(t, pair.writer.counter, "the writer's first read")
		requireNoCIReadOfGitHub(t, pair.readOnly.counter, "the read-only first read")
	})

	t.Run("17 a read-through whose commit-message read is refused for a rate limit after the heads were read", func(t *testing.T) {
		t.Parallel()
		pair := newParityPair(t, appKey)
		issue := pair.issue(t, "ROM", parityBeforeMergeCheck)
		pair.record(t, issue, "k1", headCommit)
		pair.github.answersPulls(func(string) string {
			return "[" + parityOpenPullMentioning(61, headCommit, issue) + "," +
				parityOpenPullTitled(62, newHeadCommit, "Tidy the build") + "]"
		})
		pair.github.limitsCommitsOfAfter(62, 61)

		read := pair.read(t, issue, "the first read")
		read.calls(t, parityPulls, 1)
		read.calls(t, parityPullCommits, 2)
		want := map[string]bool{fmt.Sprintf("pull request head %s#61 at %s, base main, open, issue %s", parityRepo, headCommit, issue): true}
		if held := parityRows(t, pair.writer.rig.database); !maps.Equal(held, want) {
			t.Errorf("the writer's read left the rows %v, want %v", slices.Sorted(maps.Keys(held)), slices.Sorted(maps.Keys(want)))
		}
	})

	t.Run("18 a stored row of the pull request newer than the read-through's answer", func(t *testing.T) {
		t.Parallel()
		pair := newParityPair(t, appKey)
		issue := pair.issue(t, "RON", parityBeforeMergeCheck)
		stored := pair.clock.now().Add(-time.Hour)
		pair.each(func(stack *parityStack) {
			storeParityHead(t, stack.rig.database, 5, newHeadCommit, issue, stored)
		})
		pair.record(t, issue, "k1", headCommit)
		pair.github.answersPulls(func(string) string { return parityOpenPull(5, headCommit, issue) })

		read := pair.read(t, issue, "the first read")
		bases := checkOf(t, read.writer, "k1").ComparedWith
		if names := parityBases(checkOf(t, read.writer, "k1")); !slices.Equal(names, []string{fmt.Sprintf("pull request 5 at %.7s", newHeadCommit)}) ||
			bases[0].LearnedAt == nil || !bases[0].LearnedAt.At.Equal(stored) {
			t.Errorf("the writer's k1 compared with %+v, want pull request 5 at %.7s alone, learned at %s", bases, newHeadCommit, stored)
		}
		standsAt(t, read.writer, "k1", pair.writer.ids[0], "the writer's result", model.CommitOtherCommit, false)
		read.calls(t, parityPulls, 1)
	})

	t.Run("19 two read-throughs of one request name one pull request, the second with the older updated_at", func(t *testing.T) {
		t.Parallel()
		pair := newParityPair(t, appKey)
		issue := pair.issue(t, "ROP", siblingChecks)
		pair.record(t, issue, "k1", headCommit)
		pair.record(t, issue, "k3", newHeadCommit)
		pair.github.answersPulls(func(sha string) string {
			if sha == headCommit {
				return "[" + parityOpenPullUpdated(5, headCommit, issue+" the work", "2026-11-07T07:15:08Z") + "]"
			}
			return "[" + parityOpenPullUpdated(5, newHeadCommit, issue+" the work", "2026-11-05T07:15:08Z") + "]"
		})
		// GitHub holds 5 at headCommit, the head the newer answer names, and lists its commits up to
		// it, so the history read of the older answer's view of 5 is the one that reads short,
		// whichever of the two read-throughs asks for its history first.
		pair.github.headsAt(5, headCommit)

		read := pair.read(t, issue, "the first read")
		atHead := fmt.Sprintf("pull request 5 at %.7s", headCommit)
		for _, check := range []string{"k1", "k3"} {
			if bases := parityBases(checkOf(t, read.writer, check)); !slices.Equal(bases, []string{atHead}) {
				t.Errorf("the writer's %s compared with %v, want %s alone", check, bases, atHead)
			}
		}
		standsAtBasis(t, read.writer, "k1", pair.writer.ids[0], atHead)
		standsAt(t, read.writer, "k3", pair.writer.ids[1], "the writer's result at the older head", model.CommitOtherCommit, false)
		read.calls(t, parityPulls, 2)
	})

	t.Run("20 rows 2, 9, 12 and 13's states and row 13's branch answered, read by a read-only token and then by a writer", func(t *testing.T) {
		t.Parallel()
		for _, state := range []struct {
			row  string
			made func(t *testing.T) (*parityPair, string)
		}{
			{"row 2's state", pushedPast},
			{"row 9's state", refusedUnseen},
			{"row 12's state", lapsedCache},
			{"row 13's state", func(t *testing.T) (*parityPair, string) { return onDefaultBranch(t, true) }},
			{"row 13's branch with its compare read answered", func(t *testing.T) (*parityPair, string) { return onDefaultBranch(t, false) }},
		} {
			t.Run(state.row, func(t *testing.T) {
				t.Parallel()
				pair, issue := state.made(t)
				read := pair.read(t, issue, "the read-only read of "+state.row)
				oracle := pair.writer
				after := pair.writersRead(t, issue, "the writer's read after the read-only read of "+state.row)
				if after.writerBody != read.writerBody {
					t.Errorf("%s: the writer's read after the read-only read answered\n%s\nwant the answer of a writer's read with none before it\n%s",
						state.row, after.writerBody, read.writerBody)
				}
				if got, want := parityGitHubReads(after.writerCalls), parityGitHubReads(read.writerCalls); !maps.Equal(got, want) {
					t.Errorf("%s: the writer's read after the read-only read made the GitHub reads %v, want those of a writer's read with none before it, %v",
						state.row, got, want)
				}
				if got, want := parityStoredAcross(t, pair.readOnly.rig.database), parityStoredAcross(t, oracle.rig.database); got != want {
					t.Errorf("%s: the writer's read after the read-only read left\n%s\nwant what a writer's read with none before it left\n%s",
						state.row, got, want)
				}
			})
		}
	})

	t.Run("21 a pull request stored at one result's commit, which the other result's read-through names at a third commit", func(t *testing.T) {
		t.Parallel()
		pair := newParityPair(t, appKey)
		issue := pair.issue(t, "ROQ", siblingChecks)
		var other string
		pair.each(func(stack *parityStack) {
			response := dispatchRequest(t, stack.rig.handler, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": "ROQ", "title": "Another issue's work", "spec": "A spec\n"}, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("create the other issue on the stack of %s: status=%d body=%s", stack.who, response.Code, response.Body.String())
			}
			key := decodeBody[model.Issue](t, response).Key
			if other != "" && key != other {
				t.Fatalf("the stack of %s made the other issue %s, want %s", stack.who, key, other)
			}
			other = key
			storeParityHead(t, stack.rig.database, 71, headCommit, other, time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC))
		})
		pair.record(t, issue, "k1", behindHeadCommit)
		pair.record(t, issue, "k3", headCommit)
		pair.github.answersPulls(func(string) string { return parityOpenPull(71, newHeadCommit, other) })

		read := pair.read(t, issue, "the first read")
		read.calls(t, parityPulls, 2)
		for index, check := range []string{"k1", "k3"} {
			standsAt(t, read.writer, check, pair.writer.ids[index], "the writer's result of "+check, model.CommitOtherCommit, false)
		}
		want := map[string]bool{fmt.Sprintf("pull request head %s#71 at %s, base main, open, issue %s", parityRepo, newHeadCommit, other): true}
		if held := parityRows(t, pair.writer.rig.database); !maps.Equal(held, want) {
			t.Errorf("the writer's read left the rows %v, want %v", slices.Sorted(maps.Keys(held)), slices.Sorted(maps.Keys(want)))
		}
	})

	t.Run("22 a default_branch check, nothing stored, the compare read answered GitHub's 422 not_available", func(t *testing.T) {
		t.Parallel()
		notAvailable := githubtest.ReadFixture(t, "compare-not-available.json")
		pair := newParityPair(t, appKey)
		issue := pair.issue(t, "ROR", parityDefaultBranchCheck)
		pair.github.answersCompare(func(string, string) (int, string) {
			return http.StatusUnprocessableEntity, string(notAvailable)
		})
		pair.record(t, issue, "d1", mergeCommit)
		read := pair.read(t, issue, "the first read")
		standsAt(t, read.writer, "d1", pair.writer.ids[0], "the writer's result off the trunk GitHub built no diff for",
			model.CommitOtherCommit, false)
		read.calls(t, parityCompare, 1)
	})

	t.Run("23 a discarded speculative attribution needed a commit-message read", func(t *testing.T) {
		t.Parallel()
		pair, issue := pushed(t)
		pair.github.answersPulls(func(sha string) string {
			if sha == behindHeadCommit {
				return "[" + parityOpenPullMentioning(61, headCommit, issue) + "]"
			}
			return "[" + parityOpenPullMentioning(61, newHeadCommit, issue) + "," +
				parityOpenPullTitled(62, strayCommit, "Tidy the build") + "]"
		})
		// GitHub holds 61 at headCommit, the head the applied fetch names, and lists its commits up
		// to it, so the discarded fetch's other view of 61 is the one whose history reads short.
		pair.github.headsAt(61, headCommit)
		read := pair.read(t, issue, "the read that discards an attributed fetch")
		fromPull61(t, pair, read)
		read.calls(t, parityPulls, 2)
		read.calls(t, parityPullCommits, 3)
		want := map[string]bool{fmt.Sprintf("pull request head %s#61 at %s, base main, open, issue %s", parityRepo, headCommit, issue): true}
		if got := parityRows(t, pair.writer.rig.database); !maps.Equal(got, want) {
			t.Errorf("the writer left %v, want %v", got, want)
		}
		if pair.writer.rig.served.commitPulls.Refuses(parityRepo, headCommit, pair.clock.now()) {
			t.Error("the discarded fetch left a claim for headCommit")
		}
		if !pair.writer.rig.served.commitPulls.Refuses(parityRepo, behindHeadCommit,
			pair.clock.now().Add(delivery.CommitPullSettledFor-time.Nanosecond)) {
			t.Error("the applied fetch did not settle behindHeadCommit")
		}
		serial := newParityPair(t, appKey)
		serial.clock.set(pair.clock.now())
		serialIssue := serial.issue(t, "ROB", siblingChecks)
		serial.record(t, serialIssue, "k1", behindHeadCommit)
		serial.github.answersPulls(func(string) string { return "[" + parityOpenPullMentioning(61, headCommit, serialIssue) + "]" })
		serial.writersRead(t, serialIssue, "the one-fetch serial state")
		serial.record(t, serialIssue, "k3", headCommit)
		settleAndQuiesce(t, serial.writer.rig, serial.writer.documentClock)
		if got, want := parityStoredAcross(t, pair.writer.rig.database), parityStoredAcross(t, serial.writer.rig.database); got != want {
			t.Errorf("speculative stored state\n%s\nserial state\n%s", got, want)
		}
		if got, want := parityInProcess(pair.writer), parityInProcess(serial.writer); got != want {
			t.Errorf("speculative process state\n%s\nserial state\n%s", got, want)
		}
	})

	t.Run("24 a row at the result's commit written from a read missing a source, which the read-through reads complete", func(t *testing.T) {
		t.Parallel()
		pair := newParityPair(t, appKey)
		issue := pair.issue(t, "ROS", parityBeforeMergeCheck)
		pair.record(t, issue, "k1", headCommit)
		pair.each(func(stack *parityStack) { storeUnattributedHead(t, stack.rig.database, 61, headCommit) })
		pair.github.answersPulls(func(string) string { return parityOpenPull(61, headCommit, issue) })

		read := pair.read(t, issue, "the read past the row whose attribution is unread")
		standsAtBasis(t, read.writer, "k1", pair.writer.ids[0], fmt.Sprintf("pull request 61 at %.7s", headCommit))
		if stood := checkOf(t, read.writer, "k1").PassStands; stood.Answer != model.PassStandsYes {
			t.Errorf("the writer's k1 answers pass_stands %+v, want yes", stood)
		}
		read.calls(t, parityPulls, 1)
		if !parityAttributionComplete(t, pair.writer.rig.database, 61) {
			t.Error("the writer's read left pull request 61's attribution incomplete, want the complete answer's")
		}
	})

	t.Run("25 a read-through whose commit-message read fails leaves the row's attribution unread", func(t *testing.T) {
		t.Parallel()
		pair := newParityPair(t, appKey)
		issue := pair.issue(t, "ROU", parityBeforeMergeCheck)
		pair.record(t, issue, "k1", headCommit)
		pair.github.answersPulls(func(string) string {
			return "[" + parityOpenPullTitled(62, headCommit, "Tidy the build") + "]"
		})
		pair.each(func(stack *parityStack) {
			stack.github.intercepts(func(w http.ResponseWriter, r *http.Request, route string) bool {
				if route != parityPullCommits || r.PathValue("number") != "62" {
					return false
				}
				discoveryServerError.write(w)
				return true
			})
		})

		read := pair.read(t, issue, "the read whose commit-message read fails")
		stands := standsAt(t, read.writer, "k1", pair.writer.ids[0], "the writer's result at the commit of the row whose attribution is unread",
			model.CommitUnknown, false)
		if stands.Reason != model.ReasonReadFailed {
			t.Errorf("the writer's result is unknown for %q, want %q", stands.Reason, model.ReasonReadFailed)
		}
		if stood := checkOf(t, read.writer, "k1").PassStands; stood.Answer != model.PassStandsUnknown || stood.Reason != model.PassStandsReasonReadFailed {
			t.Errorf("the writer's k1 answers pass_stands %+v, want unknown for %s", stood, model.PassStandsReasonReadFailed)
		}
		read.calls(t, parityPulls, 1)
		read.calls(t, parityPullCommits, 1)
		if parityAttributionComplete(t, pair.writer.rig.database, 62) {
			t.Error("the writer's read stored pull request 62's attribution complete, want incomplete")
		}
	})

	t.Run("26 a merged row GitHub no longer answers, written from a read missing a source, is stamped and keeps its completeness", func(t *testing.T) {
		t.Parallel()
		pair := newParityPair(t, appKey)
		issue := pair.issue(t, "ROT", parityBeforeMergeCheck)
		// No whole read wrote 51's credit, and the refresh GitHub refused proves none, so 51 stays
		// unproven and the result at its head is not known (results_unproven.go).
		learned := pair.clock.now().Add(-time.Hour)
		pair.each(func(stack *parityStack) {
			if _, err := stack.rig.database.Pool.Exec(context.Background(), `
				insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key,
					event_at, checked_at, merge_commit_sha, merged_at, attribution_rule, attribution_complete, attribution_whole_read_at)
				values ($1, 51, $2, 'legion/work', 'main', 'merged', $3, $5, $5, $6, null, $7, false, null),
					($1, 52, $4, 'legion/more', 'main', 'merged', $3, $5, $5, $6, $5, $8, true, clock_timestamp())
			`, parityRepo, headCommit, issue, newHeadCommit, learned, mergeCommit,
				delivery.AttributionRuleVersion-1, delivery.AttributionRuleVersion); err != nil {
				t.Fatalf("store the merged heads on the stack of %s: %v", stack.who, err)
			}
		})
		pair.record(t, issue, "k1", headCommit)

		read := pair.read(t, issue, "the read that stamps the merged row")
		read.calls(t, parityPull, 1)
		stands := standsAt(t, read.writer, "k1", pair.writer.ids[0], "the writer's result at the head of the unproven merged row",
			model.CommitUnknown, false)
		if stands.Reason != model.ReasonReadFailed {
			t.Errorf("the writer's result is unknown for %q, want %q", stands.Reason, model.ReasonReadFailed)
		}
		if parityAttributionComplete(t, pair.writer.rig.database, 51) {
			t.Error("the writer's stamp left pull request 51's attribution complete, want the incomplete one its row held")
		}
	})
}

// TestAReadOnlyResultsReadOfALinkedRepositoryAnswersAsAWriter is the results row's state table
// (plan D26) for results at commits of a linked repository, one the issue links a pull request in
// and does not resolve to: GET /api/v1/issues/{key}/results read by a read-only token, each read
// compared with its oracle on a stack of its own as every read of
// TestAReadOnlyResultsReadAnswersAsAWriterInEveryState is (parityPair.read), and each row asserting
// what the writer answers, as main's linked tests read it
// (TestABeforeMergeResultAtALinkedCommitIsReadThroughThatRepository and
// TestABranchChecksResultAtALinkedPullRequestsMergeCommitIsComparedInThatRepository).
//
// In both rows Dispatch holds no row of the linked pull request, and GitHub names that pull
// request for no commit until the results are recorded, so no record's read-through stores it.
// The first read's read-through learns it: the writer's read stores the row, and the read-only
// read stores nothing and reads the linked heads and the linked merge with that answer laid on
// the stored rows for the rest of its request (plan D30). A read-only read that learned nothing
// would read the stored rows alone, as the writer's does, and would prove nothing about those two
// reads.
// If this test fails because it is brittle, delete it.
func TestAReadOnlyResultsReadOfALinkedRepositoryAnswersAsAWriter(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)

	t.Run("1 a before_merge result at the head of a linked pull request no stored row holds", func(t *testing.T) {
		t.Parallel()
		const toolsHead = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
		pair := newParityPair(t, appKey)
		pair.github.linksTo(parityLinked{held: []string{toolsHead}, states: map[int]string{7: "open"}})
		issue := pair.issue(t, "ROL", parityBeforeMergeCheck)
		learned := pair.clock.now().Add(-time.Hour)
		pair.each(func(stack *parityStack) {
			linkPullRequests(t, stack.rig.handler, issue, "https://github.com/"+parityLinkedRepo+"/pull/7")
			storeParityHead(t, stack.rig.database, 5, headCommit, issue, learned)
		})
		pair.record(t, issue, "k1", toolsHead)
		pair.takenAsLinked(t, 0)
		pair.github.namesLinkedPulls(toolsHead, parityLinkedPull(7, toolsHead, "main", ""))

		first := pair.read(t, issue, "the first read")
		standsAtBasis(t, first.writer, "k1", pair.writer.ids[0], fmt.Sprintf("pull request 7 at %.7s of %s", toolsHead, parityLinkedRepo))
		wantBases := []string{
			fmt.Sprintf("pull request 7 at %.7s of %s", toolsHead, parityLinkedRepo),
			fmt.Sprintf("pull request 5 at %.7s", headCommit),
		}
		if bases := parityBases(checkOf(t, first.writer, "k1")); !slices.Equal(bases, wantBases) {
			t.Errorf("the writer's k1 compared with %v, want %v", bases, wantBases)
		}
		first.calls(t, parityLinkedCall(parityPulls), 1)
		first.calls(t, parityPulls, 0)

		pair.clock.advance(time.Minute)
		second := pair.read(t, issue, "the second read")
		standsAtBasis(t, second.writer, "k1", pair.writer.ids[0], fmt.Sprintf("pull request 7 at %.7s of %s", toolsHead, parityLinkedRepo))
		if bases := parityBases(checkOf(t, second.writer, "k1")); !slices.Equal(bases, wantBases) {
			t.Errorf("the writer's k1 compared with %v at the second read, want %v", bases, wantBases)
		}
		second.calls(t, parityLinkedCall(parityPulls), 1)
		second.calls(t, parityPulls, 0)
	})

	t.Run("2 a linked side merge learned through a result is not an after_merge basis", func(t *testing.T) {
		t.Parallel()
		const (
			toolsHead  = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
			toolsMerge = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
		)
		pair := newParityPair(t, appKey)
		pair.github.linksTo(parityLinked{
			held:     []string{toolsHead, toolsMerge},
			states:   map[int]string{10: "merged"},
			branches: map[string][]string{"integration/x": {toolsMerge}},
		})
		issue := pair.issue(t, "ROM", parityChecksOfEachWhen)
		pair.each(func(stack *parityStack) {
			linkPullRequests(t, stack.rig.handler, issue, "https://github.com/"+parityLinkedRepo+"/pull/10")
		})
		pair.record(t, issue, "k1", toolsHead)
		pair.record(t, issue, "k4", toolsMerge)
		pair.record(t, issue, "k5", toolsMerge)
		for index := range 3 {
			pair.takenAsLinked(t, index)
		}
		pair.github.namesLinkedPulls(toolsHead, parityLinkedPull(10, toolsHead, "integration/x", toolsMerge))

		read := pair.read(t, issue, "the first read")
		standsAtBasis(t, read.writer, "k1", pair.writer.ids[0], fmt.Sprintf("pull request 10 at %.7s of %s", toolsHead, parityLinkedRepo))
		comparedNothing(t, read.writer, "k4", model.ReasonNotMerged, model.PassStandsNo)
		standsAt(t, read.writer, "k4", pair.writer.ids[1], "a linked side merge", model.CommitOtherCommit, false)
		want := []string{"branch main", "branch main of " + parityLinkedRepo}
		if bases := parityBases(checkOf(t, read.writer, "k5")); !slices.Equal(bases, want) {
			t.Errorf("the writer's k5 compared with %v, want %v", bases, want)
		}
		offTrunk := standsAt(t, read.writer, "k5", pair.writer.ids[2], "the writer's result of k5", model.CommitOtherCommit, false)
		if offTrunk.Repo != parityLinkedRepo {
			t.Errorf("the writer's result of k5 is at another commit of %q, want of %s", offTrunk.Repo, parityLinkedRepo)
		}
		read.calls(t, parityLinkedCall(parityPulls), 1)
		read.calls(t, parityLinkedCall(parityCompare), 0)
		read.calls(t, parityPulls, 0)
		read.calls(t, parityCompare, 0)
	})
}

func ciCheckAtLearnedHead(t *testing.T, appKey, project string) (pair *parityPair, issue, atHead string) {
	t.Helper()
	pair = newParityPair(t, appKey)
	issue = pair.issue(t, project, ciCheckBlock("c1", ciCheckKept)+"\n"+parityBeforeMergeCheck)
	pair.record(t, issue, "k1", headCommit)
	pair.github.answersPulls(func(string) string { return parityOpenPull(5, headCommit, issue) })
	pair.github.deliversRuns(headCommit, completedRun(11, ciCheckRun, "success"))
	return pair, issue, fmt.Sprintf("pull request 5 at %.7s", headCommit)
}

// TestACheckCIProvesIsAnsweredFromTheHeadItsFirstReadLearned holds the order of the results read
// (plan D31): the comparison reader learns the heads GitHub names before a check CI proves is
// derived, so a first read derives that check at the head its own read-through learned. A writer's
// first read and a read-only read's first read are each made alone, on a fresh stack of its own
// (newParityPair's two), of an issue whose newest pull request head no stored row holds. k1's
// result is recorded at that head itself, so the read-through finds the result's commit as the
// head and reads the bases again in the same read (comparisonReader.learn). Each read must derive
// c1 from the run Dispatch's CI record holds at that head, asking GitHub for no CI, and stand c1's
// derived result and k1's result at the one pull request headed there. Derived before the reader
// learns, each read answers c1 no_head.
func TestACheckCIProvesIsAnsweredFromTheHeadItsFirstReadLearned(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	pair, issue, atHead := ciCheckAtLearnedHead(t, appKey, "RON")

	for _, stack := range []*parityStack{pair.writer, pair.readOnly} {
		t.Run(stack.who, func(t *testing.T) {
			settleAndQuiesce(t, stack.rig, stack.documentClock)
			before := stack.calls.snapshot()
			response := stack.rig.serve(pair.caller.presenting(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", stack.token, nil))
			if response.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s", stack.who, response.Code, response.Body.String())
			}
			read := decodeBody[issueResults](t, response)
			calls := stack.calls.since(before)
			t.Logf("%s answered %s, with the GitHub calls %v", stack.who, stack.summary(read), calls)

			ci := checkOf(t, read, "c1")
			assertCI(t, ci, ciCheckRun, model.CIStatePass, "success",
				ciVerdictLineOf("c1", ciCheckRun, model.CIStatePass, headCommit))
			derived := assertDerived(t, ci, 11, ciCheckRun, "success", model.CIStatePass, headCommit)
			if basis := derived.CommitStands.Basis; basis == nil || parityBasisName(basis) != atHead {
				t.Errorf("%s stands c1's derived result at %+v, want %s", stack.who, basis, atHead)
			}
			if bases := parityBases(checkOf(t, read, "k1")); !slices.Equal(bases, []string{atHead}) {
				t.Errorf("%s compares k1 with %v, want %s alone", stack.who, bases, atHead)
			}
			stands := standsAt(t, read, "k1", stack.ids[0], stack.who+": k1's result", model.CommitAtBasis, false)
			if stands.Basis == nil || parityBasisName(stands.Basis) != atHead {
				t.Errorf("%s stands k1's result at %+v, want %s", stack.who, stands.Basis, atHead)
			}
			if calls[parityPulls] != 1 {
				t.Errorf("%s made the GitHub calls %v, want one of %s", stack.who, calls, parityPulls)
			}
			requireNoCIReadOfGitHub(t, stack.counter, stack.who)
		})
	}
}

const parityRepo = "acme/widgets"

const parityLinkedRepo = "acme/tools"

const parityParentRepo = "acme-upstream/widgets"

const behindHeadCommit = "7777777777777777777777777777777777777777"

const (
	parityBeforeMergeCheck   = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\nThe server records a result against a check.\n:::\n"
	parityAfterMergeCheck    = ":::check{#m1 when=\"after_merge\"}\nThe branch the work merged into carries the commit.\n:::\n"
	parityDefaultBranchCheck = ":::check{#d1 when=\"default_branch\"}\nThe trunk carries the commit.\n:::\n"
	parityChecksOfEachWhen   = parityBeforeMergeCheck + "\n" + afterMergeAndDefaultChecks
)

const (
	parityInstallation = "GET /repos/{owner}/{repo}/installation"
	parityToken        = "POST /app/installations/{id}/access_tokens"
	parityRepository   = "GET /repos/{owner}/{repo}"
	parityCommit       = "GET /repos/{owner}/{repo}/commits/{sha}"
	parityPulls        = "GET /repos/{owner}/{repo}/commits/{sha}/pulls"
	parityPull         = "GET /repos/{owner}/{repo}/pulls/{number}"
	parityPullCommits  = "GET /repos/{owner}/{repo}/pulls/{number}/commits"
	parityCompare      = "GET /repos/{owner}/{repo}/compare/{basehead}"
	parityCheckRuns    = "GET /repos/{owner}/{repo}/commits/{sha}/check-runs"
)

func parityLinkedCall(route string) string {
	return route + " of " + parityLinkedRepo
}

const parityTestSession = "ses_parity"

const (
	parityWriterToken   = "a-token-that-writes"
	parityReadOnlyToken = "a-token-narrowed-to-reading"
)

type parityClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *parityClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *parityClock) advance(by time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(by)
}

func (c *parityClock) set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = at
}

type parityGitHub struct {
	mu          sync.Mutex
	unreadable  bool
	pulls       func(sha string) string
	compare     func(base, head string) (int, string)
	limited     map[int]bool
	waits       map[int]chan struct{}
	served      map[int]chan struct{}
	details     map[int]string
	heads       map[int]string
	linked      *parityLinked
	parentPulls map[string]string
	runs        map[string][]map[string]any
	// parentInstalled makes the App's installation lookup of parityParentRepo answer installed; every
	// other route of the parent still answers as one the App cannot read.
	parentInstalled bool
	// parentReadable makes every route of parityParentRepo answer as a repository the App reads
	// (an installed parent whose commit pulls a read-through asks under the parent).
	parentReadable bool
	// pullsHold, where set for a repository, runs before that repository's commit-pulls answer;
	// pullsDone runs after it is written.
	pullsHold map[string]func(context.Context)
	pullsDone map[string]func()
	intercept func(w http.ResponseWriter, r *http.Request, route string) bool
}

type parityLinked struct {
	held     []string
	states   map[int]string
	pulls    map[string]string
	branches map[string][]string
}

func (l *parityLinked) compare(base, head string) (int, string) {
	switch {
	case !slices.Contains(l.held, head):
		return http.StatusNotFound, ""
	case slices.Contains(l.branches[base], head):
		return http.StatusOK, "behind"
	}
	return http.StatusOK, "diverged"
}

func (g *parityGitHub) answersPulls(pulls func(sha string) string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls = pulls
}

func (g *parityGitHub) answersCompare(compare func(base, head string) (int, string)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.compare = compare
}

func (g *parityGitHub) limitsCommitsOf(number int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.limited == nil {
		g.limited = map[int]bool{}
	}
	g.limited[number] = true
}

// limitsCommitsOfAfter is limitsCommitsOf for number, whose refusal GitHub answers only once it has
// served the commit list of pull request after: a reader that reads the two side by side records
// the refusal's rate-limit hold only after it sent after's read, which the hold would refuse.
func (g *parityGitHub) limitsCommitsOfAfter(number, after int) {
	g.limitsCommitsOf(number)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.served == nil {
		g.served = map[int]chan struct{}{}
	}
	if g.served[after] == nil {
		g.served[after] = make(chan struct{})
	}
	if g.waits == nil {
		g.waits = map[int]chan struct{}{}
	}
	g.waits[number] = g.served[after]
}

// listsRuns makes GitHub list runs as the check runs of sha, which a read lists only in legacy
// serving.
func (g *parityGitHub) listsRuns(sha string, runs ...map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.runs == nil {
		g.runs = map[string][]map[string]any{}
	}
	g.runs[sha] = runs
}

// headsAt makes GitHub list the commits of parityRepo's pull request number up to head from now
// on, the head it holds for that pull request now, whatever head an answer of a moment before
// named for it.
func (g *parityGitHub) headsAt(number int, head string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.heads == nil {
		g.heads = map[int]string{}
	}
	g.heads[number] = head
}

func (g *parityGitHub) loseRepository() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.unreadable = true
}

func (g *parityGitHub) intercepts(intercept func(w http.ResponseWriter, r *http.Request, route string) bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.intercept = intercept
}

func (g *parityGitHub) linksTo(linked parityLinked) {
	g.mu.Lock()
	defer g.mu.Unlock()
	linked.pulls = map[string]string{}
	g.linked = &linked
}

func (g *parityGitHub) namesLinkedPulls(sha, pulls string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.linked.pulls[sha] = pulls
}

func (g *parityGitHub) namesParentPulls(sha, pulls string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.parentPulls == nil {
		g.parentPulls = map[string]string{}
	}
	g.parentPulls[sha] = pulls
}

func (g *parityGitHub) installsOnParent() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.parentInstalled = true
}

type parityScript struct {
	pair *parityPair
}

func (s parityScript) answersPulls(pulls func(sha string) string) {
	s.pair.each(func(stack *parityStack) { stack.github.answersPulls(pulls) })
}

func (s parityScript) answersCompare(compare func(base, head string) (int, string)) {
	s.pair.each(func(stack *parityStack) { stack.github.answersCompare(compare) })
}

func (s parityScript) limitsCommitsOfAfter(number, after int) {
	s.pair.each(func(stack *parityStack) { stack.github.limitsCommitsOfAfter(number, after) })
}

func (s parityScript) deliversRuns(sha string, runs ...map[string]any) {
	s.pair.each(func(stack *parityStack) { stack.deliversRuns(sha, runs...) })
}

func (s parityScript) headsAt(number int, head string) {
	s.pair.each(func(stack *parityStack) { stack.github.headsAt(number, head) })
}

func (s parityScript) loseRepository() {
	s.pair.each(func(stack *parityStack) { stack.github.loseRepository() })
}

func (s parityScript) linksTo(linked parityLinked) {
	s.pair.each(func(stack *parityStack) { stack.github.linksTo(linked) })
}

func (s parityScript) namesLinkedPulls(sha, pulls string) {
	s.pair.each(func(stack *parityStack) { stack.github.namesLinkedPulls(sha, pulls) })
}

func (s parityScript) namesParentPulls(sha, pulls string) {
	s.pair.each(func(stack *parityStack) { stack.github.namesParentPulls(sha, pulls) })
}

func (s parityScript) installsOnParent() {
	s.pair.each(func(stack *parityStack) { stack.github.installsOnParent() })
}

func (g *parityGitHub) holds(repo, sha string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	linked := g.linked != nil && slices.Contains(g.linked.held, sha)
	if repo == parityLinkedRepo {
		return linked
	}
	return !linked
}

type parityCalls struct {
	mu     sync.Mutex
	counts map[string]int
}

func (c *parityCalls) add(route string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.counts[route]++
}

func (c *parityCalls) snapshot() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return maps.Clone(c.counts)
}

func (c *parityCalls) since(before map[string]int) map[string]int {
	made := map[string]int{}
	for route, count := range c.snapshot() {
		if count > before[route] {
			made[route] = count - before[route]
		}
	}
	return made
}

func parityStandIn(t *testing.T, script *parityGitHub, calls *parityCalls) *githubtest.Counter {
	t.Helper()
	mux, heads := http.NewServeMux(), &pullHeads{}
	repoOf := func(r *http.Request) string { return r.PathValue("owner") + "/" + r.PathValue("repo") }
	route := func(pattern string, serve func(w http.ResponseWriter, r *http.Request)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if repoOf(r) == parityLinkedRepo {
				calls.add(parityLinkedCall(pattern))
			} else {
				calls.add(pattern)
			}
			script.mu.Lock()
			intercept := script.intercept
			script.mu.Unlock()
			if intercept != nil && intercept(w, r, pattern) {
				return
			}
			serve(w, r)
		})
	}
	unread := func(w http.ResponseWriter, r *http.Request) bool {
		script.mu.Lock()
		readable := !script.unreadable &&
			(repoOf(r) == parityRepo || (repoOf(r) == parityLinkedRepo && script.linked != nil) ||
				(repoOf(r) == parityParentRepo && script.parentReadable))
		script.mu.Unlock()
		if readable {
			return false
		}
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
		return true
	}
	route(parityInstallation, func(w http.ResponseWriter, r *http.Request) {
		script.mu.Lock()
		installedParent := script.parentInstalled && repoOf(r) == parityParentRepo
		script.mu.Unlock()
		if installedParent || !unread(w, r) {
			fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
		}
	})
	route(parityToken, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(pastTheRun).Format(time.RFC3339))
	})
	route(parityRepository, func(w http.ResponseWriter, r *http.Request) {
		if unread(w, r) {
			return
		}
		parent := ""
		if repoOf(r) == parityRepo {
			parent = fmt.Sprintf(`,"fork":true,"parent":{"full_name":%q}`, parityParentRepo)
		}
		fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"%s}`, repoOf(r), parent)
	})
	route(parityCommit, func(w http.ResponseWriter, r *http.Request) {
		if unread(w, r) {
			return
		}
		sha := r.PathValue("sha")
		if !script.holds(repoOf(r), sha) {
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprintf(w, `{"message":"No commit found for SHA: %s"}`, sha)
			return
		}
		fmt.Fprintf(w, `{"sha":%q}`, sha)
	})
	route(parityPulls, func(w http.ResponseWriter, r *http.Request) {
		if unread(w, r) {
			return
		}
		sha := r.PathValue("sha")
		script.mu.Lock()
		pulls, named, parents := script.pulls, "", ""
		hold, done := script.pullsHold[repoOf(r)], script.pullsDone[repoOf(r)]
		switch repoOf(r) {
		case parityLinkedRepo:
			pulls, named = nil, script.linked.pulls[sha]
		case parityParentRepo:
			pulls = nil
			parents = script.parentPulls[sha]
		default:
			parents = script.parentPulls[sha]
		}
		script.mu.Unlock()
		if hold != nil {
			hold(r.Context())
		}
		if done != nil {
			defer done()
		}
		if pulls != nil {
			named = pulls(sha)
		}
		if named == "" {
			named = `[]`
		}
		if parents != "" {
			var listed, added []json.RawMessage
			if err := json.Unmarshal([]byte(named), &listed); err != nil {
				t.Errorf("decode the pull requests the script names for %s: %v", sha, err)
			}
			if err := json.Unmarshal([]byte(parents), &added); err != nil {
				t.Errorf("decode the parent's pull requests the script names for %s: %v", sha, err)
			}
			joined, err := json.Marshal(append(listed, added...))
			if err != nil {
				t.Errorf("encode the pull requests of %s: %v", sha, err)
			}
			named = string(joined)
		}
		fmt.Fprint(w, named)
	})
	route(parityPull, func(w http.ResponseWriter, r *http.Request) {
		if unread(w, r) {
			return
		}
		number, _ := strconv.Atoi(r.PathValue("number"))
		state := ""
		detail := ""
		script.mu.Lock()
		if repoOf(r) == parityRepo {
			detail = script.details[number]
		}
		if repoOf(r) == parityLinkedRepo {
			state = script.linked.states[number]
		}
		script.mu.Unlock()
		if detail != "" {
			fmt.Fprint(w, detail)
			return
		}
		switch state {
		case "open":
			fmt.Fprintf(w, `{"number":%d,"state":"open","merged":false,"merged_at":null}`, number)
		case "merged":
			fmt.Fprintf(w, `{"number":%d,"state":"closed","merged":true,"merged_at":"2026-11-14T00:00:00Z"}`, number)
		default:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		}
	})
	route(parityPullCommits, func(w http.ResponseWriter, r *http.Request) {
		number, _ := strconv.Atoi(r.PathValue("number"))
		script.mu.Lock()
		limited := repoOf(r) == parityRepo && script.limited[number]
		wait := script.waits[number]
		pinned := ""
		var served chan struct{}
		if repoOf(r) == parityRepo {
			pinned = script.heads[number]
			if !limited {
				served = script.served[number]
				delete(script.served, number)
			}
		}
		script.mu.Unlock()
		if served != nil {
			defer close(served)
		}
		if limited {
			if wait != nil {
				select {
				case <-wait:
				case <-r.Context().Done():
					return
				}
			}
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"API rate limit exceeded for installation ID 77."}`)
			return
		}
		if pinned != "" {
			fmt.Fprint(w, commitListAt(pinned))
			return
		}
		fmt.Fprint(w, heads.commitList(repoOf(r), r.PathValue("number")))
	})
	route(parityCheckRuns, func(w http.ResponseWriter, r *http.Request) {
		if unread(w, r) {
			return
		}
		script.mu.Lock()
		listed := script.runs[r.PathValue("sha")]
		script.mu.Unlock()
		runs := []map[string]any{}
		if repoOf(r) == parityRepo && r.URL.Query().Get("page") == "1" && listed != nil {
			runs = listed
		}
		body, err := json.Marshal(map[string]any{"total_count": len(runs), "check_runs": runs})
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(body)
	})
	route(parityCompare, func(w http.ResponseWriter, r *http.Request) {
		if unread(w, r) {
			return
		}
		base, head, _ := strings.Cut(r.PathValue("basehead"), "...")
		script.mu.Lock()
		compare := script.compare
		if repoOf(r) == parityLinkedRepo {
			compare = script.linked.compare
		}
		script.mu.Unlock()
		status, comparison := http.StatusOK, "diverged"
		if compare != nil {
			status, comparison = compare(base, head)
		}
		if status != http.StatusOK {
			w.WriteHeader(status)
			if comparison != "" {
				_, _ = fmt.Fprint(w, comparison)
				return
			}
			fmt.Fprintf(w, `{"message":%q}`, http.StatusText(status))
			return
		}
		fmt.Fprintf(w, `{"status":%q}`, comparison)
	})
	return githubtest.NewCounter(t, githubtest.Spec{Handle: heads.recording(mux).ServeHTTP})
}

func parityOpenPull(number int, head, issueKey string) string {
	return "[" + parityOpenPullTitled(number, head, issueKey+" the work") + "]"
}

const parityPullUpdatedAt = "2026-11-05T07:15:08Z"

func parityOpenPullMentioning(number int, head, issueKey string) string {
	return parityOpenPullText(number, head, "Tidy the build", "Follows "+issueKey+".", parityPullUpdatedAt)
}

func parityOpenPullTitled(number int, head, title string) string {
	return parityOpenPullUpdated(number, head, title, parityPullUpdatedAt)
}

func parityOpenPullUpdated(number int, head, title, updatedAt string) string {
	return parityOpenPullText(number, head, title, "", updatedAt)
}

func parityOpenPullText(number int, head, title, body, updatedAt string) string {
	return fmt.Sprintf(`{"number":%d,"title":%q,"body":%q,"html_url":"https://github.com/%s/pull/%d",
		"state":"open","merged":false,"updated_at":%q,
		"head":{"ref":"legion/x","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main"}}`,
		number, title, body, parityRepo, number, updatedAt, head, parityRepo)
}

func parityLinkedPull(number int, head, base, mergeCommit string) string {
	state := `"state":"open","merged_at":null,"merge_commit_sha":null`
	if mergeCommit != "" {
		state = fmt.Sprintf(`"state":"closed","merged_at":"2026-11-14T00:00:00Z","merge_commit_sha":%q`, mergeCommit)
	}
	return fmt.Sprintf(`[{"number":%d,"title":"The second half of the work","body":"","html_url":"https://github.com/%s/pull/%d",
		%s,"updated_at":"2026-11-14T00:00:00Z",
		"head":{"ref":"work","sha":%q,"repo":{"full_name":%q}},"base":{"ref":%q}}]`,
		number, parityLinkedRepo, number, state, head, parityLinkedRepo, base)
}

func parityParentPull(number int, head, issueKey string) string {
	return fmt.Sprintf(`[{"number":%d,"title":"Fix the popup","body":"","html_url":"https://github.com/%s/pull/%d",
		"state":"open","merged":false,"updated_at":"2026-12-10T05:13:17Z",
		"head":{"ref":%q,"sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":%q}}}]`,
		number, parityParentRepo, number, issueKey+"-fix", head, parityRepo, parityParentRepo)
}

type parityStack struct {
	t             *testing.T
	who           string
	rig           *brokerTokenRig
	github        *parityGitHub
	calls         *parityCalls
	counter       *githubtest.Counter
	record        *ciRecordRig
	token         string
	ids           []string
	documentClock *clocktest.Fake
}

func (s *parityStack) deliversRuns(sha string, runs ...map[string]any) {
	s.t.Helper()
	deliverCIRuns(s.t, s.record, parityRepo, sha, runs)
}

type parityPair struct {
	clock             *parityClock
	github            parityScript
	caller            *brokerCaller
	appKey            string
	writing, narrowed ciphertoken.Introspection
	writer            *parityStack
	readOnly          *parityStack
	steps             []parityStep
	spent             bool
}

type parityStep struct {
	at  time.Time
	run func(stack *parityStack)
}

func newParityPair(t *testing.T, appKey string) *parityPair {
	t.Helper()
	pair := newParityIdentity(t, appKey)
	pair.writer = pair.stack(t, "the writer's read", parityWriterToken)
	pair.readOnly = pair.stack(t, "the read-only read", parityReadOnlyToken)
	return pair
}

func newParityIdentity(t *testing.T, appKey string) *parityPair {
	t.Helper()
	pair := &parityPair{
		clock:  &parityClock{at: time.Now().UTC().Truncate(time.Second)},
		caller: newBrokerCaller(t),
		appKey: appKey,
	}
	pair.github = parityScript{pair: pair}
	pair.narrowed = ciphertokentest.NarrowedAnswers(t, pair.caller.jkt, parityTestSession, time.Now().Add(pastTheRun).Unix())["machine-login"]
	pair.writing = pair.narrowed
	pair.writing.ProjectScope, pair.writing.Scope = ciphertoken.ProjectScopePerson, ""
	return pair
}

func (p *parityPair) stack(t *testing.T, who, token string) *parityStack {
	t.Helper()
	return p.stackWith(t, who, token, nil)
}

// stackWith is stack whose server configure sets more of the options of, where configure is not
// nil: a row that reads the server's lines, runs its server on a clock of its own, gives it the
// process's memo of whole histories, puts it on another stack's database, or holds its results
// computations to fewer call slots.
func (p *parityPair) stackWith(t *testing.T, who, token string, configure func(*testServerOptions)) *parityStack {
	t.Helper()
	stack := &parityStack{t: t, who: who, token: token, github: &parityGitHub{}, calls: &parityCalls{counts: map[string]int{}},
		record: newCIRecordRig(t), documentClock: clocktest.New(time.Now())}
	stack.counter = parityStandIn(t, stack.github, stack.calls)
	pageWaits := clocktest.New(time.Now())
	pageWaits.MoveAtEachArm(t)
	options := testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: p.appKey},
		githubAPIBase: stack.counter.URL(),
		documentClock: stack.documentClock,
		pageWaits:     pageWaits,
		ciRecord:      stack.record,
	}
	if configure != nil {
		configure(&options)
	}
	stack.rig = newBrokerTokenRigOn(t, options)
	stack.rig.served.resultsClock = p.clock.now
	stack.rig.broker.Says(parityWriterToken, p.writing)
	stack.rig.broker.Says(parityReadOnlyToken, p.narrowed)
	return stack
}

func (p *parityPair) each(step func(stack *parityStack)) {
	p.steps = append(p.steps, parityStep{at: p.clock.now(), run: step})
	if !p.spent {
		step(p.writer)
	}
	step(p.readOnly)
}

func (p *parityPair) replayed(t *testing.T) *parityStack {
	t.Helper()
	oracle := p.stack(t, "the writer's read", parityWriterToken)
	now := p.clock.now()
	for _, step := range p.steps {
		p.clock.set(step.at)
		step.run(oracle)
	}
	p.clock.set(now)
	return oracle
}

func (p *parityPair) issue(t *testing.T, project, verification string) string {
	t.Helper()
	keys := map[string]bool{}
	p.each(func(stack *parityStack) {
		issue := issueInRepository(t, stack.rig.handler, project, parityRepo, "Read as a writer reads")
		uploadDocument(t, stack.rig.handler, "/api/v1/issues/"+issue.Key, "verification.md", verification)
		keys[issue.Key] = true
	})
	if len(keys) != 1 {
		t.Fatalf("the two stacks made the issues %v, want one key", slices.Collect(maps.Keys(keys)))
	}
	return slices.Collect(maps.Keys(keys))[0]
}

func (p *parityPair) record(t *testing.T, issueKey, check, commit string) {
	t.Helper()
	p.each(func(stack *parityStack) {
		response := recordResult(t, stack.rig.handler, issueKey, resultBody(check, "pass", commit, nil))
		if response.Code != http.StatusCreated {
			t.Fatalf("record %s at %s on %s's stack: status=%d body=%s", check, commit, stack.who, response.Code, response.Body.String())
		}
		stack.ids = append(stack.ids, decodeBody[recordedResult](t, response).Result.ID)
	})
}

// only a repository the issue links a pull request in holds (refuseUnknownCommit).
func (p *parityPair) takenAsLinked(t *testing.T, index int) {
	t.Helper()
	p.each(func(stack *parityStack) {
		repo := storedCommitRepo(t, stack.rig.database, displaymodel.CheckResult{ID: stack.ids[index]})
		if repo == nil || *repo != parityLinkedRepo {
			t.Fatalf("result %d, on the stack of %s, stored commit_repo %v, want %s", index, stack.who, repo, parityLinkedRepo)
		}
	})
}

type parityRead struct {
	writer      issueResults
	writerBody  string
	writerCalls map[string]int
}

func (s parityRead) calls(t *testing.T, route string, count int) {
	t.Helper()
	if s.writerCalls[route] != count {
		t.Errorf("the writer's read made %d calls of %s, want %d (all its calls: %v)", s.writerCalls[route], route, count, s.writerCalls)
	}
}

func (s parityRead) callsNone(t *testing.T) {
	t.Helper()
	if len(s.writerCalls) != 0 {
		t.Errorf("the writer's read made the GitHub calls %v, want none", s.writerCalls)
	}
}

func (s *parityStack) serve(t *testing.T, caller *brokerCaller, issueKey, token, what string) (string, map[string]int) {
	t.Helper()
	before := s.calls.snapshot()
	response := s.rig.serve(caller.presenting(t, http.MethodGet, "/api/v1/issues/"+issueKey+"/results", token, nil))
	if response.Code != http.StatusOK {
		t.Fatalf("%s, on the stack of %s: status=%d body=%s", what, s.who, response.Code, response.Body.String())
	}
	return response.Body.String(), s.calls.since(before)
}

func (s *parityStack) answered(t *testing.T, raw string, calls map[string]int, what string) parityRead {
	t.Helper()
	read := parityRead{writerBody: s.normalized(t, raw), writerCalls: calls}
	if err := json.Unmarshal([]byte(raw), &read.writer); err != nil {
		t.Fatalf("decode %s, on the stack of %s: %v", what, s.who, err)
	}
	return read
}

func (p *parityPair) writersRead(t *testing.T, issueKey, what string) parityRead {
	t.Helper()
	var made parityRead
	p.each(func(stack *parityStack) {
		settleAndQuiesce(t, stack.rig, stack.documentClock)
		raw, calls := stack.serve(t, p.caller, issueKey, parityWriterToken, what)
		if stack == p.readOnly {
			made = stack.answered(t, raw, calls, what)
		}
	})
	t.Logf("%s: answered %s, with the GitHub calls %v", what, p.readOnly.summary(made.writer), made.writerCalls)
	return made
}

func (p *parityPair) read(t *testing.T, issueKey, what string) parityRead {
	t.Helper()
	if p.spent {
		p.writer = p.replayed(t)
	}
	p.spent = true
	settleAndQuiesce(t, p.writer.rig, p.writer.documentClock)
	settleAndQuiesce(t, p.readOnly.rig, p.readOnly.documentClock)

	writerRaw, writerCalls := p.writer.serve(t, p.caller, issueKey, p.writer.token, what)
	found := parityStateOf(t, p.readOnly)
	readOnlyRaw, readOnlyCalls := p.readOnly.serve(t, p.caller, issueKey, p.readOnly.token, what)
	left := parityStateOf(t, p.readOnly)
	p.steps = append(p.steps, parityStep{at: p.clock.now(), run: func(stack *parityStack) {
		settleAndQuiesce(t, stack.rig, stack.documentClock)
		stack.serve(t, p.caller, issueKey, parityReadOnlyToken, what+", made again")
	}})

	read := p.writer.answered(t, writerRaw, writerCalls, what)
	t.Logf("%s: the writer answered %s, with the GitHub calls %v", what, p.writer.summary(read.writer), writerCalls)
	if got := p.readOnly.normalized(t, readOnlyRaw); got != read.writerBody {
		var readOnly issueResults
		if err := json.Unmarshal([]byte(readOnlyRaw), &readOnly); err != nil {
			t.Fatalf("decode %s, the read-only read's: %v", what, err)
		}
		t.Errorf("%s: the read-only read answered %s, and the writer %s; in whole, the read-only read answered\n%s\nwant the writer's answer\n%s",
			what, p.readOnly.summary(readOnly), p.writer.summary(read.writer), got, read.writerBody)
	}
	if !maps.Equal(readOnlyCalls, writerCalls) {
		t.Errorf("%s: the read-only read made the GitHub calls %v, want the writer's %v", what, readOnlyCalls, writerCalls)
	}
	if left.stored != found.stored {
		t.Errorf("%s: the read-only read changed the rows its stack holds; it found\n%s\nand left\n%s", what, found.stored, left.stored)
	}
	if left.inProcess != found.inProcess {
		t.Errorf("%s: the read-only read changed its server's in-process state; it found\n%s\nand left\n%s", what, found.inProcess, left.inProcess)
	}
	return read
}

func settleAndQuiesce(t *testing.T, rig *brokerTokenRig, documentClock *clocktest.Fake) {
	t.Helper()
	awaitNoSettlementOwedOn(t, rig.database, documentClock)
	awaitBackgroundWrites(t, rig.served)
}

func parityGitHubReads(calls map[string]int) map[string]int {
	reads := maps.Clone(calls)
	delete(reads, parityInstallation)
	delete(reads, parityToken)
	return reads
}

type parityState struct {
	stored, inProcess string
}

func parityStateOf(t *testing.T, stack *parityStack) parityState {
	t.Helper()
	return parityState{stored: parityStored(t, stack.rig.database), inProcess: parityInProcess(stack)}
}

func parityInProcess(stack *parityStack) string {
	return fmt.Sprintf("%+v\n%+v", &stack.rig.served.commitPulls, &stack.rig.served.branches)
}

func parityStored(t *testing.T, database *store.Store) string {
	t.Helper()
	return parityStoredAs(t, database, "to_jsonb(head)", "to_jsonb(answer)")
}

// parityStoredAcross is parityStored as the rows of two stacks compare: each whole-read marker
// (pull_request_heads.attribution_whole_read_at, commit_pull_reads.answered_whole_at) as whether
// it is set. A write stamps the marker with its own database's clock (clock_timestamp()), which no
// two stacks share, and every read of a row's proof takes only whether it is set (delivery's
// storedProof and AnsweredCommitPulls).
func parityStoredAcross(t *testing.T, database *store.Store) string {
	t.Helper()
	return parityStoredAs(t, database,
		`to_jsonb(head) || jsonb_build_object('attribution_whole_read_at', head.attribution_whole_read_at is not null)`,
		`to_jsonb(answer) || jsonb_build_object('answered_whole_at', answer.answered_whole_at is not null)`)
}

func parityStoredAs(t *testing.T, database *store.Store, heads, reads string) string {
	t.Helper()
	var stored string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(string_agg(row, E'\n' order by row), '')
		from (
			select 'pull request head ' || (`+heads+`)::text as row from pull_request_heads head
			union all
			select 'branch answer ' || to_jsonb(answer)::text from branch_commits answer
			union all
			select 'commit history answer ' || to_jsonb(answer)::text from commit_holds answer
			union all
			select 'commit pull read ' || (`+reads+`)::text from commit_pull_reads answer
			union all
			select count(*)::text || ' events' from events
		) held
	`).Scan(&stored); err != nil {
		t.Fatalf("read the stored rows: %v", err)
	}
	return stored
}

func (s *parityStack) normalized(t *testing.T, body string) string {
	t.Helper()
	var answer any
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		t.Fatalf("decode %s: %v", s.who, err)
	}
	var walk func(value any)
	walk = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			for member, inner := range value {
				switch member {
				case "verification_artifact_id", "artifact_id", "check_artifact_id", "created_at", "event_seq":
					value[member] = "cleared"
				case "id":
					if id, isString := inner.(string); isString {
						if index := slices.Index(s.ids, id); index >= 0 {
							value[member] = fmt.Sprintf("result %d", index)
						}
					}
				default:
					walk(inner)
				}
			}
		case []any:
			for place, inner := range value {
				if id, isString := inner.(string); isString {
					if index := slices.Index(s.ids, id); index >= 0 {
						value[place] = fmt.Sprintf("result %d", index)
						continue
					}
				}
				walk(inner)
			}
		}
	}
	walk(answer)
	encoded, err := json.Marshal(answer)
	if err != nil {
		t.Fatalf("encode %s: %v", s.who, err)
	}
	return string(encoded)
}

func (s *parityStack) summary(read issueResults) string {
	var checks []string
	for _, check := range read.Checks {
		bases := make([]string, 0, len(check.ComparedWith))
		for _, basis := range check.ComparedWith {
			name := parityBasisName(&basis)
			if basis.LearnedAt != nil {
				name += fmt.Sprintf(" learned by %s %s", basis.LearnedAt.Kind, basis.LearnedAt.At.Format(time.TimeOnly))
			}
			bases = append(bases, name)
		}
		compared := "[" + strings.Join(bases, ", ") + "]"
		if check.ComparedNothing != "" {
			compared = "nothing (" + check.ComparedNothing + ")"
		}
		if check.CI != nil {
			compared += fmt.Sprintf(", CI %s (%s)", check.CI.State, check.CI.Case)
		}
		results := make([]string, 0, len(check.Results))
		for _, result := range check.Results {
			stands := "no answer"
			if result.CommitStands != nil {
				stands = result.CommitStands.Answer
				if result.CommitStands.Basis != nil {
					stands += " " + parityBasisName(result.CommitStands.Basis)
				}
				if result.CommitStands.Reason != "" {
					stands += " (" + result.CommitStands.Reason + ")"
				}
			}
			results = append(results, fmt.Sprintf("result %d at %.7s %s", slices.Index(s.ids, result.ID), result.CommitSHA, stands))
		}
		checks = append(checks, fmt.Sprintf("%s compared with %s: %s", check.BlockID, compared, strings.Join(results, "; ")))
	}
	return strings.Join(checks, " | ")
}

func parityBases(check displaymodel.CheckBlock) []string {
	bases := make([]string, 0, len(check.ComparedWith))
	for _, basis := range check.ComparedWith {
		bases = append(bases, parityBasisName(&basis))
	}
	return bases
}

func parityBasisName(basis *model.CheckBasis) string {
	var name string
	switch {
	case basis.PullRequest != nil:
		name = fmt.Sprintf("pull request %d at %.7s", *basis.PullRequest, basis.Commit)
	case basis.Branch != "":
		name = "branch " + basis.Branch
	default:
		name = fmt.Sprintf("commit %.7s", basis.Commit)
	}
	if basis.Repo != "" {
		name += " of " + basis.Repo
	}
	return name
}

func standsAtBasis(t *testing.T, read issueResults, check, resultID, want string) {
	t.Helper()
	stands := standsAt(t, read, check, resultID, "the writer's result of "+check, model.CommitAtBasis, false)
	if stands.Basis == nil || parityBasisName(stands.Basis) != want {
		t.Errorf("the writer's result of %s stands at %+v, want %s", check, stands.Basis, want)
	}
}

func standsAtBranch(t *testing.T, read issueResults, check, resultID, branch string) {
	t.Helper()
	stands := standsAt(t, read, check, resultID, "the writer's result on "+branch, model.CommitAtBasis, false)
	if stands.Basis == nil || stands.Basis.Branch != branch {
		t.Errorf("the writer's result stands at %+v, want the branch %s", stands.Basis, branch)
	}
}

func storeParityHead(t *testing.T, database *store.Store, number int, sha, issueKey string, learned time.Time) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at,
			attribution_whole_read_at)
		values ($1, $2, $3, 'legion/work', 'main', 'open', $4, $5, $5, clock_timestamp())
	`, parityRepo, number, sha, issueKey, learned); err != nil {
		t.Fatalf("store the head of %s#%d: %v", parityRepo, number, err)
	}
}

// storeParityParentHead stores the parent's pull request number under the parent with read_via the
// fork, and headRepo and headRepoID as head_repo and head_repo_id ("" and 0: null, as the release
// before writes it).
func storeParityParentHead(t *testing.T, database *store.Store, number int, sha, issueKey string, learned time.Time, headRepo string, headRepoID int64) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at, read_via,
			attribution_whole_read_at, head_repo, head_repo_id)
		values ($1, $2, $3, 'legion/work', 'main', 'open', $4, $5, $5, $6, clock_timestamp(), nullif($7, ''), nullif($8::bigint, 0))
	`, parityParentRepo, number, sha, issueKey, learned, parityRepo, headRepo, headRepoID); err != nil {
		t.Fatalf("store the head of %s#%d: %v", parityParentRepo, number, err)
	}
}

func storeUnattributedHead(t *testing.T, database *store.Store, number int, sha string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, attribution_complete)
		values ($1, $2, $3, 'legion/x', 'main', 'open', false)
	`, parityRepo, number, sha); err != nil {
		t.Fatalf("store the head of %s#%d: %v", parityRepo, number, err)
	}
}

func parityAttributionComplete(t *testing.T, database *store.Store, number int) bool {
	t.Helper()
	var complete bool
	if err := database.Pool.QueryRow(context.Background(),
		`select attribution_complete from pull_request_heads where repo = $1 and number = $2`, parityRepo, number).Scan(&complete); err != nil {
		t.Fatalf("read the attribution of %s#%d: %v", parityRepo, number, err)
	}
	return complete
}

func parityRows(t *testing.T, database *store.Store) map[string]bool {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select format('pull request head %s#%s at %s, base %s, %s, issue %s', repo, number, head_sha, base_ref, state, coalesce(issue_key, 'none'))
		from pull_request_heads
		union all
		select format('branch answer %s %s %s on the branch: %s', repo, branch, sha, on_branch)
		from branch_commits
	`)
	if err != nil {
		t.Fatalf("read the stored rows: %v", err)
	}
	defer rows.Close()
	held := map[string]bool{}
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatalf("read a stored row: %v", err)
		}
		held[row] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the stored rows: %v", err)
	}
	return held
}
