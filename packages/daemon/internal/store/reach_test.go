package store

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func reopened(t *testing.T, st *Store) *Store {
	t.Helper()
	second, err := Open(context.Background(), st.Pool().Config().ConnString())
	if err != nil {
		t.Fatalf("open the same database again: %v", err)
	}
	t.Cleanup(second.Close)
	return second
}

func TestTheReachRecordSurvivesARestartAndNoClaimWriteCarriesIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	want := supervise.Reach{Session: "ses_implementer", FirstReady: at(1), Since: at(2), LastSeen: at(3),
		RefusedAt: at(4), SuspensionHeldAt: at(5), RelaunchedAt: at(6), Relaunched: true}
	if known, err := st.PutClaimReach(ctx, c.Token, want); err != nil || !known {
		t.Fatalf("PutClaimReach = %t, %v", known, err)
	}
	c.Generation++
	c.BootTokenHash = supervise.HashBootToken("next launch")
	c.Reach = supervise.Reach{}
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	second := reopened(t, st)
	read, found, err := second.ReadClaim(ctx, c.Token)
	if err != nil || !found || read.Reach != want {
		t.Fatalf("claim after restart = %+v, found %t, %v; want reach %+v", read.Reach, found, err, want)
	}
	if reach, err := second.ClaimReach(ctx, c.Token); err != nil || reach != want {
		t.Fatalf("fresh reach = %+v, %v; want %+v", reach, err, want)
	}
	if known, err := st.PutClaimReach(ctx, "legion-LEGION-999-implementer", want); err != nil || known {
		t.Fatalf("unknown claim write = %t, %v", known, err)
	}
	if reach, err := second.ClaimReach(ctx, "legion-LEGION-999-implementer"); err != nil || reach != (supervise.Reach{}) {
		t.Fatalf("unknown claim read = %+v, %v", reach, err)
	}
}

func TestAClaimNothingHasBeenReadOfCarriesNoReach(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	if err := st.PutClaim(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	got := onlyClaim(t, st)
	if got.Reach != (supervise.Reach{}) || got.Reach.Unreachable() {
		t.Fatalf("new claim reach = %+v", got.Reach)
	}
}

func TestAClaimsLastRelaunchIsWrittenWithItsLaunchAndNoLaterWriteMovesItBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	c.Generation++
	c.LastRelaunch = at(20)
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	kept := supervise.Reach{Session: c.Session, Since: at(1), Relaunched: true, RelaunchedAt: at(20)}
	if known, err := st.PutClaimReach(ctx, c.Token, kept); err != nil || !known {
		t.Fatalf("PutClaimReach = %t, %v", known, err)
	}
	for _, earlier := range []time.Time{{}, at(19)} {
		c.LastRelaunch = earlier
		if err := st.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	got := onlyClaim(t, reopened(t, st))
	if !got.LastRelaunch.Equal(at(20)) || got.Reach != kept {
		t.Fatalf("reloaded relaunch %v, reach %+v; want %v, %+v", got.LastRelaunch, got.Reach, at(20), kept)
	}
}

func TestTheRelaunchGenerationGoesWithItsRelaunch(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	for _, row := range []struct {
		at             time.Time
		generation     uint64
		wantAt         time.Time
		wantGeneration uint64
	}{
		{at(10), 0, at(10), 0},
		{at(10), 4, at(10), 4},
		{time.Time{}, 0, at(10), 4},
		{at(9), 9, at(10), 4},
		{at(30), 0, at(30), 0},
	} {
		c.LastRelaunch, c.LastRelaunchGeneration = row.at, row.generation
		if err := st.PutClaim(context.Background(), c); err != nil {
			t.Fatal(err)
		}
		got := onlyClaim(t, reopened(t, st))
		if !got.LastRelaunch.Equal(row.wantAt) || got.LastRelaunchGeneration != row.wantGeneration {
			t.Fatalf("relaunch = %v at %d; want %v at %d", got.LastRelaunch, got.LastRelaunchGeneration, row.wantAt, row.wantGeneration)
		}
	}
}

func TestEndingAReachEpisodeRetainsItsSessionAndAllowance(t *testing.T) {
	t.Parallel()
	r := supervise.Reach{Session: "ses_implementer", FirstReady: at(1), Since: at(2), LastSeen: at(3),
		RefusedAt: at(4), SuspensionHeldAt: at(5), Relaunched: true, RelaunchedAt: at(6)}
	if !r.Unreachable() {
		t.Fatal("episode with a count origin is not marked")
	}
	ended := r.EndEpisode()
	want := supervise.Reach{Session: "ses_implementer", FirstReady: at(1), RelaunchedAt: at(6)}
	if ended != want || ended.Unreachable() {
		t.Fatalf("ended episode = %+v, want %+v without a mark", ended, want)
	}
}
