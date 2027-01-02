package daemon

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestTheActorOwnerStoreRecordsARecoveryWithItsTransition(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	putOutboxIssue(t, pool, record.NewStore(), record.Issue{Key: "TEST-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testpg.Project, Tree: "TEST-1", Title: "TEST-1", Phase: phase.Planning, Generation: 1, Status: "in_progress"})
	owners := actorOwners{st: st, project: testpg.Project}
	reserved, _, err := owners.Reserve(ctx, actors.Owner{Atespace: "legion-test", Name: "test-1-aaaaaaaa", RequestID: uuid.NewString(), Kind: actors.OwnerIssue,
		Key: "TEST-1", Template: "legion-issue"})
	if err != nil {
		t.Fatal(err)
	}
	bound, err := owners.Bind(ctx, "legion-test", reserved.Name, "uid-1")
	if err != nil {
		t.Fatal(err)
	}
	owner, sleep, fresh, err := owners.Recovery(ctx, "uid-1")
	if err != nil {
		t.Fatal(err)
	}
	if owner.Revision != bound.Revision || sleep.Suspended || sleep.Transition != "" || sleep.Phase != "" || len(sleep.Opens) != 0 || sleep.ResumeOwed ||
		fresh.Saved || fresh.Version != "" || fresh.Worker != (actors.Worker{}) || len(fresh.Restarts) != 0 || fresh.Template != "legion-issue" ||
		fresh.Snapshot != "" || fresh.Owed != "" || fresh.Target != "" || fresh.TemplateUIDs != nil {
		t.Fatalf("the recovery of a new record is %+v, %+v, %+v; want nothing recorded", owner, sleep, fresh)
	}
	at := time.Date(2027, 1, 1, 21, 0, 0, 0, time.UTC)
	want := actors.Recovery{
		Template: "legion-issue-cold", Saved: true, Version: "41",
		Worker: actors.Worker{Activation: "act-1", Boot: "act-0", Before: "act-prev", Template: "legion-issue", NodeUID: "node-uid", Project: "p", Zone: "z", Instance: "gke-1", InstanceID: 9,
			Placement: substrate.Placement{Namespace: "workers", Pod: "worker-a", PodUID: "pod-uid", Node: "node-a", Worker: "worker-a", Epoch: 3},
			Started:   at.Add(-time.Hour), Finished: at.Add(-time.Minute), DrainBy: at.Add(30 * time.Minute)},
		Restarts: []actors.Restart{{Cause: actors.CauseCrashed, Cold: true, Transition: "recover/crashed/uid-1/x", Request: "start-1", At: at, Pending: true}},
		Snapshot: "legion-issue", Owed: actors.CauseRelease, Target: "legion-issue-next",
		TemplateUIDs: map[string]string{"legion-issue": "template-uid-1", "legion-issue-cold": "template-uid-2"},
	}
	moving := actors.Sleep{Suspended: true, Transition: "move/release/uid-1/y", Phase: actors.PhaseMoving, Opens: []string{"token-1"}, ResumeOwed: true}
	recorded, err := owners.RecordRecovery(ctx, "uid-1", bound.Revision, moving, want)
	if err != nil || recorded.Revision == bound.Revision || recorded.Template != want.Template {
		t.Fatalf("RecordRecovery = %+v, %v; want a new revision on template %s", recorded, err, want.Template)
	}
	if _, err := owners.RecordRecovery(ctx, "uid-1", bound.Revision, actors.Sleep{}, want); !errors.Is(err, actors.ErrOwnerChanged) {
		t.Fatalf("RecordRecovery at a stale revision = %v, want ErrOwnerChanged", err)
	}
	_, sleep, got, err := owners.Recovery(ctx, "uid-1")
	if err != nil {
		t.Fatal(err)
	}
	if sleep.Suspended != moving.Suspended || sleep.Transition != moving.Transition || sleep.Phase != moving.Phase || !slices.Equal(sleep.Opens, moving.Opens) ||
		sleep.ResumeOwed != moving.ResumeOwed || got.Template != want.Template || got.Saved != want.Saved || got.Version != want.Version ||
		got.Worker != want.Worker || got.Snapshot != want.Snapshot || got.Owed != want.Owed || len(got.Restarts) != 1 ||
		got.Restarts[0].Cause != actors.CauseCrashed || !got.Restarts[0].At.Equal(at) || !got.Restarts[0].Cold || got.Restarts[0].Request != "start-1" ||
		!got.Restarts[0].Pending || got.Target != want.Target || !maps.Equal(got.TemplateUIDs, want.TemplateUIDs) {
		t.Fatalf("the recovery read back is %+v in %+v, want %+v in %+v", got, sleep, want, moving)
	}
	if _, err := owners.RecordRecovery(ctx, "uid-1", recorded.Revision, actors.Sleep{}, actors.Recovery{Version: "not a version"}); err == nil {
		t.Fatal("RecordRecovery took an actor version that is not a metadata version")
	}
}
