package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// stopOf is the stop pauseLegion asked of token among stops, which fails the test where it asked
// none.
func stopOf(t *testing.T, stops []PauseStopClaim, token claim.Token) PauseStopClaim {
	t.Helper()
	for _, stop := range stops {
		if stop.Claim == token {
			return stop
		}
	}
	t.Fatalf("the pause asked no stop of %s: %+v", token, stops)
	return PauseStopClaim{}
}

// recordStopIn records pause's stop of stop at at in pod, as the stop transaction records it
// (LockIssueForPause, RecordPauseStopTx), and answers whether it was the stop's first record.
func recordStopIn(t *testing.T, st *Store, pause Pause, stop PauseStopClaim, pod string, at time.Time) bool {
	t.Helper()
	var first bool
	inTx(t, st, func(tx pgx.Tx) error {
		if err := LockIssueForPause(context.Background(), tx, stop.Issue); err != nil {
			return err
		}
		var err error
		first, err = RecordPauseStopTx(context.Background(), tx, PauseStopRecord{Pause: pause, Stop: stop, At: at, PodUID: pod})
		return err
	})
	return first
}

// stopRowOf is how pause's newest stop row of token ended and the pod it names, "<null>" for none.
func stopRowOf(t *testing.T, st *Store, pause int64, token claim.Token) (string, string) {
	t.Helper()
	var end, pod string
	if err := st.Pool().QueryRow(context.Background(), `select coalesce(ended_as, ''), coalesce(pod_uid, '<null>')
		from project_pause_stops where pause_id = $1 and claim = $2 order by id desc limit 1`, pause, string(token)).Scan(&end, &pod); err != nil {
		t.Fatalf("read pause %d's stop row of %s: %v", pause, token, err)
	}
	return end, pod
}

// samePauseStopPods is whether got says what want says: the same pods, in order, and the same
// Unbound.
func samePauseStopPods(got, want pods.PauseStopPods) bool {
	return slices.Equal(got.Pods, want.Pods) && got.Unbound == want.Unbound
}

// A pause's stop names the pod in which it stopped the role (PauseStopRecord.PodUID): an open
// stop ended `stopped` names it, so does a stop the resume cancelled and the role's stop then
// ended, and so does a stop written ended, a stop that knows no pod writing NULL. A stop recorded
// again keeps the pod its row names, and takes the new one only where its row names none: NULL,
// or "", a row bound while the issue had no pod.
func TestAPauseStopRecordWritesThePodItStoppedTheRoleIn(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	seedPauseClaims(t, st)
	pause, stops := pauseLegion(t, st, pausedAt)
	implementer := stopOf(t, stops, "legion-legion-legion-208-implementer")
	tester := stopOf(t, stops, "legion-legion-legion-209-tester")
	at := pausedAt.Add(time.Minute)

	if !recordStopIn(t, st, pause, implementer, "pod-a", at) {
		t.Fatal("the stop of the implementer's open row answered that it was on record already")
	}
	if end, pod := stopRowOf(t, st, pause.ID, implementer.Claim); end != string(PauseStopStopped) || pod != "pod-a" {
		t.Fatalf("the implementer's open row after its stop = %s in %s, want stopped in pod-a", end, pod)
	}
	if recordStopIn(t, st, pause, implementer, "pod-b", at.Add(time.Minute)) {
		t.Fatal("the implementer's stop recorded again answered that it was its first record")
	}
	if _, pod := stopRowOf(t, st, pause.ID, implementer.Claim); pod != "pod-a" {
		t.Fatalf("the implementer's stopped row recorded again in pod-b names %s, want its own pod-a", pod)
	}

	if _, err := st.Pool().Exec(context.Background(), `update project_pause_stops set ended_at = $3, ended_as = $4
		where pause_id = $1 and claim = $2`, pause.ID, string(tester.Claim), at, string(PauseStopCancelled)); err != nil {
		t.Fatalf("cancel the tester's stop as the resume does: %v", err)
	}
	if !recordStopIn(t, st, pause, tester, "pod-t", at) {
		t.Fatal("the stop of the tester's cancelled row answered that it was on record already")
	}
	if end, pod := stopRowOf(t, st, pause.ID, tester.Claim); end != string(PauseStopStopped) || pod != "pod-t" {
		t.Fatalf("the tester's cancelled row after its stop = %s in %s, want stopped in pod-t", end, pod)
	}

	// The architect, released before the pause, has no row of it: its stop is written ended.
	architect := PauseStopClaim{Claim: "legion-legion-legion-208-architect", Tree: rootIssue, Issue: rootIssue, Role: claim.RoleArchitect}
	if !recordStopIn(t, st, pause, architect, "", at) {
		t.Fatal("the architect's stop answered that it was on record already")
	}
	if end, pod := stopRowOf(t, st, pause.ID, architect.Claim); end != string(PauseStopStopped) || pod != "<null>" {
		t.Fatalf("the architect's stop written with no pod = %s in %s, want stopped in NULL", end, pod)
	}
	if recordStopIn(t, st, pause, architect, "pod-c", at.Add(time.Minute)) {
		t.Fatal("the architect's stop recorded again answered that it was its first record")
	}
	if _, pod := stopRowOf(t, st, pause.ID, architect.Claim); pod != "pod-c" {
		t.Fatalf("the architect's stopped row that named no pod, recorded again in pod-c, names %s, want pod-c", pod)
	}

	reviewer := PauseStopClaim{Claim: "legion-legion-legion-210-reviewer", Tree: rootIssue, Issue: "LEGION-210", Role: claim.RoleReviewer}
	recordStopIn(t, st, pause, reviewer, "", at)
	if err := st.BindPauseStopPods(context.Background(), "LEGION", "LEGION-210", ""); err != nil {
		t.Fatal(err)
	}
	if _, pod := stopRowOf(t, st, pause.ID, reviewer.Claim); pod != "" {
		t.Fatalf("the reviewer's row bound while its issue had no pod names %q, want ''", pod)
	}
	recordStopIn(t, st, pause, reviewer, "pod-r", at.Add(time.Minute))
	if _, pod := stopRowOf(t, st, pause.ID, reviewer.Claim); pod != "pod-r" {
		t.Fatalf("the reviewer's row bound to no pod, recorded again in pod-r, names %q, want pod-r", pod)
	}
	merger := PauseStopClaim{Claim: "legion-legion-legion-210-merger", Tree: rootIssue, Issue: "LEGION-210", Role: claim.RoleMerger}
	recordStopIn(t, st, pause, merger, "pod-m", at)
	if end, pod := stopRowOf(t, st, pause.ID, merger.Claim); end != string(PauseStopStopped) || pod != "pod-m" {
		t.Fatalf("the merger's stop written in pod-m = %s in %s, want stopped in pod-m", end, pod)
	}
}

// PauseStopPodsOf answers, for each issue asked, the pods the stops of the project's pauses that
// stopped a role of it name, of every pause, ended or open, and whether one names none; and
// BindPauseStopPods names a pod on the stopped rows of one issue that name none. Neither reads a
// row that did not end `stopped`, a row of another project's pause, or a row of another issue. A
// row bound while its issue had no pod ("") names none and leaves the issue bound, and a bound
// row keeps its pod at a later binding.
func TestThePodsOfAnIssuesPauseStopsAreItsStoppedRowsPods(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	seedPauseClaims(t, st)
	read := func(project string, issues ...string) map[string]pods.PauseStopPods {
		t.Helper()
		got, err := st.PauseStopPodsOf(ctx, project, issues)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	want := func(what string, got map[string]pods.PauseStopPods, want map[string]pods.PauseStopPods) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s = %+v, want %+v", what, got, want)
		}
		for issue, w := range want {
			if g, ok := got[issue]; !ok || !samePauseStopPods(g, w) {
				t.Fatalf("%s = %+v, want %+v", what, got, want)
			}
		}
	}

	earlier, stops := pauseLegion(t, st, pausedAt)
	recordStopIn(t, st, earlier, stopOf(t, stops, "legion-legion-legion-208-implementer"), "pod-old", pausedAt.Add(time.Minute))
	endPause(t, st, earlier.ID, pausedAt.Add(2*time.Minute))
	pause, stops := pauseLegion(t, st, pausedAt.Add(3*time.Minute))
	at := pausedAt.Add(4 * time.Minute)
	recordStopIn(t, st, pause, stopOf(t, stops, "legion-legion-legion-208-implementer"), "pod-a", at)
	tester := stopOf(t, stops, "legion-legion-legion-209-tester")
	if ended, err := st.EndPauseStop(ctx, pause.ID, tester.Claim, PauseStopTakenOver, at); err != nil || !ended {
		t.Fatalf("end the tester's stop as taken over = %t, %v; want it ended", ended, err)
	}
	architect := PauseStopClaim{Claim: "legion-legion-legion-208-architect", Tree: rootIssue, Issue: rootIssue, Role: claim.RoleArchitect}
	recordStopIn(t, st, pause, architect, "", at)
	other := PauseStopClaim{Claim: "legion-legion-legion-211-implementer", Tree: rootIssue, Issue: "LEGION-211", Role: claim.RoleImplementer}
	recordStopIn(t, st, pause, other, "", at)
	infra, _ := pauseProject(t, st, "INFRA", at)
	infraImplementer := PauseStopClaim{Claim: "legion-infra-legion-208-implementer", Tree: rootIssue, Issue: rootIssue, Role: claim.RoleImplementer}
	infraTester := PauseStopClaim{Claim: "legion-infra-legion-208-tester", Tree: rootIssue, Issue: rootIssue, Role: claim.RoleTester}
	recordStopIn(t, st, infra, infraImplementer, "pod-infra", at)
	recordStopIn(t, st, infra, infraTester, "", at)

	want("LEGION's stop pods of LEGION-208 and LEGION-209", read("LEGION", rootIssue, "LEGION-209"),
		map[string]pods.PauseStopPods{rootIssue: {Pods: []string{"pod-a", "pod-old"}, Unbound: true}})
	want("INFRA's stop pods of LEGION-208", read("INFRA", rootIssue),
		map[string]pods.PauseStopPods{rootIssue: {Pods: []string{"pod-infra"}, Unbound: true}})

	if err := st.BindPauseStopPods(ctx, "LEGION", rootIssue, "pod-a"); err != nil {
		t.Fatal(err)
	}
	want("LEGION's stop pods of LEGION-208 once bound to pod-a", read("LEGION", rootIssue),
		map[string]pods.PauseStopPods{rootIssue: {Pods: []string{"pod-a", "pod-old"}}})
	if _, pod := stopRowOf(t, st, pause.ID, architect.Claim); pod != "pod-a" {
		t.Fatalf("the architect's row bound to pod-a names %s", pod)
	}
	if _, pod := stopRowOf(t, st, infra.ID, infraTester.Claim); pod != "<null>" {
		t.Fatalf("INFRA's row of LEGION-208 after LEGION's binding names %s, want NULL: the binding is of LEGION's rows", pod)
	}
	if err := st.BindPauseStopPods(ctx, "LEGION", "LEGION-209", "pod-x"); err != nil {
		t.Fatal(err)
	}
	for _, of := range []int64{earlier.ID, pause.ID} {
		if _, pod := stopRowOf(t, st, of, tester.Claim); pod != "<null>" {
			t.Fatalf("pause %d's row of the tester, which did not end stopped, names %s after a binding, want NULL", of, pod)
		}
	}
	want("LEGION's stop pods of LEGION-209 after a binding", read("LEGION", "LEGION-209"), map[string]pods.PauseStopPods{})

	if err := st.BindPauseStopPods(ctx, "LEGION", "LEGION-211", ""); err != nil {
		t.Fatal(err)
	}
	if err := st.BindPauseStopPods(ctx, "LEGION", "LEGION-211", "pod-z"); err != nil {
		t.Fatal(err)
	}
	if _, pod := stopRowOf(t, st, pause.ID, other.Claim); pod != "" {
		t.Fatalf("LEGION-211's row bound while it had no pod, then bound again to pod-z, names %q, want ''", pod)
	}
	got := read("LEGION", "LEGION-211")
	want("LEGION's stop pods of LEGION-211 bound to no pod", got, map[string]pods.PauseStopPods{"LEGION-211": {}})
	if got["LEGION-211"].Covers("pod-z") {
		t.Fatal("LEGION-211's stops, bound while it had no pod, cover pod-z")
	}
}

// The idle view carries what the stops of the project's pauses that stopped a role of the issue
// say of its pods (pods.IdleView.PauseStops), from the rows PauseStopPodsOf reads, by the view's
// project token: a stop of another project's pause is none of it. A row bound is no longer
// Unbound, and the view then covers the pods its stops name and no other.
func TestTheIdleViewCarriesThePodsOfItsIssuesPauseStops(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	openRunningTree(t, st)
	seedPauseClaims(t, st)
	pause, stops := pauseLegion(t, st, pausedAt)
	at := pausedAt.Add(time.Minute)
	recordStopIn(t, st, pause, stopOf(t, stops, "legion-legion-legion-208-implementer"), "pod-a", at)
	recordStopIn(t, st, pause, PauseStopClaim{Claim: "legion-legion-legion-208-architect", Tree: rootIssue, Issue: rootIssue,
		Role: claim.RoleArchitect}, "", at)
	infra, _ := pauseProject(t, st, "INFRA", at)
	recordStopIn(t, st, infra, PauseStopClaim{Claim: "legion-infra-legion-208-implementer", Tree: rootIssue, Issue: rootIssue,
		Role: claim.RoleImplementer}, "pod-infra", at)

	view := idleViewOf(t, st, rootIssue)
	if !view.Found {
		t.Fatalf("the idle view of %s found no record", rootIssue)
	}
	if want := (pods.PauseStopPods{Pods: []string{"pod-a"}, Unbound: true}); !samePauseStopPods(view.PauseStops, want) {
		t.Fatalf("the idle view's pause stops = %+v, want %+v", view.PauseStops, want)
	}
	if err := st.BindPauseStopPods(ctx, "LEGION", rootIssue, "pod-a"); err != nil {
		t.Fatal(err)
	}
	view = idleViewOf(t, st, rootIssue)
	if want := (pods.PauseStopPods{Pods: []string{"pod-a"}}); !samePauseStopPods(view.PauseStops, want) {
		t.Fatalf("the idle view's pause stops once bound = %+v, want %+v", view.PauseStops, want)
	}
	for pod, covered := range map[string]bool{"pod-a": true, "pod-infra": false, "pod-next": false} {
		view.PodUID = pod
		if got := view.PauseStopCovers(); got != covered {
			t.Errorf("the idle view of pod %s: PauseStopCovers = %t, want %t", pod, got, covered)
		}
	}
}
