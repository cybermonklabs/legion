package requests

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

func TestOnlyCreateLifetimeErrorsCarryTheStructuredBound(t *testing.T) {
	t.Parallel()
	m, enrollment, key, approver := newFixture(t)
	retag(t, m,
		requestTypeSecret("AGENT_LOGIN", policy.TypeGoogleLogin, policy.TierAgent, ""),
		requestTypeSecret("HUMAN_LOGIN", policy.TypeGoogleLogin, policy.TierHuman, ""),
	)
	granted, err := m.Create(t.Context(), enrollment, signRequestFor(t, m, key, 7200, "AGENT_LOGIN"), "")
	if err != nil || granted.GrantID == nil {
		t.Fatalf("initial grant: %v", err)
	}
	pending, err := m.Create(t.Context(), enrollment, signRequestFor(t, m, key, 7200, "HUMAN_LOGIN"), "")
	if err != nil || pending.RecordID == nil {
		t.Fatalf("pending request: %v", err)
	}
	retag(t, m,
		requestTypeSecret("AGENT_LOGIN", policy.TypeGoogleLogin, policy.TierAgent, "1h"),
		requestTypeSecret("HUMAN_LOGIN", policy.TypeGoogleLogin, policy.TierHuman, "1h"),
	)
	_, createErr := m.Create(t.Context(), enrollment, signRequestFor(t, m, key, 7200, "AGENT_LOGIN"), "")
	var bound *LifetimeBoundError
	if !errors.Is(createErr, ErrGrantRequiresLifetime) || !errors.As(createErr, &bound) || bound.MaxSeconds != 3600 {
		t.Fatalf("create error = %v, want typed 3600-second refusal", createErr)
	}
	want := "a requested secret requires a shorter grant lifetime: AGENT_LOGIN allows at most 1h; ask with agent-secrets --ttl 1h"
	if createErr.Error() != want {
		t.Fatalf("refusal = %q, want unchanged text %q", createErr.Error(), want)
	}
	_, releaseErr := m.Values(t.Context(), *granted.GrantID, enrollment, ReleaseCall{})
	_, approveErr := m.ApplyDecision(t.Context(), *pending.RecordID, true, approver)
	for _, err := range []error{releaseErr, approveErr} {
		if !errors.Is(err, ErrGrantRequiresLifetime) || errors.As(err, &bound) {
			t.Fatalf("non-create error = %v, want old sentinel without structured bound", err)
		}
	}
}

func TestSuccessorPreservesTargetAndRechecksProfileCandidates(t *testing.T) {
	t.Parallel()
	m, enrollment, key := targetFixture(t, policy.TierAgent, policytest.ProfilesFile(policytest.AppProfile("APP_KEY")))
	first, err := m.Create(t.Context(), enrollment, signTargetRequest(t, m, key, "APP_KEY", "https://github.com/ada"), "")
	if err != nil || first.GrantID == nil {
		t.Fatalf("initial target grant: %v", err)
	}
	next, err := m.CreateReplacing(t.Context(), enrollment, signTargetRequest(t, m, key, "APP_KEY", "https://github.com/ada"), "", *first.GrantID)
	if err != nil || next.GrantID == nil || *next.GrantID == *first.GrantID {
		t.Fatalf("same-target successor = %+v, %v", next, err)
	}
	if _, err := m.CreateReplacing(t.Context(), enrollment, signTargetRequest(t, m, key, "APP_KEY", "https://github.com/acme"), "", *first.GrantID); !errors.Is(err, record.ErrRequestInvalid) {
		t.Fatalf("changed target = %v, want RequestInvalid", err)
	}
	// Changing the profile invalidates a candidate even though it still ends later than the
	// predecessor. The ordinary reuse checks end it, then the new request is decided afresh.
	rollProfiles(t, m, policytest.ProfilesFile(`{"name":"APP_KEY","github":{"accounts":["ada","acme"],"permissions":{"metadata":"read","contents":"read"}}}`))
	fresh, err := m.CreateReplacing(t.Context(), enrollment, signTargetRequest(t, m, key, "APP_KEY", "https://github.com/ada"), "", *first.GrantID)
	if err != nil || fresh.GrantID == nil || *fresh.GrantID == *next.GrantID || *fresh.GrantID == *first.GrantID {
		t.Fatalf("profile-rechecked successor = %+v, %v", fresh, err)
	}
	var revoked bool
	if err := m.Store.Pool.QueryRow(t.Context(), `select revoked_at is not null from grants where id=$1`, *next.GrantID).Scan(&revoked); err != nil {
		t.Fatal(err)
	}
	if !revoked {
		t.Fatal("the changed-profile successor candidate was not ended")
	}
}
