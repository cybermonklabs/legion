package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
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
	notice := workspaceTaken(t, nil)

	finish, err := st.FinishPodReplacement(ctx, "legion", rootIssue, "launch-1", nil, notice)
	if err != nil || !finish.Found || !finish.Told {
		t.Fatalf("the finish of launch-1 = %+v, %v; want its record finished and its notice queued", finish, err)
	}
	if standing := operationsStanding(t, st); !slices.Equal(standing, []string{"launch-2", "launch-3"}) {
		t.Errorf("records standing once launch-1's act on pod-a is finished = %v, want the two records of the Sandbox's volume: round-1's record of pod-a goes with launch-1's", standing)
	}
	finish, err = st.FinishPodReplacement(ctx, "legion", rootIssue, "round-1", nil, notice)
	if err != nil || finish.Found || finish.Told {
		t.Errorf("the later finish of round-1 = %+v, %v; want no record found and nothing queued", finish, err)
	}
	if queued := workspaceTakenQueued(t, st); queued != 1 {
		t.Errorf("workspace-taken notices queued = %d, want one for the one act on pod-a", queued)
	}

	finish, err = st.FinishPodReplacement(ctx, "legion", rootIssue, "launch-2", nil, nil)
	if err != nil || !finish.Found || finish.Told {
		t.Fatalf("the finish of launch-2 with no notice = %+v, %v; want its record finished and nothing queued", finish, err)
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
			if finish, err := st.FinishPodReplacement(ctx, "legion", rootIssue, "launch-volume", nil, nil); err != nil || !finish.Found {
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
			var handed []PodReplacement
			moved := []byte(`{"moved": "round-a"}`)
			var onto []string
			var yield func(onto PodReplacement, both []PodReplacement) ([]byte, error)
			if tc.yield {
				yield = func(to PodReplacement, both []PodReplacement) ([]byte, error) {
					names := make([]string, 0, len(both))
					for _, r := range both {
						names = append(names, r.Operation)
					}
					onto = append(onto, to.Operation+"<-"+strings.Join(names, ","))
					return moved, nil
				}
			}
			finish, err := st.FinishPodReplacement(ctx, "legion", rootIssue, tc.operation, yield, workspaceTaken(t, &handed))
			if err != nil || !finish.Found {
				t.Fatalf("the finish of %s = %+v, %v; want its record found", tc.operation, finish, err)
			}
			took := make([]string, 0, len(finish.Took))
			for _, r := range finish.Took {
				took = append(took, r.Operation)
			}
			if yielded := len(tc.took) == 0; !slices.Equal(took, tc.took) || finish.Yielded != yielded || finish.Told == yielded {
				t.Errorf("the finish of %s took %v, yielded %t and told %t; want it to take %v, yield %t and tell %t",
					tc.operation, took, finish.Yielded, finish.Told, tc.took, yielded, !yielded)
			}
			if len(handed) != len(finish.Took) || len(handed) > 0 && handed[0].Operation != took[0] {
				t.Errorf("the notice was asked for with %d records, want every record the finish took, %v, oldest first", len(handed), took)
			}
			if standing := operationsStanding(t, st); !slices.Equal(standing, tc.standing) {
				t.Errorf("records standing once %s is finished = %v, want %v", tc.operation, standing, tc.standing)
			}
			if queued, want := workspaceTakenQueued(t, st), len(tc.took) > 0; (queued == 1) != want || queued > 1 {
				t.Errorf("workspace-taken notices queued = %d, want one only where the finish took its records", queued)
			}
			wantOnto := []string(nil)
			if finish.Yielded {
				wantOnto = []string{"launch-volume<-launch-volume," + tc.operation}
				var record string
				if err := st.Pool().QueryRow(ctx, `select record::text from pod_replacements where operation = 'launch-volume'`).Scan(&record); err != nil || record != `{"moved": "round-a"}` {
					t.Errorf("the record of launch-volume after the yield = %q, %v; want the record the yield answered, %s", record, err, moved)
				}
			}
			if !slices.Equal(onto, wantOnto) {
				t.Errorf("the yield was asked %v, want %v", onto, wantOnto)
			}
		})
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
		finish, err := st.FinishPodReplacement(ctx, "legion", rootIssue, "round-b", nil, nil)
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

func workspaceTaken(t *testing.T, handed *[]PodReplacement) func([]PodReplacement) (*IdleReleaseRow, error) {
	t.Helper()
	row, err := record.NewOutboxRow(rootIssue, record.Notice{Kind: record.WorkspaceTakenNotice, Role: claim.RoleArchitect,
		Reason: "The pod is gone."}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return func(took []PodReplacement) (*IdleReleaseRow, error) {
		if handed != nil {
			*handed = took
		}
		return &IdleReleaseRow{Kind: string(row.Kind), Payload: row.Payload}, nil
	}
}

func workspaceTakenQueued(t *testing.T, st *Store) int {
	t.Helper()
	var queued int
	if err := st.Pool().QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'workspace-taken'`,
		rootIssue).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	return queued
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
