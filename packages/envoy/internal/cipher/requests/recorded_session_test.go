package requests

import (
	"context"
	"testing"
)

// TestARecordNamesTheSessionItsEnrollmentRecorded is what a pod's approval card reads beside the
// session the broker names the pod: the agent session its enrollment recorded from the pod's
// Sandbox (enrollments.recorded_session), on GET /v1/pending's list and on the record's page. A
// record of an enrollment that recorded none names none.
func TestARecordNamesTheSessionItsEnrollmentRecorded(t *testing.T) {
	t.Parallel()
	m, enr, key, approver := newFixture(t)
	ctx := context.Background()
	const recorded = "01a2aaff-6b5d-7d5c-b23f-600ddf39e192"
	if _, err := m.Store.Pool.Exec(ctx, `update enrollments set session_id=$2, recorded_session=$3 where id=$1`, enr, "pod/uid-1", recorded); err != nil {
		t.Fatalf("set the enrollment's sessions: %v", err)
	}
	pending, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it", "DEEL_API_KEY"), "")
	if err != nil || pending.RecordID == nil {
		t.Fatalf("Create = %+v, %v", pending, err)
	}

	detail, err := m.ReadRecord(ctx, *pending.RecordID)
	if err != nil || detail.Session.Enrollment != "pod/uid-1" || detail.Session.Recorded != recorded {
		t.Fatalf("ReadRecord.Session = %+v, %v; want enrollment pod/uid-1 and recorded %s", detail.Session, err, recorded)
	}
	listed, err := m.PendingForApprover(ctx, approver, PendingStates{})
	if err != nil {
		t.Fatalf("PendingForApprover: %v", err)
	}
	found := false
	for _, p := range listed {
		if p.RecordID == *pending.RecordID {
			found = true
			if p.Session.Recorded != recorded {
				t.Errorf("PendingForApprover's row session = %+v, want recorded %s", p.Session, recorded)
			}
		}
	}
	if !found {
		t.Fatalf("PendingForApprover(%s) = %+v, want record %s listed", approver, listed, *pending.RecordID)
	}

	if _, err := m.Store.Pool.Exec(ctx, `update enrollments set recorded_session=null where id=$1`, enr); err != nil {
		t.Fatal(err)
	}
	if detail, err := m.ReadRecord(ctx, *pending.RecordID); err != nil || detail.Session.Recorded != "" {
		t.Fatalf("control: ReadRecord.Session once the enrollment records none = %+v, %v; want no recorded session", detail.Session, err)
	}
}
