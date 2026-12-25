package enroll

import (
	"context"
	"encoding/json"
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
