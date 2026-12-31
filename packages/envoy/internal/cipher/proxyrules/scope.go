package proxyrules

import (
	"cmp"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fold"
)

// CanonicalScope is the complete kind scope in a stable order, without changing k.
// Hosts and effective headers are ASCII case-folded, sorted and deduplicated.
// An absent header list means Authorization; an empty list still means no header.
// Variables, ways and allow rows are sorted and deduplicated. A nil allow still
// means any path, and an empty allow still means no path.
func (k Kind) CanonicalScope() Kind {
	k.Hosts = canonicalScopeWords(k.Hosts, true)
	k.Headers = canonicalScopeWords(k.HeaderNames(), true)
	k.Variables = canonicalScopeWords(k.Variables, false)
	k.Ways = canonicalScopeWords(k.Ways, false)
	k.Allow = slices.Clone(k.Allow)
	for i := range k.Allow {
		k.Allow[i].Host = fold.ASCII(k.Allow[i].Host)
	}
	slices.SortFunc(k.Allow, func(a, b Allow) int {
		order := cmp.Or(
			cmp.Compare(a.Method, b.Method),
			cmp.Compare(a.PathPrefix, b.PathPrefix),
			cmp.Compare(a.Host, b.Host),
			CompareExactRoutes(a, b),
		)
		if order != 0 || a.PathExact == "" {
			return order
		}
		return cmp.Compare(a.Operation, b.Operation)
	})
	k.Allow = slices.Compact(k.Allow)
	if duration, err := time.ParseDuration(k.MaxGrant); err == nil {
		k.MaxGrant = duration.String()
	}
	return k
}

// CompareExactRoutes orders the exact path and optional query fields of two allow rows.
func CompareExactRoutes(a, b Allow) int {
	if order := cmp.Compare(a.PathExact, b.PathExact); order != 0 {
		return order
	}
	if a.QueryExact.set == b.QueryExact.set {
		return cmp.Compare(a.QueryExact.raw, b.QueryExact.raw)
	}
	if a.QueryExact.set {
		return 1
	}
	return -1
}

func canonicalScopeWords(words []string, folded bool) []string {
	if len(words) == 0 {
		return []string{}
	}
	words = slices.Clone(words)
	if folded {
		for i := range words {
			words[i] = fold.ASCII(words[i])
		}
	}
	slices.Sort(words)
	return slices.Compact(words)
}
