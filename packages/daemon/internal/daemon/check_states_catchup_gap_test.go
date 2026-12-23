package daemon

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The boot's catch-up holds a state event whose issue and serial read but whose payload does not
// read whole (intake.ErrUnreadableCheckState) as it holds one whose state word this release does
// not know: it holds no state, set or serial of it, applies every other event of the log, and
// keeps the cursor just below it. So serial 2 of ACME-1 stays unheld after the first boot, with
// serial 3 held above the gap, and the next boot reads the log again from just below the event.
// The next boot of a release that reads the payload applies it there: here the log serves that
// event as such a release reads it, the serial fills the gap, k2 is held and the cursor passes
// the log.
func TestTheCheckStatesCatchUpReadsAnUnreadablePayloadAgainAtTheNextBoot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		shape  string
		fields map[string]any
	}{
		{"a state that is no word", map[string]any{"state": "Pass!"}},
		{"a reason outside the list", map[string]any{"reason": "not_placed"}},
		{"a head that is no commit", map[string]any{"head": "not-a-commit"}},
		{"a check that is no string", map[string]any{"check": 3}},
		{"an empty repo", map[string]any{"repo": ""}},
		{"a set that is no list", map[string]any{"checks": "k2"}},
		{"a null set", map[string]any{"checks": nil}},
	} {
		t.Run(tc.shape, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			serialOf := func(event json.RawMessage, serial int) json.RawMessage {
				return payloadWith(t, event, map[string]any{"serial": serial})
			}
			k2 := serialOf(passedAt(t, "ACME-1", 11, statesHeadOne, "k2", "k1", "k2", "k3"), 2)
			client := &stateLogs{logs: map[string][]json.RawMessage{"ACME-1": {
				serialOf(passedAt(t, "ACME-1", 10, statesHeadOne, "k1", "k1", "k2", "k3"), 1),
				payloadWith(t, k2, tc.fields),
				serialOf(passedAt(t, "ACME-1", 12, statesHeadOne, "k3", "k1", "k2", "k3"), 3),
			}}}
			pool, w := checkStatesRig(t, client)
			seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
				return seedCheckStateIssue(ctx, tx, records, acmeIssue("ACME-1", phase.Implementing, "in_progress"))
			})
			serials := func() []string {
				return textRows(t, pool, `select 'through ' || through::text from check_state_through where issue = 'ACME-1'
					union all select 'held ' || serial::text from check_state_serials where issue = 'ACME-1' order by 1`)
			}

			if err := w.catchUpCheckStates(ctx); err != nil {
				t.Fatalf("the first boot's catch-up: %v", err)
			}
			if got, want := heldStates(t, pool, "ACME-1", statesHeadOne), []string{"k1=yes", "k3=yes"}; !slices.Equal(got, want) {
				t.Fatalf("the states after the first boot = %v, want %v: nothing of the unreadable event, every other event applied", got, want)
			}
			if got, want := serials(), []string{"held 3", "through 1"}; !slices.Equal(got, want) {
				t.Fatalf("the serials after the first boot = %v, want %v: serial 2 unheld, a gap below 3", got, want)
			}
			if got := statesCursor(t, pool, "ACME-1"); got != 10 {
				t.Fatalf("the cursor after the first boot = %d, want 10, just below the unreadable event at 11", got)
			}

			client.logs["ACME-1"][1] = k2
			w.checkStatesRead, w.bootID = nil, "boot-2"
			if err := w.catchUpCheckStates(ctx); err != nil {
				t.Fatalf("the second boot's catch-up: %v", err)
			}
			if got, want := heldStates(t, pool, "ACME-1", statesHeadOne), []string{"k1=yes", "k2=yes", "k3=yes"}; !slices.Equal(got, want) {
				t.Fatalf("the states after the second boot = %v, want %v", got, want)
			}
			if got, want := serials(), []string{"through 3"}; !slices.Equal(got, want) {
				t.Fatalf("the serials after the second boot = %v, want %v: the gap filled", got, want)
			}
			if got := statesCursor(t, pool, "ACME-1"); got != 12 {
				t.Fatalf("the cursor after the second boot = %d, want 12", got)
			}
			if got, want := client.readsOf("ACME-1"), []string{"ACME-1>0", "ACME-1>10"}; !slices.Equal(got, want) {
				t.Fatalf("the reads of ACME-1's log = %v, want %v", got, want)
			}
		})
	}
}
