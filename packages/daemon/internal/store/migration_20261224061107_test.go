package store

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

const startPluginContractFloorRelease = "the release that holds a claim's start to its minimum plugin contract"

func TestTheStartPluginContractFloorWayBackIsItsBlockAlone(t *testing.T) {
	t.Parallel()
	block := wayBackOf(t, startPluginContractFloorVersion, startPluginContractFloorRelease)
	if first, _, _ := strings.Cut(block, "\n"); first != "begin;" {
		t.Fatalf("the way back of %s begins %q, want %q\n%s", startPluginContractFloorRelease, first, "begin;", block)
	}
}

func TestTheStartPluginContractFloorWayBackTakesTheFloorOffEachStart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	floored := tmuxClaim("legion-LEGION-209-implementer")
	floored.Start.MinPluginContract = 300
	plain := tmuxClaim("legion-LEGION-209-tester")
	plain.Role, plain.Session, plain.SessionFile = claim.RoleTester, "ses_tester", "/state/sessions/tester.jsonl"
	for _, c := range []struct {
		token string
		put   func() error
	}{
		{string(floored.Token), func() error { _, err := st.PutClaim(ctx, floored); return err }},
		{string(plain.Token), func() error { _, err := st.PutClaim(ctx, plain); return err }},
	} {
		if err := c.put(); err != nil {
			t.Fatalf("put %s: %v", c.token, err)
		}
	}
	const starts = `select token || ' ' || start_obligation::text from claims order by token`
	if got, want := rowsAsText(t, st, starts), []string{
		`legion-LEGION-209-implementer {"minPluginContract": 300}`,
		`legion-LEGION-209-tester {}`,
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("before the way back the start work is %q, want %q", got, want)
	}

	block := wayBackOf(t, startPluginContractFloorVersion, startPluginContractFloorRelease)
	for run := 1; run <= 2; run++ {
		if err := runWayBack(t, st, block); err != nil {
			t.Fatalf("way back run %d: %v", run, err)
		}
		if got, want := rowsAsText(t, st, starts), []string{
			`legion-LEGION-209-implementer {}`,
			`legion-LEGION-209-tester {}`,
		}; !reflect.DeepEqual(got, want) {
			t.Fatalf("after way back run %d the start work is %q, want %q", run, got, want)
		}
		if got := timesRecorded(t, st, startPluginContractFloorVersion); got != 0 {
			t.Fatalf("the version rows of the migration after way back run %d = %d, want none", run, got)
		}
	}

	if applied := migrateThrough(t, st, startPluginContractFloorVersion); applied != 1 {
		t.Fatalf("the roll forward applied %d migrations, want one: this one, the one version row the way back deleted", applied)
	}
	c, found, err := st.ReadClaim(ctx, floored.Token)
	if err != nil || !found || c.Start.MinPluginContract != 0 {
		t.Fatalf("after the roll forward the store reads %s with start floor %d (found %t, error %v), want 0", floored.Token, c.Start.MinPluginContract, found, err)
	}
}
