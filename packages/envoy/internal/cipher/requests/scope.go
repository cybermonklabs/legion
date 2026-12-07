package requests

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

// ScopeDigest binds an approval or denial to the record and the scope of just its
// requested names in set. It is the lowercase hex SHA-256 of a canonical JSON
// document: record id, effective grant lifetime (null for no expiry), names in
// name order, each with its served status, Secret.ProfileDigest and complete bound
// kind scope, and the target the record's signed request names (RecordDetail.Target, the target
// each RecordProfile.Target names to the page), its kind and its locations, which a record of no
// target leaves out, so its digest is the one it had before the target was in it.
// Header defaults and set-like kind fields use Kind.CanonicalScope.
// This is separate from the fingerprints that govern an already granted release.
func ScopeDigest(set *policy.Set, record RecordDetail) string {
	type nameScope struct {
		Kind          *proxyrules.Kind `json:"kind"`
		Name          string           `json:"name"`
		ProfileDigest string           `json:"fingerprint"`
		Served        bool             `json:"served"`
	}
	type targetScope struct {
		Kind      string   `json:"kind"`
		Locations []string `json:"locations"`
	}
	document := struct {
		ID       string       `json:"id"`
		Lifetime *int         `json:"lifetime_seconds"`
		Names    []nameScope  `json:"names"`
		Target   *targetScope `json:"target,omitempty"`
	}{ID: record.RecordID, Lifetime: defaultLifetime(set, record.Identifiers, record.LifetimeSeconds), Names: make([]nameScope, 0, len(record.Identifiers))}
	if kind := record.Target.Kind(); kind != "" {
		document.Target = &targetScope{Kind: kind, Locations: record.Target.Locations()}
	}
	rules := set.ProxyRules()
	names := record.Identifiers
	if !slices.IsSorted(names) {
		names = slices.Sorted(slices.Values(names))
	}
	for _, name := range names {
		secret, served := set.Secrets[name]
		scope := nameScope{Name: name, ProfileDigest: secret.ProfileDigest, Served: served}
		if kind := boundKind(rules, name); kind != nil {
			canonical := kind.CanonicalScope()
			scope.Kind = &canonical
		}
		document.Names = append(document.Names, scope)
	}
	raw, err := json.Marshal(document)
	if err != nil {
		panic(err)
	} // The document contains only JSON primitives and slices of them.
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}
