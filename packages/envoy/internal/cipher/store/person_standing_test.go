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

var (
	answerHeld    = new(true)
	answerNotHeld = new(false)
)

func TestPersonStandingKeepsTheLaterAnswerOfACanonicalLogin(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	const ada = "ada@example.com"
	if standing, found, err := st.PersonStanding(ctx, ada); err != nil || found || standing != (store.Standing{}) {
		t.Fatalf("PersonStanding(ada) with nothing kept = %+v, %t, %v; want not found", standing, found, err)
	}
	t1 := time.Date(2026, 11, 16, 0, 0, 1, 0, time.UTC)
	t2, t3 := t1.Add(time.Second), t1.Add(2*time.Second)
	read := func(wantHeld bool, wantAt time.Time, after string) {
		t.Helper()
		standing, found, err := st.PersonStanding(ctx, ada)
		if err != nil || !found || standing.Held != wantHeld || !standing.AsOf.Equal(wantAt) {
			t.Fatalf("PersonStanding(ada) after %s = %+v, %t, %v; want held %t as of %v", after, standing, found, err, wantHeld, wantAt)
		}
	}
	for _, write := range []struct {
		held *bool
		asOf time.Time
	}{{answerHeld, t2}, {answerNotHeld, t1}} {
		if _, err := st.KeepPersonAnswer(ctx, ada, "full", write.asOf, write.held, write.asOf, nil, 0); err != nil {
			t.Fatalf("KeepPersonAnswer(ada, %t, %v): %v", *write.held, write.asOf, err)
		}
	}
	read(true, t2, "a held answer as of t2, then a not-held one as of t1")
	if _, err := st.KeepPersonAnswer(ctx, ada, "full", t3, answerNotHeld, t3, nil, 0); err != nil {
		t.Fatal(err)
	}
	read(false, t3, "a not-held answer as of t3")
	for _, spelled := range []string{"Ada@example.com", " ada@example.com", "ada@example.com ", ""} {
		if _, err := st.KeepPersonAnswer(ctx, spelled, "full", t3, answerHeld, t3, nil, 0); !isCheckViolation(err) {
			t.Errorf("KeepPersonAnswer(%q) = %v, want the tables' checks to refuse a login not spelled canonically", spelled, err)
		}
	}
}

func TestPersonStandingKeepsTheDeadlineWithItsAnswer(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	const ada = "ada@example.com"
	t1 := time.Date(2026, 11, 16, 0, 0, 1, 0, time.UTC)
	t2, t3, t4 := t1.Add(time.Second), t1.Add(2*time.Second), t1.Add(3*time.Second)
	deadline := func(at time.Time) *time.Time { until := at.Add(24 * time.Hour); return &until }
	for _, step := range []struct {
		held      *bool
		asOf      time.Time
		until     *time.Time
		wantHeld  bool
		wantAsOf  time.Time
		wantUntil *time.Time
		write     string
	}{
		{answerNotHeld, t1, deadline(t1), false, t1, deadline(t1), "a not-held answer as of t1 with its deadline"},
		{answerHeld, t2, nil, true, t2, nil, "a held answer as of t2, which names no deadline"},
		{answerNotHeld, t1, deadline(t1), true, t2, nil, "the not-held answer as of t1 again, older than the row's"},
		{answerNotHeld, t3, deadline(t3), false, t3, deadline(t3), "a not-held answer as of t3 with its deadline"},
		{answerNotHeld, t4, nil, false, t4, nil, "a not-held answer as of t4 naming no deadline"},
	} {
		if _, err := st.KeepPersonAnswer(ctx, ada, "full", step.asOf, step.held, step.asOf, step.until, 0); err != nil {
			t.Fatalf("KeepPersonAnswer for %s: %v", step.write, err)
		}
		standing, found, err := st.PersonStanding(ctx, ada)
		held, at, until := standing.Held, standing.AsOf, standing.NotHeldUntil
		if err != nil || !found || held != step.wantHeld || !at.Equal(step.wantAsOf) || (until == nil) != (step.wantUntil == nil) ||
			(until != nil && !until.Equal(*step.wantUntil)) {
			t.Fatalf("PersonStanding(ada) after %s = held %t as of %v until %v (found %t, %v); want held %t as of %v until %v",
				step.write, held, at, until, found, err, step.wantHeld, step.wantAsOf, step.wantUntil)
		}
	}
}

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
		held     *bool
		asOf     time.Time
		wantKind string
		wantAsOf time.Time
		write    string
	}{
		{"full", answerNotHeld, t1, "full", t1, "a full answer as of t1"},
		{"restricted", nil, t2, "restricted", t2, "a restricted answer as of t2 whose held Dispatch left out"},
		{"full", answerNotHeld, t1, "restricted", t2, "the full answer as of t1 again, older than the row's"},
		{"", answerNotHeld, t3, "restricted", t3, "an answer as of t3 naming no kind"},
		{"full", answerHeld, t4, "full", t4, "a full answer as of t4"},
		{"guest-of-honour", answerNotHeld, t5, "guest-of-honour", t5, "an answer as of t5 naming a kind this broker does not know"},
	} {
		if _, err := st.KeepPersonAnswer(ctx, ada, step.kind, step.asOf, step.held, step.asOf, nil, 0); err != nil {
			t.Fatalf("KeepPersonAnswer for %s: %v", step.write, err)
		}
		member, found, err := st.KeptMemberKind(ctx, ada)
		if err != nil || !found || member.Kind != step.wantKind || !member.AsOf.Equal(step.wantAsOf) {
			t.Fatalf("KeptMemberKind(ada) after %s = %+v (found %t, %v); want kind %q as of %v", step.write, member, found, err, step.wantKind, step.wantAsOf)
		}
	}
	for _, spelled := range []string{"Ada@example.com", " ada@example.com", "ada@example.com ", ""} {
		if _, err := st.KeepPersonAnswer(ctx, spelled, "full", t5, nil, time.Time{}, nil, 0); !isCheckViolation(err) {
			t.Errorf("KeepPersonAnswer(%q) of its kind alone = %v, want the table's check to refuse a login not spelled canonically", spelled, err)
		}
	}
}

func TestKeepPersonAnswerWritesBothRowsOrNeither(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	const ada = "ada@example.com"
	t1 := time.Date(2026, 11, 22, 0, 0, 1, 0, time.UTC)
	t2, t3 := t1.Add(time.Second), t1.Add(2*time.Second)
	rows := func(wantKind string, wantKindAsOf time.Time, wantHeld bool, wantHeldAsOf time.Time, after string) {
		t.Helper()
		member, kindFound, kindErr := st.KeptMemberKind(ctx, ada)
		standing, heldFound, heldErr := st.PersonStanding(ctx, ada)
		if kindErr != nil || heldErr != nil || !kindFound || !heldFound || member.Kind != wantKind || !member.AsOf.Equal(wantKindAsOf) ||
			standing.Held != wantHeld || !standing.AsOf.Equal(wantHeldAsOf) {
			t.Fatalf("after %s: kind %+v (found %t, %v), standing %+v (found %t, %v); want kind %q as of %v, held %t as of %v",
				after, member, kindFound, kindErr, standing, heldFound, heldErr, wantKind, wantKindAsOf, wantHeld, wantHeldAsOf)
		}
	}
	if written, err := st.KeepPersonAnswer(ctx, ada, "full", t1, answerNotHeld, t2, nil, 0); err != nil || !written {
		t.Fatalf("first kind write: written %t, %v; want true, nil", written, err)
	}
	rows("full", t1, false, t2, "a full answer with a later hold time")
	if written, err := st.KeepPersonAnswer(ctx, ada, "full", t2, nil, time.Time{}, nil, 0); err != nil || !written {
		t.Fatalf("kind-only write: written %t, %v; want true, nil", written, err)
	}
	rows("full", t2, false, t2, "a full answer whose held Dispatch left out")
	refuseStandingWrites(t, st)
	if written, err := st.KeepPersonAnswer(ctx, ada, "restricted", t3, answerHeld, t3, nil, 0); err == nil || written {
		t.Fatalf("kind write with person_standing refusing writes: written %t, %v; want false and an error", written, err)
	}
	rows("full", t2, false, t2, "a restricted, held answer as of t3 whose hold could not be written")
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
	if err := st.ForgetMemberKind(ctx, ada, asked); !errors.Is(err, accesscount.ErrMoved) {
		t.Fatalf("ForgetMemberKind for an undated answer asked for before the note = %v, want ErrMoved", err)
	}
	kind("restricted", "an undated answer that was asked for before the note")

	if _, err := st.KeepPersonAnswer(ctx, ada, "full", limited.Add(time.Second), answerNotHeld, limited.Add(time.Second), nil, asked); !errors.Is(err, accesscount.ErrMoved) {
		t.Fatalf("KeepPersonAnswer of a full that was asked for before the note = %v, want ErrMoved", err)
	}
	kind("restricted", "a later full that was asked for before the note")
	if standing, found, err := st.PersonStanding(ctx, ada); err != nil || found {
		t.Fatalf("PersonStanding(ada) after a not-held answer asked for before the note = %+v, %t, %v; want nothing kept", standing, found, err)
	}
	if _, err := st.KeepPersonAnswer(ctx, ada, "full", limited.Add(2*time.Second), answerHeld, limited.Add(2*time.Second), nil, asked); !errors.Is(err, accesscount.ErrMoved) {
		t.Fatalf("KeepPersonAnswer of a held full that was asked for before the note = %v, want ErrMoved", err)
	}
	kind("restricted", "a held full that was asked for before the note")
	if standing, found, err := st.PersonStanding(ctx, ada); err != nil || !found || !standing.Held {
		t.Fatalf("PersonStanding(ada) after a held answer asked for before the note = %+v, %t, %v; want it kept, since it refuses", standing, found, err)
	}
	if _, err := st.KeepPersonAnswer(ctx, ada, "full", limited.Add(3*time.Second), answerNotHeld, limited.Add(3*time.Second), nil, count()); err != nil {
		t.Fatalf("KeepPersonAnswer of a full that was asked for after the note: %v", err)
	}
	kind("full", "a full that was asked for after the note")
}
