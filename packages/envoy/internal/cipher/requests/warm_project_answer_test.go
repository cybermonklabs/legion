package requests

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"runtime/debug"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

// askThroughOneClient makes m ask dispatch through one real client whose clock stands still, so an
// answer that the client keeps never ages out during the test. pass moves that clock: the client
// replaces a kept answer only by one asked at a later time.
func askThroughOneClient(m *Machine, dispatch *projectaccesstest.Server) (pass func(time.Duration)) {
	now := time.Now()
	client := projectaccess.New(dispatch.URL, dispatch.Account, nil)
	client.UseClock(func() time.Time { return now })
	m.Projects = client
	return func(d time.Duration) { now = now.Add(d) }
}

// turnPrivateUnseen makes TEAM the private project row in dispatch while m's client still keeps the
// answer that TEAM is public. It fails t where the client asks again, since the test would then not
// reach the case it is for.
func turnPrivateUnseen(t *testing.T, m *Machine, dispatch *projectaccesstest.Server, row projectaccesstest.Row) {
	t.Helper()
	readsPublic := func() bool {
		states, err := m.Projects.States(t.Context(), []string{teamProject})
		if err != nil {
			t.Fatalf("read TEAM's state: %v", err)
		}
		return states[teamProject].Public()
	}
	before := readsPublic()
	dispatch.SetRow(teamProject, row)
	calls := dispatch.ProjectCalls()
	if after := readsPublic(); !before || !after || dispatch.ProjectCalls() != calls {
		t.Fatalf("TEAM reads public %v before the change and %v after it, with %d calls to Dispatch; want the kept public answer and no call", before, after, dispatch.ProjectCalls()-calls)
	}
}

// askFor recovers a panic of m, so that it fails t alone and not the run of the whole package.
func askFor(t *testing.T, m *Machine, enrollmentID string, key *ecdsa.PrivateKey, name string) (Request, error) {
	t.Helper()
	defer func() {
		if crash := recover(); crash != nil {
			t.Fatalf("a request for %s panics: %v\n%s", name, crash, debug.Stack())
		}
	}()
	return m.Create(t.Context(), fixturePrincipal(t, m, enrollmentID), signRequest(t, m, key, "read it", name), "")
}

// mappedMachine enrolls a machine's own session, whose account an operator's entry maps to project for
// insider.
func mappedMachine(t *testing.T, m *Machine, project string) (string, *ecdsa.PrivateKey) {
	t.Helper()
	m.Exchange = fleetPolicy(t, google.GoogleEntry{Account: fixtureMachineAccount, Service: fixtureService, Project: project, Person: insider})
	machine, key := newMachineEnrollment(t, m, fixtureService, fixtureMachineSubject, "machine-"+t.Name())
	setLogin(t, m, machine, new(fixtureService), new(fixtureMachineSubject))
	return machine, key
}

// TestAKeptPublicAnswerReleasesNothingToASharedLogin: the broker keeps a public answer for a while, so
// a grant's first use after its project turned private must not rest on it. A Dispatch that does not
// answer gives nothing and ends nothing.
func TestAKeptPublicAnswerReleasesNothingToASharedLogin(t *testing.T) {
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
				m, enr, key, dispatch := newProjectFixture(t, bound(rule("TEAM_TOKEN", "example")), publicTeam)
				enr, key = login.enrol(t, m, enr, key)
				nameProjects(t, m, enr, teamProject)
				askThroughOneClient(m, dispatch)
				_, grantID := grantOf(t, m, enr, key, "read it", "TEAM_TOKEN")
				if _, err := m.Values(t.Context(), grantID, enr, ReleaseCall{}); err != nil {
					t.Fatalf("Values while TEAM is public: %v", err)
				}
				placeholder := placeholderRows(t, m, grantID)["TEAM_TOKEN/"+SlotValue]
				if err := path.use(t.Context(), m, enr, grantID, placeholder); err != nil {
					t.Fatalf("%s while TEAM is public: %v", path.name, err)
				}

				turnPrivateUnseen(t, m, dispatch, privateTeam(fixtureOperator))
				dispatch.SetProjectsDown(true)
				if err := path.use(t.Context(), m, enr, grantID, placeholder); !errors.Is(err, ErrProjectAccessUnavailable) {
					t.Errorf("%s on the kept public answer while Dispatch is down = %v; want ErrProjectAccessUnavailable", path.name, err)
				}
				if by, _ := endedForGood(t, m, grantID); by != "" {
					t.Fatalf("an outage ended grant %s (revoked by %q); want it live", grantID, by)
				}

				dispatch.SetProjectsDown(false)
				if err := path.use(t.Context(), m, enr, grantID, placeholder); !errors.Is(err, ErrGrantNotLive) {
					t.Errorf("%s on the kept public answer after TEAM turned private = %v; want ErrGrantNotLive", path.name, err)
				}
				if by, _ := endedForGood(t, m, grantID); by != GrantEndedActor {
					t.Errorf("grant %s revoked by %q; want %q", grantID, by, GrantEndedActor)
				}
			})
		}
	}
}

// TestAKeptPublicAnswerGrantsNothingToASharedLogin: a new request, one made again while the earlier
// grant lives, and an approval must not rest on the kept public answer either. A session that does not
// name TEAM is held to the same, or naming a project would give less than leaving it out.
func TestAKeptPublicAnswerGrantsNothingToASharedLogin(t *testing.T) {
	t.Parallel()
	for _, login := range sharedLogins {
		for _, c := range []struct {
			name     string
			projects []string
		}{{"naming TEAM", []string{teamProject}}, {"naming no project", nil}} {
			t.Run("a new request, "+login.name+" "+c.name, func(t *testing.T) {
				m, enr, key, dispatch := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
				enr, key = login.enrol(t, m, enr, key)
				nameProjects(t, m, enr, c.projects...)
				askThroughOneClient(m, dispatch)
				turnPrivateUnseen(t, m, dispatch, privateTeam(fixtureOperator))
				dispatch.SetProjectsDown(true)
				if request, err := askFor(t, m, enr, key, "TEAM_TOKEN"); !errors.Is(err, ErrProjectAccessUnavailable) {
					t.Errorf("a request on the kept public answer while Dispatch is down = %+v, %v; want ErrProjectAccessUnavailable", request, err)
				}
				dispatch.SetProjectsDown(false)
				request, err := askFor(t, m, enr, key, "TEAM_TOKEN")
				deniedFor(t, "a request on the kept public answer after TEAM turned private", request, err, "TEAM_TOKEN", policy.ReasonProjectNotNamed)
			})
		}
		t.Run("a request beside a live grant, "+login.name, func(t *testing.T) {
			m, enr, key, dispatch := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
			enr, key = login.enrol(t, m, enr, key)
			nameProjects(t, m, enr, teamProject)
			askThroughOneClient(m, dispatch)
			_, grantID := grantOf(t, m, enr, key, "read it", "TEAM_TOKEN")
			turnPrivateUnseen(t, m, dispatch, privateTeam(fixtureOperator))
			dispatch.SetProjectsDown(true)
			if request, err := askFor(t, m, enr, key, "TEAM_TOKEN"); !errors.Is(err, ErrProjectAccessUnavailable) {
				t.Errorf("a request beside a live grant while Dispatch is down = %+v, %v; want ErrProjectAccessUnavailable", request, err)
			}
			if by, _ := endedForGood(t, m, grantID); by != "" {
				t.Fatalf("an outage ended grant %s (revoked by %q); want it live", grantID, by)
			}
			dispatch.SetProjectsDown(false)
			request, err := askFor(t, m, enr, key, "TEAM_TOKEN")
			deniedFor(t, "a request beside a grant from before TEAM turned private", request, err, "TEAM_TOKEN", policy.ReasonProjectNotNamed)
			if by, _ := endedForGood(t, m, grantID); by != GrantEndedActor {
				t.Errorf("the request left grant %s revoked by %q; want %q", grantID, by, GrantEndedActor)
			}
		})
		t.Run("an approval, "+login.name, func(t *testing.T) {
			m, enr, key, dispatch := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
			enr, key = login.enrol(t, m, enr, key)
			nameProjects(t, m, enr, teamProject)
			retag(t, m, taggedSecret("TEAM_HUMAN", fixtureOperator, policy.TierHuman, teamProject, "team-human-v1"))
			askThroughOneClient(m, dispatch)
			request, err := askFor(t, m, enr, key, "TEAM_HUMAN")
			if err != nil || request.State != "pending" || request.RecordID == nil {
				t.Fatalf("a request for TEAM_HUMAN while TEAM is public = %+v, %v; want pending", request, err)
			}
			turnPrivateUnseen(t, m, dispatch, privateTeam(fixtureOperator))
			dispatch.SetProjectsDown(true)
			if decision, err := m.ApplyDecision(t.Context(), *request.RecordID, true, fixtureOperator); !errors.Is(err, ErrProjectAccessUnavailable) {
				t.Fatalf("an approval while Dispatch is down = %+v, %v; want ErrProjectAccessUnavailable", decision, err)
			}
			dispatch.SetProjectsDown(false)
			decision, err := m.ApplyDecision(t.Context(), *request.RecordID, true, fixtureOperator)
			if err != nil || decision.State != "denied" || decision.GrantID != "" {
				t.Fatalf("an approval on the kept public answer = %+v, %v; want it denied with no grant", decision, err)
			}
		})
	}
}

// TestAKeptPublicAnswerReleasesNothingThatTheLoginDoesNotOpen: an entry shows only that its own
// account belongs to its own project, for the person it names, so a login with an entry is held to a
// fresh answer about anything else, and so is one that names no project.
func TestAKeptPublicAnswerReleasesNothingThatTheLoginDoesNotOpen(t *testing.T) {
	t.Parallel()
	mappedPod := func(project, person string, projects ...string) func(t *testing.T, m *Machine) (string, *ecdsa.PrivateKey) {
		return func(t *testing.T, m *Machine) (string, *ecdsa.PrivateKey) {
			t.Helper()
			pod, key := samisMappedPod(t, m, kubernetes.AccountEntry{Account: samisPod.account, Project: project, Person: person})
			nameProjects(t, m, pod, projects...)
			return pod, key
		}
	}
	for _, c := range []struct {
		name    string
		enrol   func(t *testing.T, m *Machine) (string, *ecdsa.PrivateKey)
		secrets []string
	}{
		{"a person's pod whose entry maps PRIV, for the secrets of both projects", mappedPod(privProject, samisPod.person, privProject, teamProject), []string{"PRIV_KEY", "TEAM_SHARED"}},
		{"a person's pod whose entry maps TEAM for another person", mappedPod(teamProject, insider, teamProject), []string{"TEAM_SHARED"}},
		{"a person's pod that no entry maps and that names no project", func(t *testing.T, m *Machine) (string, *ecdsa.PrivateKey) {
			t.Helper()
			return samisMappedPod(t, m)
		}, []string{"TEAM_SHARED"}},
		{"a machine's own session whose entry maps PRIV", func(t *testing.T, m *Machine) (string, *ecdsa.PrivateKey) {
			t.Helper()
			return mappedMachine(t, m, privProject)
		}, []string{"TEAM_SHARED"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, _, _, dispatch := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
			retag(t, m, taggedSecret("TEAM_SHARED", policy.OwnerShared, policy.TierAgent, teamProject, "team-shared-v1"))
			enr, key := c.enrol(t, m)
			askThroughOneClient(m, dispatch)
			_, grantID := grantOf(t, m, enr, key, "read it", c.secrets...)
			turnPrivateUnseen(t, m, dispatch, privateTeam(fixtureOperator, insider))
			if release, err := m.Values(t.Context(), grantID, enr, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) || release.Values != nil {
				t.Fatalf("Values(%v) to %s = %v, %v; want ErrGrantNotLive", c.secrets, c.name, release.Values, err)
			}
		})
	}
}

// TestAnotherBrokersKeptPublicAnswerReleasesNothing: the pods of the broker share a database, and each
// keeps answers of its own that another pod's read does not replace.
func TestAnotherBrokersKeptPublicAnswerReleasesNothing(t *testing.T) {
	t.Parallel()
	m, enr, key, dispatch := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	type session struct {
		name, enrollmentID, grantID string
		broker                      projectaccess.Access
	}
	var sessions []session
	for _, login := range sharedLogins {
		askThroughOneClient(m, dispatch)
		id, signer := login.enrol(t, m, enr, key)
		nameProjects(t, m, id, teamProject)
		_, grantID := grantOf(t, m, id, signer, "read it", "TEAM_TOKEN")
		sessions = append(sessions, session{login.name, id, grantID, m.Projects})
	}
	for _, s := range sessions {
		m.Projects = s.broker
		turnPrivateUnseen(t, m, dispatch, privateTeam(fixtureOperator))
		if release, err := m.Values(t.Context(), s.grantID, s.enrollmentID, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) || release.Values != nil {
			t.Errorf("Values under %s on its own broker's kept public answer = %v, %v; want ErrGrantNotLive", s.name, release.Values, err)
		}
	}
}

// TestAKeptPublicAnswerLiftsNoChannelLimitOfASharedLogin: a project's channel limit holds a session's
// Slack token from the broker's next read of the token after the project turned private.
func TestAKeptPublicAnswerLiftsNoChannelLimitOfASharedLogin(t *testing.T) {
	t.Parallel()
	team := privateTeam(fixtureOperator)
	team.SlackChannels = []string{"C0TEAMONLY"}
	for _, login := range sharedLogins {
		t.Run("behind the proxy, "+login.name, func(t *testing.T) {
			m, enr, key, dispatch := newProjectFixture(t, bound(rule(slackToken, "slack")), publicTeam)
			enr, key = login.enrol(t, m, enr, key)
			nameProjects(t, m, enr, teamProject)
			askThroughOneClient(m, dispatch)
			_, grantID := grantOf(t, m, enr, key, "post the release notes", slackToken)
			values, _, err := m.AirlockValues(t.Context(), grantID)
			if got, held := values[slackToken]; err != nil || !held || got.Limited {
				t.Fatalf("AirlockValues while TEAM is public = %d values, Limited %v, %v; want %s with no limit", len(values), got.Limited, err, slackToken)
			}

			turnPrivateUnseen(t, m, dispatch, team)
			dispatch.SetProjectsDown(true)
			if values, _, err := m.AirlockValues(t.Context(), grantID); !errors.Is(err, ErrProjectAccessUnavailable) || len(values) != 0 {
				t.Errorf("AirlockValues on the kept public answer while Dispatch is down = %d values, %v; want none and ErrProjectAccessUnavailable", len(values), err)
			}
			dispatch.SetProjectsDown(false)
			values, _, err = m.AirlockValues(t.Context(), grantID)
			if got := values[slackToken]; err != nil || !got.Limited || !slices.Equal(got.Channels, team.SlackChannels) {
				t.Errorf("%s on the kept public answer = Limited %v Channels %#v, %v; want Limited to %v", slackToken, got.Limited, got.Channels, err, team.SlackChannels)
			}
		})
		t.Run("with no proxy, "+login.name, func(t *testing.T) {
			m, enr, key, dispatch := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
			enr, key = login.enrol(t, m, enr, key)
			nameProjects(t, m, enr, teamProject)
			askThroughOneClient(m, dispatch)
			turnPrivateUnseen(t, m, dispatch, team)
			request, err := askFor(t, m, enr, key, slackToken)
			deniedFor(t, "a request for "+slackToken+" on the kept public answer", request, err, slackToken, policy.ReasonProjectChannelsNeedAirlock)
		})
	}
}

// TestAKeptChannelListLimitsNoSharedLogin: the broker keeps a project's channel list with its answer
// that the person sees the project, so each read of a Slack token under a shared login must ask for
// that answer again too. A person who has lost the project has no channel left.
func TestAKeptChannelListLimitsNoSharedLogin(t *testing.T) {
	t.Parallel()
	for _, login := range sharedLogins {
		t.Run(login.name, func(t *testing.T) {
			m, enr, key, dispatch := newProjectFixture(t, bound(rule(slackToken, "slack")), publicTeam)
			enr, key = login.enrol(t, m, enr, key)
			nameProjects(t, m, enr, teamProject)
			pass := askThroughOneClient(m, dispatch)
			_, grantID := grantOf(t, m, enr, key, "post the release notes", slackToken)
			for _, c := range []struct {
				state, listed string
				channels      []string
				want          []string
			}{
				{"private with one channel", fixtureOperator, []string{"C0TEAMONE"}, []string{"C0TEAMONE"}},
				{"private with another channel", fixtureOperator, []string{"C0TEAMTWO"}, []string{"C0TEAMTWO"}},
				{"private without the person", insider, []string{"C0TEAMTWO"}, nil},
			} {
				team := privateTeam(c.listed)
				team.SlackChannels = c.channels
				dispatch.SetRow(teamProject, team)
				pass(time.Second)
				values, _, err := m.AirlockValues(t.Context(), grantID)
				if got, held := values[slackToken]; err != nil || !held || !got.Limited || !slices.Equal(got.Channels, c.want) {
					t.Fatalf("%s while TEAM is %s = Limited %v Channels %#v, %v; want Limited to %v", slackToken, c.state, got.Limited, got.Channels, err, c.want)
				}
			}
		})
	}
}

// TestASessionsOtherGrantsAskOnceAboutAProject: the proxy checks every other grant of a session in one
// read. A shared login gets no kept answer, and one question to Dispatch serves all of its grants.
func TestASessionsOtherGrantsAskOnceAboutAProject(t *testing.T) {
	t.Parallel()
	names := []string{"TEAM_TOKEN", "TEAM_SECOND", "TEAM_THIRD"}
	for _, login := range sharedLogins {
		t.Run(login.name, func(t *testing.T) {
			m, enr, key, dispatch := newProjectFixture(t, bound(rule(names[0], "example"), rule(names[1], "example"), rule(names[2], "example")), publicTeam)
			for _, name := range names[1:] {
				retag(t, m, taggedSecret(name, fixtureOperator, policy.TierAgent, teamProject, "value-of-"+name))
			}
			enr, key = login.enrol(t, m, enr, key)
			nameProjects(t, m, enr, teamProject)
			askThroughOneClient(m, dispatch)
			var held []string
			for _, name := range names {
				_, grantID := grantOf(t, m, enr, key, "read "+name, name)
				if _, err := m.Values(t.Context(), grantID, enr, ReleaseCall{}); err != nil {
					t.Fatalf("Values(%s): %v", name, err)
				}
				held = append(held, grantID)
			}
			slices.Sort(held)

			calls := dispatch.ProjectCalls()
			grants, err := m.ProxyGrantsOfEnrollment(t.Context(), enr, "", names)
			if asked := dispatch.ProjectCalls() - calls; err != nil || !slices.Equal(grantIDs(grants), held) || asked != 1 {
				t.Fatalf("the session's grants while TEAM is public = %v, %v, with %d questions about it; want %v and one question", grantIDs(grants), err, asked, held)
			}

			turnPrivateUnseen(t, m, dispatch, privateTeam(fixtureOperator))
			if grants, err := m.ProxyGrantsOfEnrollment(t.Context(), enr, "", names); err != nil || len(grants) != 0 {
				t.Fatalf("the session's grants after TEAM turned private = %v, %v; want none", grantIDs(grants), err)
			}
			for _, grantID := range held {
				if by, _ := endedForGood(t, m, grantID); by != GrantEndedActor {
					t.Errorf("grant %s revoked by %q; want %q", grantID, by, GrantEndedActor)
				}
			}
		})
	}
}

// TestAKeptPublicAnswerStopsNoAllowedRelease: a hand sign-in, and a worker whose own account an entry
// maps to TEAM, may have TEAM's secret whether TEAM is public or private, so the kept answer still
// serves them while Dispatch does not answer. A shared login gets nothing then, and its grant serves
// again once Dispatch answers that TEAM is public.
func TestAKeptPublicAnswerStopsNoAllowedRelease(t *testing.T) {
	t.Parallel()
	for _, login := range sharedLogins {
		t.Run(login.name+", and TEAM stays public", func(t *testing.T) {
			m, enr, key, dispatch := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
			enr, key = login.enrol(t, m, enr, key)
			nameProjects(t, m, enr, teamProject)
			askThroughOneClient(m, dispatch)
			_, grantID := grantOf(t, m, enr, key, "read it", "TEAM_TOKEN")
			dispatch.SetProjectsDown(true)
			if release, err := m.Values(t.Context(), grantID, enr, ReleaseCall{}); !errors.Is(err, ErrProjectAccessUnavailable) || release.Values != nil {
				t.Errorf("Values while Dispatch is down = %v, %v; want ErrProjectAccessUnavailable", release.Values, err)
			}
			dispatch.SetProjectsDown(false)
			if release, err := m.Values(t.Context(), grantID, enr, ReleaseCall{}); err != nil || release.Values["TEAM_TOKEN"] != "team-v1" {
				t.Fatalf("Values of the same grant once Dispatch answers that TEAM is public = %v, %v; want its value", release.Values, err)
			}
		})
	}
	t.Run("a hand sign-in", func(t *testing.T) {
		m, enr, key, dispatch := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
		handSignIn(t, m, enr)
		nameProjects(t, m, enr, teamProject)
		askThroughOneClient(m, dispatch)
		_, grantID := grantOf(t, m, enr, key, "read it", "TEAM_TOKEN")
		turnPrivateUnseen(t, m, dispatch, privateTeam(fixtureOperator))
		for _, down := range []bool{true, false} {
			dispatch.SetProjectsDown(down)
			if release, err := m.Values(t.Context(), grantID, enr, ReleaseCall{}); err != nil || release.Values["TEAM_TOKEN"] != "team-v1" {
				t.Fatalf("Values under a hand sign-in with Dispatch down %v = %v, %v; want its value", down, release.Values, err)
			}
		}
	})
	for _, worker := range []struct {
		name  string
		enrol func(t *testing.T, m *Machine) (string, *ecdsa.PrivateKey)
	}{
		{"a machine's own account that an entry maps to TEAM", func(t *testing.T, m *Machine) (string, *ecdsa.PrivateKey) {
			t.Helper()
			return mappedMachine(t, m, teamProject)
		}},
		{"a pod's own account that an entry maps to TEAM", func(t *testing.T, m *Machine) (string, *ecdsa.PrivateKey) {
			t.Helper()
			return everyonesPod(t, m, "pod-worker", teamProject)
		}},
	} {
		t.Run(worker.name, func(t *testing.T) {
			m, _, _, dispatch := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
			retag(t, m, taggedSecret("TEAM_SHARED", policy.OwnerShared, policy.TierAgent, teamProject, "team-shared-v1"))
			enr, key := worker.enrol(t, m)
			askThroughOneClient(m, dispatch)
			_, grantID := grantOf(t, m, enr, key, "read it", "TEAM_SHARED")
			turnPrivateUnseen(t, m, dispatch, privateTeam(insider))
			for _, down := range []bool{true, false} {
				dispatch.SetProjectsDown(down)
				if release, err := m.Values(t.Context(), grantID, enr, ReleaseCall{}); err != nil || release.Values["TEAM_SHARED"] != "team-shared-v1" {
					t.Fatalf("Values to %s with Dispatch down %v = %v, %v; want its value", worker.name, down, release.Values, err)
				}
			}
		})
	}
}

// TestABrokerThatReadsNoSubjectOpensNoPrivateProject: a broker that holds no reader of subjects cannot
// tell whose account a session enrolled with, so an entry for that account opens nothing.
func TestABrokerThatReadsNoSubjectOpensNoPrivateProject(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		enrol func(t *testing.T, m *Machine) (string, *ecdsa.PrivateKey)
	}{
		{"a person's pod", func(t *testing.T, m *Machine) (string, *ecdsa.PrivateKey) {
			t.Helper()
			pod, key := samisMappedPod(t, m, kubernetes.AccountEntry{Account: samisPod.account, Project: privProject, Person: samisPod.person})
			nameProjects(t, m, pod, privProject)
			return pod, key
		}},
		{"a pod that acts for no person", func(t *testing.T, m *Machine) (string, *ecdsa.PrivateKey) {
			t.Helper()
			return everyonesPod(t, m, "pod-worker", privProject)
		}},
		{"a machine's own session", func(t *testing.T, m *Machine) (string, *ecdsa.PrivateKey) {
			t.Helper()
			return mappedMachine(t, m, privProject)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, _, _, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
			enr, key := c.enrol(t, m)
			m.Subjects = nil
			request, err := askFor(t, m, enr, key, "PRIV_KEY")
			deniedFor(t, "a request for PRIV_KEY from "+c.name+" on a broker that reads no subject", request, err, "PRIV_KEY", policy.ReasonProjectNotNamed)
		})
	}
}

// TestAnEntryForAnotherPersonOpensNothingToAPersonsPod: PRIV's list names carol too, but the pod still
// acts for sami, so an entry that names carol opens nothing to it.
func TestAnEntryForAnotherPersonOpensNothingToAPersonsPod(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	entry := kubernetes.AccountEntry{Account: samisPod.account, Project: privProject, Person: samisPod.person}
	pod, key := samisMappedPod(t, m, entry)
	nameProjects(t, m, pod, privProject)
	_, grantID := grantOf(t, m, pod, key, "read it", "PRIV_KEY")
	if release, err := m.Values(t.Context(), grantID, pod, ReleaseCall{}); err != nil || release.Values["PRIV_KEY"] != "priv-v1" {
		t.Fatalf("Values(PRIV_KEY) while the entry names %s = %v, %v; want its value", samisPod.person, release.Values, err)
	}

	entry.Person = insider
	set, err := kubernetesPolicy([]kubernetes.AccountEntry{entry})
	if err != nil {
		t.Fatalf("the exchange's listed identities: %v", err)
	}
	m.Exchange = set
	if release, err := m.Values(t.Context(), grantID, pod, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) || release.Values != nil {
		t.Errorf("Values(PRIV_KEY) once the entry names %s = %v, %v; want ErrGrantNotLive", insider, release.Values, err)
	}
	if by, _ := endedForGood(t, m, grantID); by != GrantEndedActor {
		t.Errorf("grant %s revoked by %q; want %q", grantID, by, GrantEndedActor)
	}
	request, err := askFor(t, m, pod, key, "PRIV_KEY")
	deniedFor(t, "a request for PRIV_KEY while the entry names another person", request, err, "PRIV_KEY", policy.ReasonProjectNotNamed)
}
