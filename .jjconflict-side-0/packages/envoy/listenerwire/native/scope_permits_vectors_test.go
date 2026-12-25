//go:build natslive

// The scope predicate vectors, packages/contracts/fixtures/envoy-native/scope-permits.json, which
// src/envoy-native-token.test.ts runs too.

package native_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Each copy is permitted exactly when its vector says, by ScopePermits and by the ScopePermits of
// a token answer holding the same scope, read_only, approve_only and projects.
func TestScopePermitsVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Copies []struct {
			Name             string   `json:"name"`
			Scope            string   `json:"scope"`
			ReadOnly         bool     `json:"read_only"`
			ApproveOnly      bool     `json:"approve_only"`
			Projects         []string `json:"projects"`
			OriginProject    string   `json:"origin_project"`
			OriginSubject    string   `json:"origin_subject"`
			OriginVisibility string   `json:"origin_visibility"`
			Permitted        bool     `json:"permitted"`
		} `json:"copies"`
	}
	readVectors(t, "scope-permits", &vectors)
	atLeast(t, "scope predicate copies", len(vectors.Copies), 79)
	visibilities := map[string]native.ProjectVisibility{
		"public":  native.ProjectVisibilityPublic,
		"private": native.ProjectVisibilityPrivate,
		"unknown": native.ProjectVisibilityUnknown,
	}
	for _, vector := range vectors.Copies {
		t.Run(vector.Name, func(t *testing.T) {
			visibility, ok := visibilities[vector.OriginVisibility]
			if !ok {
				t.Fatalf("the vector names the visibility %q, which is none of public, private and unknown", vector.OriginVisibility)
			}
			if got := native.ScopePermits(vector.Scope, vector.ReadOnly, vector.ApproveOnly, vector.Projects, vector.OriginProject, vector.OriginSubject, visibility); got != vector.Permitted {
				t.Fatalf("ScopePermits = %t, want %t", got, vector.Permitted)
			}
			answer := native.TokenAnswer{
				AdmissionProfile:        "native",
				AdmissionProfileVersion: "1",
				Scope:                   vector.Scope,
				ReadOnly:                vector.ReadOnly,
				ApproveOnly:             vector.ApproveOnly,
				Projects:                vector.Projects,
			}
			if got := answer.ScopePermits(vector.OriginProject, vector.OriginSubject, visibility); got != vector.Permitted {
				t.Fatalf("TokenAnswer.ScopePermits = %t, want %t", got, vector.Permitted)
			}
		})
	}
}

// The project scope words ScopePermits knows, generated from PROJECT_SCOPES in
// packages/contracts, are the broker's ProjectScope* word for word. oauthwire declares its words in
// one const block and lists them nowhere, so a word added there is a row added here.
func TestScopePermitsKnowsTheBrokersProjectScopes(t *testing.T) {
	t.Parallel()
	for _, pair := range []struct{ generated, broker string }{
		{native.ProjectScopeNamed, oauthwire.ProjectScopeNamed},
		{native.ProjectScopePerson, oauthwire.ProjectScopePerson},
		{native.ProjectScopeNone, oauthwire.ProjectScopeNone},
		{native.ProjectScopeResults, oauthwire.ProjectScopeResults},
		{native.ProjectScopePublic, oauthwire.ProjectScopePublic},
		{native.ProjectScopeReadNamed, oauthwire.ProjectScopeReadNamed},
		{native.ProjectScopeReadPerson, oauthwire.ProjectScopeReadPerson},
		{native.ProjectScopeReadNone, oauthwire.ProjectScopeReadNone},
		{native.ProjectScopeConsented, oauthwire.ProjectScopeConsented},
	} {
		if pair.generated != pair.broker {
			t.Errorf("the generated project scope %q is the broker's %q", pair.generated, pair.broker)
		}
	}
}
