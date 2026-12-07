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
// document: record id, effective grant lifetime (null for no expiry), and names in
// name order, each with its served status, Secret.ProfileDigest and complete bound
// kind scope. Header defaults and set-like kind fields use Kind.CanonicalScope.
// This is separate from the fingerprints that govern an already granted release.
func ScopeDigest(set *policy.Set, record RecordDetail) string {
	type nameScope struct {
		Kind          *proxyrules.Kind `json:"kind"`
		Name          string           `json:"name"`
		ProfileDigest string           `json:"fingerprint"`
		Served        bool             `json:"served"`
	}
	document := struct {
		ID       string      `json:"id"`
		Lifetime *int        `json:"lifetime_seconds"`
		Names    []nameScope `json:"names"`
	}{ID: record.RecordID, Lifetime: defaultLifetime(set, record.Identifiers, record.LifetimeSeconds), Names: make([]nameScope, 0, len(record.Identifiers))}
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
