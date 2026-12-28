package boot_test

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/boot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/google"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type issuers struct {
	cluster, google, github          *oidctest.Issuer
	clusterKey, googleKey, githubKey *oidctest.Key
}

func newIssuers(t *testing.T) issuers {
	t.Helper()
	i := issuers{cluster: oidctest.New(t), google: oidctest.New(t), github: oidctest.New(t)}
	i.clusterKey = i.cluster.PublishKey(t, "cluster-key")
	i.googleKey = i.google.PublishKey(t, "google-key")
	i.githubKey = i.github.PublishKey(t, "github-key")
	return i
}

func verifyAsType(t *testing.T, b boot.Boot, tokenType string, issuer *oidctest.Issuer, key *oidctest.Key) error {
	t.Helper()
	tt, _, _ := b.Registry.TokenType(tokenType)
	if tt.Keys == nil {
		t.Fatalf("%s is registered with no keys", tokenType)
	}
	token := issuer.Mint(t, key, issuer.Claims("example-subject", tt.Audience))
	_, err := oidc.NewWithKeys(tt.Issuer, tt.Audience, tt.Keys).Verify(t.Context(), token)
	return err
}

func TestOpenBuildsEachProviderFromItsSettings(t *testing.T) {
	i := newIssuers(t)
	b, err := boot.Open(t.Context(), settingsOf(t, everyIssuer(i)), newCountingKeys(t).keys)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	for _, c := range []struct {
		tokenType string
		issuer    *oidctest.Issuer
		key       *oidctest.Key
	}{
		{oauthwire.SubjectTokenTypeKubernetes, i.cluster, i.clusterKey},
		{oauthwire.SubjectTokenTypeGitHub, i.github, i.githubKey},
		{oauthwire.SubjectTokenTypeGoogle, i.google, i.googleKey},
		{oauthwire.SubjectTokenTypePerson, i.google, i.googleKey},
		{oauthwire.ActorTokenTypeMachine, i.google, i.googleKey},
	} {
		if err := verifyAsType(t, b, c.tokenType, c.issuer, c.key); err != nil {
			t.Errorf("a token of %s's issuer for its audience: %v, want it verified", c.tokenType, err)
		}
		other := oidctest.New(t)
		if err := verifyAsType(t, b, c.tokenType, other, other.PublishKey(t, "other-key")); err == nil {
			t.Errorf("a token of another issuer verified as %s", c.tokenType)
		}
	}
	if b.Pods == nil {
		t.Fatal("Pods = nil, want the cluster's pod verifier")
	}
	token := i.cluster.Mint(t, i.clusterKey, i.cluster.Claims("system:serviceaccount:example:example-sa", "broker"))
	if _, err := b.Pods.VerifyAccount(t.Context(), token); err != nil {
		t.Errorf("the pod verifier on a cluster token: %v, want it verified", err)
	}
	if b.PodRegistration != nil {
		t.Error("PodRegistration is set with no BROKER_POD_REGISTRATION_AUDIENCE")
	}
}

func TestWithNoGoogleAudienceTheBrokerDiscoversOneIssuer(t *testing.T) {
	cluster, clusterKey := localCluster(t)
	d := &discovery{}
	b, err := boot.Open(t.Context(), settingsOf(t, vmEnv(cluster.URL(), "")).WithWaitArm(testwait.BoundArm(t)), d.keysFor)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.asked) != 0 {
		t.Fatalf("read the key sets of %v through keysFor, want none", d.asked)
	}
	if b.Pods == nil {
		t.Fatal("Pods = nil; want a pod verifier for the cluster's issuer")
	}
	token := cluster.Mint(t, clusterKey, cluster.Claims("system:serviceaccount:example:example-sa", "example-broker-pod"))
	if claims, err := b.Pods.VerifyAccount(t.Context(), token); err != nil || claims.Subject != "system:serviceaccount:example:example-sa" || claims.Issuer != "" {
		t.Fatalf("the pod verifier on a token of the cluster's issuer = %+v, %v; want it verified, naming the issuer's empty name", claims, err)
	}
	tt, _, _ := b.Registry.TokenType(oauthwire.SubjectTokenTypeKubernetes)
	if tt.Issuer != cluster.URL() || tt.Issuers != nil || tt.Audience != "example-broker-exchange" {
		t.Fatalf("the exchange's kubernetes type = issuer %q, issuers %+v, audience %q; want the one bare issuer and the exchange audience", tt.Issuer, tt.Issuers, tt.Audience)
	}
	if err := verifyAsType(t, b, oauthwire.SubjectTokenTypeKubernetes, cluster, clusterKey); err != nil {
		t.Fatalf("a cluster token for the exchange audience: %v, want it verified", err)
	}
	if tt, _, _ := b.Registry.TokenType(oauthwire.SubjectTokenTypeGoogle); tt.Keys != nil {
		t.Fatal("the exchange holds a Google key set with no Google audience")
	}
}

func TestTheGoogleIssuerIsTheConfiguredOne(t *testing.T) {
	t.Run("Google's own by default", func(t *testing.T) {
		d := &discovery{}
		b, err := boot.Open(t.Context(), settingsOf(t, vmEnv(localClusterURL(t), "example-vm-audience")), d.keysFor)
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{google.DefaultIssuer}; !slices.Equal(d.asked, want) {
			t.Fatalf("read the key sets of %v, want %v", d.asked, want)
		}
		if tt, _, _ := b.Registry.TokenType(oauthwire.SubjectTokenTypeGoogle); tt.Issuer != google.DefaultIssuer || tt.Keys == nil {
			t.Fatalf("the exchange's Google type = issuer %q, keys %v; want Google's issuer and its keys", tt.Issuer, tt.Keys)
		}
	})
	t.Run("a stand-in named by BROKER_GOOGLE_OIDC_ISSUER", func(t *testing.T) {
		standIn := oidctest.New(t)
		key := standIn.PublishKey(t, "stand-in-key")
		reads := newCountingKeys(t)
		env := withEnv(vmEnv(localClusterURL(t), "example-vm-audience"), map[string]string{"BROKER_GOOGLE_OIDC_ISSUER": standIn.URL()})
		b, err := boot.Open(t.Context(), settingsOf(t, env), reads.keys)
		if err != nil {
			t.Fatal(err)
		}
		if err := verifyAsType(t, b, oauthwire.SubjectTokenTypeGoogle, standIn, key); err != nil {
			t.Fatalf("a token of the stand-in issuer: %v, want it verified", err)
		}
		if reads.reads[google.DefaultIssuer] != 0 {
			t.Fatalf("read Google's own keys with a stand-in issuer named")
		}
	})
}
