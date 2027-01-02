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
)

const (
	audience = "envoy-nats-aws"
	role     = "arn:aws:iam::111122223333:role/envoy/example-listener"
	stsClaim = "https://sts.amazonaws.com/"
)

func atTheHubAlone(t *testing.T, issuer string) identity.Opened {
	t.Helper()
	c, err := aws.LoadConfig(func(name string) string {
		return map[string]string{"BROKER_AWS_OIDC_ISSUER": issuer, "BROKER_NATS_AWS_AUDIENCE": audience}[name]
	})
	if err != nil {
		t.Fatal(err)
	}
	opened, err := c.WithShared(identity.Shared{NATSServices: []identity.NATSService{{Kind: aws.Kind, Name: "listener/" + role}}}).Open(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if opened.Callers[identity.UseNATS] == nil || len(opened.Callers) != 1 {
		t.Fatalf("the provider verifies callers for %v, want the hub alone", opened.Callers)
	}
	return opened
}

func roleClaims(issuer *oidctest.Issuer, subject, audience string, sts map[string]any) map[string]any {
	claims := maps.Clone(issuer.Claims(subject, audience))
	issued := time.Now().Add(-time.Minute).Truncate(time.Second)
	claims["iat"], claims["exp"] = issued.Unix(), issued.Add(time.Hour).Unix()
	if sts != nil {
		claims[stsClaim] = sts
	}
	return claims
}

func TestAWSAtTheHubAloneRunsTheIdentityContract(t *testing.T) {
	identitytest.Contract(t, identitytest.Fixture{
		New: func(t *testing.T, issuer string, _ *oidc.Keys, _ string) identity.Provider {
			opened := atTheHubAlone(t, issuer)
			return awsContractProvider{Provider: opened.Provider, caller: opened.Callers[identity.UseNATS]}
		},
		Kind:           aws.Kind,
		Audience:       audience,
		Subject:        role,
		Claims:         map[string]any{stsClaim: map[string]any{"aws_account": "111122223333", "principal_id": role}},
		CallerLifetime: 5 * time.Minute,
		Want:           identity.Account{Kind: aws.Kind, Address: role},
	})
}

func TestOnlyATokenThatAWSGaveTheRoleItselfNamesTheRole(t *testing.T) {
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "sts-key")
	verifier := atTheHubAlone(t, issuer.URL()).Callers[identity.UseNATS]
	const pathNamesAnotherAccount = "arn:aws:iam::111122223333:role/example:iam::444455556666:role/listener"
	for _, c := range []struct {
		name    string
		subject string
		sts     map[string]any
		want    string
	}{
		{"a task role's token", role, map[string]any{"aws_account": "111122223333", "principal_id": role, "source_region": "us-east-1", "ou_path": []string{"o-a/r-b/"}}, role},
		{"the same with the subject mode", role, map[string]any{"aws_account": "111122223333", "principal_id": role, "subject_mode": "AWSIdentity"}, role},
		{"a subject that an outside sign-in chose", role, map[string]any{"aws_account": "111122223333", "principal_id": "arn:aws:iam::111122223333:role/other"}, ""},
		{"the subject mode of an outside sign-in", role, map[string]any{"aws_account": "111122223333", "principal_id": role, "subject_mode": "OriginIdentity"}, ""},
		{"a role of another account", role, map[string]any{"aws_account": "444455556666", "principal_id": role}, ""},
		{"a role with no STS account", role, map[string]any{"principal_id": role}, ""},
		{"another account only in the role path", pathNamesAnotherAccount, map[string]any{"aws_account": "444455556666", "principal_id": pathNamesAnotherAccount}, ""},
		{"a workload identity's token, with no claims of STS", role, nil, ""},
		{"a user of the account", "arn:aws:iam::111122223333:user/example", map[string]any{"aws_account": "111122223333", "principal_id": "arn:aws:iam::111122223333:user/example"}, ""},
		{"a role session", "arn:aws:sts::111122223333:assumed-role/example-listener/task", map[string]any{"aws_account": "111122223333", "principal_id": "arn:aws:sts::111122223333:assumed-role/example-listener/task"}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			claims := roleClaims(issuer, c.subject, audience, c.sts)
			caller, err := verifier.VerifyCaller(t.Context(), issuer.Mint(t, key, claims))
			var none *identity.NoAccountError
			if c.want == "" {
				if !errors.As(err, &none) {
					t.Fatalf("VerifyCaller = %+v, %v, want a refusal that names no caller", caller, err)
				}
				return
			}
			if err != nil || caller.Account != (identity.Account{Kind: aws.Kind, Address: c.want}) || caller.IssuedAt.Unix() != claims["iat"] {
				t.Fatalf("VerifyCaller = %+v, %v, want the role %s issued at %d", caller, err, c.want, claims["iat"])
			}
		})
	}
}

func TestAnAccountIsOneWholeRole(t *testing.T) {
	for account, want := range map[string]struct{ claimed, taken bool }{
		role: {true, true},
		"arn:aws-us-gov:iam::111122223333:role/Example_role+a,b.c@d-e": {true, true},
		"arn:aws:iam::111122223333:role/a=b":                           {true, true},
		"arn:aws:iam::1111:role/example":                               {true, false},
		"arn:aws:iam::111122223333:role/":                              {true, false},
		"arn:aws:iam::111122223333:role/*":                             {true, false},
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

func TestEachUseOfARoleNeedsItsOwnAudience(t *testing.T) {
	hub := identity.Site{Setting: "BROKER_NATS_SERVICES", Entry: "listener/" + role}
	api := identity.Site{Setting: "BROKER_API_ACCOUNTS"}
	edge := identity.Site{Setting: "BROKER_NATS_SERVICES", Entry: "edge-listener/edge-a/EXAMPLE=" + role, Edge: true}
	for _, c := range []struct {
		name  string
		given aws.Config
		use   identity.Use
		site  identity.Site
		needs string
	}{
		{"the hub, with its audience alone", aws.Config{Issuer: "https://issuer.example", NATSAudience: audience}, identity.UseNATS, hub, ""},
		{"the API, with the hub's audience alone", aws.Config{Issuer: "https://issuer.example", NATSAudience: audience}, identity.UseAPI, api, "BROKER_AWS_OIDC_AUDIENCE"},
		{"an edge listener, with the hub's audience alone", aws.Config{Issuer: "https://issuer.example", NATSAudience: audience}, identity.UseAPI, edge, "BROKER_AWS_OIDC_AUDIENCE"},
		{"the API, with its audience alone", aws.Config{Issuer: "https://issuer.example", Audience: "broker"}, identity.UseAPI, api, ""},
		{"the hub, with the API's audience alone", aws.Config{Issuer: "https://issuer.example", Audience: "broker"}, identity.UseNATS, hub, "BROKER_NATS_AWS_AUDIENCE"},
		{"the hub, with no setting", aws.Config{}, identity.UseNATS, hub, "BROKER_NATS_AWS_AUDIENCE"},
	} {
		err := c.given.Serves(c.use, c.site)
		if c.needs == "" {
			if err != nil {
				t.Errorf("%s: Serves = %v, want it served", c.name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.needs) || !strings.Contains(err.Error(), c.site.Setting) {
			t.Errorf("%s: Serves = %v, want a refusal that names %s and %s", c.name, err, c.site.Setting, c.needs)
		}
	}
	if _, err := (aws.Config{}).EntryIssuers("BROKER_NATS_SERVICES", "listener/example/*="+role+"=first", "first"); err == nil {
		t.Error("EntryIssuers took an issuer's name on a role's entry, want a refusal")
	}
}

func TestTheIssuerNeedsAnAudienceAndEachAudienceTheIssuer(t *testing.T) {
	const issuer = "https://issuer.example"
	for _, c := range []struct {
		env   map[string]string
		names []string
	}{
		{map[string]string{}, nil},
		{map[string]string{"BROKER_AWS_OIDC_ISSUER": issuer, "BROKER_NATS_AWS_AUDIENCE": audience}, nil},
		{map[string]string{"BROKER_AWS_OIDC_ISSUER": issuer, "BROKER_AWS_OIDC_AUDIENCE": "broker"}, nil},
		{map[string]string{"BROKER_AWS_OIDC_ISSUER": issuer}, []string{"BROKER_AWS_OIDC_ISSUER", "BROKER_AWS_OIDC_AUDIENCE", "BROKER_NATS_AWS_AUDIENCE"}},
		{map[string]string{"BROKER_AWS_OIDC_AUDIENCE": "broker"}, []string{"BROKER_AWS_OIDC_ISSUER", "BROKER_AWS_OIDC_AUDIENCE"}},
		{map[string]string{"BROKER_NATS_AWS_AUDIENCE": audience}, []string{"BROKER_AWS_OIDC_ISSUER", "BROKER_NATS_AWS_AUDIENCE"}},
		{map[string]string{"BROKER_AWS_OIDC_ISSUER": issuer, "BROKER_NATS_AWS_AUDIENCE": audience, "BROKER_AWS_MACHINE_ROLES": "worker=" + role}, []string{"BROKER_AWS_MACHINE_ROLES", "BROKER_AWS_OIDC_AUDIENCE"}},
	} {
		_, err := aws.LoadConfig(func(name string) string { return c.env[name] })
		if (err != nil) != (c.names != nil) {
			t.Errorf("LoadConfig(%v) = %v, want a refusal: %t", c.env, err, c.names != nil)
			continue
		}
		for _, name := range c.names {
			if !strings.Contains(err.Error(), name) {
				t.Errorf("LoadConfig(%v) = %v, want it to name %s", c.env, err, name)
			}
		}
	}
}

func TestTheHubVerifierTakesARoleWithoutAServiceEntry(t *testing.T) {
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "sts-key")
	t.Run("load with the hub audience alone", func(t *testing.T) {
		settings, err := aws.LoadConfig(func(name string) string {
			return map[string]string{
				"BROKER_AWS_OIDC_ISSUER":   issuer.URL(),
				"BROKER_NATS_AWS_AUDIENCE": audience,
			}[name]
		})
		if err != nil || !settings.NATSAudienceSet() {
			t.Fatalf("LoadConfig with the issuer and hub audience = %+v, %v", settings, err)
		}
	})
	settings := aws.Config{Issuer: issuer.URL(), NATSAudience: audience}
	t.Run("check without any service entry", func(t *testing.T) {
		if err := settings.Check(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("verify a token without any service entry", func(t *testing.T) {
		opened, err := settings.Open(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		verifier := opened.Callers[identity.UseNATS]
		if verifier == nil || opened.Callers[identity.UseAPI] != nil {
			t.Fatalf("Open returned callers %v, want a hub verifier alone", opened.Callers)
		}
		claims := roleClaims(issuer, role, audience, map[string]any{"aws_account": "111122223333", "principal_id": role})
		caller, err := verifier.VerifyCaller(t.Context(), issuer.Mint(t, key, claims))
		if want := (identity.Account{Kind: aws.Kind, Address: role}); err != nil || caller.Account != want {
			t.Errorf("VerifyCaller = %+v, %v, want %v", caller, err, want)
		}
	})
}

func TestTheOpenedProviderTakesOneIssuerAndOneAudience(t *testing.T) {
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "sts-key")
	verifier := atTheHubAlone(t, issuer.URL()).Callers[identity.UseNATS]
	for iss, want := range map[string]bool{issuer.URL(): true, "https://accounts.google.com": false, "https://kubernetes.default.svc": false} {
		if got := verifier.TakesIssuer(iss); got != want {
			t.Errorf("TakesIssuer(%s) = %t, want %t", iss, got, want)
		}
	}
	for aud, want := range map[string]bool{audience: true, "sts.amazonaws.com": false, "envoy-broker": false} {
		claims := roleClaims(issuer, role, aud, map[string]any{"aws_account": "111122223333", "principal_id": role})
		if caller, err := verifier.VerifyCaller(t.Context(), issuer.Mint(t, key, claims)); (err == nil) != want {
			t.Errorf("a token for %s: VerifyCaller = %+v, %v, want it taken: %t", aud, caller, err, want)
		}
	}
}
