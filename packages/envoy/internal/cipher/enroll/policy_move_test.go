package enroll

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// twoPolicies gives r's service a policy of profile generation 1, whose BROKER_SERVICE_ENROLLERS is
// first, and loads generation 2, whose is second (policiesOf).
func twoPolicies(t *testing.T, r podRig, first, second map[string]string, holds bool) (activate func()) {
	t.Helper()
	enrollers := func(listed map[string]string) func(*policy.Loader) {
		return func(l *policy.Loader) { l.Configuration.ServiceEnrollers = listed }
	}
	return policiesOf(t, r.svc, enrollers(first), enrollers(second), holds)
}

// policiesOf gives svc a policy of profile generation 1, whose loader first sets, and loads
// generation 2, whose loader second sets, held prepared where holds is true. It answers what
// activates generation 2, as another process does.
func policiesOf(t *testing.T, svc *Service, first, second func(*policy.Loader), holds bool) (activate func()) {
	t.Helper()
	secrets := memory.New(policytest.Secret("KEY", policy.OwnerShared, policy.TierAgent, "v"))
	loader := func(generation int, set func(*policy.Loader)) policy.Loader {
		loader := policytest.Loader(secrets)
		set(&loader)
		loader.Profiles = policytest.Profiles(t, fmt.Sprintf(`{"generation":%d,"profiles":[]}`, generation))
		return policytest.Bind(loader, svc.Store)
	}
	serving, err := policy.NewCurrentOn(t.Context(), loader(1, first), 24*time.Hour, nil)
	if err != nil {
		t.Fatalf("load the served policy: %v", err)
	}
	next, err := policy.NewCandidateOn(t.Context(), loader(2, second), nil)
	if err != nil {
		t.Fatalf("load the candidate policy: %v", err)
	}
	if holds {
		serving.HoldCandidate(t.Context(), next, nil)
	}
	svc.Live = serving
	return func() {
		t.Helper()
		if err := policytest.ActivateGeneration(t.Context(), loader(2, second), svc.Store, nil); err != nil {
			t.Fatalf("activate generation 2: %v", err)
		}
	}
}

// newDaemonRig is newPodRig where the launcher's account logs in as legion-daemon and the worker
// pods' is legion-worker's, so BROKER_SERVICE_ENROLLERS alone says whether one enrols the other.
func newDaemonRig(t *testing.T) podRig {
	t.Helper()
	r := newPodRig(t)
	r.svc.ServiceLogins = map[string]ServiceLogin{launcherAccount: {Service: "legion-daemon"}}
	r.svc.ServicesByAccount = map[string]string{workerPodAccount: "legion-worker"}
	return r
}

// TestAnEnrollmentIsDecidedUnderTheCommittedPolicy: the first enrollment after an activation is
// decided by the new generation's enrollers, whether they list the launcher or no longer do, and a
// process that does not hold that generation enrols nothing.
//
// Control: read the live set in CapturedPolicy and not the set at the head.
func TestAnEnrollmentIsDecidedUnderTheCommittedPolicy(t *testing.T) {
	listed := map[string]string{"legion-daemon": "legion-worker"}
	for _, row := range []struct {
		name          string
		first, second map[string]string
		holds         bool
		want          error
	}{
		{"the new policy lists the launcher", nil, listed, true, nil},
		{"the new policy no longer lists the launcher", listed, nil, true, ErrPodNotLaunched},
		{"the process does not hold the new policy", listed, listed, false, policy.ErrPolicyStale},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newDaemonRig(t)
			activate := twoPolicies(t, r, row.first, row.second, row.holds)
			daemon := r.login(t, launcherAccount, "pod-uid-daemon")
			activate()
			enr, err := r.enrollSession(t, daemon, workerPodAccount, "pod-uid-worker", "worker-g1")
			if !errors.Is(err, row.want) {
				t.Fatalf("Create after the activation = %+v, %v; want %v", enr, err, row.want)
			}
			want := 0
			if row.want == nil {
				want = 1
			}
			if got := r.rows(t, "pod-uid-worker"); got != want {
				t.Fatalf("enrollments of the pod = %d; want %d", got, want)
			}
		})
	}
}

// TestAnEnrollmentAnActivationOvertakesWritesNothing: a policy that no longer lists the launcher
// activates between an enrollment's decision and its write. The write finds the head moved, writes
// nothing, and Create decides again under the new policy, which refuses.
//
// Control: take holdPolicy out of createAttempt, and the overtaken enrollment is written.
func TestAnEnrollmentAnActivationOvertakesWritesNothing(t *testing.T) {
	r := newDaemonRig(t)
	activate := twoPolicies(t, r, map[string]string{"legion-daemon": "legion-worker"}, nil, true)
	daemon := r.login(t, launcherAccount, "pod-uid-daemon")
	decided, err := r.svc.CapturedPolicy(t.Context())
	if err != nil {
		t.Fatalf("CapturedPolicy: %v", err)
	}
	activate()
	in := r.podEnrollment(t, daemon, workerPodAccount, "pod-uid-worker")
	in.SessionID = str("worker-g1")
	if enr, err := r.svc.createUnder(t.Context(), decided, daemon, in); !errors.Is(err, ErrPolicyMoved) {
		t.Fatalf("the enrollment decided before the activation = %+v, %v; want ErrPolicyMoved", enr, err)
	}
	if enr, err := r.svc.Create(t.Context(), daemon, in); !errors.Is(err, ErrPodNotLaunched) {
		t.Fatalf("Create after the activation = %+v, %v; want ErrPodNotLaunched", enr, err)
	}
	if got := r.rows(t, "pod-uid-worker"); got != 0 {
		t.Fatalf("enrollments of the pod = %d; want none", got)
	}
}

// TestALoginEndsWhileTheSecretStoreIsDown: another process recorded a changed secret under the new
// generation, the secret store is down, and this process has not switched yet. A person's revoke of her
// pod's login still ends the login and the pod's enrollment, under the policy at the head.
//
// Control: have the switch describe the secrets that changed since the candidate was prepared
// (policy-switch-asks-the-store), and the process stays at the activated revision, below the head.
func TestALoginEndsWhileTheSecretStoreIsDown(t *testing.T) {
	r := newPersonPodRig(t)
	var secrets *memory.Store
	activate := policiesOf(t, r.svc, func(*policy.Loader) {}, func(l *policy.Loader) { secrets = l.Store.(*memory.Store) }, true)
	cred := personLogin(t, r, adaPodAccount, "pod-uid-ada", adaPerson)
	pod, err := r.enroll(t, cred, adaPodAccount, "pod-uid-ada")
	if err != nil {
		t.Fatalf("Create(ada's own pod) = %v", err)
	}
	activate()
	loader := policytest.Loader(secrets)
	loader.Profiles = policytest.Profiles(t, `{"generation":2,"profiles":[]}`)
	peer := policytest.Bound(t, loader, r.svc.Store, nil)
	head, err := policytest.CommitThrough(t.Context(), r.svc.Store, peer, func() {
		secrets.Put(policytest.Secret("KEY", policy.OwnerShared, policy.TierHuman, "v"))
	})
	if err != nil {
		t.Fatalf("another process's load of the changed secret: %v", err)
	}
	for _, call := range []string{"list", "describe", "read"} {
		secrets.Fail(call, errors.New("the secret store is down"))
	}

	if err := r.svc.RevokeCredential(t.Context(), cred.ID.String(), adaPerson, record.HumanActor(adaPerson)); err != nil {
		t.Fatalf("RevokeCredential(ada's pod login) with the store down = %v; want it ended", err)
	}
	if !r.revoked(t, pod.ID.String()) {
		t.Fatalf("enrollment %s is still live; want it ended with the login", pod.ID)
	}
	if got := r.svc.Live.Get().Head; got.Revision != head.Revision {
		t.Fatalf("the process publishes revision %d; want the head's, %d", got.Revision, head.Revision)
	}
}

// outage activates generation 2 of policiesOf, whose loader second sets over secrets, and has another
// process commit a later revision of it whose record does not make its digest at svc's process, as one of
// another image does. The secret store is down from then on. It answers the policy of that other process,
// which serves generation 2 already, and the head's revision.
func outage(t *testing.T, svc *Service, second func(*policy.Loader), secrets *memory.Store, activate func()) (switched *policy.Current, head int64) {
	t.Helper()
	activate()
	loader := policytest.Loader(secrets)
	second(&loader)
	loader.Profiles = policytest.Profiles(t, `{"generation":2,"profiles":[]}`)
	switched = policytest.Bound(t, loader, svc.Store, nil)
	committed, err := policytest.CommitThrough(t.Context(), svc.Store, switched, func() {
		secrets.Put(policytest.Secret("KEY", policy.OwnerShared, policy.TierHuman, "v"))
	})
	if err != nil {
		t.Fatalf("another process's load of the changed secret: %v", err)
	}
	if _, err := svc.Store.Pool.Exec(t.Context(), `update policy_revisions set snapshot_digest='sha256:counted-by-another-image' where revision=$1`, committed.Revision); err != nil {
		t.Fatalf("record the head as another image counts it: %v", err)
	}
	for _, call := range []string{"list", "describe", "read"} {
		secrets.Fail(call, errors.New("the secret store is down"))
	}
	return switched, committed.Revision
}

// TestAnOutageEnrollsAsASwitchedProcessDoes: the secret store is down, one process serves the new
// generation already, and another holds it prepared, below the head. Each answers a launcher the same, by the
// new generation's enrollers and by whether its login is live, and an enrollment the second decided under the
// old generation is not written.
//
// Control: testdata/mutants/policy-switch-waits-for-the-description.patch (package policy) keeps the second
// from switching, and it refuses every launcher.
func TestAnOutageEnrollsAsASwitchedProcessDoes(t *testing.T) {
	listed := map[string]string{"legion-daemon": "legion-worker"}
	for _, row := range []struct {
		name          string
		first, second map[string]string
		ended         bool
		want          error
	}{
		{"the new policy lists the launcher", nil, listed, false, nil},
		{"the new policy no longer lists the launcher", listed, nil, false, ErrPodNotLaunched},
		{"the launcher's login has ended", listed, listed, true, ErrUnauthenticated},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newDaemonRig(t)
			var secrets *memory.Store
			second := func(l *policy.Loader) {
				l.Configuration.ServiceEnrollers = row.second
				secrets = l.Store.(*memory.Store)
			}
			activate := policiesOf(t, r.svc, func(l *policy.Loader) { l.Configuration.ServiceEnrollers = row.first }, second, true)
			daemon := r.login(t, launcherAccount, "pod-uid-daemon")
			decided, err := r.svc.CapturedPolicy(t.Context())
			if err != nil {
				t.Fatalf("CapturedPolicy: %v", err)
			}
			below := r.svc.Live
			switched, head := outage(t, r.svc, second, secrets, activate)
			if row.ended {
				if _, err := r.svc.Store.Pool.Exec(t.Context(), `update launcher_credentials set revoked_at=now() where id=$1`, daemon.ID); err != nil {
					t.Fatalf("end the launcher's login: %v", err)
				}
			}
			if row.first != nil {
				in := r.podEnrollment(t, daemon, workerPodAccount, "pod-uid-overtaken")
				in.SessionID = str("worker-g0")
				if enr, err := r.svc.createUnder(t.Context(), decided, daemon, in); !errors.Is(err, ErrPolicyMoved) || r.rows(t, "pod-uid-overtaken") != 0 {
					t.Fatalf("the enrollment decided before the activation = %+v, %v; want ErrPolicyMoved and no row", enr, err)
				}
			}
			for _, process := range []struct {
				name, pod, session string
				policy             *policy.Current
			}{
				{"the process that had switched", "pod-uid-switched", "worker-g1", switched},
				{"the process below the head", "pod-uid-below", "worker-g2", below},
			} {
				r.svc.Live = process.policy
				enr, err := r.enrollSession(t, daemon, workerPodAccount, process.pod, process.session)
				want := 0
				if row.want == nil {
					want = 1
				}
				if got := r.rows(t, process.pod); !errors.Is(err, row.want) || got != want {
					t.Fatalf("%s: Create = %+v, %v with %d rows; want %v with %d", process.name, enr, err, got, row.want, want)
				}
			}
			if got := below.Get().Head; got.ProfileGeneration != 2 || got.Revision >= head {
				t.Fatalf("the second process publishes generation %d at revision %d; want 2 below the head's %d, or this proves nothing of it", got.ProfileGeneration, got.Revision, head)
			}
		})
	}
}

// TestAnOutageRenewsAsASwitchedProcessDoes: in the outage of TestAnOutageEnrollsAsASwitchedProcessDoes, each
// process renews the lease of a session whose machine the new generation still lists for its service, and of
// no other.
//
// Control: testdata/mutants/policy-switch-waits-for-the-description.patch (package policy), as there.
func TestAnOutageRenewsAsASwitchedProcessDoes(t *testing.T) {
	listed := map[string]string{machineAccountEmail: machineFleet}
	for _, row := range []struct {
		name string
		next map[string]string
		want error
	}{
		{"the next policy keeps the account", listed, nil},
		{"the next policy drops the account", map[string]string{}, ErrMachineLoginEnded},
		{"the next policy moves the account", map[string]string{machineAccountEmail: "another-service"}, ErrMachineLoginEnded},
	} {
		t.Run(row.name, func(t *testing.T) {
			svc := newService(t)
			svc.Policy = fleets(listed)
			var secrets *memory.Store
			second := func(l *policy.Loader) {
				l.Attribution.Machines = row.next
				secrets = l.Store.(*memory.Store)
			}
			activate := policiesOf(t, svc, func(l *policy.Loader) { l.Attribution.Machines = listed }, second, true)
			var sessions []Enrollment
			for _, machine := range []string{"one", "two"} {
				key := "tp-" + machine
				cred := machineCredentialFor(t, svc, google.MachineSubject(google.Identity{Account: machineAccountEmail}, key), key)
				enrolled, err := svc.Create(t.Context(), cred, Enrollment{Kind: "session", RuntimeID: "machine-" + machine, Thumbprint: "tp-session-" + machine})
				if err != nil {
					t.Fatalf("the session of machine %s: %v", machine, err)
				}
				sessions = append(sessions, enrolled)
			}
			below := svc.Live
			switched, head := outage(t, svc, second, secrets, activate)
			for i, process := range []*policy.Current{switched, below} {
				svc.Live = process
				lease := leaseEnd(t, svc, sessions[i].ID)
				renewal, err := svc.Renew(t.Context(), sessions[i].ID.String(), "")
				if extended := leaseEnd(t, svc, sessions[i].ID).After(lease); !errors.Is(err, row.want) || extended != (row.want == nil) {
					t.Fatalf("Renew on process %d of the switched one and the one below = %+v, %v, extended=%t; want %v and %t", i, renewal, err, extended, row.want, row.want == nil)
				}
			}
			if got := below.Get().Head; got.ProfileGeneration != 2 || got.Revision >= head {
				t.Fatalf("the second process publishes generation %d at revision %d; want 2 below the head's %d, or this proves nothing of it", got.ProfileGeneration, got.Revision, head)
			}
		})
	}
}

// TestARenewalIsDecidedUnderTheCommittedPolicy: a machine's session renews its lease across an
// activation. The renewal decided before it, which the activation overtakes, writes nothing, and the
// first one after it is the new policy's: it extends the lease of a machine that policy still lists
// for its service, and no other's.
//
// Control: take holdPolicy out of renewUnder, and the overtaken renewal extends the lease.
func TestARenewalIsDecidedUnderTheCommittedPolicy(t *testing.T) {
	listed := map[string]string{machineAccountEmail: machineFleet}
	for _, row := range []struct {
		name string
		next map[string]string
		want error
	}{
		{"the next policy keeps the account", listed, nil},
		{"the next policy drops the account", map[string]string{}, ErrMachineLoginEnded},
		{"the next policy moves the account", map[string]string{machineAccountEmail: "another-service"}, ErrMachineLoginEnded},
	} {
		t.Run(row.name, func(t *testing.T) {
			svc := newService(t)
			svc.Policy = fleets(listed)
			machines := func(services map[string]string) func(*policy.Loader) {
				return func(l *policy.Loader) { l.Attribution.Machines = services }
			}
			activate := policiesOf(t, svc, machines(listed), machines(row.next), true)
			cred := machineCredentialFor(t, svc, google.MachineSubject(google.Identity{Account: machineAccountEmail}, "tp-machine"), "tp-machine")
			enrolled, err := svc.Create(t.Context(), cred, Enrollment{Kind: "session", RuntimeID: "machine-1", Thumbprint: "tp-session"})
			if err != nil {
				t.Fatalf("a machine's session enrollment: %v", err)
			}
			decided, err := svc.CapturedPolicy(t.Context())
			if err != nil {
				t.Fatalf("CapturedPolicy: %v", err)
			}
			lease := leaseEnd(t, svc, enrolled.ID)
			activate()
			if renewal, err := svc.renewUnder(t.Context(), decided, enrolled.ID.String(), ""); !errors.Is(err, ErrPolicyMoved) {
				t.Fatalf("the renewal decided before the activation = %+v, %v; want ErrPolicyMoved", renewal, err)
			}
			if now := leaseEnd(t, svc, enrolled.ID); !now.Equal(lease) {
				t.Fatalf("the overtaken renewal moved the lease from %s to %s; want it as it was", lease, now)
			}
			if renewal, err := svc.Renew(t.Context(), enrolled.ID.String(), ""); !errors.Is(err, row.want) {
				t.Fatalf("Renew after the activation = %+v, %v; want %v", renewal, err, row.want)
			}
			if extended := leaseEnd(t, svc, enrolled.ID).After(lease); extended != (row.want == nil) {
				t.Errorf("the lease was extended after the activation = %t; want %t", extended, row.want == nil)
			}
		})
	}
}

// TestAPodOperatorIsMappedByThePolicyThatListsItsLogin: BROKER_POD_OPERATORS holds the entries of both
// policies, and an account is mapped only while the committed policy's BROKER_SERVICE_LOGINS lists
// it: from the switch on where the next policy adds it, and until the switch where it drops it.
//
// Control: answer every entry of PodOperators, and the account is mapped under both policies.
func TestAPodOperatorIsMappedByThePolicyThatListsItsLogin(t *testing.T) {
	listed := map[string]ServiceLogin{adaPodAccount: {Service: adaLoginService}}
	for _, row := range []struct {
		name          string
		first, second map[string]ServiceLogin
		before, after string
	}{
		{"the next policy adds the account", nil, listed, "", adaPerson},
		{"the next policy drops the account", listed, nil, adaPerson, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			svc := newService(t)
			svc.PodOperators = map[string]string{adaPodAccount: adaPerson}
			logins := func(accounts map[string]ServiceLogin) func(*policy.Loader) {
				return func(l *policy.Loader) {
					l.Attribution.ServiceLogins, l.Attribution.Machines = accounts, map[string]string{}
				}
			}
			activate := policiesOf(t, svc, logins(row.first), logins(row.second), true)
			if got := svc.PodOperator(svc.ShownPolicy(t.Context()), adaPodAccount); got != row.before {
				t.Fatalf("PodOperator before the activation = %q; want %q", got, row.before)
			}
			activate()
			if got := svc.PodOperator(svc.ShownPolicy(t.Context()), adaPodAccount); got != row.after {
				t.Fatalf("PodOperator after the activation = %q; want %q", got, row.after)
			}
		})
	}
}
