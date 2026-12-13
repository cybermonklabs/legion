package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func storedSentAt(t *testing.T, st *Store, token claim.Token) time.Time {
	t.Helper()
	var sent *time.Time
	if err := st.Pool().QueryRow(context.Background(), `select activity_sent_at from claims where token = $1`, string(token)).Scan(&sent); err != nil {
		t.Fatal(err)
	}
	return orZero(sent)
}

func TestAnActivityReportNeverOverwritesANewerOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	due := at(20)
	newest := claim.SessionActivity{At: at(10), BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}}, Phase: claim.PhaseActivity{NextReminderAt: &due}}
	if known, err := st.PutClaimActivity(ctx, c.Token, c.Generation, newest, at(10)); err != nil || !known {
		t.Fatalf("newest = %t, %v", known, err)
	}
	if known, err := st.PutClaimActivity(ctx, c.Token, c.Generation, claim.SessionActivity{At: at(9)}, at(10).Add(time.Second)); err != nil || !known {
		t.Fatalf("stale = %t, %v", known, err)
	}
	_, background, kinds, reminder := storedActivity(t, st, c.Token)
	if sent := storedSentAt(t, st, c.Token); !sent.Equal(at(10)) || !background || kinds != "async-job" || !reminder.Equal(due) {
		t.Fatalf("stale replaced report: sent %s, background %t, kinds %q, reminder %s", sent, background, kinds, reminder)
	}
	for _, sent := range []time.Time{at(10), at(11)} {
		if known, err := st.PutClaimActivity(ctx, c.Token, c.Generation, claim.SessionActivity{At: sent}, sent); err != nil || !known {
			t.Fatalf("quiet = %t, %v", known, err)
		}
		_, background, kinds, reminder = storedActivity(t, st, c.Token)
		if got := storedSentAt(t, st, c.Token); !got.Equal(sent) || background || kinds != "" || !reminder.IsZero() {
			t.Fatalf("quiet report = %s, %t, %q, %s", got, background, kinds, reminder)
		}
	}
}

func TestAnActivityReportDatedAheadOfTheDaemonIsBoundedToItsReceipt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	c := tmuxClaim("legion-LEGION-210-implementer")
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	received := at(30)
	ahead := claim.SessionActivity{At: received.Add(2 * time.Hour), BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}}}
	if known, err := st.PutClaimActivity(ctx, c.Token, c.Generation, ahead, received); err != nil || !known {
		t.Fatalf("ahead = %t, %v", known, err)
	}
	got, _, _, _ := storedActivity(t, st, c.Token)
	if sent := storedSentAt(t, st, c.Token); !got.Equal(received) || !sent.Equal(received) {
		t.Fatalf("received %s, sent %s; want %s", got, sent, received)
	}
	honest := received.Add(time.Minute)
	if known, err := st.PutClaimActivity(ctx, c.Token, c.Generation, claim.SessionActivity{At: honest}, honest); err != nil || !known {
		t.Fatalf("honest = %t, %v", known, err)
	}
	if _, background, kinds, _ := storedActivity(t, st, c.Token); background || kinds != "" {
		t.Fatalf("honest report left %t, %q", background, kinds)
	}
}

func TestAReportFromASessionClockBehindTheDaemonStillHoldsTheTurnReportGuard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	c := tmuxClaim("legion-LEGION-211-implementer")
	c.State, c.LastTurnEnd, c.LastTurnStart = supervise.StateWorking, at(1), at(29)
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	received := at(30)
	if known, err := st.PutClaimActivity(ctx, c.Token, c.Generation, claim.SessionActivity{At: received.Add(-25 * time.Minute)}, received); err != nil || !known {
		t.Fatalf("behind = %t, %v", known, err)
	}
	got := onlyClaim(t, st)
	if !got.ActivityAt.Equal(received) || !got.ActivityAt.After(got.LastTurnStart) {
		t.Fatalf("turn report dated %s, turn began %s; want receipt %s inside the turn", got.ActivityAt, got.LastTurnStart, received)
	}
	if why := supervise.RelaunchGuard(got, time.Time{}, received.Add(time.Minute)); !strings.Contains(why, "still runs that turn") {
		t.Fatalf("the receipt-dated report did not hold the real turn guard: %q", why)
	}
	report, held, err := st.ClaimActivity(ctx, c.Token, c.Generation)
	if err != nil || !held || !report.At.Equal(received) {
		t.Fatalf("fresh report = %+v, %t, %v", report, held, err)
	}
}

func TestAReportAfterALaunchTheEarlierReleaseMadeIsWritten(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	c := tmuxClaim("legion-LEGION-212-implementer")
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if known, err := st.PutClaimActivity(ctx, c.Token, c.Generation, claim.SessionActivity{At: at(20)}, at(20)); err != nil || !known {
		t.Fatalf("before = %t, %v", known, err)
	}
	if _, err := st.Pool().Exec(ctx, `update claims set generation = generation + 1, activity_at = null, activity_background = false, activity_kinds = '', activity_next_reminder_at = null, updated_at = now() where token = $1`, string(c.Token)); err != nil {
		t.Fatal(err)
	}
	first := claim.SessionActivity{At: at(5), BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}}}
	if known, err := st.PutClaimActivity(ctx, c.Token, c.Generation+1, first, at(21)); err != nil || !known {
		t.Fatalf("first = %t, %v", known, err)
	}
	if got, background, kinds, _ := storedActivity(t, st, c.Token); !got.Equal(at(21)) || !background || kinds != "async-job" {
		t.Fatalf("first = %s, %t, %q", got, background, kinds)
	}
}

func TestAnActivityReportOfAnUnknownClaimIsNotRecorded(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	if known, err := st.PutClaimActivity(context.Background(), "legion-LEGION-999-implementer", 1, claim.SessionActivity{At: at(1)}, at(1)); err != nil || known {
		t.Fatalf("unknown = %t, %v", known, err)
	}
}

func TestAnActivityReportAfterTheSessionClockSteppedBackIsWritten(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	c := tmuxClaim("legion-LEGION-213-implementer")
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		sent, received, wantSent time.Time
		running, wantRunning     bool
	}{
		{at(30), at(30), at(30), true, true},
		{at(20), at(30).Add(30 * time.Second), at(20), false, false},
		{at(21), at(31).Add(30 * time.Second), at(21), true, true},
		{at(20).Add(30 * time.Second), at(31).Add(31 * time.Second), at(21), false, true},
	} {
		a := claim.SessionActivity{At: row.sent, BackgroundWork: claim.BackgroundWork{Running: row.running}}
		if known, err := st.PutClaimActivity(ctx, c.Token, c.Generation, a, row.received); err != nil || !known {
			t.Fatalf("report = %t, %v", known, err)
		}
		_, running, _, _ := storedActivity(t, st, c.Token)
		if got := storedSentAt(t, st, c.Token); !got.Equal(row.wantSent) || running != row.wantRunning {
			t.Fatalf("sent %s, running %t; want %s, %t", got, running, row.wantSent, row.wantRunning)
		}
	}
}
