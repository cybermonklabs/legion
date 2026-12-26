package api_test

import (
	"crypto/ecdsa"
	"net/http"
	"testing"
)

// TestThePendingListNamesTheSessionAPodsSandboxRecords is the Inbox row's half of a person's
// pod's approval card: GET /v1/pending names, beside the session the broker gives the pod, the
// agent session its enrollment recorded from the pod's Sandbox, and names none for an enrollment
// that recorded none.
func TestThePendingListNamesTheSessionAPodsSandboxRecords(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	const recorded = "01a2aaff-6b5d-7d5c-b23f-600ddf39e192"
	pod, podKey := ts.newSessionEnrollment(t, "session-"+t.Name()+"-pod", testApprover)
	other, otherKey := ts.newSessionEnrollment(t, "session-"+t.Name()+"-other", testApprover)
	if _, err := ts.Store.Pool.Exec(t.Context(), `update enrollments set recorded_session=$2 where id=$1`, pod, recorded); err != nil {
		t.Fatal(err)
	}
	records := map[string]string{}
	for _, enr := range []struct {
		who, id string
		key     *ecdsa.PrivateKey
	}{{"pod", pod, podKey}, {"other", other, otherKey}} {
		status, body := ts.session(t, enr.key, enr.id, http.MethodPost, "/v1/requests",
			map[string]any{"request": signAgentSecretRequest(t, enr.key, ts.URL, "need it", "DEEL_API_KEY"), "session_id": nil})
		if status != http.StatusOK {
			t.Fatalf("POST /v1/requests (%s) = %d: %s", enr.who, status, body)
		}
		created := decode[wireCreateRequestResponse](t, body)
		if created.RecordID == nil {
			t.Fatalf("POST /v1/requests (%s) = %+v, want a pending record", enr.who, created)
		}
		records[*created.RecordID] = enr.who
	}

	status, body := ts.ui(t, http.MethodGet, "/v1/pending?approver="+testApprover, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /v1/pending = %d: %s", status, body)
	}
	seen := 0
	for _, p := range decode[struct {
		Pending []wirePendingEntry `json:"pending"`
	}](t, body).Pending {
		switch records[p.RecordID] {
		case "pod":
			seen++
			if p.Session.Recorded == nil || *p.Session.Recorded != recorded {
				t.Errorf("the pod's row session = %+v, want recorded %s", p.Session, recorded)
			}
		case "other":
			seen++
			if p.Session.Recorded != nil {
				t.Errorf("control: the other enrollment's row session = %+v, want no recorded session", p.Session)
			}
		}
	}
	if seen != 2 {
		t.Fatalf("GET /v1/pending listed %d of the two records: %s", seen, body)
	}
}
