package policywrite

import (
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/scopediff"
)

// unproxiedProfile is one profile whose token leaves Cipher: behind no proxy kind, so the session
// holds it, or through the old github_app field, which hands it to the person or service an
// app-field permit names. Either way Cipher decides the profile at its grant and never sees a
// request made with the token, so a policy that reads a request's method, path or type limits
// nothing there, and the report says so: a person approving a change must not read a
// request-only policy as a restriction on a token Cipher will never see again.
//
// It is reported and never refused. A credential may have one profile behind the proxy and
// another not, and a policy on the credential that limits the first is a real limit; refusing it
// because the second exists would stop an owner tightening what they can tighten.
type unproxiedProfile struct {
	Profile    string `json:"profile"`
	Credential string `json:"credential"`
	// HandedOver is each way this profile's token leaves Cipher, in a reader's words. A profile
	// can leave by both ways at once, and the page names each: a reader who put a profile behind
	// a proxy and left its app-field permit standing has changed less than they think.
	HandedOver []string `json:"handed_over"`
	// Scope is everything a token of this profile reaches once it is handed over, by the same
	// reader the scope section uses (scopediff.Of): the accounts, the repositories it is cut to
	// with null for every repository of the installation, the permissions, and what it hands out.
	Scope *scopediff.Scope `json:"scope"`
	// ScopeUnread says why the scope could not be read, and is absent where it was. A row nobody
	// can read is reported rather than left out: a profile missing from this member reads as one
	// whose token Cipher still sees, which is the one thing it must never be read as.
	ScopeUnread string `json:"scope_unread,omitempty"`
	// NotEnforced is each policy that covers this profile in that revision and reads something of
	// a request it cannot hold, with the fields it cannot hold.
	NotEnforced []notEnforced `json:"not_enforced"`
}

// notEnforced is one policy and the attributes of a request it reads that no longer decide
// anything for this profile.
type notEnforced struct {
	Policy string   `json:"policy"`
	Fields []string `json:"fields"`
}

// handedNoProxy and handedByField are the two ways a token leaves, said in the words the page and
// the command both print.
const handedNoProxy = "no proxy kind stands in front of it, so the session holds its token"

func handedByField(principal string) string {
	return "through the github_app field, for " + principal
}

// unproxiedProfiles is the unproxied_profiles member of the report: one entry for each profile
// the change affects whose token leaves Cipher in the revision the change leaves, by standing
// behind no kind or by an app-field permit of its credential. A profile is affected where its own
// row or its credential's row is written or removed, or where a policy the change writes or
// removes covers it; a profile of an unrelated credential is in no entry, so a change to one App
// never lists another's.
//
// An App-operation binding profile is in none of them: it serves no grant, hands out no token,
// and the App-operations route decides each of its operations itself.
func (s *Service) unproxiedProfiles(p *proposal) ([]unproxiedProfile, error) {
	next := rowIndex(p.next)
	affected := p.affectedProfiles(next)
	out := make([]unproxiedProfile, 0, len(affected))
	for _, name := range slices.Sorted(maps.Keys(affected)) {
		row, held := next.profiles[name]
		if !held || row.BindingAppID != "" {
			continue
		}
		scope, unread := s.scopeOf(next, name)
		handed := handedOver(next, row, name, scope, unread)
		if unread == "" && len(handed) == 0 {
			continue
		}
		entry := unproxiedProfile{Profile: name, Credential: row.Credential, HandedOver: handed, Scope: scope, ScopeUnread: unread}
		if unread != "" {
			entry.Scope = nil
		}
		entry.NotEnforced = notEnforcedBy(next, row, name, scope)
		out = append(out, entry)
	}
	return out, nil
}

// handedOver is each way this profile's token leaves Cipher, in the order a reader meets them.
// A scope that could not be read says nothing about the proxy: its reason stands in place of
// every value it would have given, and claiming the profile is behind no kind would be inventing
// the one fact nobody could read.
func handedOver(next index, row policyrev.ProfileRow, name string, scope *scopediff.Scope, unread string) []string {
	out := []string{}
	if unread == "" && scope != nil && scope.Kind == nil {
		out = append(out, handedNoProxy)
	}
	for _, id := range slices.Sorted(maps.Keys(next.policies)) {
		held := next.policies[id]
		if held.Effect != "permit" {
			continue
		}
		parsed, err := cedarpolicy.ParsePolicyUnchecked(id, held.Text)
		if err != nil || policy.Action(parsed.ActionScope()) != policy.ActionAppField || !policyCoversProfile(parsed, row, name) {
			continue
		}
		out = append(out, handedByField(principalWords(parsed)))
	}
	return out
}

// principalWords is whom a permit is for, in a reader's words. A permit that names no one
// principal in its scope is for every principal its conditions admit, which is what the page must
// say rather than leaving the line to read as a permit for nobody.
func principalWords(parsed cedarpolicy.Policy) string {
	if entityType, id := parsed.PrincipalScope(); entityType != "" {
		return entityType + " " + id
	}
	return "every principal its conditions admit"
}

// notEnforcedBy is each policy of the revision that covers this profile and reads a request
// attribute that no longer holds for it, sorted by policy id. A policy that reads none of them,
// and one whose every read field is still held, is in no entry: it limits this profile as much as
// it says it does.
//
// repository is held where the profile lists its repositories, since a grant of it is decided at
// each repository on the list and the minted token reaches no other; with no list the grant is
// decided at none, and the token reaches every repository of the installation, so a condition on
// a repository holds nothing.
//
// A policy that decides no token is in no entry either: one that says who may administer a
// credential, or what an App operation may do, limits no token of any profile, so naming it as a
// limit Cipher cannot hold would be naming a limit it never was (decidesTokens, needsproxy.go,
// which the refusal reads too, so the page and the refusal agree).
//
// A policy row nobody can parse is in no entry: it says nothing a reader could act on, and it is
// already a change nobody can make, since a text that will not parse covers every credential and
// so waits for every owner.
func notEnforcedBy(next index, row policyrev.ProfileRow, name string, scope *scopediff.Scope) []notEnforced {
	out := []notEnforced{}
	listsRepositories := scope != nil && scope.Repositories != nil
	for _, id := range slices.Sorted(maps.Keys(next.policies)) {
		parsed, err := cedarpolicy.ParsePolicyUnchecked(id, next.policies[id].Text)
		if err != nil || !decidesTokens(parsed) || !policyCoversProfile(parsed, row, name) {
			continue
		}
		fields := parsed.RequestFields()
		if listsRepositories {
			fields = slices.DeleteFunc(fields, func(field string) bool { return field == "repository" })
		}
		if len(fields) == 0 {
			continue
		}
		out = append(out, notEnforced{Policy: id, Fields: fields})
	}
	return out
}

// policyCoversProfile reports whether a policy's resource scope covers one profile: the profile
// it names, every profile of the credential it names, and every profile where it names no one
// entity. A policy that can decide on Cipher's own authority alone covers none, though it may name
// no resource (validate.go's scopeCredentials reads it the same way), so the page and the refusal
// agree on what a policy covers.
func policyCoversProfile(parsed cedarpolicy.Policy, row policyrev.ProfileRow, name string) bool {
	if !parsed.ConfersAccess() {
		return false
	}
	switch entityType, id := parsed.ResourceScope(); entityType {
	case "Profile":
		return id == name
	case "Credential":
		return id == row.Credential
	default:
		return true
	}
}

// affectedProfiles is every profile of the revision the change leaves that the change concerns:
// its own row written or removed, its credential's row written or removed, or a policy the change
// writes or removes that covers it. A policy row this cannot parse covers them all, as it does
// for whose word the change waits.
func (p *proposal) affectedProfiles(next index) map[string]bool {
	affected := map[string]bool{}
	live := rowIndex(p.base)
	every := func() {
		for name := range next.profiles {
			affected[name] = true
		}
	}
	for _, key := range p.items {
		switch key.Item {
		case "profile":
			affected[key.Key] = true
		case "credential":
			for _, side := range []index{live, next} {
				for name, row := range side.profiles {
					if row.Credential == key.Key {
						affected[name] = true
					}
				}
			}
		case "policy":
			for _, side := range []index{live, next} {
				row, held := side.policies[key.Key]
				if !held {
					continue
				}
				parsed, err := cedarpolicy.ParsePolicyUnchecked(row.ID, row.Text)
				if err != nil {
					every()
					continue
				}
				for name, profile := range next.profiles {
					if policyCoversProfile(parsed, profile, name) {
						affected[name] = true
					}
				}
			}
		}
	}
	return affected
}
