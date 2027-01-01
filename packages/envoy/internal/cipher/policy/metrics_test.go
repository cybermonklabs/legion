package policy_test

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

// TestBrokerCredentialFaultNamesWhatBreaksTheShape pins the shape of the broker's own GitHub App
// credential: one secret of its name, no owner tag and no tier tag, each counted by its presence,
// a GitHub App type, a source, and a current value. The first fault in that order is the one named.
func TestBrokerCredentialFaultNamesWhatBreaksTheShape(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		ls   secretstore.Listing
		want string
	}{
		{"the shape, github-app-kms", secretstore.Listing{Source: "memory:app", Tags: map[string]string{"type": "github-app-kms"}, HasCurrentValue: true}, ""},
		{"the shape, github-app", secretstore.Listing{Source: "memory:app", Tags: map[string]string{"type": "github-app"}, HasCurrentValue: true}, ""},
		{"an owner tag", secretstore.Listing{Source: "memory:app", Tags: map[string]string{"type": "github-app-kms", "owner": "operator@example.com"}, HasCurrentValue: true}, "it carries an owner tag"},
		{"an empty owner tag", secretstore.Listing{Source: "memory:app", Tags: map[string]string{"type": "github-app-kms", "owner": ""}, HasCurrentValue: true}, "it carries an owner tag"},
		{"a tier tag", secretstore.Listing{Source: "memory:app", Tags: map[string]string{"type": "github-app-kms", "tier": "agent"}, HasCurrentValue: true}, "it carries a tier tag"},
		{"an empty tier tag", secretstore.Listing{Source: "memory:app", Tags: map[string]string{"type": "github-app-kms", "tier": ""}, HasCurrentValue: true}, "it carries a tier tag"},
		{"another type", secretstore.Listing{Source: "memory:app", Tags: map[string]string{"type": "google-login"}, HasCurrentValue: true}, "its type tag names no GitHub App type"},
		{"no type tag", secretstore.Listing{Source: "memory:app", Tags: map[string]string{}, HasCurrentValue: true}, "its type tag names no GitHub App type"},
		{"no source", secretstore.Listing{Tags: map[string]string{"type": "github-app-kms"}, HasCurrentValue: true}, "the store names no source for it"},
		{"no current value", secretstore.Listing{Source: "memory:app", Tags: map[string]string{"type": "github-app-kms"}}, "it holds no current value"},
		{"a name two secrets hold", secretstore.Listing{Source: "memory:app", Tags: map[string]string{"type": "github-app-kms"}, HasCurrentValue: true,
			Duplicates: []string{"memory:app", "memory:other-app"}}, "more than one secret holds its name"},
	} {
		if got := policy.BrokerCredentialFault(tc.ls); got != tc.want {
			t.Errorf("%s: BrokerCredentialFault = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestUnservableSecretsLeaveOutOnlyTheBrokersCredentialOfItsShape pins the gauge's one exclusion.
// The broker's own App secret carries no owner tag and no tier tag, so the policy refuses it
// owner-tag-missing at its owner check and weighs nothing after it. The gauge leaves out a private
// secret refused so only while the load's observation of it has the credential's shape. A private
// secret that also carries a tier tag, holds no value or has another type is counted under the
// policy's reason, as is a secret of the credential's shape that is not private. A reread that
// adds a tier tag to the credential counts it, and the reload that finds the tag gone leaves it
// out again.
//
// The named revert: leave a private secret out whenever its reason is owner-tag-missing; the
// first load's scrape then lacks empty-app, login-app and tiered-app.
func TestUnservableSecretsLeaveOutOnlyTheBrokersCredentialOfItsShape(t *testing.T) {
	// Not parallel: NewCurrent writes its lines to the process's default logger, which other tests of the package capture.
	credential := func(tags map[string]string, value string) memory.Secret {
		return memory.Secret{Name: "example/agent-secrets/grade-app", Tags: tags, Value: value}
	}
	store := memory.New(
		credential(map[string]string{"type": "github-app-kms"}, "app"),
		memory.Secret{Name: "example/agent-secrets/tiered-app", Tags: map[string]string{"type": "github-app-kms", "tier": "agent"}, Value: "app"},
		memory.Secret{Name: "example/agent-secrets/empty-app", Tags: map[string]string{"type": "github-app-kms"}, Value: ""},
		memory.Secret{Name: "example/agent-secrets/login-app", Tags: map[string]string{"type": "google-login"}, Value: "app"},
		memory.Secret{Name: "example/agent-secrets/unowned-app", Tags: map[string]string{"type": "github-app-kms"}, Value: "app"},
	)
	loader := policy.Loader{Store: store, Configuration: policy.Configuration{Prefix: "example/agent-secrets/"}}
	cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatalf("NewCurrent: %v", err)
	}
	registry := metrics.New()
	policy.NewUnservableSecrets(registry, cur,
		"example/agent-secrets/grade-app", "example/agent-secrets/tiered-app",
		"example/agent-secrets/empty-app", "example/agent-secrets/login-app")
	const (
		empty    = `broker_unservable_secrets{secret="example/agent-secrets/empty-app",reason="owner-tag-missing",owner=""} 1` + "\n"
		grade    = `broker_unservable_secrets{secret="example/agent-secrets/grade-app",reason="owner-tag-missing",owner=""} 1` + "\n"
		login    = `broker_unservable_secrets{secret="example/agent-secrets/login-app",reason="owner-tag-missing",owner=""} 1` + "\n"
		tiered   = `broker_unservable_secrets{secret="example/agent-secrets/tiered-app",reason="owner-tag-missing",owner=""} 1` + "\n"
		unowned  = `broker_unservable_secrets{secret="example/agent-secrets/unowned-app",reason="owner-tag-missing",owner=""} 1` + "\n"
		faulted  = empty + login + tiered + unowned
		withTier = empty + grade + login + tiered + unowned
	)
	if got := samplesOf(t, registry, "broker_unservable_secrets"); got != faulted {
		t.Fatalf("after the first load broker_unservable_secrets reads\n%s\nwant\n%s", got, faulted)
	}

	store.Put(credential(map[string]string{"type": "github-app-kms", "tier": "human"}, "app"))
	if lk, err := cur.RefreshOne(context.Background(), "GRADE_APP"); err != nil || lk.Reason != "owner-tag-missing" {
		t.Fatalf("RefreshOne(GRADE_APP) with a tier tag = %+v, %v; want refused owner-tag-missing", lk, err)
	}
	if got := samplesOf(t, registry, "broker_unservable_secrets"); got != withTier {
		t.Fatalf("after a reread of the credential with a tier tag broker_unservable_secrets reads\n%s\nwant\n%s", got, withTier)
	}

	store.Put(credential(map[string]string{"type": "github-app-kms"}, "app"))
	if err := cur.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if got := samplesOf(t, registry, "broker_unservable_secrets"); got != faulted {
		t.Fatalf("after the reload that finds the tier tag gone broker_unservable_secrets reads\n%s\nwant\n%s", got, faulted)
	}
}
