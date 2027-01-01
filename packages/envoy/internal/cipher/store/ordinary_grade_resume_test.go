package store_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ordinarygrade"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
)

func TestOrdinaryGradeObservationResumesOnlyTheExactSavedClosure(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	ctx := t.Context()
	resumer, ok := any(st).(interface {
		ResumeOrdinaryGradeObservation(context.Context, string, string, string) (ordinarygrade.ForwardContinuation, error)
	})
	if !ok {
		t.Fatal("the observation store cannot resume a saved closure")
	}
	admission := claimObservationInstall(t, st, ordinaryInstallClaim())
	previous, pending := makeObservation(t, st, admission), makeObservation(t, st, admission)
	unclosed := makeObservation(t, st, admission)
	_, err := resumer.ResumeOrdinaryGradeObservation(ctx, admission.AdmissionID,
		pending.Scope.ObservationID, unclosed.Scope.ObservationID)
	requireObservationDenied(t, err)

	activityPath, rows := observationActivity(previous.Scope)
	at := previous.Scope.Boundary.At.Add(time.Second)
	mid, tip := strings.Repeat("d", 40), strings.Repeat("e", 40)
	rows = append([]map[string]any{
		{"id": "newest", "ref": previous.Scope.Ref, "before": mid, "after": tip, "activity_type": "push", "timestamp": at},
		{"id": "middle", "ref": previous.Scope.Ref, "before": previous.Scope.Boundary.After, "after": mid,
			"activity_type": "push", "timestamp": at},
	}, rows...)
	for _, step := range []struct {
		target string
		answer any
	}{
		{activityPath, rows},
		{"/git/ref/" + strings.TrimPrefix(previous.Scope.Ref, "refs/"), map[string]any{
			"ref": previous.Scope.Ref, "object": map[string]any{"type": "commit", "sha": tip},
		}},
		{activityPath, rows},
	} {
		lease := reserveObservation(t, st, previous.Scope)
		next := observationSuccessor(t, lease, step.target, step.answer)
		if err := st.FinishOrdinaryGradeObservation(ctx, lease, next); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.Pool.Exec(ctx, `update ordinary_grade_observations set expires_at = clock_timestamp() - interval '1 second'
		where observation_id = $1`, previous.Scope.ObservationID); err != nil {
		t.Fatal(err)
	}

	result, err := resumer.ResumeOrdinaryGradeObservation(ctx, admission.AdmissionID,
		pending.Scope.ObservationID, previous.Scope.ObservationID)
	if err != nil {
		t.Fatal(err)
	}
	if result.RepositoryID != previous.Scope.RepositoryID || result.Ref != previous.Scope.Ref || result.Push.ID != "middle" ||
		result.Position != 2 || result.Tip != tip || !result.Cutoff.Equal(previous.Scope.Cutoff) {
		t.Fatalf("resumed boundary = %+v, want middle push at position 2 with tip %s", result, tip)
	}
	lease := reserveObservation(t, st, pending.Scope)
	if lease.Scope.Boundary != result.Push || lease.Scope.BoundaryPosition != 2 {
		t.Fatalf("reserved resume scope = %+v, want the returned push and position 2", lease.Scope)
	}
	forward, err := ordinarygrade.NewForward(lease.Scope)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := forward.Authorize(lease.Envelope, ordinarygrade.ForwardRequest{
		AdmissionID: admission.AdmissionID, ObservationID: pending.Scope.ObservationID, Method: http.MethodGet,
		Target: "/repos/" + pending.Scope.Repository + activityPath, StartedAt: pending.Scope.Cutoff,
	}); err != nil {
		t.Fatalf("the original ticket cannot start its bounded activity read: %v", err)
	}
	if err := st.AbortOrdinaryGradeObservation(ctx, lease); err != nil {
		t.Fatal(err)
	}
	second, err := resumer.ResumeOrdinaryGradeObservation(ctx, admission.AdmissionID,
		pending.Scope.ObservationID, previous.Scope.ObservationID)
	if err != nil || second != result {
		t.Fatalf("identical resume = %+v, %v; want %+v", second, err, result)
	}
	closeObservationActivity(t, st, unclosed.Scope)
	_, err = resumer.ResumeOrdinaryGradeObservation(ctx, admission.AdmissionID,
		pending.Scope.ObservationID, unclosed.Scope.ObservationID)
	requireObservationDenied(t, err)
}
