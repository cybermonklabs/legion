package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// obsoleteHoldsVersion is the version of 20261222065143_obsolete_holds, whose header carries the
// way back to the release before a step's return to itself became a move (phase.IsMovePair).
const obsoleteHoldsVersion = 20261222065143

// obsoleteHoldsRelease names the release whose way back the header of 20261222065143_obsolete_holds
// carries, as a failure to read that block names it.
const obsoleteHoldsRelease = "the release that releases obsolete holds"

// movePairBeforeSameStep is the preceding release's phase.IsMovePair, which its
// validateOutboxPayload holds a hook prompt's move to: two different phases of its line or step,
// or step-step. A phase of the line paired with itself is no move there, so that release refuses
// such a row at every attempt. Its code is not in the tree, so this is a copy.
func movePairBeforeSameStep(from, to phase.Phase) bool {
	onLine := func(p phase.Phase) bool {
		return slices.Contains([]phase.Phase{phase.Planning, phase.Implementing, phase.Testing, phase.Reviewing,
			phase.Accepting, phase.Retro, phase.Merging, phase.Step}, p)
	}
	return onLine(from) && onLine(to) && (from != to || from == phase.Step)
}

// The way back of 20261222065143_obsolete_holds deletes each queued hook prompt of a step's return
// to itself, which this release queues and the preceding release refuses at every attempt
// (movePairBeforeSameStep): implementing-implementing, testing-testing and reviewing-reviewing,
// one that a stopped daemon still leased among them. Every other row stays as it was: a hook
// prompt of an older pair, reviewing-implementing, and one of step-step, the one pair of a phase
// with itself the preceding release counts. The block runs as the migration's header carries it,
// two times: the second run deletes nothing more.
//
// The control comes first: the preceding release refuses each row the way back must delete and
// takes each row it must keep, so the test sees the rows the way back exists for.
func TestTheObsoleteHoldsWayBackDeletesQueuedSameStepHookPrompts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	at := time.Date(2026, 12, 21, 18, 0, 0, 0, time.UTC)
	type queued struct {
		row    record.OutboxRow
		prompt record.HookPrompt
		gone   bool
	}
	queue := func(role claim.Role, from, to phase.Phase, leased, gone bool) queued {
		t.Helper()
		prompt := record.HookPrompt{Hook: "work-back", Role: role, From: from, To: to, Count: 1,
			Counts: map[string]int{phase.Pair(from, to): 1}, Prompt: "Read the thread."}
		row, err := record.NewOutboxRow("LEGION-7", prompt, at)
		if err != nil {
			t.Fatalf("this release refuses the hook prompt of %s: %v", phase.Pair(from, to), err)
		}
		lease, until, attempts := "", (*time.Time)(nil), 0
		if leased {
			held := at.Add(time.Hour)
			lease, until, attempts = "a-stopped-daemons-lease", &held, 1
		}
		if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token, lease_until)
			values ($1, $2, $3, $4, $5, '', $6, $7) returning id`, string(row.Kind), row.Issue, row.Payload, attempts, row.NextAt,
			lease, until).Scan(&row.ID); err != nil {
			t.Fatalf("queue the hook prompt of %s: %v", phase.Pair(from, to), err)
		}
		return queued{row: row, prompt: prompt, gone: gone}
	}
	rows := []queued{
		queue(claim.RoleReviewer, phase.Reviewing, phase.Reviewing, false, true),
		queue(claim.RoleTester, phase.Testing, phase.Testing, true, true),
		queue(claim.RoleImplementer, phase.Implementing, phase.Implementing, false, true),
		queue(claim.RoleImplementer, phase.Reviewing, phase.Implementing, false, false),
		queue(claim.RoleImplementer, phase.Step, phase.Step, false, false),
	}
	read := func(id int64) (string, bool) {
		t.Helper()
		var text string
		err := st.Pool().QueryRow(ctx, `select row_to_json(o)::text from outbox o where id = $1`, id).Scan(&text)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", false
		}
		if err != nil {
			t.Fatalf("read outbox row %d: %v", id, err)
		}
		return text, true
	}
	before := make(map[int64]string, len(rows))
	for _, q := range rows {
		if refused := !movePairBeforeSameStep(q.prompt.From, q.prompt.To); refused != q.gone {
			t.Fatalf("the preceding release refuses the hook prompt of %s: %t, want %t", phase.Pair(q.prompt.From, q.prompt.To), refused, q.gone)
		}
		before[q.row.ID], _ = read(q.row.ID)
	}

	block := wayBackOf(t, obsoleteHoldsVersion, obsoleteHoldsRelease)
	for run := 1; run <= 2; run++ {
		if _, err := st.Pool().Exec(ctx, block, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("way back run %d: %v", run, err)
		}
		for _, q := range rows {
			pair := phase.Pair(q.prompt.From, q.prompt.To)
			after, found := read(q.row.ID)
			switch {
			case q.gone && found:
				t.Errorf("way back run %d left the hook prompt of %s to the %s (row %d), which the preceding release refuses at every attempt",
					run, pair, q.prompt.Role, q.row.ID)
			case !q.gone && !found:
				t.Errorf("way back run %d deleted the hook prompt of %s to the %s (row %d), which the preceding release takes", run, pair, q.prompt.Role, q.row.ID)
			case !q.gone && after != before[q.row.ID]:
				t.Errorf("way back run %d changed the hook prompt of %s (row %d):\n%s\nwant\n%s", run, pair, q.row.ID, after, before[q.row.ID])
			}
		}
	}
}
