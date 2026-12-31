package requests

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/oidc"
)

// setLogin gives the login that enrollmentID's session enrolled under the service and the subject
// that the broker records for a login of its kind.
func setLogin(t *testing.T, m *Machine, enrollmentID string, service, subject *string) {
	t.Helper()
	tag, err := m.Store.Pool.Exec(t.Context(), `update launcher_credentials set service=$2, subject=$3
		where id=(select launcher_credential_id from enrollments where id=$1)`, enrollmentID, service, subject)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set the login of enrollment %s: %v, %d rows; want one", enrollmentID, err, tag.RowsAffected())
	}
}

// handSignIn puts enrollmentID's session under a sign-in that fixtureOperator confirmed by hand on
// the session's machine. The enrollment's id stands for the machine's key, so each session's sign-in
// has a subject of its own.
func handSignIn(t *testing.T, m *Machine, enrollmentID string) {
	t.Helper()
	subject := google.PersonSubject(fixtureOperator, "example-box@example-project.iam.gserviceaccount.com", enrollmentID)
	setLogin(t, m, enrollmentID, new("devbox"), &subject)
}

// samisMappedPod enrolls a pod of samisPod's account, which BROKER_POD_OPERATORS maps to its person,
// on a broker whose exchange entries are entries.
func samisMappedPod(t *testing.T, m *Machine, entries ...kubernetes.AccountEntry) (string, *ecdsa.PrivateKey) {
	t.Helper()
	set, err := kubernetesPolicy(entries)
	if err != nil {
		t.Fatalf("the exchange's listed identities: %v", err)
	}
	m.Exchange = set
	m.Persons.PodOperators = map[string]string{samisPod.account: samisPod.person}
	return samisPod.enroll(t, m.Store, "pod-sami-"+t.Name())
}

// sharedLogins are the logins of fixtureOperator that a shared machine or pod holds. Each puts the
// fixture's session under itself, or enrolls a pod of its own, and answers the session it made.
var sharedLogins = []struct {
	name  string
	enrol func(t *testing.T, m *Machine, enrollmentID string, key *ecdsa.PrivateKey) (string, *ecdsa.PrivateKey)
}{
	{"a machine login", func(t *testing.T, m *Machine, enrollmentID string, key *ecdsa.PrivateKey) (string, *ecdsa.PrivateKey) {
		t.Helper()
		setLogin(t, m, enrollmentID, nil, nil)
		return enrollmentID, key
	}},
	{"a person's pod that no entry maps", func(t *testing.T, m *Machine, _ string, _ *ecdsa.PrivateKey) (string, *ecdsa.PrivateKey) {
		t.Helper()
		return samisMappedPod(t, m)
	}},
}

// TestASharedLoginGetsNoSecretOfAPrivateProjectItNames: a shared login shows whom its session acts
// for and not whose project runs there. Its session names PRIV, whose list names its person, and is
// denied PRIV_KEY project-not-named. The controls are what the login keeps: a public project's
// secret, PRIV among its session's projects, and an outage told as one and not as a denial.
func TestASharedLoginGetsNoSecretOfAPrivateProjectItNames(t *testing.T) {
	t.Parallel()
	for _, login := range sharedLogins {
		t.Run(login.name, func(t *testing.T) {
			m, enr, key, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
			enr, key = login.enrol(t, m, enr, key)
			nameProjects(t, m, enr, privProject)

			_, grantID := grantOf(t, m, enr, key, "read it", "TEAM_TOKEN")
			if release, err := m.Values(t.Context(), grantID, enr, ReleaseCall{}); err != nil || release.Values["TEAM_TOKEN"] != "team-v1" {
				t.Fatalf("Values(TEAM_TOKEN), of public TEAM = %v, %v; want its value", release.Values, err)
			}
			pending, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), signRequest(t, m, key, "rotate the vendor key", "SHARED_KEY"), "")
			if err != nil || pending.RecordID == nil {
				t.Fatalf("Create(SHARED_KEY) = %+v, %v; want pending", pending, err)
			}
			if detail, err := m.ReadRecord(t.Context(), *pending.RecordID); err != nil || !slices.Contains(detail.SessionProjects, privProject) {
				t.Fatalf("the record of the session's request names its projects %v, %v; want PRIV among them", detail.SessionProjects, err)
			}
			dispatch := answerFrom(t, m, dispatchRows(publicTeam))
			dispatch.SetProjectsDown(true)
			if request, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), signRequest(t, m, key, "read it", "PRIV_KEY"), ""); !errors.Is(err, ErrProjectAccessUnavailable) {
				t.Fatalf("a request for PRIV_KEY while Dispatch is down = %+v, %v; want ErrProjectAccessUnavailable", request, err)
			}
			dispatch.SetProjectsDown(false)

			request, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), signRequest(t, m, key, "read it", "PRIV_KEY"), "")
			deniedFor(t, "a request for PRIV_KEY under "+login.name+" naming PRIV", request, err, "PRIV_KEY", policy.ReasonProjectNotNamed)
		})
	}
}

// TestALoginTheBrokerCannotReadGetsNoSecretOfAPrivateProject: a login counts as a hand sign-in only
// when the broker reads it as one, so an unreadable subject, and a broker with no reader of
// subjects, are held to a shared login's rule.
func TestALoginTheBrokerCannotReadGetsNoSecretOfAPrivateProject(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	nameProjects(t, m, enr, privProject)
	denied := func(t *testing.T, login string) {
		t.Helper()
		request, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), signRequest(t, m, key, "read it", "PRIV_KEY"), "")
		deniedFor(t, "a request for PRIV_KEY under "+login, request, err, "PRIV_KEY", policy.ReasonProjectNotNamed)
	}
	for _, c := range []struct{ name, subject string }{
		{"a sign-in that names no machine", "signin:" + fixtureOperator},
		{"a sign-in that names no person", "signin:|example-box@example-project.iam.gserviceaccount.com#key"},
		{"a subject no provider reads", "other:" + fixtureOperator},
	} {
		t.Run(c.name, func(t *testing.T) {
			setLogin(t, m, enr, new("devbox"), &c.subject)
			denied(t, c.name)
		})
	}
	t.Run("a hand sign-in on a broker that reads no subject", func(t *testing.T) {
		handSignIn(t, m, enr)
		m.Subjects = nil
		denied(t, "a hand sign-in on a broker that reads no subject")
	})
}

// TestAGrantFromBeforeAProjectTurnedPrivateEndsUnderASharedLogin: a session under a shared login
// names TEAM and is granted TEAM_TOKEN while TEAM is public. TEAM then turns private, and its list
// still names the session's person. Each way to use the grant first meets a Dispatch that does not
// answer, which gives nothing and keeps the grant, and then ends the grant for good. Asking again is
// denied.
func TestAGrantFromBeforeAProjectTurnedPrivateEndsUnderASharedLogin(t *testing.T) {
	t.Parallel()
	for _, login := range sharedLogins {
		for _, path := range []struct {
			name string
			use  func(ctx context.Context, m *Machine, enrollmentID, grantID, placeholder string) error
		}{
			{"a release", func(ctx context.Context, m *Machine, enrollmentID, grantID, _ string) error {
				_, err := m.Values(ctx, grantID, enrollmentID, ReleaseCall{})
				return err
			}},
			{"the proxy's read of the values", func(ctx context.Context, m *Machine, _, grantID, _ string) error {
				_, _, err := m.AirlockValues(ctx, grantID)
				return err
			}},
			{"a proxy connection", func(ctx context.Context, m *Machine, _, _, placeholder string) error {
				_, err := m.AirlockConnection(ctx, placeholder)
				return err
			}},
		} {
			t.Run(login.name+", "+path.name, func(t *testing.T) {
				m, enr, key, _ := newProjectFixture(t, bound(rule("TEAM_TOKEN", "example")), publicTeam)
				enr, key = login.enrol(t, m, enr, key)
				nameProjects(t, m, enr, teamProject)
				_, grantID := grantOf(t, m, enr, key, "read it", "TEAM_TOKEN")
				if _, err := m.Values(t.Context(), grantID, enr, ReleaseCall{}); err != nil {
					t.Fatalf("Values while TEAM is public: %v", err)
				}
				placeholder := placeholderRows(t, m, grantID)["TEAM_TOKEN/"+SlotValue]
				if err := path.use(t.Context(), m, enr, grantID, placeholder); err != nil {
					t.Fatalf("%s while TEAM is public: %v", path.name, err)
				}

				dispatch := answerFrom(t, m, dispatchRows(privateTeam(fixtureOperator)))
				dispatch.SetProjectsDown(true)
				if err := path.use(t.Context(), m, enr, grantID, placeholder); !errors.Is(err, ErrProjectAccessUnavailable) {
					t.Fatalf("%s while Dispatch is down = %v; want ErrProjectAccessUnavailable", path.name, err)
				}
				if by, _ := endedForGood(t, m, grantID); by != "" {
					t.Fatalf("an outage ended grant %s (revoked by %q); want it live", grantID, by)
				}

				dispatch.SetProjectsDown(false)
				if err := path.use(t.Context(), m, enr, grantID, placeholder); !errors.Is(err, ErrGrantNotLive) {
					t.Fatalf("%s after TEAM turned private = %v; want ErrGrantNotLive", path.name, err)
				}
				if by, _ := endedForGood(t, m, grantID); by != GrantEndedActor {
					t.Fatalf("grant %s revoked by %q; want %q", grantID, by, GrantEndedActor)
				}
				request, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), signRequest(t, m, key, "read it", "TEAM_TOKEN"), "")
				deniedFor(t, "asking again for TEAM_TOKEN after TEAM turned private", request, err, "TEAM_TOKEN", policy.ReasonProjectNotNamed)
			})
		}
	}
}

// TestAnApprovalAfterAProjectTurnedPrivateGrantsASharedLoginNothing: a session under a shared login
// names TEAM and asks for a human-tier secret of TEAM while TEAM is public. Its owner approves after
// TEAM turned private, and the approval is recorded as the request's denial, with no grant.
func TestAnApprovalAfterAProjectTurnedPrivateGrantsASharedLoginNothing(t *testing.T) {
	t.Parallel()
	for _, login := range sharedLogins {
		t.Run(login.name, func(t *testing.T) {
			m, enr, key, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
			enr, key = login.enrol(t, m, enr, key)
			nameProjects(t, m, enr, teamProject)
			retag(t, m, taggedSecret("TEAM_HUMAN", fixtureOperator, policy.TierHuman, teamProject, "team-human-v1"))
			request, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), signRequest(t, m, key, "read it", "TEAM_HUMAN"), "")
			if err != nil || request.State != "pending" || request.RecordID == nil {
				t.Fatalf("Create(TEAM_HUMAN) while TEAM is public = %+v, %v; want pending", request, err)
			}
			answerFrom(t, m, dispatchRows(privateTeam(fixtureOperator)))
			const want = "TEAM_HUMAN: " + policy.ReasonProjectNotNamed
			decision, err := m.ApplyDecision(t.Context(), *request.RecordID, true, fixtureOperator)
			if err != nil || decision.State != "denied" || decision.GrantID != "" || decision.Detail != want {
				t.Fatalf("an approval after TEAM turned private = %+v, %v; want it denied with no grant and the detail %q", decision, err, want)
			}
		})
	}
}

// TestAHandSignInKeepsItsPrivateProjectsSecrets: a session under a sign-in its person confirmed by
// hand names PRIV and TEAM. It is released PRIV_KEY, and its grant of TEAM_TOKEN, made while TEAM was
// public, still gives the value and opens a proxy connection after TEAM turned private, while TEAM's
// list names the person. The grant ends when the list no longer does.
func TestAHandSignInKeepsItsPrivateProjectsSecrets(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newProjectFixture(t, bound(rule("TEAM_TOKEN", "example")), publicTeam)
	handSignIn(t, m, enr)
	nameProjects(t, m, enr, privProject, teamProject)
	_, direct := grantOf(t, m, enr, key, "read it", "PRIV_KEY")
	if release, err := m.Values(t.Context(), direct, enr, ReleaseCall{}); err != nil || release.Values["PRIV_KEY"] != "priv-v1" {
		t.Fatalf("Values(PRIV_KEY) = %v, %v; want its value", release.Values, err)
	}
	_, proxied := grantOf(t, m, enr, key, "read it", "TEAM_TOKEN")
	if _, err := m.Values(t.Context(), proxied, enr, ReleaseCall{}); err != nil {
		t.Fatalf("Values(TEAM_TOKEN) while TEAM is public: %v", err)
	}
	placeholder := placeholderRows(t, m, proxied)["TEAM_TOKEN/"+SlotValue]

	answerFrom(t, m, dispatchRows(privateTeam(fixtureOperator)))
	if _, err := m.AirlockConnection(t.Context(), placeholder); err != nil {
		t.Fatalf("AirlockConnection after TEAM turned private: %v", err)
	}
	if values, _, err := m.AirlockValues(t.Context(), proxied); err != nil || values["TEAM_TOKEN"].Slots[SlotValue] != "team-v1" {
		t.Fatalf("AirlockValues after TEAM turned private = %+v, %v; want TEAM_TOKEN's value", values, err)
	}
	answerFrom(t, m, dispatchRows(privateTeam(insider)))
	if _, err := m.AirlockConnection(t.Context(), placeholder); !errors.Is(err, ErrGrantNotLive) {
		t.Fatalf("AirlockConnection once TEAM's list no longer names %s = %v; want ErrGrantNotLive", fixtureOperator, err)
	}
}

// TestAPersonsPodGetsOnlyThePrivateProjectItsEntryMaps: a person's pod names PRIV and TEAM, both
// private with its person on their lists. The entry that maps its own account to PRIV gives it
// PRIV_KEY and nothing of TEAM. A job's entry, and one that does not name the issuer whose token
// enrolled the pod, give a person's pod no private project.
func TestAPersonsPodGetsOnlyThePrivateProjectItsEntryMaps(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newProjectFixture(t, proxyrules.Rules{}, privateTeam(fixtureOperator))
	entry := kubernetes.AccountEntry{Account: samisPod.account, Project: privProject, Person: samisPod.person}
	pod, key := samisMappedPod(t, m, entry)
	nameProjects(t, m, pod, privProject, teamProject)
	_, grantID := grantOf(t, m, pod, key, "read it", "PRIV_KEY")
	if release, err := m.Values(t.Context(), grantID, pod, ReleaseCall{}); err != nil || release.Values["PRIV_KEY"] != "priv-v1" {
		t.Fatalf("Values(PRIV_KEY) to a pod whose entry maps PRIV = %v, %v; want its value", release.Values, err)
	}
	denied := func(t *testing.T, what, name string) {
		t.Helper()
		request, err := m.Create(t.Context(), fixturePrincipal(t, m, pod), signRequest(t, m, key, "read it", name), "")
		deniedFor(t, "a request for "+name+" from "+what, request, err, name, policy.ReasonProjectNotNamed)
	}
	t.Run("another private project", func(t *testing.T) {
		denied(t, "a pod whose entry maps PRIV alone", "TEAM_TOKEN")
	})
	t.Run("a job's entry", func(t *testing.T) {
		job, err := exchange.ParseJobProjects(privProject)
		if err != nil {
			t.Fatalf("exchange.ParseJobProjects(%s): %v", privProject, err)
		}
		set, err := kubernetesPolicy([]kubernetes.AccountEntry{{Account: samisPod.account, Job: job}})
		if err != nil {
			t.Fatalf("the exchange's listed identities: %v", err)
		}
		m.Exchange = set
		denied(t, "a person's pod whose entry is a job's", "PRIV_KEY")
	})
	t.Run("another issuer's entry", func(t *testing.T) {
		entry.Issuers = []string{firstIssuer.Name}
		set, err := kubernetesPolicy([]kubernetes.AccountEntry{entry})
		if err != nil {
			t.Fatalf("the exchange's listed identities: %v", err)
		}
		m.Exchange, m.Issuers = set, []oidc.NamedIssuer{firstIssuer, secondIssuer}
		recordIssuer(t, m, pod, &secondIssuer.URL)
		denied(t, "a pod of the second issuer whose entry names the first", "PRIV_KEY")
	})
}

// TestAMachinesOwnSessionGetsOnlyThePrivateProjectItsEntryMaps: a session that a machine enrolled
// with its own account acts for no person. The entry that maps the account to PRIV gives it PRIV_KEY
// and nothing of TEAM, which is private too. Once the entry maps no project, the next release ends the
// grant, and asking again is denied.
func TestAMachinesOwnSessionGetsOnlyThePrivateProjectItsEntryMaps(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newProjectFixture(t, proxyrules.Rules{}, privateTeam(insider))
	retag(t, m, taggedSecret("TEAM_SHARED", policy.OwnerShared, policy.TierAgent, teamProject, "team-shared-v1"))
	m.Exchange = fleetPolicy(t, google.GoogleEntry{Account: fixtureMachineAccount, Service: fixtureService, Project: privProject, Person: insider})
	machine, key := newMachineEnrollment(t, m, fixtureService, fixtureMachineSubject, "machine-"+t.Name())
	setLogin(t, m, machine, new(fixtureService), new(fixtureMachineSubject))
	denied := func(name string) {
		t.Helper()
		request, err := m.Create(t.Context(), fixturePrincipal(t, m, machine), signRequest(t, m, key, "read it", name), "")
		deniedFor(t, "a request for "+name+" from the machine's own session", request, err, name, policy.ReasonProjectNotNamed)
	}
	_, grantID := grantOf(t, m, machine, key, "read it", "PRIV_KEY")
	if release, err := m.Values(t.Context(), grantID, machine, ReleaseCall{}); err != nil || release.Values["PRIV_KEY"] != "priv-v1" {
		t.Fatalf("Values(PRIV_KEY) to a machine whose entry maps PRIV = %v, %v; want its value", release.Values, err)
	}
	denied("TEAM_SHARED")

	m.Exchange = fleetPolicy(t, google.GoogleEntry{Account: fixtureMachineAccount, Service: fixtureService})
	if release, err := m.Values(t.Context(), grantID, machine, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) || release.Values != nil {
		t.Fatalf("Values(PRIV_KEY) once the entry maps no project = %v, %v; want ErrGrantNotLive", release.Values, err)
	}
	denied("PRIV_KEY")
}

// TestASharedLoginKeepsItsPrivateProjectsChannelLimit: a shared login gets no secret of the private
// project it names, and that project's limits still hold it. Its Slack token posts only to the
// channels PRIV's owner named, and with no proxy to hold it to them it gets no token.
func TestASharedLoginKeepsItsPrivateProjectsChannelLimit(t *testing.T) {
	t.Parallel()
	t.Run("behind the proxy", func(t *testing.T) {
		m, enr, _, release := slackFixture(t, slackRows(projectaccesstest.Row{SlackChannels: []string{"C0ALLOWED1"}}, publicTeam))
		setLogin(t, m, enr, nil, nil)
		nameProjects(t, m, enr, privProject)
		values, _ := release(slackToken)
		if got := values[slackToken]; !got.Limited || !slices.Equal(got.Channels, []string{"C0ALLOWED1"}) {
			t.Fatalf("%s is released with Limited=%v Channels=%#v; want Limited and [C0ALLOWED1]", slackToken, got.Limited, got.Channels)
		}
	})
	t.Run("with no proxy", func(t *testing.T) {
		m, enr, key, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
		setLogin(t, m, enr, nil, nil)
		nameProjects(t, m, enr, privProject)
		request, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), signRequest(t, m, key, "post the release notes", slackToken), "")
		deniedFor(t, "a request for "+slackToken+", which no proxy profile serves", request, err, slackToken, policy.ReasonProjectChannelsNeedAirlock)
	})
}
