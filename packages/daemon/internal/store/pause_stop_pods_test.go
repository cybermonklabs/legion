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

// recordStopIn records pause's stop of stop at at in pod, as the daemon records a stop
// (openStopIn, then the stop's executor's EndPauseStop `stopped`), and answers whether the stop
// was open to end.
func recordStopIn(t *testing.T, st *Store, pause Pause, stop PauseStopClaim, pod string, at time.Time) bool {
	t.Helper()
	openStopIn(t, st, pause, stop, pod, at)
	ended, err := st.EndPauseStop(context.Background(), pause.ID, stop.Claim, PauseStopStopped, at)
	if err != nil {
		t.Fatalf("end pause %d's stop of %s stopped: %v", pause.ID, stop.Claim, err)
	}
	return ended
}

// openStopIn asks pause's stop of stop at at where the pause holds no open stop of it
// (OpenPauseStopTx, as the pause's ask writes it), and then binds the issue's rows of pause's
// project that name no pod to pod (BindPauseStopPods, as the daemon binds them to the issue's live
// pod), or leaves them naming none for pod "".
func openStopIn(t *testing.T, st *Store, pause Pause, stop PauseStopClaim, pod string, at time.Time) {
	t.Helper()
	ctx := context.Background()
	inTx(t, st, func(tx pgx.Tx) error {
		_, err := OpenPauseStopTx(ctx, tx, pause, stop, at)
		return err
	})
	if pod == "" {
		return
	}
	if err := st.BindPauseStopPods(ctx, pause.Project, stop.Issue, pod); err != nil {
		t.Fatalf("bind %s's pause stops to %s: %v", stop.Issue, pod, err)
	}
}

// resumeProjectAt resumes project, a Dispatch key, at at as the operator, through the store's own
// transaction, which ends the pause's open stops `cancelled` (Resume).
func resumeProjectAt(t *testing.T, st *Store, project string, at time.Time) {
	t.Helper()
	if _, err := st.Resume(context.Background(), ResumeRequest{Project: project, By: PauseActor{Kind: PauseByOperator}, At: at}); err != nil {
		t.Fatalf("resume %s: %v", project, err)
	}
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

// A pause's stop names the pod the daemon binds it to (BindPauseStopPods): an open stop bound to a
// pod keeps it through its end `stopped`, and a later binding to another pod leaves it. A stop the
// resume cancelled is bound to no pod and covers nothing. A stop ended `stopped` before any binding
// names no pod (NULL) and takes the pod of the next binding, and a binding names a pod only on the
// rows of its issue.
func TestAPauseStopNamesThePodTheDaemonBindsItTo(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	seedPauseClaims(t, st)
	pause, stops := pauseLegion(t, st, pausedAt)
	implementer := stopOf(t, stops, "legion-legion-legion-208-implementer")
	tester := stopOf(t, stops, "legion-legion-legion-209-tester")
	at := pausedAt.Add(time.Minute)

	if err := st.BindPauseStopPods(ctx, "LEGION", implementer.Issue, "pod-a"); err != nil {
		t.Fatal(err)
	}
	if end, pod := stopRowOf(t, st, pause.ID, implementer.Claim); end != "" || pod != "pod-a" {
		t.Fatalf("the implementer's open row bound to pod-a = %q in %s, want open in pod-a", end, pod)
	}
	if !recordStopIn(t, st, pause, implementer, "", at) {
		t.Fatal("the end of the implementer's open stop found none open")
	}
	if end, pod := stopRowOf(t, st, pause.ID, implementer.Claim); end != string(PauseStopStopped) || pod != "pod-a" {
		t.Fatalf("the implementer's row after its stop = %s in %s, want stopped in pod-a", end, pod)
	}
	if err := st.BindPauseStopPods(ctx, "LEGION", implementer.Issue, "pod-b"); err != nil {
		t.Fatal(err)
	}
	if _, pod := stopRowOf(t, st, pause.ID, implementer.Claim); pod != "pod-a" {
		t.Fatalf("the implementer's stopped row bound again to pod-b names %s, want its own pod-a", pod)
	}

	if _, err := st.Pool().Exec(ctx, `update project_pause_stops set ended_at = $3, ended_as = $4
		where pause_id = $1 and claim = $2`, pause.ID, string(tester.Claim), at, string(PauseStopCancelled)); err != nil {
		t.Fatalf("cancel the tester's stop as the resume does: %v", err)
	}
	if err := st.BindPauseStopPods(ctx, "LEGION", tester.Issue, "pod-t"); err != nil {
		t.Fatal(err)
	}
	if end, pod := stopRowOf(t, st, pause.ID, tester.Claim); end != string(PauseStopCancelled) || pod != "<null>" {
		t.Fatalf("the tester's cancelled row after a binding = %s in %s, want cancelled in NULL", end, pod)
	}
	if got, err := st.PauseStopPodsOf(ctx, "LEGION", []string{tester.Issue}); err != nil || len(got) != 0 {
		t.Fatalf("the stop pods of %s once its stop was cancelled = %+v, %v; want none", tester.Issue, got, err)
	}

	// The architect's session an earlier end left queued: its stop, asked and ended here before any
	// binding of its issue since, names no pod until the next one.
	architect := PauseStopClaim{Claim: "legion-legion-legion-208-architect", Tree: rootIssue, Issue: rootIssue, Role: claim.RoleArchitect}
	recordStopIn(t, st, pause, architect, "", at)
	if end, pod := stopRowOf(t, st, pause.ID, architect.Claim); end != string(PauseStopStopped) || pod != "<null>" {
		t.Fatalf("the architect's stop ended with no binding = %s in %s, want stopped in NULL", end, pod)
	}
	if err := st.BindPauseStopPods(ctx, "LEGION", rootIssue, "pod-c"); err != nil {
		t.Fatal(err)
	}
	if _, pod := stopRowOf(t, st, pause.ID, architect.Claim); pod != "pod-c" {
		t.Fatalf("the architect's stopped row that named no pod, bound to pod-c, names %s, want pod-c", pod)
	}
	if _, pod := stopRowOf(t, st, pause.ID, implementer.Claim); pod != "pod-a" {
		t.Fatalf("the implementer's row after the architect's binding names %s, want its own pod-a", pod)
	}

	merger := PauseStopClaim{Claim: "legion-legion-legion-210-merger", Tree: rootIssue, Issue: "LEGION-210", Role: claim.RoleMerger}
	recordStopIn(t, st, pause, merger, "pod-m", at)
	if end, pod := stopRowOf(t, st, pause.ID, merger.Claim); end != string(PauseStopStopped) || pod != "pod-m" {
		t.Fatalf("the merger's stop recorded in pod-m = %s in %s, want stopped in pod-m", end, pod)
	}
}

// PauseStopPodsOf answers, for each issue asked, the pods the stops of the project's pauses that
// stopped a role of it name, of every pause, ended or open, and whether one names none; and
// BindPauseStopPods names a pod on the covering rows of one issue that name none. Neither reads a
// row that ended other than `stopped` (here taken over, or cancelled by the resume), a row of
// another project's pause, or a row of another issue. A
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
	resumeProjectAt(t, st, "LEGION", pausedAt.Add(2*time.Minute))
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
			t.Fatalf("pause %d's row of the tester, which ended other than stopped, names %s after a binding, want NULL", of, pod)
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

// A stop the pause has asked and not yet ended covers its issue's pod as a stopped row does
// (PauseStopPodsOf): the daemon asks a stop before the role's session ends and ends it `stopped`
// after, so an open row may be a stop whose session already ended. It names no pod (Unbound) until
// a binding names one, keeps that pod through its end `stopped`, and covers nothing once it ends
// any other way.
func TestAnOpenPauseStopCoversItsIssuesPodUntilItEnds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	seedPauseClaims(t, st)
	pause, stops := pauseLegion(t, st, pausedAt)
	implementer := stopOf(t, stops, "legion-legion-legion-208-implementer")
	tester := stopOf(t, stops, "legion-legion-legion-209-tester")
	at := pausedAt.Add(time.Minute)
	read := func(what string, want map[string]pods.PauseStopPods) {
		t.Helper()
		got, err := st.PauseStopPodsOf(ctx, "LEGION", []string{rootIssue, "LEGION-209"})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(want) {
			t.Fatalf("%s = %+v, want %+v", what, got, want)
		}
		for issue, w := range want {
			if g, ok := got[issue]; !ok || !samePauseStopPods(g, w) {
				t.Fatalf("%s = %+v, want %+v", what, got, want)
			}
		}
	}

	read("the stop pods of the open stops", map[string]pods.PauseStopPods{rootIssue: {Unbound: true}, "LEGION-209": {Unbound: true}})
	if err := st.BindPauseStopPods(ctx, "LEGION", rootIssue, "pod-a"); err != nil {
		t.Fatal(err)
	}
	read("the stop pods once the implementer's open stop is bound to pod-a",
		map[string]pods.PauseStopPods{rootIssue: {Pods: []string{"pod-a"}}, "LEGION-209": {Unbound: true}})
	if ended, err := st.EndPauseStop(ctx, pause.ID, implementer.Claim, PauseStopStopped, at); err != nil || !ended {
		t.Fatalf("end the implementer's stop stopped = %t, %v; want it ended", ended, err)
	}
	if ended, err := st.EndPauseStop(ctx, pause.ID, tester.Claim, PauseStopFailed, at); err != nil || !ended {
		t.Fatalf("end the tester's stop failed = %t, %v; want it ended", ended, err)
	}
	read("the stop pods once the implementer's stop ended stopped and the tester's failed",
		map[string]pods.PauseStopPods{rootIssue: {Pods: []string{"pod-a"}}})
	resumeProjectAt(t, st, "LEGION", at.Add(time.Minute))
	read("the stop pods after the resume", map[string]pods.PauseStopPods{rootIssue: {Pods: []string{"pod-a"}}})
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
