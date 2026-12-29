package store

import (
	"context"
	"testing"
	"time"
)

func TestAClaimedMachineLoginRevocationIsSendableWithinItsWindow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	revocations := NewMachineLoginRevocations(database.Pool)
	record := func(email string) { recordedMachineLoginRevocation(t, database, email) }
	const email = "erin@other.example"
	before := databaseNow(t, database.Pool)
	record(email)
	claimed, err := revocations.Claim(ctx, time.Minute, 1)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("Claim = %+v, %v; want erin's one revocation", claimed, err)
	}
	var recordedAt time.Time
	if err := database.Pool.QueryRow(ctx, `select recorded_at from machine_login_revocations where email = $1`, email).Scan(&recordedAt); err != nil {
		t.Fatal(err)
	}
	if !claimed[0].RecordedAt.Equal(recordedAt) || claimed[0].RecordedAt.Before(before) {
		t.Fatalf("the claim's RecordedAt = %s, want the row's recorded_at %s, after %s", claimed[0].RecordedAt, recordedAt, before)
	}
	const other = "frank@other.example"
	record(other)
	others, err := revocations.Claim(ctx, time.Minute, 1)
	if err != nil || len(others) != 1 || others[0].Email != other {
		t.Fatalf("Claim = %+v, %v; want frank's one revocation", others, err)
	}
	judgedAroundTheCall(t, database.Pool, "Sendable on the database's clock", func(span time.Duration) time.Time {
		return claimEndingAfter(t, database, other, 25*time.Second, span)
	}, func() string {
		sendable, err := revocations.Sendable(ctx, others[0], 25*time.Second)
		if err != nil {
			t.Fatalf("Sendable: %v", err)
		}
		if sendable {
			return "sendable"
		}
		return "not sendable"
	}, "sendable", "not sendable")

	if _, err := database.Pool.Exec(ctx, `update machine_login_revocations set tried_at = tried_at - interval '26 seconds' where email = $1`, email); err != nil {
		t.Fatal(err)
	}
	if sendable, err := revocations.Sendable(ctx, claimed[0], 25*time.Second); err != nil || sendable {
		t.Errorf("Sendable with the claim 26 s old and a 25 s window = %t, %v; want not sendable", sendable, err)
	}

	aged := claimed[0].ClaimedAt.Add(-26 * time.Second)
	inside, past := aged.Add(24*time.Second), aged.Add(26*time.Second)
	revocations.judgeAt = &inside
	if sendable, err := revocations.Sendable(ctx, claimed[0], 25*time.Second); err != nil || !sendable {
		t.Fatalf("Sendable at the instant the claim is 24 s old, with a 25 s window = %t, %v; want sendable", sendable, err)
	}
	revocations.judgeAt = &past
	if sendable, err := revocations.Sendable(ctx, claimed[0], 25*time.Second); err != nil || sendable {
		t.Errorf("Sendable at the instant the claim is 26 s old, with a 25 s window = %t, %v; want not sendable", sendable, err)
	}

	revocations.judgeAt = &inside
	record(email)
	if sendable, err := revocations.Sendable(ctx, claimed[0], 25*time.Second); err != nil || sendable {
		t.Errorf("Sendable under the claim's generation after a removal recorded it again = %t, %v; want not sendable", sendable, err)
	}
}
