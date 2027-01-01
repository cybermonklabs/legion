package store_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/accesscount"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/wire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
		if err := st.KeepProjectStanding(ctx, step.person, "PRIV", store.ProjectStanding{Visibility: step.visibility, Visible: step.visible, AskedAt: step.asked}, nil); err != nil {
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
		if err := st.KeepProjectStanding(ctx, step.person, "ACME", store.ProjectStanding{Visibility: step.visibility, Visible: step.visible, AskedAt: step.asked}, nil); err != nil {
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
	if err := st.KeepProjectStanding(ctx, "", "PUB", store.ProjectStanding{Visibility: "public", Visible: true, AskedAt: asked}, nil); err != nil {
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
		if err := st.KeepProjectStanding(ctx, step.person, "PUBP", store.ProjectStanding{Visibility: step.visibility, Visible: step.visible, AskedAt: step.asked}, nil); err != nil {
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
		if err := st.KeepProjectStanding(ctx, step.person, "PRIV", store.ProjectStanding{Visibility: step.visibility, Visible: step.visible, AskedAt: step.asked}, nil); err != nil {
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
	if err := st.KeepProjectStanding(ctx, "", "PRIV", store.ProjectStanding{Visibility: "private", AskedAt: t4}, nil); err != nil {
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
	if err := st.KeepProjectStanding(ctx, carol, "NEWEST", store.ProjectStanding{AskedAt: newest}, nil); err != nil {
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

func TestTheCleanUpOfNoSuchProjectAnswersWaitsForNoLock(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	t0 := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
	if _, err := st.Pool.Exec(t.Context(), `insert into project_standing (person, project, visibility, visible, asked_at)
		select '', 'K' || i, null, false, $1::timestamptz + make_interval(secs => i) from generate_series(1, $2::int) i`,
		t0, store.MaxKeptMissingProjects); err != nil {
		t.Fatal(err)
	}
	holder, err := st.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(t.Context()) }()
	if _, err := holder.Exec(t.Context(), `select from project_standing where project = 'K1' for update`); err != nil {
		t.Fatal(err)
	}
	kept := make(chan error, 2)
	for _, project := range []string{"NEWER", "NEWEST"} {
		go func() {
			kept <- st.KeepProjectStanding(t.Context(), "", project, store.ProjectStanding{AskedAt: t0.AddDate(0, 0, 1)}, nil)
		}()
	}
	if waited := testwait.Until(t, "both answers to be kept, or one to wait for the oldest row", func() (bool, bool) {
		waits := len(storetest.LockWaitersBehind(t, st.Pool, holder.Conn().PgConn().PID())) > 0
		return waits, waits || len(kept) == 2
	}); waited {
		t.Error("a new answer waits for the oldest one, which another transaction holds and whose holder can wait for the new one's rows")
	}
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := testwait.Receive(t, "a new answer to be kept", kept); err != nil {
			t.Errorf("keep that there is no such project: %v", err)
		}
	}
	var left []string
	if err := st.Pool.QueryRow(t.Context(), `select array_agg(project order by project) from project_standing where project in ('K1', 'K2', 'K3', 'NEWER', 'NEWEST')`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if want := []string{"K1", "K3", "NEWER", "NEWEST"}; !slices.Equal(left, want) {
		t.Errorf("kept after the clean-up: %v, want %v: each answer past the limit but the one that was held", left, want)
	}
}

func sameStanding(got, want store.ProjectStanding) bool {
	return got.Visibility == want.Visibility && got.Visible == want.Visible && got.AskedAt.Equal(want.AskedAt)
}

// besideALoss tells the broker of losses of PUBP, stops them at the row of stopAt in the kept answers, runs
// keep beside them, and answers how both ended.
func besideALoss(t *testing.T, st *store.Store, losses []wire.AccessLoss, stopAt string, keep func() error) (lost, kept error) {
	t.Helper()
	holder, err := st.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(t.Context()) }()
	if _, err := holder.Exec(t.Context(), `select from project_standing where project = 'PUBP' and person = $1 for update`, stopAt); err != nil {
		t.Fatal(err)
	}
	for i := range losses {
		losses[i].ID, losses[i].Project, losses[i].RecordedAt = uuid.NewString(), "PUBP", time.Now()
	}
	losing, keeping := make(chan error, 1), make(chan error, 1)
	go func() { losing <- oauthstore.New(st.Pool).EndLost(t.Context(), losses) }()
	storetest.AwaitLockWaiters(t, st.Pool, holder, 1)
	go func() { keeping <- keep() }()
	testwait.Until(t, "the answer to wait beside the loss, or to be kept", func() (int, bool) {
		waiting := len(storetest.LockWaitersBehind(t, st.Pool, holder.Conn().PgConn().PID()))
		return waiting, waiting == 2 || len(keeping) > 0
	})
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	return testwait.Receive(t, "the end of the loss", losing), testwait.Receive(t, "the end of the answer's write", keeping)
}

func TestAnAnswerThatHidesNothingWaitsForALossThatIsUnderWay(t *testing.T) {
	t.Parallel()
	const ada, bob = "ada@example.com", "bob@example.com"
	asked := time.Date(2026, 11, 22, 0, 0, 1, 0, time.UTC)
	public := store.ProjectStanding{Visibility: "public", Visible: true, AskedAt: asked}
	for name, late := range map[string]store.ProjectStanding{
		"a yes":           {Visibility: "public", Visible: true, AskedAt: asked.Add(time.Second)},
		"no such project": {AskedAt: asked.Add(time.Second)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t)
			ctx := t.Context()
			if err := st.KeepProjectStanding(ctx, bob, "PUBP", public, nil); err != nil {
				t.Fatal(err)
			}
			counts, err := st.AccessCounts(ctx, accesscount.Question("PUBP", ada))
			if err != nil {
				t.Fatal(err)
			}
			lost, kept := besideALoss(t, st, []wire.AccessLoss{{}}, bob, func() error { return st.KeepProjectStanding(ctx, ada, "PUBP", late, counts) })
			if lost != nil || !errors.Is(kept, accesscount.ErrMoved) {
				t.Errorf("the loss ended with %v, and an answer from before it with %v; want nil and ErrMoved", lost, kept)
			}
			if got, found, err := st.KeptProjectStanding(ctx, ada, "PUBP"); err != nil || found {
				t.Errorf("KeptProjectStanding(ada, PUBP) after the loss = %+v (found %t, %v); want nothing kept", got, found, err)
			}
		})
	}
}

func TestALateYesShowsTheProjectToNobodyElse(t *testing.T) {
	t.Parallel()
	const ada, bob = "ada@example.com", "bob@example.com"
	asked := time.Date(2026, 11, 22, 0, 0, 1, 0, time.UTC)
	for name, c := range map[string]struct {
		public []string
		loss   wire.AccessLoss
		yes    string
		shown  bool
	}{
		"private":                            {[]string{bob, ""}, wire.AccessLoss{Person: ada, Project: "OTHER"}, "private", false},
		"public before this project is lost": {[]string{bob}, wire.AccessLoss{Project: "PUBP"}, "public", false},
		"public before another one is lost":  {[]string{bob, ""}, wire.AccessLoss{Person: ada, Project: "OTHER"}, "public", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t)
			ctx := t.Context()
			counts := func(person string) accesscount.Counts {
				counts, err := st.AccessCounts(ctx, accesscount.Question("PUBP", person))
				if err != nil {
					t.Fatal(err)
				}
				return counts
			}
			for _, person := range c.public {
				if err := st.KeepProjectStanding(ctx, person, "PUBP", store.ProjectStanding{Visibility: "public", Visible: true, AskedAt: asked}, nil); err != nil {
					t.Fatal(err)
				}
			}
			before := counts(ada)
			c.loss.ID, c.loss.RecordedAt = uuid.NewString(), time.Now()
			if err := oauthstore.New(st.Pool).EndLost(ctx, []wire.AccessLoss{c.loss}); err != nil {
				t.Fatal(err)
			}
			late := store.ProjectStanding{Visibility: c.yes, Visible: true, AskedAt: asked.Add(2 * time.Second)}
			if err := st.KeepProjectStanding(ctx, ada, "PUBP", late, before); !errors.Is(err, accesscount.ErrMoved) {
				t.Errorf("a yes from before the loss ended with %v, want ErrMoved", err)
			}
			for person, want := range map[string]bool{ada: false, bob: c.shown, "": c.shown} {
				if got, _, err := st.KeptProjectStanding(ctx, person, "PUBP"); err != nil || got.Visible != want {
					t.Errorf("KeptProjectStanding(%q, PUBP) after the late yes = %+v, %v; want visible %t", person, got, err, want)
				}
			}
			if err := st.KeepProjectStanding(ctx, bob, "PUBP", store.ProjectStanding{AskedAt: asked.Add(time.Second)}, counts(bob)); err != nil {
				t.Fatal(err)
			}
			if got, found, err := st.KeptProjectStanding(ctx, "", "PUBP"); err != nil || found && got.Visibility == "" || got.Visible != c.shown {
				t.Errorf("KeptProjectStanding(no person, PUBP) after an older answer that there is no such project = %+v (found %t, %v); want visible %t, and that it exists", got, found, err, c.shown)
			}
		})
	}
}

func TestALossAndANoSuchProjectNeverBlockEachOther(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	const ada, bob = "ada@example.com", "bob@example.com"
	asked := time.Date(2026, 11, 22, 0, 0, 1, 0, time.UTC)
	for _, person := range []string{bob, ada} {
		if err := st.KeepProjectStanding(ctx, person, "PUBP", store.ProjectStanding{Visibility: "public", Visible: true, AskedAt: asked}, nil); err != nil {
			t.Fatal(err)
		}
	}
	lost, kept := besideALoss(t, st, []wire.AccessLoss{{Person: ada}, {Person: bob}}, ada, func() error {
		return st.KeepProjectStanding(ctx, "", "PUBP", store.ProjectStanding{AskedAt: asked.Add(time.Second)}, nil)
	})
	if lost != nil || kept != nil {
		t.Errorf("the loss ended with %v, and the answer that there is no such project with %v; want neither to fail", lost, kept)
	}
}
