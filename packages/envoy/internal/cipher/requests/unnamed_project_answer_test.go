package requests

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

// TestAKeptPublicAnswerReleasesNothingOfAProjectThatAHandSignInDoesNotName: the login opens each project that
// its person may see, and the session names none, so it has TEAM's secret only while TEAM is public. The
// answer that TEAM is public is still kept when TEAM turns private, and each use of the grant must ask again.
// A Dispatch that does not answer gives nothing and ends nothing.
func TestAKeptPublicAnswerReleasesNothingOfAProjectThatAHandSignInDoesNotName(t *testing.T) {
	t.Parallel()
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
		t.Run(path.name, func(t *testing.T) {
			m, enr, key, dispatch := newProjectFixture(t, bound(rule("TEAM_TOKEN", "example")), publicTeam)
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

// TestAKeptPublicAnswerGrantsNothingOfAProjectThatAHandSignInDoesNotName: a new request, one made again beside
// a live grant, and an approval must not rest on the kept public answer either.
func TestAKeptPublicAnswerGrantsNothingOfAProjectThatAHandSignInDoesNotName(t *testing.T) {
	t.Parallel()
	for _, beside := range []bool{false, true} {
		name := "a new request"
		if beside {
			name = "a request beside a live grant"
		}
		t.Run(name, func(t *testing.T) {
			m, enr, key, dispatch := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
			askThroughOneClient(m, dispatch)
			var grantID string
			if beside {
				_, grantID = grantOf(t, m, enr, key, "read it", "TEAM_TOKEN")
			}
			turnPrivateUnseen(t, m, dispatch, privateTeam(fixtureOperator))
			dispatch.SetProjectsDown(true)
			if request, err := askFor(t, m, enr, key, "TEAM_TOKEN"); !errors.Is(err, ErrProjectAccessUnavailable) {
				t.Errorf("%s while Dispatch is down = %+v, %v; want ErrProjectAccessUnavailable", name, request, err)
			}
			if beside {
				if by, _ := endedForGood(t, m, grantID); by != "" {
					t.Fatalf("an outage ended grant %s (revoked by %q); want it live", grantID, by)
				}
			}
			dispatch.SetProjectsDown(false)
			request, err := askFor(t, m, enr, key, "TEAM_TOKEN")
			deniedFor(t, name+" after TEAM turned private", request, err, "TEAM_TOKEN", policy.ReasonProjectNotNamed)
			if beside {
				if by, _ := endedForGood(t, m, grantID); by != GrantEndedActor {
					t.Errorf("the request left grant %s revoked by %q; want %q", grantID, by, GrantEndedActor)
				}
			}
		})
	}
	t.Run("an approval", func(t *testing.T) {
		m, enr, key, dispatch := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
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

// TestAHandSignInAsksAgainOnlyAboutAProjectThatItsSessionDoesNotName: the session names PRIV, so the kept
// answers about PRIV serve it, beside a secret of public TEAM, which it does not name. The one question is
// about TEAM. A secret of no project asks nothing.
func TestAHandSignInAsksAgainOnlyAboutAProjectThatItsSessionDoesNotName(t *testing.T) {
	t.Parallel()
	names := []string{"TEAM_TOKEN", "PRIV_KEY"}
	m, enr, key, dispatch := newProjectFixture(t, bound(rule(names[0], "example"), rule(names[1], "example")), publicTeam)
	nameProjects(t, m, enr, privProject)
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
		t.Errorf("the session's grants = %v, %v, with %d questions about their projects; want %v and one question, about TEAM", grantIDs(grants), err, asked, held)
	}

	calls = dispatch.ProjectCalls()
	_, untagged := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
	if release, err := m.Values(t.Context(), untagged, enr, ReleaseCall{}); err != nil || release.Values["AUTO_TOKEN"] != "auto-v1" {
		t.Fatalf("Values(AUTO_TOKEN) = %v, %v; want its value", release.Values, err)
	}
	if asked := dispatch.ProjectCalls() - calls; asked != 0 {
		t.Errorf("a secret of no project asked Dispatch %d questions about a project; want none", asked)
	}
}

// TestAReadForNoSessionAsksDispatchNothingNew: the judge reads a secret's project for no session and releases
// nothing on the answer, so the kept one serves it.
func TestAReadForNoSessionAsksDispatchNothingNew(t *testing.T) {
	t.Parallel()
	m, enr, _, dispatch := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	askThroughOneClient(m, dispatch)
	judge := func() {
		t.Helper()
		if private, err := m.JudgeProject(t.Context(), enr, "TEAM_TOKEN", ""); err != nil || private {
			t.Fatalf("JudgeProject(TEAM_TOKEN) while TEAM is public = %v, %v; want false", private, err)
		}
	}
	judge()
	calls := dispatch.ProjectCalls()
	judge()
	if asked := dispatch.ProjectCalls() - calls; calls == 0 || asked != 0 {
		t.Errorf("the first judgement asked Dispatch %d questions about TEAM and the second %d; want some and then none", calls, asked)
	}
}
