package policywrite

import (
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/scopediff"
)

// profileScope is one profile whose effective scope the change alters, as the report carries it.
// The replayed decisions beside it say nothing about a profile's scope: Cedar decides over the
// Profile entity and its target, and the proxy and the mint enforce the scope, so a narrowed
// repositories list or a raised permission alters no decision and would otherwise reach the person
// approving the change nowhere.
type profileScope struct {
	Profile    string           `json:"profile"`
	Credential string           `json:"credential"`
	Wider      []string         `json:"wider"`
	Before     *scopediff.Scope `json:"before"`
	// BeforeUnread and AfterUnread say why a side could not be read, and are absent where it
	// was. A stored row nobody can read must not fail the proposal that would repair it, nor
	// every edit of its credential, so the report carries the reason and the person reads it.
	BeforeUnread string           `json:"before_unread,omitempty"`
	After        *scopediff.Scope `json:"after"`
	AfterUnread  string           `json:"after_unread,omitempty"`
}

// profileScopes is the scope member of the report: one entry for each profile the change writes,
// and for each profile of a credential it writes, whose effective scope differs on the two sides.
// A credential's own row carries the tier its profiles inherit where their rows name none, and
// the proxy tag that decides where their credentials go, so an edit of it moves the scope of
// profiles that the change does not write. Its accounts do not: what a token is minted for is the
// profile's own list, which the credential's only has to hold.
//
// A side that cannot be read is reported with its reason and never left out: a reader who is shown
// no entry for a profile reads that its scope did not move.
func (s *Service) profileScopes(p *proposal) ([]profileScope, error) {
	live, next := rowIndex(p.base), rowIndex(p.next)
	named := map[string]bool{}
	for _, row := range p.change.Put.Profiles {
		named[row.Name] = true
	}
	for _, key := range p.change.Removed {
		if key.Item == "profile" {
			named[key.Key] = true
		}
	}
	for _, written := range p.change.Put.Credentials {
		for _, rows := range []policyrev.Rows{p.base, p.next} {
			for _, row := range rows.Profiles {
				if row.Credential == written.Name {
					named[row.Name] = true
				}
			}
		}
	}
	scopes := make([]profileScope, 0, len(named))
	for _, name := range slices.Sorted(maps.Keys(named)) {
		before, beforeUnread := s.scopeOf(live, name)
		after, afterUnread := s.scopeOf(next, name)
		// A reason stands in place of that side's values and never beside them: a page that
		// printed both would read as a contradiction. scopeOf answers one or the other, and this
		// holds it so whatever a later reader of it does.
		if beforeUnread != "" {
			before = nil
		}
		if afterUnread != "" {
			after = nil
		}
		if beforeUnread == "" && afterUnread == "" {
			same, err := sameScope(before, after)
			if err != nil {
				return nil, err
			}
			if same {
				continue
			}
		}
		entry := profileScope{Profile: name, Credential: credentialOfProfile(live, next, name),
			Before: before, BeforeUnread: beforeUnread, After: after, AfterUnread: afterUnread}
		switch {
		case beforeUnread != "" && after != nil:
			// Wider would call it a new profile, which says less than the truth: it reached
			// something, and nobody can say what.
			entry.Wider = []string{"what it reached before cannot be read, so everything it reaches now is to be read as new"}
		case beforeUnread == "":
			entry.Wider = scopediff.Wider(before, after)
		}
		if entry.Wider == nil {
			entry.Wider = []string{}
		}
		scopes = append(scopes, entry)
	}
	return scopes, nil
}

// scopeOf is the effective scope of one profile in one revision, and nil where that revision
// holds no such profile or holds an App-operation row, which serves no credential and so reaches
// nothing of its own.
func (s *Service) scopeOf(rows index, name string) (*scopediff.Scope, string) {
	row, held := rows.profiles[name]
	if !held || row.BindingAppID != "" {
		return nil, ""
	}
	credential, held := rows.credentials[row.Credential]
	if !held {
		return nil, "its credential " + row.Credential + " has no row in that revision"
	}
	scope, err := scopediff.Of(row, credential, s.kinds(), 0)
	if err != nil {
		return nil, err.Error()
	}
	return scope, ""
}

// sameScope reports whether two scopes mean the same, by their canonical documents rather than
// their bytes: a key written in another order is the same scope, and a list that is missing is
// not a list that is empty.
func sameScope(before, after *scopediff.Scope) (bool, error) {
	switch {
	case before == nil && after == nil:
		return true, nil
	case before == nil || after == nil:
		return false, nil
	}
	_, was, err := policy.CanonicalDigest(before)
	if err != nil {
		return false, err
	}
	_, is, err := policy.CanonicalDigest(after)
	if err != nil {
		return false, err
	}
	return was == is, nil
}

// credentialOfProfile is the credential the profile belongs to, as the change leaves it.
func credentialOfProfile(live, next index, name string) string {
	if row, held := next.profiles[name]; held {
		return row.Credential
	}
	if row, held := live.profiles[name]; held {
		return row.Credential
	}
	return ""
}
