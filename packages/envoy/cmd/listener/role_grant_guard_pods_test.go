package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func machineRenewalFailures() []store.OpenOption {
	return []store.OpenOption{store.WithSharedRenewalFailures(bus.ListenerDurable("test-machine"), contracts.SessionLiveWindow)}
}

func awaitMachineRenewalFailure(t *testing.T, pod *grantGuardRig, role, holder string) {
	t.Helper()
	testwait.Until(t, "pod B to read the renewal failure pod A recorded", func() (string, bool) {
		failure, failed, err := pod.deps.registry.RenewalFailedFor(testwait.Context(t), role, holder, pod.liveWindow())
		return fmt.Sprintf("%+v, %v, %v", failure, failed, err), err == nil && failed
	})
}

type machinePods struct {
	a, b *grantGuardRig
}

func newMachinePods(t *testing.T, holder, role string) machinePods {
	t.Helper()
	clock := &listenerClock{now: time.Now()}
	a := newGrantGuardRigOn(t, setupPublishTestClient(t), clock, machineRenewalFailures()...)
	if _, err := openListenerState(t.Context(), a.client.Conn, 1, listenerStateRequestWait); err != nil {
		t.Fatalf("open the listener state bucket: %v", err)
	}
	b := newGrantGuardRigOn(t, setupPublishTestClient(t), clock, machineRenewalFailures()...)
	a.seed(t, holder, role)
	a.failRenewal(t, holder, role)
	a.ageClaim(t, role, 2*a.liveWindow())
	a.passEpoch(a.storedClaim(t, role).HolderEpoch())
	return machinePods{a: a, b: b}
}

func TestEachPodOfTheMachineRefusesTheSecondProcessWhileTheHoldersRenewalsFail(t *testing.T) {
	t.Parallel()
	const (
		holder = "ses_grant_guard_pods"
		role   = "guard-pods-renewal-failed"
	)
	pods := newMachinePods(t, holder, role)
	awaitMachineRenewalFailure(t, pods.b, role, holder)
	requireGuardState(t, pods.b.deps.registry, role, holder, pods.b.liveWindow(), true, true, false)

	atA := pods.a.claim(t, holder, role, secondProcess)
	atB := pods.b.claim(t, holder, role, secondProcess)

	if atA.Code != http.StatusConflict || atB.Code != http.StatusConflict {
		t.Fatalf("the second process's claim answered %d at pod A, whose renewals failed, and %d at pod B; want 409 from both", atA.Code, atB.Code)
	}
	arm := fmt.Sprintf("role %s's renewal for %s failed at", role, holder)
	for pod, answered := range map[string]*httptest.ResponseRecorder{"A": atA, "B": atB} {
		answer := requireGuardRefusal(t, answered, role, holder, arm)
		if strings.Contains(answer.Error, "on this listener") || !strings.Contains(answer.Error, errRoleBucketReadFailed.Error()) {
			t.Errorf("pod %s's refusal reads %q; want it to quote the renewal's failure %q and not to say it failed on this listener", pod, answer.Error, errRoleBucketReadFailed)
		}
	}
	pods.b.requireHeldBy(t, role, holdingProcess, "a claim refused writes nothing")
}

func TestAPodThatCannotReadTheMachinesRenewalFailuresGrantsNothing(t *testing.T) {
	t.Parallel()
	const (
		holder = "ses_grant_guard_pods_unread"
		role   = "guard-pods-shared-unread"
	)
	pods := newMachinePods(t, holder, role)
	awaitMachineRenewalFailure(t, pods.b, role, holder)
	if err := pods.a.client.JS().DeleteKeyValue(bus.ListenerStateBucket); err != nil {
		t.Fatalf("delete the listener state bucket: %v", err)
	}

	recorder := pods.b.claim(t, holder, role, secondProcess)

	if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" || !strings.Contains(recorder.Body.String(), "shared record") {
		t.Fatalf("the claim at the pod that cannot read the shared record answered %d, Retry-After %q: %s; want 503 with Retry-After 1 naming the failed read",
			recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String())
	}
	pods.b.requireHeldBy(t, role, holdingProcess, "a claim the guard could not decide writes nothing")
}
