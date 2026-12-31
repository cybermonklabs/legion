package requests

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// TestADaemonEnrolledWorkerPodAsksAsItsService pins BROKER_SERVICE_ENROLLERS at a request, on the
// settings Legion's worker split leaves: the pod's launcher credential logs in as legion-daemon,
// and BROKER_SERVICES binds the pod's account to legion-worker and no account to legion-daemon.
// Two shared agent-tier secrets list one service each, so a pod a list names is granted at once:
// WORKER_KEY lists legion-worker alone and DAEMON_KEY legion-daemon alone. The policy registers
// both services, since a requesters entry names a registered service. With
// legion-daemon=legion-worker listed, the pod asks as legion-worker: DAEMON_KEY is denied
// requester-not-listed, while WORKER_KEY is granted and its request.created audit row names the
// service legion-worker. With the setting unset, the pod asks as no service, and
// WORKER_KEY is denied requester-not-listed. The two negative controls it catches, each at the
// request it names, since DAEMON_KEY is asked for first: a requester that gives such a pod the
// service of the login that enrolled it (DAEMON_KEY is served), and one that ignores the setting
// (WORKER_KEY is refused with the setting listed).
// If this test fails because it is brittle, delete it.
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
	m.Policy = policytest.Roll(t, m.Policy, fixtureStore(m), m.Store, policytest.ProfilesFile(), fixtureService, workerService, daemonService)
	m.ServicesByAccount = map[string]string{workerAccount: workerService}

	t.Run("legion-daemon=legion-worker listed", func(t *testing.T) {
		configure(t, m, policytest.ProfilesFile(), func(c *policy.Configuration) { c.ServiceEnrollers = map[string]string{daemonService: workerService} })
		pod, podKey := newServiceEnrollment(t, m.Store, daemonService, workerAccount, "pod-listed-"+t.Name())
		const want = daemonKey + ": " + policy.ReasonRequesterNotListed
		denied, err := m.Create(ctx, fixturePrincipal(t, m, pod), signRequestFor(t, m, podKey, anHour, daemonKey), "")
		if err != nil || denied.State != "denied" || denied.GrantID != nil {
			t.Fatalf("Create(%s, the setting listing legion-daemon=legion-worker) = %+v, %v; want it denied with no grant: the pod asks as legion-worker, never as legion-daemon", daemonKey, denied, err)
		}
		if denied.Detail == nil || *denied.Detail != want {
			t.Fatalf("the denied request's detail = %v, want %q", denied.Detail, want)
		}
		granted, err := m.Create(ctx, fixturePrincipal(t, m, pod), signRequestFor(t, m, podKey, anHour, workerKey), "")
		if err != nil || granted.State != "granted" || granted.GrantID == nil {
			t.Fatalf("Create(%s, the setting listing legion-daemon=legion-worker) = %+v, %v; want it granted at once to the pod that asks as legion-worker", workerKey, granted, err)
		}
		if state, person, service := createdAudit(t, m, granted.ID); state != "granted" || person != "" || service != workerService {
			t.Fatalf("request.created audit = state %q person %q service %q; want granted to no person, service %q", state, person, service, workerService)
		}
	})

	t.Run("the setting unset", func(t *testing.T) {
		configure(t, m, policytest.ProfilesFile(), func(c *policy.Configuration) { c.ServiceEnrollers = nil })
		pod, podKey := newServiceEnrollment(t, m.Store, daemonService, workerAccount, "pod-unset-"+t.Name())
		const want = workerKey + ": " + policy.ReasonRequesterNotListed
		denied, err := m.Create(ctx, fixturePrincipal(t, m, pod), signRequestFor(t, m, podKey, anHour, workerKey), "")
		if err != nil || denied.State != "denied" || denied.GrantID != nil {
			t.Fatalf("Create(%s, the setting unset) = %+v, %v; want it denied with no grant: the pod asks as no service", workerKey, denied, err)
		}
		if denied.Detail == nil || *denied.Detail != want {
			t.Fatalf("the denied request's detail = %v, want %q", denied.Detail, want)
		}
	})
}

// TestAPodOfAnUnlistedLoginAsksAsNoService pins, while BROKER_SERVICE_ENROLLERS is set, that
// legion-daemon=legion-worker gives legion-worker only to a pod whose launcher credential logs
// in as legion-daemon. A pod whose account BROKER_SERVICES binds to legion-worker, and whose
// launcher credential logs in as other-launcher, which the setting lists for no service, asks as
// no service, so WORKER_KEY is denied requester-not-listed. Such an enrolment is reachable without
// the setting's help: a service's login a person approved carries no subject and so is held to
// no launcher rule at Create (enroll.Service.podUnderTokenLogin), and a pod other-launcher enrolled
// while the setting listed other-launcher=legion-worker outlives that entry. The same account
// under a legion-daemon login is granted WORKER_KEY in the same fixture, so the denial is the
// launcher's service and nothing else. It catches a requester that admits the pod service of any
// entry rather than of the entries of the launcher's own service.
// If this test fails because it is brittle, delete it.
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
	m.Policy = policytest.Roll(t, m.Policy, fixtureStore(m), m.Store, policytest.ProfilesFile(), fixtureService, workerService, daemonService)
	m.ServicesByAccount = map[string]string{workerAccount: workerService}
	configure(t, m, policytest.ProfilesFile(), func(c *policy.Configuration) { c.ServiceEnrollers = map[string]string{daemonService: workerService} })

	unlisted, unlistedKey := newServiceEnrollment(t, m.Store, otherService, workerAccount, "pod-other-launcher")
	const want = workerKey + ": " + policy.ReasonRequesterNotListed
	denied, err := m.Create(ctx, fixturePrincipal(t, m, unlisted), signRequestFor(t, m, unlistedKey, anHour, workerKey), "")
	if err != nil || denied.State != "denied" || denied.GrantID != nil {
		t.Fatalf("Create(%s, a pod other-launcher enrolled, the setting listing legion-daemon=legion-worker alone) = %+v, %v; want it denied with no grant: the pod asks as no service", workerKey, denied, err)
	}
	if denied.Detail == nil || *denied.Detail != want {
		t.Fatalf("the denied request's detail = %v, want %q", denied.Detail, want)
	}

	listed, listedKey := newServiceEnrollment(t, m.Store, daemonService, workerAccount, "pod-legion-daemon")
	granted, err := m.Create(ctx, fixturePrincipal(t, m, listed), signRequestFor(t, m, listedKey, anHour, workerKey), "")
	if err != nil || granted.State != "granted" || granted.GrantID == nil {
		t.Fatalf("Create(%s, a pod legion-daemon enrolled) = %+v, %v; want it granted at once to the pod that asks as legion-worker", workerKey, granted, err)
	}
}

// TestTheGitHubAppAnswerLineNamesTheServiceThePodAsksAs pins the two services of
// GitHubAppFieldAnsweredMessage, on the settings Legion's worker split leaves: BROKER_SERVICES
// binds the workers' account to legion-worker and BROKER_SERVICE_ENROLLERS lists
// legion-daemon=legion-worker. For a pod of that account that a legion-daemon login enrolled, the
// line names service=legion-worker, the service the pod asks as and the policy decides under
// (serviceOf), and claimed_service=legion-daemon, the one its launcher credential claims. For a
// pod of the same account that other-launcher enrolled, which the setting lists for no service,
// it names an empty service and claimed_service=other-launcher. Its negative control is a line
// that logs the claimed service as service: the first row then reads service=legion-daemon and
// the second service=other-launcher.
// If this test fails because it is brittle, delete it.
func TestTheGitHubAppAnswerLineNamesTheServiceThePodAsksAs(t *testing.T) {
	t.Parallel()
	const (
		daemonService = "legion-daemon"
		workerService = "legion-worker"
		otherService  = "other-launcher"
		workerAccount = "system:serviceaccount:legion:legion-worker"
	)
	loader := policytest.Loader(memory.New(), workerService, daemonService)
	loader.Configuration.ServiceEnrollers = map[string]string{daemonService: workerService}
	current, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	m := &Machine{Policy: current, ServicesByAccount: map[string]string{workerAccount: workerService}}
	for _, row := range []struct {
		name            string
		launcherService string
		wantService     string
	}{
		{name: "a pod legion-daemon enrolled", launcherService: daemonService, wantService: workerService},
		{name: "a pod a login the setting lists nothing for enrolled", launcherService: otherService, wantService: ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			capture := captureRecords(m)
			launcherService, account := row.launcherService, workerAccount
			pod := enrollmentRow{ID: "pod-of-" + row.launcherService, Kind: "pod", Service: &launcherService, Subject: &account}
			m.logGitHubAppAnswer(context.Background(), "request", "LEGION_IMPLEMENT_APP", "GITHUB_READ", m.principalOf(m.live(), pod), pod,
				GitHubAppNarrowing{Owner: "example-org", ReadOnly: true}, "request", "request-of-"+row.launcherService)

			lines := loggedLines(t, capture, GitHubAppFieldAnsweredMessage)
			if len(lines) != 1 {
				t.Fatalf("%q was logged %d times, want once: %+v", GitHubAppFieldAnsweredMessage, len(lines), lines)
			}
			line := lines[0]
			if line.level != slog.LevelInfo {
				t.Errorf("%q was logged at %s, want INFO", GitHubAppFieldAnsweredMessage, line.level)
			}
			if got, has := line.attrs["service"]; !has || got != row.wantService {
				t.Errorf("the line's service = %v (present %t), want %q: the service the pod asks as, never its launcher's claim %q", got, has, row.wantService, row.launcherService)
			}
			if got, has := line.attrs["claimed_service"]; !has || got != row.launcherService {
				t.Errorf("the line's claimed_service = %v (present %t), want %q, the service the pod's launcher credential claims", got, has, row.launcherService)
			}
			if got := line.attrs["enrollment"]; got != pod.ID {
				t.Errorf("the line's enrollment = %v, want %q", got, pod.ID)
			}
		})
	}
}
