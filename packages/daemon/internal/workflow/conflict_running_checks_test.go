package workflow

import (
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A head that conflicts with its base can still have checks running, and a merge pushed onto it
// while they run cancels them (dispatch://INFRA-8195). So where the base's rules decide a
// confirmed conflict - implementing, an acceptance a step of the task follows (the plan
// `implementer acceptance:owner reviewer`, whose line is implementing, accepting, reviewing,
// retro, merging), and held from implementing - a required check with no pass asks for nothing
// while the read shows a check of the head running (record.HeadChecksRunning): the conflict is on
// record, no merge-forward row is queued and the record holds no ask (R1). The settlement of the
// head's checks owes a read of its merge state (Config.ReadMergeState, R2), and that read of the
// same head, with nothing pushed to the head or the base in between, decides again on the checks
// as they ended: one ask of required-check-not-green that names the required check that failed,
// and not the one that passed, on the record's ask and on its row, whose message names it (R3);
// and nothing where every required check passed.
//
// The control the reviewer relies on is a settlement that owes no read outside reviewing, as on
// main: `cause == causeHeadSettled && issue.Phase == phase.Reviewing &&` in mergeStateOwed's
// settlement clause, under which every row fails at the settlement's read.
func TestAConflictPutOffForRunningChecksIsAskedOnceTheyEnd(t *testing.T) {
	t.Parallel()
	// The base requires ci and lint. While the head's checks run, no settlement stands for it, so
	// neither has a pass on it.
	rules := &record.BaseRules{Required: []string{"ci", "lint"}}
	running := conflictingRead(rules)
	running.HeadChecks = record.HeadChecksRunning
	for _, place := range []struct {
		name string
		seed func(t *testing.T) *pgxpool.Pool
		// at is the phase the ask names, and stands the phase the issue stands in.
		at, stands phase.Phase
	}{
		{"implementing", func(t *testing.T) *pgxpool.Pool {
			return seedConflictIssue(t, phase.Implementing, "in_progress", record.PullRequest{})
		}, phase.Implementing, phase.Implementing},
		{"accepting with a step of the task after it", func(t *testing.T) *pgxpool.Pool {
			return plannedConflictIssue(t, phase.Accepting, record.PullRequest{}, "implementer", "acceptance:owner", "reviewer")
		}, phase.Accepting, phase.Accepting},
		{"held from implementing", func(t *testing.T) *pgxpool.Pool {
			pool := seedConflictIssue(t, phase.Implementing, "in_progress", record.PullRequest{})
			holdFrom(t, pool, "LEGION-208", phase.Implementing)
			return pool
		}, phase.Implementing, phase.Held},
	} {
		for _, ended := range []struct {
			name    string
			settled intake.Fact
			// checks is what the ask names, nil where nothing is asked.
			checks []string
		}{
			{"the required check ci failed", settledRunsAt(conflictHead, 1, []record.AttemptRun{{Name: "ci", ID: 1}, {Name: "lint", ID: 2}}, "ci"),
				[]string{"ci"}},
			{"every required check passed", settledRunsAt(conflictHead, 1, []record.AttemptRun{{Name: "ci", ID: 1}, {Name: "lint", ID: 2}}), nil},
		} {
			t.Run(place.name+", "+ended.name, func(t *testing.T) {
				pool := place.seed(t)
				applyRefusingNothing(t, pool, readsAfter(0), running)
				applyRefusingNothing(t, pool, readsAfter(conflictConfirmWait), running)
				if pr := recordedPR(t, pool, "LEGION-208"); pr.ConflictingHead != conflictHead || pr.HeadChecks != record.HeadChecksRunning || pr.MergeForward != nil {
					t.Fatalf("while the head's checks run the record holds %q conflicting, the head's checks %q and the ask %+v; want the conflict at %s on record, its checks running and no ask",
						pr.ConflictingHead, pr.HeadChecks, pr.MergeForward, conflictHead)
				}
				if messages := mergeForwardMessages(t, pool); len(messages) != 0 {
					t.Fatalf("while the head's checks run the merge-forward messages are %+v, want none: a merge pushed now would cancel them", messages)
				}

				var asked []string
				settling := readsAfter(2 * time.Minute)
				settling.cfg.ReadMergeState = func(key string) { asked = append(asked, key) }
				applyRefusingNothing(t, pool, settling, ended.settled)
				if !slices.Equal(asked, []string{"LEGION-208"}) {
					t.Fatalf("the settlement of the head's checks asked for reads of %v, want one read of LEGION-208: the conflict put off while they ran is decided again once they end", asked)
				}

				// The read the settlement owed: the same head, still conflicting, its checks ended.
				applyRefusingNothing(t, pool, readsAfter(3*time.Minute), conflictingRead(rules))
				pr := recordedPR(t, pool, "LEGION-208")
				if pr.HeadSHA != conflictHead || pr.ConflictingHead != conflictHead {
					t.Fatalf("the record stands at %s with %q conflicting, want %s and its conflict: nothing was pushed", pr.HeadSHA, pr.ConflictingHead, conflictHead)
				}
				if got := issuePhase(t, pool); got != place.stands {
					t.Fatalf("the issue is in %s, want it still in %s", got, place.stands)
				}
				messages := mergeForwardMessages(t, pool)
				if ended.checks == nil {
					if len(messages) != 0 || pr.MergeForward != nil {
						t.Fatalf("with every required check passed the merge-forward messages are %+v and the record's ask %+v, want none", messages, pr.MergeForward)
					}
					return
				}
				want := record.MergeForwardMessage{Role: claim.RoleImplementer, Step: record.MergeForwardAsk, Head: conflictHead, Base: "main",
					Phase: place.at, PullRequest: 42, Why: record.ConflictCheckNotGreen, Checks: ended.checks}
				if !reflect.DeepEqual(messages, []record.MergeForwardMessage{want}) {
					t.Fatalf("the merge-forward messages are %+v, want the one ask %+v", messages, want)
				}
				if said := messages[0].Message("LEGION-208", "sjawhar/legion"); !strings.Contains(said, strconv.Quote("ci")) || strings.Contains(said, strconv.Quote("lint")) {
					t.Fatalf("the ask reads %q, want it to name the required check ci, which failed, and not lint, which passed", said)
				}
				if asked := pr.MergeForward; asked == nil || asked.Head != conflictHead || asked.Asked() != claim.RoleImplementer || asked.Phase != place.at ||
					asked.Why != record.ConflictCheckNotGreen || !slices.Equal(asked.Checks, ended.checks) {
					t.Fatalf("the record's ask = %+v, want the implementer asked in %s for %s naming %q", asked, place.at, record.ConflictCheckNotGreen, ended.checks)
				}
			})
		}
	}
}
