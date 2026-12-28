package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/lockwaittest"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheFinishOfAnActFinishesEveryRecordOfItsTarget(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	for _, r := range []PodReplacement{
		{Operation: "round-1", Issue: rootIssue, PodUID: "pod-a", Act: runtime.PodAct("pod-a"), Record: []byte(`{}`)},
		{Operation: "launch-1", Issue: rootIssue, PodUID: "pod-a", Act: runtime.PodAct("pod-a"), Record: []byte(`{}`)},
		{Operation: "launch-2", Issue: rootIssue, PodUID: "pod-a", Act: runtime.VolumeAct("uid-sandbox"), Record: []byte(`{}`)},
		{Operation: "launch-3", Issue: rootIssue, Act: runtime.VolumeAct("uid-sandbox"), Record: []byte(`{}`)},
	} {
		if err := st.RecordPodReplacement(ctx, "legion", r); err != nil {
			t.Fatalf("record %s: %v", r.Operation, err)
		}
	}

	finish, err := st.FinishPodReplacement(ctx, "legion", rootIssue, "launch-1", false, nil)
	if err != nil || !finish.Found || len(finish.Took) != 2 {
		t.Fatalf("finish of launch-1 = %+v, %v, want both records of pod-a", finish, err)
	}
	if standing := operationsStanding(t, st); !slices.Equal(standing, []string{"launch-2", "launch-3"}) {
		t.Errorf("records standing once launch-1's act on pod-a is finished = %v, want the two records of the Sandbox's volume: round-1's record of pod-a goes with launch-1's", standing)
	}
	finish, err = st.FinishPodReplacement(ctx, "legion", rootIssue, "round-1", false, nil)
	if err != nil || finish.Found || len(finish.Took) != 0 {
		t.Errorf("second finish = %+v, %v, want no record found", finish, err)
	}

	finish, err = st.FinishPodReplacement(ctx, "legion", rootIssue, "launch-2", false, nil)
	if err != nil || !finish.Found || len(finish.Took) != 2 {
		t.Fatalf("finish of launch-2 = %+v, %v, want both records of the volume", finish, err)
	}
	if standing := operationsStanding(t, st); len(standing) != 0 {
		t.Errorf("records standing once launch-2's delete of the Sandbox is finished = %v, want none: launch-3's record of the same Sandbox goes with it", standing)
	}
}

func TestTheFinishOfAVolumeActWithItsPodFinishesThatPodsRecords(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		withPod  bool
		standing []string
	}{
		{name: "with_its_pod", withPod: true, standing: []string{"round-b"}},
		{name: "control:_no_pod_taken_with_it", standing: []string{"round-a", "round-b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			ctx := context.Background()
			openRunningTree(t, st)
			for _, r := range []PodReplacement{
				{Operation: "round-a", Issue: rootIssue, PodUID: "pod-a", Act: runtime.PodAct("pod-a"), Record: []byte(`{}`)},
				{Operation: "round-b", Issue: rootIssue, PodUID: "pod-b", Act: runtime.PodAct("pod-b"), Record: []byte(`{}`)},
				{Operation: "launch-volume", Issue: rootIssue, PodUID: "pod-a", Act: runtime.VolumeAct("uid-sandbox"), WithPod: tc.withPod, Record: []byte(`{}`)},
			} {
				if err := st.RecordPodReplacement(ctx, "legion", r); err != nil {
					t.Fatalf("record %s: %v", r.Operation, err)
				}
			}
			if finish, err := st.FinishPodReplacement(ctx, "legion", rootIssue, "launch-volume", false, nil); err != nil || !finish.Found {
				t.Fatalf("the finish of launch-volume = %+v, %v; want its record finished", finish, err)
			}
			if standing := operationsStanding(t, st); !slices.Equal(standing, tc.standing) {
				t.Errorf("records standing once the launch's delete of the Sandbox is finished = %v, want %v", standing, tc.standing)
			}
		})
	}
}

func TestTheFinishOfAnActTakesTheRecordsOfEveryTargetItTook(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		operation      string
		yield          bool
		took, standing []string
	}{
		{name: "a_round's_act_on_the_pod", operation: "round-a",
			took: []string{"launch-volume", "round-a"}, standing: []string{"launch-reset", "round-b", "launch-next"}},
		{name: "a_round's_call_that_took_nothing", operation: "round-a", yield: true,
			standing: []string{"launch-reset", "launch-volume", "round-b", "launch-next"}},
		{name: "the_next_delete_of_the_sandbox", operation: "launch-next",
			took: []string{"launch-reset", "launch-volume", "round-a", "launch-next"}, standing: []string{"round-b"}},
		{name: "control:_a_call_that_took_nothing_of_a_pod_no_delete_took", operation: "round-b", yield: true,
			took: []string{"round-b"}, standing: []string{"launch-reset", "launch-volume", "round-a", "launch-next"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			ctx := context.Background()
			openRunningTree(t, st)
			for _, r := range []PodReplacement{
				{Operation: "launch-reset", Issue: rootIssue, Act: runtime.VolumeAct("uid-sandbox"), Record: []byte(`{}`)},
				{Operation: "launch-volume", Issue: rootIssue, PodUID: "pod-a", Act: runtime.VolumeAct("uid-sandbox"), WithPod: true, Record: []byte(`{}`)},
				{Operation: "round-a", Issue: rootIssue, PodUID: "pod-a", Act: runtime.PodAct("pod-a"), Record: []byte(`{}`)},
				{Operation: "round-b", Issue: rootIssue, PodUID: "pod-b", Act: runtime.PodAct("pod-b"), Record: []byte(`{}`)},
				{Operation: "launch-next", Issue: rootIssue, Act: runtime.VolumeAct("uid-sandbox"), Record: []byte(`{}`)},
			} {
				if err := st.RecordPodReplacement(ctx, "legion", r); err != nil {
					t.Fatalf("record %s: %v", r.Operation, err)
				}
			}
			finish, err := st.FinishPodReplacement(ctx, "legion", rootIssue, tc.operation, tc.yield, nil)
			if err != nil || !finish.Found {
				t.Fatalf("the finish of %s = %+v, %v; want its record found", tc.operation, finish, err)
			}
			took := make([]string, 0, len(finish.Took))
			for _, r := range finish.Took {
				took = append(took, r.Operation)
			}
			if yielded := len(tc.took) == 0; !slices.Equal(took, tc.took) || finish.Yielded != yielded {
				t.Errorf("finish of %s took %v and yielded %t, want %v and %t",
					tc.operation, took, finish.Yielded, tc.took, yielded)
			}
			if standing := operationsStanding(t, st); !slices.Equal(standing, tc.standing) {
				t.Errorf("records standing once %s is finished = %v, want %v", tc.operation, standing, tc.standing)
			}
		})
	}
}

func TestAFinishKeepsTheRecordsItNamesFinishedAndNoLaterFinishTakesThem(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	const roundRecord = `{"round": "pod:pod-a", "reasons": "[breaks the pod] image v1, now v2", "sandbox": "sandbox-a"}`
	for _, r := range []PodReplacement{
		{Operation: "round-a", Issue: rootIssue, PodUID: "pod-a", Act: runtime.PodAct("pod-a"), Record: []byte(roundRecord)},
		{Operation: "launch-a", Issue: rootIssue, PodUID: "pod-a", Act: runtime.PodAct("pod-a"), Record: []byte(`{}`)},
		{Operation: "round-b", Issue: rootIssue, PodUID: "pod-b", Act: runtime.PodAct("pod-b"), Record: []byte(roundRecord)},
		{Operation: "launch-volume", Issue: rootIssue, PodUID: "pod-b", Act: runtime.VolumeAct("uid-sandbox"), WithPod: true, Record: []byte(`{}`)},
	} {
		if err := st.RecordPodReplacement(ctx, "legion", r); err != nil {
			t.Fatalf("record %s: %v", r.Operation, err)
		}
	}
	keep := func(r PodReplacement) bool { return strings.HasPrefix(r.Operation, "round-") }

	finish, err := st.FinishPodReplacement(ctx, "legion", rootIssue, "launch-a", false, keep)
	if err != nil || !finish.Found || len(finish.Took) != 2 {
		t.Fatalf("the finish of launch-a = %+v, %v; want it to take round-a's record with its own", finish, err)
	}
	if finish, err = st.FinishPodReplacement(ctx, "legion", rootIssue, "round-b", true, keep); err != nil || !finish.Yielded {
		t.Fatalf("the finish of round-b = %+v, %v; want it to yield to launch-volume", finish, err)
	}
	if standing := operationsStanding(t, st); !slices.Equal(standing, []string{"launch-volume"}) {
		t.Errorf("records standing = %v, want launch-volume's alone: the finishes settled round-a, launch-a and round-b", standing)
	}
	if finished := operationsFinished(t, st); !slices.Equal(finished, []string{"round-a", "round-b"}) {
		t.Errorf("finished records = %v, want round-a and round-b, the records keep names, and not launch-a", finished)
	}
	var reasons, sandbox string
	var marked bool
	if err := st.Pool().QueryRow(ctx, `select record->>'reasons', record->>'sandbox', record->'finished' is not null
		from pod_replacements where operation = 'round-a'`).Scan(&reasons, &sandbox, &marked); err != nil ||
		reasons != "[breaks the pod] image v1, now v2" || sandbox != "sandbox-a" || !marked {
		t.Errorf("round-a's record reads reasons %q, sandbox %q, finished %t, %v; want every key it was written with, marked finished", reasons, sandbox, marked, err)
	}

	if finish, err = st.FinishPodReplacement(ctx, "legion", rootIssue, "round-a", false, keep); err != nil || finish.Found {
		t.Errorf("a second finish of round-a = %+v, %v; want no record found: a finished record is settled", finish, err)
	}
	if finish, err = st.FinishPodReplacement(ctx, "legion", rootIssue, "launch-volume", false, keep); err != nil ||
		len(finish.Took) != 1 || finish.Took[0].Operation != "launch-volume" {
		t.Errorf("the finish of launch-volume = %+v, %v; want it to take its own record alone, and not round-b's, which is finished", finish, err)
	}

	if err := st.RecordPodReplacement(ctx, "legion", PodReplacement{Operation: "round-c", Issue: rootIssue, PodUID: "pod-c",
		Act: runtime.PodAct("pod-c"), Record: []byte(roundRecord)}); err != nil {
		t.Fatal(err)
	}
	for _, operation := range []string{"round-a", "round-c"} {
		if err := st.ForgetFinishedPodReplacement(ctx, "legion", rootIssue, operation); err != nil {
			t.Fatalf("forget the finished record %s: %v", operation, err)
		}
	}
	if finished, standing := operationsFinished(t, st), operationsStanding(t, st); !slices.Equal(finished, []string{"round-b"}) || !slices.Equal(standing, []string{"round-c"}) {
		t.Errorf("after the forget of round-a and round-c, finished = %v and standing = %v; want round-b finished and round-c standing: the forget deletes only a finished record", finished, standing)
	}
}

func TestTwoFinishesOfOneIssueAtOnceBothCommit(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	for _, r := range []PodReplacement{
		{Operation: "round-a", Issue: rootIssue, PodUID: "pod-a", Act: runtime.PodAct("pod-a"), Record: []byte(`{}`)},
		{Operation: "round-b", Issue: rootIssue, PodUID: "pod-b", Act: runtime.PodAct("pod-b"), Record: []byte(`{}`)},
	} {
		if err := st.RecordPodReplacement(ctx, "legion", r); err != nil {
			t.Fatalf("record %s: %v", r.Operation, err)
		}
	}
	other, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Rollback(ctx) }()
	lock := func(operation string) error {
		_, err := other.Exec(ctx, `select 1 from pod_replacements where project = 'legion' and issue = $1 and operation = $2 for update`,
			rootIssue, operation)
		return err
	}
	if err := lock("round-a"); err != nil {
		t.Fatalf("lock round-a's row: %v", err)
	}
	type result struct {
		finish PodReplacementFinish
		err    error
	}
	finished := make(chan result, 1)
	go func() {
		finish, err := st.FinishPodReplacement(ctx, "legion", rootIssue, "round-b", false, nil)
		finished <- result{finish, err}
	}()
	awaitLockWait(t, st)
	if err := lock("round-b"); err != nil {
		t.Fatalf("the other finish's lock of round-b's row while the finish of round-b waits = %v; want it granted: a finish holds no row of its issue while it waits for an older one", err)
	}
	if err := other.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "the finish of round-b", finished); got.err != nil || !got.finish.Found {
		t.Fatalf("the finish of round-b = %+v, %v; want its record finished", got.finish, got.err)
	}
	if standing := operationsStanding(t, st); !slices.Equal(standing, []string{"round-a"}) {
		t.Errorf("records standing once round-b is finished = %v, want round-a's", standing)
	}
}

func awaitLockWait(t *testing.T, st *Store) {
	t.Helper()
	awaitLockWaitUnless(t, st, nil, "")
}

func awaitLockWaitUnless(t *testing.T, st *Store, ended <-chan error, failed string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		select {
		case err := <-ended:
			t.Fatalf("%s (it ended: %v)", failed, err)
		default:
		}
		var waiting int
		if err := st.Pool().QueryRow(context.Background(), `select count(*) from pg_stat_activity
			where datname = current_database() and `+lockwaittest.Waiting).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("no session waited on a lock within 10s")
		}
	}
}

func operationsStanding(t *testing.T, st *Store) []string {
	t.Helper()
	standing, err := st.PodReplacements(context.Background(), "legion")
	if err != nil {
		t.Fatal(err)
	}
	operations := make([]string, 0, len(standing))
	for _, r := range standing {
		operations = append(operations, r.Operation)
	}
	return operations
}

func operationsFinished(t *testing.T, st *Store) []string {
	t.Helper()
	finished, err := st.FinishedPodReplacements(context.Background(), "legion")
	if err != nil {
		t.Fatal(err)
	}
	operations := make([]string, 0, len(finished))
	for _, r := range finished {
		operations = append(operations, r.Operation)
	}
	return operations
}
