package aws_test

import (
	"errors"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/aws"
	"github.com/sjawhar/envoy/internal/cipher/identity/identitytest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	audience = "envoy-nats-aws"
	role     = "arn:aws:iam::111122223333:role/envoy/example-listener"
	stsClaim = "https://sts.amazonaws.com/"
)

func TestAWSRunsTheIdentityContract(t *testing.T) {
	identitytest.Contract(t, identitytest.Fixture{
		New: func(_ *testing.T, issuer string, keys *oidc.Keys, audience string) identity.Provider {
			return aws.New(aws.Config{Issuer: issuer, Keys: keys, NATSAudience: audience})
		},
		Kind:     aws.Kind,
		Audience: audience,
		Subject:  role,
		Claims:   map[string]any{stsClaim: map[string]any{"aws_account": "111122223333"}},
		Want:     identity.Account{Kind: aws.Kind, Address: role},
	})
}

func TestOnlyATokenThatAWSGaveTheRoleItselfNamesTheRole(t *testing.T) {
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "sts-key")
	keys, err := oidc.NewKeys(t.Context(), issuer.URL(), oidc.WithWaitArm(testwait.BoundArm(t)))
	if err != nil {
		t.Fatal(err)
	}
	verifier := aws.New(aws.Config{Issuer: issuer.URL(), Keys: keys, NATSAudience: audience}).CallerVerifier([]string{audience})
	for _, c := range []struct {
		name    string
		subject string
		sts     map[string]any
		want    string
	}{
		{"a task role's token", role, map[string]any{"aws_account": "111122223333", "source_region": "us-east-1", "ou_path": []string{"o-a/r-b/"}}, role},
		{"the same with the caller AWS names", role, map[string]any{"aws_account": "111122223333", "principal_id": role, "subject_mode": "AWSIdentity"}, role},
		{"a subject that an outside sign-in chose", role, map[string]any{"aws_account": "111122223333", "principal_id": "arn:aws:iam::111122223333:role/other", "subject_mode": "OriginIdentity"}, ""},
		{"a role of another account", role, map[string]any{"aws_account": "444455556666"}, ""},
		{"a workload identity's token, with no claims of STS", role, nil, ""},
		{"a user of the account", "arn:aws:iam::111122223333:user/example", map[string]any{"aws_account": "111122223333"}, ""},
		{"a role session", "arn:aws:sts::111122223333:assumed-role/example-listener/task", map[string]any{"aws_account": "111122223333"}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			claims := maps.Clone(issuer.Claims(c.subject, audience))
			if c.sts != nil {
				claims[stsClaim] = c.sts
			}
			issued := time.Now().Add(-time.Minute).Truncate(time.Second)
			claims["iat"] = issued.Unix()
			caller, err := verifier.VerifyCaller(t.Context(), issuer.Mint(t, key, claims))
			var none *identity.NoAccountError
			if c.want == "" {
				if !errors.As(err, &none) {
					t.Fatalf("VerifyCaller = %+v, %v, want a refusal that names no caller", caller, err)
				}
				return
			}
			if err != nil || caller.Account != (identity.Account{Kind: aws.Kind, Address: c.want}) || !caller.IssuedAt.Equal(issued) {
				t.Fatalf("VerifyCaller = %+v, %v, want the role %s issued at %s", caller, err, c.want, issued)
			}
		})
	}
}

func TestAnAccountIsOneWholeRole(t *testing.T) {
	for account, want := range map[string]struct{ claimed, taken bool }{
		role: {true, true},
		"arn:aws-us-gov:iam::111122223333:role/Example_role+a,b.c@d-e": {true, true},
		"arn:aws:iam::1111:role/example":                               {true, false},
		"arn:aws:iam::111122223333:role/":                              {true, false},
		"arn:aws:iam::111122223333:role/*":                             {true, false},
		"arn:aws:iam::111122223333:role/a=b":                           {true, false},
		"arn:aws:iam::111122223333:root":                               {true, false},
		"arn:aws:sts::111122223333:assumed-role/example/task":          {true, false},
		"example-listener":                                             {},
		"google:example@example-project.iam.gserviceaccount.com":       {},
	} {
		got, claimed, err := aws.ParseAccount("BROKER_NATS_SERVICES", "listener/example/*="+account, account)
		if claimed != want.claimed || (claimed && (err == nil) != want.taken) || (!claimed && err != nil) {
			t.Errorf("ParseAccount(%s) = %+v, claimed %t, %v; want claimed %t and taken %t", account, got, claimed, err, want.claimed, want.taken)
		}
		if want.taken && got != (identity.Account{Kind: aws.Kind, Address: account}) {
			t.Errorf("ParseAccount(%s) = %+v, want the whole role", account, got)
		}
	}
}

func TestARoleSignsInToTheHubAlone(t *testing.T) {
	c := aws.Config{Issuer: "https://issuer.example", NATSAudience: audience}
	if err := c.Serves(identity.UseNATS, identity.Site{Setting: "BROKER_NATS_SERVICES", Entry: "listener/" + role}); err != nil {
		t.Errorf("Serves(the hub) = %v, want it served", err)
	}
	for _, site := range []identity.Site{
		{Setting: "BROKER_API_ACCOUNTS"},
		{Setting: "BROKER_NATS_SERVICES", Entry: "edge-listener/edge-a/EXAMPLE=" + role, Edge: true},
	} {
		if err := c.Serves(identity.UseAPI, site); err == nil || !strings.Contains(err.Error(), site.Setting) || !strings.Contains(err.Error(), "AWS role") {
			t.Errorf("Serves(the API, %+v) = %v, want a refusal that names the setting", site, err)
		}
	}
	if _, err := c.EntryIssuers("BROKER_NATS_SERVICES", "listener/example/*="+role+"=first", "first"); err == nil {
		t.Error("EntryIssuers took an issuer's name on a role's entry, want a refusal")
	}
}

func TestTheOpenedProviderTakesOneIssuerAndOneAudience(t *testing.T) {
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "sts-key")
	c, err := aws.LoadConfig(func(name string) string {
		return map[string]string{"BROKER_AWS_OIDC_ISSUER": issuer.URL(), "BROKER_NATS_AWS_AUDIENCE": audience}[name]
	})
	if err != nil {
		t.Fatal(err)
	}
	opened, err := c.Open(t.Context(), func(url string) (*oidc.Keys, error) {
		return oidc.NewKeys(t.Context(), url, oidc.WithWaitArm(testwait.BoundArm(t)))
	})
	if err != nil {
		t.Fatal(err)
	}
	verifier := opened.Callers[identity.UseNATS]
	for iss, want := range map[string]bool{issuer.URL(): true, "https://accounts.google.com": false, "https://kubernetes.default.svc": false} {
		if got := verifier.TakesIssuer(iss); got != want {
			t.Errorf("TakesIssuer(%s) = %t, want %t", iss, got, want)
		}
	}
	for aud, want := range map[string]bool{audience: true, "sts.amazonaws.com": false, "envoy-broker": false} {
		claims := maps.Clone(issuer.Claims(role, aud))
		claims[stsClaim] = map[string]any{"aws_account": "111122223333"}
		if caller, err := verifier.VerifyCaller(t.Context(), issuer.Mint(t, key, claims)); (err == nil) != want {
			t.Errorf("a token for %s: VerifyCaller = %+v, %v, want it taken: %t", aud, caller, err, want)
		}
	}
}
