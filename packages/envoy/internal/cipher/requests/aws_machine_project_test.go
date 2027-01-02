//go:build !cipher_no_aws_roles

package requests

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/aws"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

func TestAWSMachineLosesItsGrantWhenTheProjectBecomesPrivate(t *testing.T) {
	t.Parallel()
	const (
		role  = "arn:aws:iam::123456789012:role/fixtures/Runner"
		name  = "TEAM_TOKEN"
		value = "fixture-team-value"
	)
	ctx := t.Context()
	settings := map[string]string{
		aws.IssuerVariable:       "https://sts.example.net/aws/123456789012",
		aws.AudienceVariable:     "fixture-broker",
		aws.MachineRolesVariable: fixtureService + "=" + role,
	}
	config, err := aws.LoadConfig(func(name string) string { return settings[name] })
	if err != nil {
		t.Fatal(err)
	}
	opened, err := config.Open(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := identity.NewRegistry([]identity.Provider{opened.Provider}, nil)
	if err != nil {
		t.Fatal(err)
	}
	launcher := opened.Provider.(identity.LauncherProvider)
	subject, _ := launcher.LauncherSubject(identity.Trade{Subject: map[string]any{"sub": role}}, exchange.Claims{}, fixtureMachineKey)
	m, _, _, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	m.Subjects, m.Exchange = registry, registry.Policy()
	retag(t, m, taggedSecret(name, fixtureService, policy.TierAgent, teamProject, value))
	enrollment, key := newMachineEnrollment(t, m, fixtureService, subject, "aws-project-transition")
	nameProjects(t, m, enrollment, teamProject)
	_, grantID := grantOf(t, m, enrollment, key, "read the public team's token", name)
	if release, err := m.Values(ctx, grantID, enrollment, ReleaseCall{}); err != nil || release.Values[name] != value {
		t.Fatalf("public-project grant did not serve the fixture value: %v", err)
	}

	answerFrom(t, m, dispatchRows(privateTeam()))
	if release, err := m.Values(ctx, grantID, enrollment, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) || len(release.Values) != 0 {
		t.Fatalf("after the project became private, the old grant returned %d values and error %v", len(release.Values), err)
	}
	request, err := m.Create(ctx, fixturePrincipal(t, m, enrollment), signRequest(t, m, key, "ask again for the private team's token", name), "")
	if err != nil || request.State != "denied" || request.GrantID != nil {
		t.Fatalf("a new request under the old AWS enrollment returned state %q, grant present %t, error %v", request.State, request.GrantID != nil, err)
	}

	answerFrom(t, m, dispatchRows(publicTeam))
	if release, err := m.Values(ctx, grantID, enrollment, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) || len(release.Values) != 0 {
		t.Fatalf("the ended grant returned %d values and error %v once the project became public again", len(release.Values), err)
	}
	_, newGrantID := grantOf(t, m, enrollment, key, "read the public team's token again", name)
	if newGrantID == grantID {
		t.Fatal("the broker reused the grant it had ended on loss of project access")
	}
}
