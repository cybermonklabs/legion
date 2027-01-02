package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/accesscount"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

func TestMemberKindKeepsTheLaterAnswer(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	const ada = "ada@example.com"
	if member, found, err := st.KeptMemberKind(ctx, ada); err != nil || found || member != (store.MemberKind{}) {
		t.Fatalf("KeptMemberKind(ada) with nothing kept = %+v, %t, %v; want not found", member, found, err)
	}
	t1 := time.Date(2026, 11, 22, 0, 0, 1, 0, time.UTC)
	t2, t3, t4, t5 := t1.Add(time.Second), t1.Add(2*time.Second), t1.Add(3*time.Second), t1.Add(4*time.Second)
	for _, step := range []struct {
		kind     string
		asOf     time.Time
		wantKind string
		wantAsOf time.Time
		write    string
	}{
		{"full", t1, "full", t1, "a full answer as of t1"},
		{"restricted", t2, "restricted", t2, "a restricted answer as of t2"},
		{"full", t1, "restricted", t2, "the full answer as of t1 again, older than the row's"},
		{"", t3, "restricted", t3, "an answer as of t3 naming no kind"},
		{"full", t4, "full", t4, "a full answer as of t4"},
		{"guest-of-honour", t5, "guest-of-honour", t5, "an answer as of t5 naming a kind this broker does not know"},
	} {
		if err := st.KeepMemberKind(ctx, ada, step.kind, step.asOf, 0); err != nil {
			t.Fatalf("KeepMemberKind for %s: %v", step.write, err)
		}
		member, found, err := st.KeptMemberKind(ctx, ada)
		if err != nil || !found || member.Kind != step.wantKind || !member.AsOf.Equal(step.wantAsOf) {
			t.Fatalf("KeptMemberKind(ada) after %s = %+v (found %t, %v); want kind %q as of %v", step.write, member, found, err, step.wantKind, step.wantAsOf)
		}
	}
	for _, spelled := range []string{"Ada@example.com", " ada@example.com", "ada@example.com ", ""} {
		if err := st.KeepMemberKind(ctx, spelled, "full", t5, 0); !isCheckViolation(err) {
			t.Errorf("KeepMemberKind(%q) = %v, want the table's check to refuse a login not spelled canonically", spelled, err)
		}
	}
}

func TestMemberKindCanBeKeptWithoutWritingPersonStanding(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	const ada = "ada@example.com"
	asOf := time.Date(2026, 11, 22, 0, 0, 1, 0, time.UTC)
	refuseStandingWrites(t, st)
	if err := st.KeepMemberKind(ctx, ada, "full", asOf, 0); err != nil {
		t.Fatalf("KeepMemberKind while person_standing refuses writes: %v", err)
	}
	if member, found, err := st.KeptMemberKind(ctx, ada); err != nil || !found || member.Kind != "full" || !member.AsOf.Equal(asOf) {
		t.Fatalf("KeptMemberKind(ada) = %+v (found %t, %v), want full as of %v", member, found, err, asOf)
	}
}

func refuseStandingWrites(t *testing.T, st *store.Store) {
	t.Helper()
	for _, statement := range []string{
		`create function refuse_person_standing_writes() returns trigger language plpgsql as $$
			begin raise exception 'this test refuses every write to person_standing'; end $$`,
		`create trigger person_standing_refused before insert or update on person_standing
			for each row execute function refuse_person_standing_writes()`,
	} {
		if _, err := st.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

func TestALateFullIsNotKept(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	const ada = "ada@example.com"
	names := []accesscount.Name{accesscount.Person(ada)}
	count := func() int64 {
		t.Helper()
		counts, err := st.AccessCounts(ctx, names)
		if err != nil {
			t.Fatalf("AccessCounts(ada): %v", err)
		}
		return counts[names[0]]
	}
	asked := count()
	limited := time.Date(2026, 11, 16, 0, 0, 1, 0, time.UTC)
	if err := oauthstore.New(st.Pool).EndLost(ctx, []wire.AccessLoss{{ID: uuid.NewString(), Person: ada, Limited: true, RecordedAt: limited}}); err != nil {
		t.Fatalf("EndLost of the note that ada is limited: %v", err)
	}
	kind := func(want, after string) {
		t.Helper()
		if member, found, err := st.KeptMemberKind(ctx, ada); err != nil || !found || member.Kind != want {
			t.Fatalf("KeptMemberKind(ada) after %s = %+v, %t, %v; want %s", after, member, found, err, want)
		}
	}
	kind("restricted", "the note")

	if err := st.KeepMemberKind(ctx, ada, "full", limited.Add(time.Second), asked); !errors.Is(err, accesscount.ErrMoved) {
		t.Fatalf("KeepMemberKind of a full that was asked for before the note = %v, want ErrMoved", err)
	}
	kind("restricted", "a later full that was asked for before the note")
	if err := st.KeepMemberKind(ctx, ada, "full", limited.Add(2*time.Second), count()); err != nil {
		t.Fatalf("KeepMemberKind of a full that was asked for after the note: %v", err)
	}
	kind("full", "a full that was asked for after the note")
}
