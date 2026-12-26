package enroll

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/podperson/podpersontest"
)

// TestAPersonsPodEnrollmentRecordsTheSessionItsSandboxRecords is the record a person's pod's
// approval card reads beside pod/<pod UID>: the agent session the session watch recorded on the
// pod's controller Sandbox, which the cluster proves for a pod created after its namespace's
// cutoff. A Sandbox with no such record, and a pod created before the cutoff, record none.
func TestAPersonsPodEnrollmentRecordsTheSessionItsSandboxRecords(t *testing.T) {
	r := newPodPersonRig(t)
	cutoff := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	r.svc.Persons.SandboxAttestedAfter = map[string]time.Time{"engineering": cutoff}
	const recorded = "01a2aaff-6b5d-7d5c-b23f-600ddf39e192"
	for _, c := range []struct {
		name, podUID string
		created      time.Time
		annotations  map[string]string
		want         *string
	}{
		{"a Sandbox that records a session", "uid-recorded", cutoff.Add(time.Minute),
			map[string]string{podperson.RecordedSessionAnnotation: recorded}, new(recorded)},
		{"a Sandbox that records none", "uid-unrecorded", cutoff.Add(time.Minute), nil, nil},
		{"a pod created before the cutoff", "uid-early", cutoff.Add(-time.Minute),
			map[string]string{podperson.RecordedSessionAnnotation: recorded}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			podName := "agent-session-" + c.podUID
			box := podperson.Sandbox{APIVersion: podperson.SandboxAPIVersion, Kind: podperson.SandboxKind, Name: podName,
				UID: "sandbox-" + c.podUID, Annotations: c.annotations}
			token := r.sandboxPod(t, podName, c.podUID, ownerLocal(adaPerson), c.created, box)
			enr, err := r.enroll(r.login(t, adaPerson, podName, c.podUID), token, c.podUID, nil)
			if err != nil {
				t.Fatalf("Create(ada's pod %s) = %v, want it enrolled", podName, err)
			}
			var got *string
			if err := r.svc.Store.Pool.QueryRow(context.Background(), `select recorded_session from enrollments where id=$1`, enr.ID).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if (got == nil) != (c.want == nil) || got != nil && *got != *c.want {
				t.Errorf("the enrollment's recorded_session = %v, want %v", shown(got), shown(c.want))
			}
		})
	}
}

// TestAPersonsPodRecordsItsSessionOnceItsSandboxRecordsIt is a fresh pod's order: it enrolls
// before the session watch records its agent session on its Sandbox, so the enrollment records
// none, and its next renewal, or a re-run of its enrollment, records the session the Sandbox holds
// then. The first session recorded stays: a later change of the Sandbox's record moves nothing.
func TestAPersonsPodRecordsItsSessionOnceItsSandboxRecordsIt(t *testing.T) {
	const first, second = "01a2aaff-6b5d-7d5c-b23f-600ddf39e192", "01a2aaff-6b5d-7d5c-b23f-600ddf39e193"
	for _, way := range []string{"renewal", "re-run"} {
		t.Run(way, func(t *testing.T) {
			r := newPodPersonRig(t)
			cutoff := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
			r.svc.Persons.SandboxAttestedAfter = map[string]time.Time{"engineering": cutoff}
			podUID := "uid-" + strings.ReplaceAll(way, "-", "")
			podName := "agent-session-" + podUID
			box := podperson.Sandbox{APIVersion: podperson.SandboxAPIVersion, Kind: podperson.SandboxKind, Name: podName, UID: "sandbox-" + podUID}
			token := r.sandboxPod(t, podName, podUID, ownerLocal(adaPerson), cutoff.Add(time.Minute), box)
			cred := r.login(t, adaPerson, podName, podUID)
			enr, err := r.enroll(cred, token, podUID, nil)
			if err != nil {
				t.Fatalf("Create = %v, want it enrolled", err)
			}
			again := func() {
				t.Helper()
				if way == "renewal" {
					if _, err := r.svc.Renew(context.Background(), enr.ID.String(), token); err != nil {
						t.Fatalf("Renew = %v", err)
					}
					return
				}
				if rerun, err := r.enroll(cred, token, podUID, nil); err != nil || rerun.ID != enr.ID {
					t.Fatalf("a re-run of the enrollment = %+v, %v; want enrollment %s again", rerun, err, enr.ID)
				}
			}
			if got := r.recordedSession(t, enr.ID.String()); got != nil {
				t.Fatalf("before the Sandbox records a session, recorded_session = %s, want none", *got)
			}
			again()
			if got := r.recordedSession(t, enr.ID.String()); got != nil {
				t.Fatalf("control: a %s while the Sandbox records none sets recorded_session = %s", way, *got)
			}
			r.cluster.Annotate("engineering", podName, podperson.RecordedSessionAnnotation, first)
			again()
			if got := r.recordedSession(t, enr.ID.String()); got == nil || *got != first {
				t.Fatalf("after a %s once the Sandbox records %s, recorded_session = %s", way, first, shown(got))
			}
			r.cluster.Annotate("engineering", podName, podperson.RecordedSessionAnnotation, second)
			again()
			if got := r.recordedSession(t, enr.ID.String()); got == nil || *got != first {
				t.Fatalf("after the Sandbox's record moves to %s, recorded_session = %s, want the first, %s", second, shown(got), first)
			}
		})
	}
}

// TestASlowSandboxReadCostsAPodNotItsEnrollment is the Sandbox read's bound: the read only adds
// the recorded session to a pod's approval cards, so a Sandbox read slower than SandboxReadBound
// leaves the enrollment with none, and the enrollment is made in time.
func TestASlowSandboxReadCostsAPodNotItsEnrollment(t *testing.T) {
	r := newPodPersonRig(t)
	cutoff := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	r.svc.Persons.SandboxAttestedAfter = map[string]time.Time{"engineering": cutoff}
	r.svc.Persons.SandboxReadBound = 50 * time.Millisecond
	r.cluster.SlowSandboxes(30 * time.Second)
	const podUID, podName = "uid-slow", "agent-session-uid-slow"
	box := podperson.Sandbox{APIVersion: podperson.SandboxAPIVersion, Kind: podperson.SandboxKind, Name: podName, UID: "sandbox-" + podUID,
		Annotations: map[string]string{podperson.RecordedSessionAnnotation: "01a2aaff-6b5d-7d5c-b23f-600ddf39e192"}}
	token := r.sandboxPod(t, podName, podUID, ownerLocal(adaPerson), cutoff.Add(time.Minute), box)
	started := time.Now()
	enr, err := r.enroll(r.login(t, adaPerson, podName, podUID), token, podUID, nil)
	if took := time.Since(started); err != nil || took > 10*time.Second {
		t.Fatalf("Create under a Sandbox read of 30s = %v after %s; want it enrolled well within the read", err, took)
	}
	if got := r.recordedSession(t, enr.ID.String()); got != nil {
		t.Errorf("recorded_session = %s, want none: the read passed its bound", *got)
	}
}

func (r podPersonRig) recordedSession(t *testing.T, id string) *string {
	t.Helper()
	var got *string
	if err := r.svc.Store.Pool.QueryRow(context.Background(), `select recorded_session from enrollments where id=$1`, id).Scan(&got); err != nil {
		t.Fatal(err)
	}
	return got
}

func (r podPersonRig) sandboxPod(t *testing.T, podName, podUID, owner string, created time.Time, box podperson.Sandbox) string {
	t.Helper()
	claims := r.issuer.Claims(podPersonAccount, testAudience)
	raw, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	var merged map[string]any
	if err := json.Unmarshal(raw, &merged); err != nil {
		t.Fatal(err)
	}
	merged["kubernetes.io"] = map[string]any{"pod": map[string]any{"name": podName, "uid": podUID}}
	token := r.issuer.Mint(t, r.key, merged)
	r.cluster.AddSandboxPod(token, podPersonAccount, "engineering", podName, podUID, podpersontest.Owned(owner), created, box, testAudience)
	return token
}

func shown(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}
