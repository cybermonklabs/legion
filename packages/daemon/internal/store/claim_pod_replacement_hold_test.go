package store

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestPodReplacementPreparationsAreNarrowlyOwnedAndProcessFenced(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	c := tmuxClaim("legion-legion-legion-209-implementer")
	c.Locator = &runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: c.Token, Incarnation: "old-pod/4",
		Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "issue", PodUID: "old-pod", Container: runtime.IssuePodContainer, Generation: 4}}
	opened := at(1)
	c.UpdateRound, c.UpdateOpenedAt = supervise.PodRound("old-pod"), &opened
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	hold := supervise.PodReplacementHold{Operation: "replacement-1", Incarnation: "old-pod/4", PodUID: "old-pod"}
	prepare := func(round string, opening time.Time, h supervise.PodReplacementHold, want bool) {
		t.Helper()
		got, err := st.HoldPodReplacement(ctx, c.Token, round, opening, h)
		if err != nil || got != want {
			t.Fatalf("prepare %+v: %v, %v; want %v", h, got, err, want)
		}
	}
	prepare(c.UpdateRound, opened, hold, true)
	prepare(c.UpdateRound, opened, hold, true)
	prepare(c.UpdateRound, opened.Add(time.Second), hold, false)
	other := hold
	other.Operation = "replacement-2"
	prepare(c.UpdateRound, opened, other, false)
	other = hold
	other.Incarnation = "old-pod/3"
	prepare(c.UpdateRound, opened, other, false)
	other = hold
	other.PodUID = "another-pod"
	prepare(supervise.PodRound(other.PodUID), opened, other, false)
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	got := onlyClaim(t, st)
	if got.PodReplacement != hold {
		t.Fatalf("a stale same-process write erased the preparation: %+v", got.PodReplacement)
	}
	for _, wrong := range []supervise.PodReplacementHold{
		{Operation: "replacement-2", Incarnation: hold.Incarnation, PodUID: hold.PodUID},
		{Operation: hold.Operation, Incarnation: "old-pod/3", PodUID: hold.PodUID},
		{Operation: hold.Operation, Incarnation: hold.Incarnation, PodUID: "another-pod"},
	} {
		if err := st.ReleasePodReplacement(ctx, c.Token, wrong); err != nil {
			t.Fatal(err)
		}
		if c := onlyClaim(t, st); c.PodReplacement != hold {
			t.Fatalf("release %+v changed the preparation to %+v", wrong, c.PodReplacement)
		}
	}
	if err := st.ReleasePodReplacement(ctx, c.Token, hold); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PutClaim(ctx, got); err != nil {
		t.Fatal(err)
	}
	if c := onlyClaim(t, st); c.PodReplacement != (supervise.PodReplacementHold{}) {
		t.Fatalf("a stale whole-claim write resurrected the released preparation: %+v", c.PodReplacement)
	}
	prepare(c.UpdateRound, opened, hold, true)
	c.Locator = nil
	if _, err := st.PutClaimAndDelivery(ctx, c, supervise.Delivery{ID: "outbox:42/retry", Task: "continue", Interrupted: true}); err != nil {
		t.Fatal(err)
	}
	got = onlyClaim(t, st)
	if got.PodReplacement != (supervise.PodReplacementHold{}) || got.Pending == nil || got.Pending.ID != "outbox:42/retry" {
		t.Fatalf("departure did not clear preparation beside its interrupted task: %+v", got)
	}
}

const claimPodReplacementHoldVersion = 20261213172834

func TestPodReplacementPreparationUpgradeAndWayBackRequireResolution(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, claimPodReplacementHoldVersion-1)
	execAll(t, st, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ('legion-legion-legion-209-implementer', 'legion', 'LEGION-209', 'LEGION-209', 'implementer', 1, '', '', 'working', 0, 0, 0, 0)`)
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	const empty = `select (pod_replacement_operation='' and pod_replacement_incarnation='' and pod_replacement_pod_uid='')::text from claims`
	if got := rowsAsText(t, st, empty); !reflect.DeepEqual(got, []string{"true"}) {
		t.Fatalf("upgrade invented a preparation: %v", got)
	}
	_, err := st.Pool().Exec(t.Context(), `update claims set pod_replacement_operation='incomplete'`)
	if pg, ok := err.(*pgconn.PgError); !ok || pg.ConstraintName != "claims_pod_replacement_hold_check" {
		t.Fatalf("partial preparation = %v, want the all-or-none constraint", err)
	}
	execAll(t, st, `update claims set pod_replacement_operation='replacement-1', pod_replacement_incarnation='pod/1', pod_replacement_pod_uid='pod'`)
	back := wayBackOf(t, claimPodReplacementHoldVersion, "the release that retains interrupted tasks through pod replacement")
	if _, err := st.Pool().Exec(t.Context(), back); err == nil || !strings.Contains(err.Error(), "resolve pod replacement preparations") {
		t.Fatalf("unresolved preparation permitted rollback: %v", err)
	}
	execAll(t, st, `update claims set pod_replacement_operation='', pod_replacement_incarnation='', pod_replacement_pod_uid=''`)
	for range 2 {
		execAll(t, st, back)
	}
	if got := rowsAsText(t, st, `select count(*)::text from information_schema.columns where table_schema=current_schema() and table_name='claims' and column_name like 'pod_replacement_%'`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("way back kept preparation columns: %v", got)
	}
	if n, err := st.Migrate(t.Context()); err != nil || n != 1 {
		t.Fatalf("roll forward applied %d migrations, %v; want this migration alone", n, err)
	}
	if got := rowsAsText(t, st, empty); !reflect.DeepEqual(got, []string{"true"}) {
		t.Fatalf("roll forward restored an obsolete preparation: %v", got)
	}
}
