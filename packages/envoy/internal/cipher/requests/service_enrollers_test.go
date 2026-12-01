package requests

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
)

// TestADaemonEnrolledWorkerPodAsksAsItsService pins BROKER_SERVICE_ENROLLERS at a request, on the
// settings Legion's worker split leaves: the pod's launcher credential logs in as legion-daemon,
// and BROKER_SERVICES binds the pod's account to legion-worker and no account to legion-daemon.
// Two shared agent-tier secrets list one service each, so a pod a list names is granted at once:
// WORKER_KEY lists legion-worker alone and DAEMON_KEY legion-daemon alone. The policy registers
// both services, since a requesters entry names a registered service. With
// legion-daemon=legion-worker listed, the pod asks as legion-worker: DAEMON_KEY is denied
// requester-not-listed, while WORKER_KEY is granted and its request.created audit row names the
// service legion-worker. With the setting unset, the pod asks as no service, as before, and
// WORKER_KEY is denied requester-not-listed. The two negative controls it catches, each at the
// request it names, since DAEMON_KEY is asked for first: a requester that gives such a pod the
// service of the login that enrolled it (DAEMON_KEY is served), and one that keeps the rule from
// before the setting (WORKER_KEY is refused with the setting listed).
func TestADaemonEnrolledWorkerPodAsksAsItsService(t *testing.T) {
	t.Parallel()
	const (
		daemonService = "legion-daemon"
		workerService = "legion-worker"
		workerAccount = "system:serviceaccount:legion:legion-worker"
		workerKey     = "WORKER_KEY"
		daemonKey     = "DAEMON_KEY"
	)
	ctx := context.Background()
	m, _, _, _ := newFixture(t)
	fixtureStore(m).Put(listedSecret(workerKey, policy.OwnerShared, policy.TierAgent, workerService))
	fixtureStore(m).Put(listedSecret(daemonKey, policy.OwnerShared, policy.TierAgent, daemonService))
	m.Policy = policytest.Current(t, fixtureStore(m), fixtureService, workerService, daemonService)
	m.ServicesByAccount = map[string]string{workerAccount: workerService}

	t.Run("legion-daemon=legion-worker listed", func(t *testing.T) {
		m.ServiceEnrollers = map[string][]string{daemonService: {workerService}}
		pod, podKey := newServiceEnrollment(t, m.Store, daemonService, workerAccount, "pod-listed-"+t.Name())
		const want = daemonKey + ": " + policy.ReasonRequesterNotListed
		denied, err := m.Create(ctx, pod, signRequestFor(t, m, podKey, anHour, daemonKey), "")
		if err != nil || denied.State != "denied" || denied.GrantID != nil {
			t.Fatalf("Create(%s, the setting listing legion-daemon=legion-worker) = %+v, %v; want it denied with no grant: the pod asks as legion-worker, never as legion-daemon", daemonKey, denied, err)
		}
		if denied.Detail == nil || *denied.Detail != want {
			t.Fatalf("the denied request's detail = %v, want %q", denied.Detail, want)
		}
		granted, err := m.Create(ctx, pod, signRequestFor(t, m, podKey, anHour, workerKey), "")
		if err != nil || granted.State != "granted" || granted.GrantID == nil {
			t.Fatalf("Create(%s, the setting listing legion-daemon=legion-worker) = %+v, %v; want it granted at once to the pod that asks as legion-worker", workerKey, granted, err)
		}
		if state, person, service := createdAudit(t, m, granted.ID); state != "granted" || person != "" || service != workerService {
			t.Fatalf("request.created audit = state %q person %q service %q; want granted to no person, service %q", state, person, service, workerService)
		}
	})

	t.Run("the setting unset", func(t *testing.T) {
		m.ServiceEnrollers = nil
		pod, podKey := newServiceEnrollment(t, m.Store, daemonService, workerAccount, "pod-unset-"+t.Name())
		const want = workerKey + ": " + policy.ReasonRequesterNotListed
		denied, err := m.Create(ctx, pod, signRequestFor(t, m, podKey, anHour, workerKey), "")
		if err != nil || denied.State != "denied" || denied.GrantID != nil {
			t.Fatalf("Create(%s, the setting unset) = %+v, %v; want it denied with no grant: the pod asks as no service", workerKey, denied, err)
		}
		if denied.Detail == nil || *denied.Detail != want {
			t.Fatalf("the denied request's detail = %v, want %q", denied.Detail, want)
		}
	})
}

// TestAPodOfAnUnlistedLoginAsksAsNoService pins the rest of R2 while BROKER_SERVICE_ENROLLERS is
// set: legion-daemon=legion-worker gives legion-worker only to a pod whose launcher credential logs
// in as legion-daemon. A pod whose account BROKER_SERVICES binds to legion-worker, and whose
// launcher credential logs in as other-launcher, which the setting lists for no service, asks as
// no service, so WORKER_KEY is denied requester-not-listed. Such an enrolment is reachable without
// the setting's help: a service's login a person approved carries no subject and so is held to
// no launcher rule at Create (enroll.Service.podUnderTokenLogin), and a pod other-launcher enrolled
// while the setting listed other-launcher=legion-worker outlives that entry. The same account
// under a legion-daemon login is granted WORKER_KEY in the same fixture, so the denial is the
// launcher's service and nothing else. It catches a requester that admits the pod service of any
// entry rather than of the entries of the launcher's own service.
func TestAPodOfAnUnlistedLoginAsksAsNoService(t *testing.T) {
	t.Parallel()
	const (
		daemonService = "legion-daemon"
		workerService = "legion-worker"
		otherService  = "other-launcher"
		workerAccount = "system:serviceaccount:legion:legion-worker"
		workerKey     = "WORKER_KEY"
	)
	ctx := context.Background()
	m, _, _, _ := newFixture(t)
	fixtureStore(m).Put(listedSecret(workerKey, policy.OwnerShared, policy.TierAgent, workerService))
	m.Policy = policytest.Current(t, fixtureStore(m), fixtureService, workerService, daemonService)
	m.ServicesByAccount = map[string]string{workerAccount: workerService}
	m.ServiceEnrollers = map[string][]string{daemonService: {workerService}}

	unlisted, unlistedKey := newServiceEnrollment(t, m.Store, otherService, workerAccount, "pod-other-launcher")
	const want = workerKey + ": " + policy.ReasonRequesterNotListed
	denied, err := m.Create(ctx, unlisted, signRequestFor(t, m, unlistedKey, anHour, workerKey), "")
	if err != nil || denied.State != "denied" || denied.GrantID != nil {
		t.Fatalf("Create(%s, a pod other-launcher enrolled, the setting listing legion-daemon=legion-worker alone) = %+v, %v; want it denied with no grant: the pod asks as no service", workerKey, denied, err)
	}
	if denied.Detail == nil || *denied.Detail != want {
		t.Fatalf("the denied request's detail = %v, want %q", denied.Detail, want)
	}

	listed, listedKey := newServiceEnrollment(t, m.Store, daemonService, workerAccount, "pod-legion-daemon")
	granted, err := m.Create(ctx, listed, signRequestFor(t, m, listedKey, anHour, workerKey), "")
	if err != nil || granted.State != "granted" || granted.GrantID == nil {
		t.Fatalf("Create(%s, a pod legion-daemon enrolled) = %+v, %v; want it granted at once to the pod that asks as legion-worker", workerKey, granted, err)
	}
}
