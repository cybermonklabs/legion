package requests

import (
	"crypto/ecdsa"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

func personPodNaming(t *testing.T, podUID string, projects ...string) (*Machine, string, *ecdsa.PrivateKey) {
	t.Helper()
	m, _, _, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	m.PodOperators = map[string]string{samisPod.account: samisPod.person}
	pod, key := samisPod.enroll(t, m.Store, podUID)
	nameProjects(t, m, pod, projects...)
	return m, pod, key
}

func TestAPersonsPodNamingAPrivateProjectGetsItsSecretWhileItsPersonSeesIt(t *testing.T) {
	t.Parallel()
	m, pod, key := personPodNaming(t, "pod-sami-priv", privProject)
	_, grantID := grantOf(t, m, pod, key, "read it", "PRIV_KEY")
	if release, err := m.Values(t.Context(), grantID, pod, ReleaseCall{}); err != nil || release.Values["PRIV_KEY"] != "priv-v1" {
		t.Fatalf("Values(PRIV_KEY) to sami's pod naming PRIV = %v, %v; want its value", release.Values, err)
	}

	answerFrom(t, m, map[string]projectaccesstest.Row{
		privProject: {Visibility: "private", Owner: otherPerson, Listed: []string{insider}},
		teamProject: publicTeam,
	})
	if release, err := m.Values(t.Context(), grantID, pod, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) || release.Values != nil {
		t.Fatalf("Values of grant %s once PRIV's list no longer names %s = %v, %v; want ErrGrantNotLive", grantID, samisPod.person, release.Values, err)
	}
	if by, _ := endedForGood(t, m, grantID); by != GrantEndedActor {
		t.Fatalf("grant %s revoked by %q, want %q", grantID, by, GrantEndedActor)
	}

	other, unnamed, unnamedKey := personPodNaming(t, "pod-sami-none")
	request, err := other.Create(t.Context(), unnamed, signRequest(t, other, unnamedKey, "read it", "PRIV_KEY"), "")
	deniedFor(t, "a request for PRIV_KEY from sami's pod naming no project", request, err, "PRIV_KEY", policy.ReasonProjectNotNamed)
}

func TestAnUnmappedPersonsPodNamesNoListOfItsOwn(t *testing.T) {
	t.Parallel()
	m, pod, key := personPodNaming(t, "pod-sami-unmapped", privProject)
	_, grantID := grantOf(t, m, pod, key, "read it", "PRIV_KEY")
	delete(m.PodOperators, samisPod.account)
	if release, err := m.Values(t.Context(), grantID, pod, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) || release.Values != nil {
		t.Fatalf("Values of grant %s once the setting drops %s = %v, %v; want ErrGrantNotLive", grantID, samisPod.account, release.Values, err)
	}
	if by, _ := endedForGood(t, m, grantID); by != GrantEndedActor {
		t.Fatalf("grant %s revoked by %q, want %q", grantID, by, GrantEndedActor)
	}
}
