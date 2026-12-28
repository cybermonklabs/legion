package store_test

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
)

func TestProjectStandingKeepsTheLaterAnswer(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	const ada, bob = "ada@example.com", "bob@example.com"
	if got, found, err := st.KeptProjectStanding(ctx, ada, "PRIV"); err != nil || found || got != (store.ProjectStanding{}) {
		t.Fatalf("KeptProjectStanding(ada, PRIV) with nothing kept = %+v, %t, %v; want not found", got, found, err)
	}
	t1 := time.Date(2026, 11, 22, 0, 0, 1, 0, time.UTC)
	t2, t3, t4 := t1.Add(time.Second), t1.Add(2*time.Second), t1.Add(3*time.Second)
	type read struct {
		person, visibility string
		visible            bool
		at                 time.Time
	}
	for _, step := range []struct {
		person, visibility string
		visible            bool
		asked              time.Time
		want               []read
		write              string
	}{
		{ada, "private", false, t2, []read{{ada, "private", false, t2}}, "ada off PRIV's list as of t2"},
		{ada, "private", true, t1, []read{{ada, "private", false, t2}}, "ada on PRIV's list as of t1, older than the row's"},
		{bob, "private", true, t2, []read{{ada, "private", false, t2}, {bob, "private", true, t2}}, "bob on PRIV's list as of t2"},
		{bob, "", false, t3, []read{{ada, "", false, t3}, {bob, "", false, t3}}, "no such project as of t3, asked for bob"},
		{ada, "public", true, t4, []read{{ada, "public", true, t4}, {bob, "", false, time.Time{}}}, "PRIV made again public, ada's answer as of t4"},
	} {
		if err := st.KeepProjectStanding(ctx, step.person, "PRIV", store.ProjectStanding{Visibility: step.visibility, Visible: step.visible, AskedAt: step.asked}); err != nil {
			t.Fatalf("KeepProjectStanding for %s: %v", step.write, err)
		}
		for _, want := range step.want {
			got, found, err := st.KeptProjectStanding(ctx, want.person, "PRIV")
			vis, visible, at := got.Visibility, got.Visible, got.AskedAt
			if want.at.IsZero() {
				if err != nil || found {
					t.Fatalf("KeptProjectStanding(%s, PRIV) after %s = %q visible %t as of %v (found %t, %v); want nothing kept",
						want.person, step.write, vis, visible, at, found, err)
				}
				continue
			}
			if err != nil || !found || vis != want.visibility || visible != want.visible || !at.Equal(want.at) {
				t.Fatalf("KeptProjectStanding(%s, PRIV) after %s = %q visible %t as of %v (found %t, %v); want %q visible %t as of %v",
					want.person, step.write, vis, visible, at, found, err, want.visibility, want.visible, want.at)
			}
		}
	}
}

func TestProjectStandingNoSuchProjectEndsAtAnAnswerThatItExists(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	const ada, bob, carol, dave = "ada@example.com", "bob@example.com", "carol@example.com", "dave@example.com"
	t0 := time.Date(2026, 11, 22, 0, 0, 1, 0, time.UTC)
	t1, t2, t3 := t0.Add(time.Second), t0.Add(2*time.Second), t0.Add(3*time.Second)
	type read struct {
		person, visibility string
		visible            bool
		at                 time.Time
	}
	for _, step := range []struct {
		person, visibility string
		visible            bool
		asked              time.Time
		want               []read
		write              string
	}{
		{dave, "private", true, t0, []read{{dave, "private", true, t0}}, "dave on an earlier ACME's list as of t0"},
		{bob, "", false, t1, []read{{carol, "", false, t1}, {dave, "", false, t1}}, "no such project as of t1, asked for bob"},
		{ada, "private", true, t2, []read{{ada, "private", true, t2}, {carol, "", false, time.Time{}}, {dave, "", false, time.Time{}},
			{bob, "", false, time.Time{}}, {"", "", false, time.Time{}}}, "ACME made private, ada on its list as of t2"},
		{carol, "", false, t3, []read{{ada, "", false, t3}, {carol, "", false, t3}, {dave, "", false, t3}}, "no such project again as of t3, asked for carol"},
	} {
		if err := st.KeepProjectStanding(ctx, step.person, "ACME", store.ProjectStanding{Visibility: step.visibility, Visible: step.visible, AskedAt: step.asked}); err != nil {
			t.Fatalf("KeepProjectStanding for %s: %v", step.write, err)
		}
		for _, want := range step.want {
			got, found, err := st.KeptProjectStanding(ctx, want.person, "ACME")
			vis, visible, at := got.Visibility, got.Visible, got.AskedAt
			if want.at.IsZero() {
				if err != nil || found {
					t.Fatalf("KeptProjectStanding(%q, ACME) after %s = %q visible %t as of %v (found %t, %v); want nothing kept",
						want.person, step.write, vis, visible, at, found, err)
				}
				continue
			}
			if err != nil || !found || vis != want.visibility || visible != want.visible || !at.Equal(want.at) {
				t.Fatalf("KeptProjectStanding(%q, ACME) after %s = %q visible %t as of %v (found %t, %v); want %q visible %t as of %v",
					want.person, step.write, vis, visible, at, found, err, want.visibility, want.visible, want.at)
			}
		}
	}
}

func TestProjectStandingKeepsANoPersonAnswerForNoPersonAlone(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	asked := time.Date(2026, 11, 22, 0, 0, 1, 0, time.UTC)
	if err := st.KeepProjectStanding(ctx, "", "PUB", store.ProjectStanding{Visibility: "public", Visible: true, AskedAt: asked}); err != nil {
		t.Fatal(err)
	}
	if got, found, err := st.KeptProjectStanding(ctx, "", "PUB"); err != nil || !found || got.Visibility != "public" || !got.Visible || !got.AskedAt.Equal(asked) {
		t.Fatalf("KeptProjectStanding(no person, PUB) = %+v (found %t, %v); want public and visible as of %v", got, found, err, asked)
	}
	if got, found, err := st.KeptProjectStanding(ctx, "carol@example.com", "PUB"); err != nil || found {
		t.Fatalf("KeptProjectStanding(carol, PUB) after the no-person answer = %+v (found %t, %v); want nothing kept", got, found, err)
	}
}

func TestProjectStandingPublicEndsAtAnAnswerThatItIsPrivate(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	const ada, bob, carol, dave = "ada@example.com", "bob@example.com", "carol@example.com", "dave@example.com"
	t0 := time.Date(2026, 11, 22, 0, 0, 1, 0, time.UTC)
	t1, t2, t3, t4 := t0.Add(time.Second), t0.Add(2*time.Second), t0.Add(3*time.Second), t0.Add(4*time.Second)
	type read struct {
		person, visibility string
		visible            bool
		at                 time.Time
	}
	for _, step := range []struct {
		person, visibility string
		visible            bool
		asked              time.Time
		want               []read
		write              string
	}{
		{bob, "public", true, t1, []read{{bob, "public", true, t1}}, "bob answered PUBP public as of t1"},
		{dave, "private", true, t0, []read{{bob, "public", true, t1}, {dave, "private", true, t0}}, "dave's private answer as of t0, older, written after"},
		{ada, "private", true, t2, []read{{bob, "", false, time.Time{}}, {ada, "private", true, t2}, {"", "", false, time.Time{}}},
			"PUBP made private, ada on its list as of t2"},
		{carol, "public", true, t3, []read{{bob, "", false, time.Time{}}, {carol, "public", true, t3}, {ada, "private", true, t2}},
			"PUBP made public again, carol's answer as of t3"},
		{"", "private", false, t4, []read{{carol, "", false, time.Time{}}, {ada, "private", true, t2}, {"", "private", false, t4}},
			"PUBP made private again, the no-person answer as of t4"},
	} {
		if err := st.KeepProjectStanding(ctx, step.person, "PUBP", store.ProjectStanding{Visibility: step.visibility, Visible: step.visible, AskedAt: step.asked}); err != nil {
			t.Fatalf("KeepProjectStanding for %s: %v", step.write, err)
		}
		for _, want := range step.want {
			got, found, err := st.KeptProjectStanding(ctx, want.person, "PUBP")
			vis, visible, at := got.Visibility, got.Visible, got.AskedAt
			if want.at.IsZero() {
				if err != nil || found {
					t.Fatalf("KeptProjectStanding(%q, PUBP) after %s = %q visible %t as of %v (found %t, %v); want nothing kept",
						want.person, step.write, vis, visible, at, found, err)
				}
				continue
			}
			if err != nil || !found || vis != want.visibility || visible != want.visible || !at.Equal(want.at) {
				t.Fatalf("KeptProjectStanding(%q, PUBP) after %s = %q visible %t as of %v (found %t, %v); want %q visible %t as of %v",
					want.person, step.write, vis, visible, at, found, err, want.visibility, want.visible, want.at)
			}
		}
	}
}

func TestANoSuchProjectAnswerDeletesEveryEarlierAnswerOfItsProject(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	const ada, bob, carol = "ada@example.com", "bob@example.com", "carol@example.com"
	t1 := time.Date(2026, 11, 22, 0, 0, 1, 0, time.UTC)
	t2, t3, t4 := t1.Add(time.Second), t1.Add(2*time.Second), t1.Add(3*time.Second)
	for _, step := range []struct {
		person, visibility string
		visible            bool
		asked              time.Time
	}{
		{ada, "private", true, t1},
		{bob, "private", true, t1},
		{carol, "private", true, t3},
		{bob, "", false, t2},
	} {
		if err := st.KeepProjectStanding(ctx, step.person, "PRIV", store.ProjectStanding{Visibility: step.visibility, Visible: step.visible, AskedAt: step.asked}); err != nil {
			t.Fatalf("KeepProjectStanding(%q, PRIV, %q) as of %v: %v", step.person, step.visibility, step.asked, err)
		}
	}
	var people []string
	rows, err := st.Pool.Query(ctx, `select person from project_standing where project = 'PRIV' order by person`)
	if err != nil {
		t.Fatal(err)
	}
	if people, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(people, []string{"", carol}) {
		t.Errorf("PRIV's rows after the no-project answer as of t2 are for %q; want the no-project answer (\"\") and carol's, asked after it", people)
	}
	if err := st.KeepProjectStanding(ctx, "", "PRIV", store.ProjectStanding{Visibility: "private", AskedAt: t4}); err != nil {
		t.Fatal(err)
	}
	if got, found, err := st.KeptProjectStanding(ctx, ada, "PRIV"); err != nil || found {
		t.Fatalf("KeptProjectStanding(ada, PRIV) after PRIV was deleted and made again = %+v (found %t, %v); want nothing kept", got, found, err)
	}
	if got, found, err := st.KeptProjectStanding(ctx, carol, "PRIV"); err != nil || !found || !sameStanding(got, store.ProjectStanding{Visibility: "private", Visible: true, AskedAt: t3}) {
		t.Fatalf("KeptProjectStanding(carol, PRIV) = %+v (found %t, %v); want her own answer, private and visible as of %v", got, found, err, t3)
	}
}

func TestTheBrokerKeepsAtMostMaxKeptMissingProjectsNoSuchProjectAnswers(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	const ada, carol = "ada@example.com", "carol@example.com"
	t0 := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
	if _, err := st.Pool.Exec(ctx, `insert into project_standing (person, project, visibility, visible, asked_at)
		select '', 'K' || i, null, false, $1::timestamptz + make_interval(secs => i) from generate_series(1, $2::int) i
		union all select '', 'HIDES', null, false, $1::timestamptz
		union all select $3, 'HIDES', 'private', true, $1::timestamptz - interval '1 second'`,
		t0, store.MaxKeptMissingProjects, ada); err != nil {
		t.Fatal(err)
	}
	newest := t0.Add(time.Duration(store.MaxKeptMissingProjects+1) * time.Second)
	if err := st.KeepProjectStanding(ctx, carol, "NEWEST", store.ProjectStanding{AskedAt: newest}); err != nil {
		t.Fatal(err)
	}
	var kept int
	if err := st.Pool.QueryRow(ctx, `select count(*) from project_standing where person = '' and visibility is null`).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if kept != store.MaxKeptMissingProjects+1 {
		t.Errorf("%d no-project answers kept; want %d, the cap and HIDES", kept, store.MaxKeptMissingProjects+1)
	}
	if got, found, err := st.KeptProjectStanding(ctx, carol, "K1"); err != nil || found {
		t.Errorf("KeptProjectStanding(carol, K1), the oldest past the cap, = %+v (found %t, %v); want nothing kept", got, found, err)
	}
	for project, asked := range map[string]time.Time{"K2": t0.Add(2 * time.Second), "NEWEST": newest} {
		if got, found, err := st.KeptProjectStanding(ctx, carol, project); err != nil || !found || !sameStanding(got, store.ProjectStanding{AskedAt: asked}) {
			t.Errorf("KeptProjectStanding(carol, %s) = %+v (found %t, %v); want no project as of %v", project, got, found, err, asked)
		}
	}
	if got, found, err := st.KeptProjectStanding(ctx, ada, "HIDES"); err != nil || !found || !sameStanding(got, store.ProjectStanding{AskedAt: t0}) {
		t.Errorf("KeptProjectStanding(ada, HIDES) = %+v (found %t, %v); want no project as of %v, which hides her earlier answer", got, found, err, t0)
	}
}

func sameStanding(got, want store.ProjectStanding) bool {
	return got.Visibility == want.Visibility && got.Visible == want.Visible && got.AskedAt.Equal(want.AskedAt)
}
