package workflow

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// capNotices is how many notices of kind the architect has been sent about the issue. The cap's
// own notice is read by its kind and not by the number of notices, because every move back wakes
// the architect with a phase-finished notice of its own: a count of every wake could not tell the
// two apart.
func capNotices(t *testing.T, pool *pgxpool.Pool, kind record.NoticeKind) int {
	t.Helper()
	count := 0
	for _, got := range noticeKinds(t, pool, "LEGION-208") {
		if got == kind {
			count++
		}
	}
	return count
}

// clearsGeneration empties the issue's generation-scoped facts and opens its next generation, as
// every caller of the clear does (Engine.ClearGeneration, then ReenterChild's and moveIntoTree's
// write of the next generation): the counts of the generation it leaves stay on that generation's
// task as its history (record's runStatements), and the next generation's task starts its rounds,
// its counts by move and the cap value it told at none. The issue stands where it stood (seedAt).
func clearsGeneration(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	var next record.Issue
	seedRecord(t, pool, func(tx pgx.Tx) error {
		issue, err := record.NewStore().Issue(t.Context(), tx, "LEGION-208")
		if err != nil {
			return err
		}
		next = *issue
		return workBackEngine(3).ClearGeneration(t.Context(), tx, *issue, time.Now().UTC())
	})
	next.Generation++
	seedAt(t, pool, next, next.Phase)
}

// capCounts is the fixed start of the cap's message on the issue: the counts the cap read, which a
// reader of a fleet counts the cap by. The message of a round that prompts goes on to name the
// agents it prompted (capPrompted); the architect's notice prefixes the task label and adds stalledWorkWords.
func capCounts(value, counted, conflicts int) string {
	return fmt.Sprintf("Issue reached review_round_cap=%d: %d rounds counted, %d conflict rounds not counted.", value, counted, conflicts)
}

// capTelling is what review_round_cap has told about LEGION-208 so far: the reason of each
// pr-blocked notice to the architect and each cap message on the issue, oldest first, and how many
// cap prompts went to the agents of the task.
type capTelling struct {
	notices, messages []string
	prompts           int
}

// capTold reads capTelling as the outbox holds it.
func capTold(t *testing.T, pool *pgxpool.Pool) capTelling {
	t.Helper()
	var told capTelling
	for _, notice := range noticesOf(t, pool, "LEGION-208", "pr-blocked") {
		told.notices = append(told.notices, notice.Reason)
	}
	told.messages, _ = capPosts(t, pool)
	told.prompts = len(outboxStrings(t, pool, "select id::text from outbox where kind = '"+string(record.OutboxKindCapPrompt)+"' and issue = $1", "LEGION-208"))
	return told
}

// implementerCapTold is the cap value the task's return counts last told.
func implementerCapTold(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	return returnCountsOf(t, pool, "LEGION-208").CapTold
}

// capMove is the kind of one move of a row of TestArchitectNoticesFollowCountedRounds.
type capMove int

const (
	// countedRound is the review App's request for changes with no merge request of the head open:
	// a round the cap counts (recordRound).
	countedRound capMove = iota
	// conflictRound is the review App's request for changes while the daemon's request to merge the
	// base forward onto the head is open (asksMergeAfterTechnicalReview): a round the cap leaves out.
	conflictRound
	// testerFail and mergerBack are moves back that open no review round at all.
	testerFail
	mergerBack
)

// capStep is one move of a row of the state table, under review_round_cap value cap. clear says
// the generation is cleared before it, as a re-admission of the tree clears it. notice says the
// move sends the architect a pr-blocked notice, tells that it posts the cap's message on the issue
// and prompts the agents of the default steps (defaultCapAgents), and mark is the cap value
// record.ReturnCounts.CapTold reads after it.
type capStep struct {
	cap    int
	move   capMove
	clear  bool
	notice bool
	tells  bool
	mark   int
}

// seventeenMoves is seventeen moves back under a cap of 3: six review rounds, all counted, between
// a tester's fail and the merger's own move back to the reviewer, neither of which opens a round.
// The notice comes at counted rounds 3, 4, 5 and 6, and the message and the prompts at 3 alone.
func seventeenMoves() []capStep {
	var steps []capStep
	counted, mark := 0, 0
	for move := 1; move <= 17; move++ {
		switch move % 3 {
		case 1:
			steps = append(steps, capStep{cap: 3, move: testerFail, mark: mark})
		case 2:
			counted++
			if counted == 3 {
				mark = 3
			}
			steps = append(steps, capStep{cap: 3, notice: counted >= 3, tells: counted == 3, mark: mark})
		case 0:
			steps = append(steps, capStep{cap: 3, move: mergerBack, mark: mark})
		}
	}
	return steps
}

// The architect's pr-blocked notice follows the counted rounds: it comes at the counted round that
// reaches review_round_cap and at each counted round after it, one for each, and never at a
// conflict round or at a move back that opens no round. The cap's message on the issue and its
// prompts to the agents of the task still go once for each value the cap holds, marked by
// record.ReturnCounts.CapTold as before: the round that tells writes the cap it read there, and a
// later round compares the two with !=, so a raised cap tells again at its new number, a cap
// lowered under a row that told a higher value tells once at the lower one, which a < would never
// do, and a generation cleared from the row tells again at that generation's own first crossing. A
// notice at a round that prompted nobody names no prompt (capPrompted).
//
// Each row is a state table: each move states whether it gets a notice, whether it gets the message
// and the prompts, and the mark it leaves. The rows: counted rounds 1 to 5 at the cap 3, with a
// conflict round between rounds 2 and 3; a cap lowered from 4 to 3 at round 4; a cap lowered from 4
// to 3 after round 4 told 4; a cap raised from 3 to 4 at round 4; a new generation after round 4;
// a row an earlier release wrote, which told the cap 3 at round 3 and so holds CapTold 3, read and
// written as it always was; and seventeen moves back of three kinds, six of them counted rounds.
func TestArchitectNoticesFollowCountedRounds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// rounds and told are what the implementer's row holds before the first move, where an
		// earlier release wrote it.
		rounds, told int
		steps        []capStep
		after        func(t *testing.T, pool *pgxpool.Pool)
	}{
		{name: "counted rounds 1 to 5 at cap 3, a conflict round between rounds 2 and 3", steps: []capStep{
			{cap: 3},
			{cap: 3},
			{cap: 3, move: conflictRound},
			{cap: 3, notice: true, tells: true, mark: 3},
			{cap: 3, notice: true, mark: 3},
			{cap: 3, notice: true, mark: 3},
		}},
		{name: "a cap lowered from 4 to 3 at round 4", steps: []capStep{
			{cap: 4},
			{cap: 4},
			{cap: 4},
			{cap: 3, notice: true, tells: true, mark: 3},
			{cap: 3, notice: true, mark: 3},
		}},
		{name: "a cap lowered from 4 to 3 after round 4 told 4", steps: []capStep{
			{cap: 4},
			{cap: 4},
			{cap: 4},
			{cap: 4, notice: true, tells: true, mark: 4},
			{cap: 3, notice: true, tells: true, mark: 3},
			{cap: 3, notice: true, mark: 3},
		}},
		{name: "a cap raised from 3 to 4 at round 4", steps: []capStep{
			{cap: 3},
			{cap: 3},
			{cap: 3, notice: true, tells: true, mark: 3},
			{cap: 4, notice: true, tells: true, mark: 4},
			{cap: 4, notice: true, mark: 4},
		}},
		{name: "a new generation after round 4", steps: []capStep{
			{cap: 3},
			{cap: 3},
			{cap: 3, notice: true, tells: true, mark: 3},
			{cap: 3, notice: true, mark: 3},
			{cap: 3, clear: true},
			{cap: 3},
			{cap: 3, notice: true, tells: true, mark: 3},
			{cap: 3, notice: true, mark: 3},
		}},
		{name: "a row an earlier release wrote with CapTold 3 at round 3", rounds: 3, told: 3, steps: []capStep{
			{cap: 3, notice: true, mark: 3},
			{cap: 3, notice: true, mark: 3},
		}},
		{name: "seventeen moves back, six of them counted rounds", steps: seventeenMoves(),
			after: func(t *testing.T, pool *pgxpool.Pool) {
				if pass := implementerPass(t, pool); pass != 17 {
					t.Fatalf("the implementer's row counts %d passes, want the 17 moves back this row drove", pass)
				}
				if finished := capNotices(t, pool, "phase-finished"); finished != 17 {
					t.Fatalf("the architect was sent %d phase-finished notices over 17 moves back, want one each: a count of every wake could not read the cap's notice", finished)
				}
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			pool := migratedPool(t)
			heads := []string{conflictedHead, mergedHead, remergedHead}
			head := heads[0]
			seedWorkBackIssue(t, pool, head)
			if row.rounds > 0 {
				seedReturnCounts(t, pool, "LEGION-208", record.ReturnCounts{Rounds: row.rounds, CapTold: row.told})
			}
			counted, conflicts := row.rounds, 0
			for i, step := range row.steps {
				engine := workBackEngine(step.cap)
				label := strconv.Itoa(i + 1)
				if step.clear {
					clearsGeneration(t, pool)
					counted, conflicts = 0, 0
				}
				before := capTold(t, pool)
				switch step.move {
				case conflictRound:
					marksConflicting(t, pool, engine, head)
					asksMergeAfterTechnicalReview(t, pool, engine, label, head)
					reviewAppRequestsChanges(t, pool, engine, label, head)
					conflicts++
				case testerFail:
					testerFails(t, pool, engine, label)
				case mergerBack:
					mergerMovesBack(t, pool, engine)
				default:
					reviewerRequestsChanges(t, pool, engine, label, head)
					counted++
				}
				after := capTold(t, pool)

				notices, messages := after.notices[len(before.notices):], after.messages[len(before.messages):]
				prompts := after.prompts - before.prompts
				wantNotices, wantMessages, wantPrompts := 0, 0, 0
				if step.notice {
					wantNotices = 1
				}
				if step.tells {
					wantMessages, wantPrompts = 1, len(defaultCapAgents)
				}
				if len(notices) != wantNotices || len(messages) != wantMessages || prompts != wantPrompts {
					t.Fatalf("move %d (%d counted rounds, %d conflict rounds, review_round_cap=%d) sent %d pr-blocked notices %q, posted %q and wrote %d cap prompts; want %d notices, %d messages and %d prompts",
						i+1, counted, conflicts, step.cap, len(notices), notices, messages, prompts, wantNotices, wantMessages, wantPrompts)
				}
				counts := capCounts(step.cap, counted, conflicts)
				if step.tells && !strings.HasPrefix(messages[0], counts) {
					t.Fatalf("move %d's cap message reads %q, want it to open with %q", i+1, messages[0], counts)
				}
				if step.notice {
					// The notice of a round that prompted nobody has the task label, counts and
					// stalled-work words; the round that prompts also names the prompted agents.
					want := "task default: " + counts + " " + stalledWorkWords
					if step.tells {
						want = "task default: " + strings.TrimSuffix(messages[0], " Task: default.") + " " + stalledWorkWords
					}
					if notices[0] != want {
						t.Fatalf("move %d's pr-blocked notice reads %q, want %q", i+1, notices[0], want)
					}
				}
				if mark := implementerCapTold(t, pool); mark != step.mark {
					t.Fatalf("after move %d the implementer's row marks the cap told at %d, want %d", i+1, mark, step.mark)
				}
				if rounds, excused := implementerRounds(t, pool), implementerConflictRounds(t, pool); rounds != counted+conflicts || excused != conflicts {
					t.Fatalf("after move %d the implementer's row counts %d rounds of which %d conflict rounds, want %d and %d",
						i+1, rounds, excused, counted+conflicts, conflicts)
				}

				if step.move == conflictRound {
					// The move into implementing dropped the merge request, and the implementer answers
					// the conflict with one forward merge, so no request excuses the next round.
					next := heads[slices.Index(heads, head)+1]
					mergesForward(t, pool, engine, head, next, time.Date(2026, 9, 24, 0, 0, 0, 0, time.UTC))
					head = next
				}
			}
			if row.after != nil {
				row.after(t, pool)
			}
		})
	}
}
