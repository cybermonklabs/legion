package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// podReleaseRecords is every release, resume and hold the rig's project has recorded.
func (r *idleRig) records(t *testing.T) store.PodReleaseRecords {
	t.Helper()
	records, err := r.st.PodReleaseRecords(context.Background(), "legion", time.Time{})
	if err != nil {
		t.Fatalf("read the release records: %v", err)
	}
	return records
}

// A completed release is recorded with the run it released and the roles whose claims it
// suspended, so a deployment can count what release did without reading the daemon's log.
func TestAReleaseRecordsItsRunAndItsRoles(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)

	seedHistoricalIdleRelease(t, rig.w, rig.issue.Key)
	// Nothing is recorded until the release completes: the record is the teardown's to write.
	if records := rig.records(t); len(records.Releases) != 0 {
		t.Fatalf("releases recorded before the teardown = %+v, want none", records.Releases)
	}
	rig.drain(t)

	records := rig.records(t)
	if len(records.Releases) != 1 {
		t.Fatalf("releases = %+v, want the one the teardown completed", records.Releases)
	}
	recorded := records.Releases[0]
	if recorded.Project != "legion" || recorded.Issue != rig.issue.Key || recorded.Generation != 1 {
		t.Errorf("release = %+v, want %s at generation 1 of legion", recorded, rig.issue.Key)
	}
	if len(recorded.Roles) != 1 || recorded.Roles[0] != "implementer" {
		t.Errorf("release roles = %v, want the one role whose claim it suspended", recorded.Roles)
	}
	// No release saves the workspace's unpushed work: the check found none, and the record's
	// bundle bytes, which an earlier release filled, stay zero.
	if recorded.BundleBytes != 0 {
		t.Errorf("release bundle = %d bytes, want none: no release saves a bundle", recorded.BundleBytes)
	}
	if recorded.At.IsZero() {
		t.Error("the release was recorded with no time")
	}
	if len(records.Holds) != 0 {
		t.Errorf("holds = %+v, want none: the pod was released, not kept", records.Holds)
	}
}

// A release records the roles its own stops suspended and no others. A pod can hold a claim an
// earlier release left `released` and no wake has brought back, and counting that claim here
// would charge this release with a role it never touched — and charge a reader of the records
// for the hours that role's pod was gone twice over.
func TestAReleaseRecordsNoRoleAnEarlierReleaseSuspended(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	rig.releasedArchitect(t)

	seedHistoricalIdleRelease(t, rig.w, rig.issue.Key)
	rig.drain(t)

	records := rig.records(t)
	if len(records.Releases) != 1 {
		t.Fatalf("releases = %+v, want the one the teardown completed", records.Releases)
	}
	if roles := records.Releases[0].Roles; len(roles) != 1 || roles[0] != "implementer" {
		t.Fatalf("release roles = %v, want the one role this release's stop suspended", roles)
	}
}

// A release the check could not finish keeps the pod, and the reason it read is recorded as a hold
// in the same vocabulary the tick uses.
func TestAReleaseThatCouldNotFinishRecordsItsHold(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	rig.rt.FailWorkspaceWork(rig.issue.Key, errors.New("the launcher is gone"))

	seedHistoricalIdleRelease(t, rig.w, rig.issue.Key)
	rig.drain(t)

	records := rig.records(t)
	if len(records.Releases) != 0 {
		t.Fatalf("releases = %+v, want none: the release did not finish", records.Releases)
	}
	if len(records.Holds) != 1 || records.Holds[0].Reason != workflow.IdleHoldWorkspaceUnread.String() {
		t.Fatalf("holds = %+v, want the one %s", records.Holds, workflow.IdleHoldWorkspaceUnread)
	}
}
