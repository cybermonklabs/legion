package store

import (
	"context"
	"reflect"
	"testing"
)

// stoppedStartRowVersion is 20261222160528_claims_stopped_start_row.
const stoppedStartRowVersion = 20261222160528

// The upgrade adds the newest start an asked stop ended with every row the table holds reading
// none (0), and a claim write records it and the read gives it back. The way back drops the column
// and leaves every claim as it stands, and runs again with no error.
func TestTheUpgradeRecordsTheStartAStopEndedOfAClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, stoppedStartRowVersion)
	applyVersion(t, st, launchFromVersion)
	applyVersion(t, st, startFenceVersion)
	block := wayBackOf(t, stoppedStartRowVersion, "the start a stop ended")
	held := tmuxClaim("legion-LEGION-209-implementer")
	held.StoppedStartRow = 41
	if _, err := st.PutClaim(ctx, held); err != nil {
		t.Fatal(err)
	}
	if err := runWayBack(t, st, block); err != nil {
		t.Fatalf("take the database back to the release before: %v", err)
	}

	migrateThrough(t, st, stoppedStartRowVersion)

	if got := rowsAsText(t, st, `select token || ' ' || stopped_start_row::text from claims order by token`); !reflect.DeepEqual(got,
		[]string{"legion-LEGION-209-implementer 0"}) {
		t.Fatalf("after the upgrade the claims read %q, want the one claim with no start stopped", got)
	}
	c := tmuxClaim("legion-LEGION-210-implementer")
	for _, row := range []int64{57, 0} {
		c.StoppedStartRow = row
		if _, err := st.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
		got, found, err := st.ReadClaim(ctx, c.Token)
		if err != nil || !found || got.StoppedStartRow != row {
			t.Fatalf("the claim written with StoppedStartRow %d reads %d (found %t, error %v)", row, got.StoppedStartRow, found, err)
		}
	}

	for _, run := range []string{"first", "second"} {
		if err := runWayBack(t, st, block); err != nil {
			t.Fatalf("run the way back a %s time: %v", run, err)
		}
	}
	if left := rowsAsText(t, st, `select column_name::text from information_schema.columns
		where table_name = 'claims' and column_name = 'stopped_start_row'`); len(left) != 0 {
		t.Fatalf("after the way back the claims table still has the column %q", left)
	}
	if got, want := rowsAsText(t, st, `select token from claims order by token`), []string{
		"legion-LEGION-209-implementer", "legion-LEGION-210-implementer",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the way back the claims are %q, want %q", got, want)
	}
}
