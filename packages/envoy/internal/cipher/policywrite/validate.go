package policywrite

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/scopediff"
)

// validate checks a change stage by stage: a stage that refuses answers with every problem it
// found, and the stages after it do not run, so the reason a reader gets is the first rule the
// change breaks. It fills the proposal's rows and items on the way, and carries a converted
// profile's provenance forward where the change leaves its effective content equal.
func (s *Service) validate(ctx context.Context, p *proposal) error {
	p.next = applyChange(p.base, p.change)
	p.items = itemsOf(p.change)
	// A policy's scope is what names the owners a change waits for, and the page must name them
	// for a change any stage refuses, so it is filled before the stages run. The policy stage
	// reads it again under the strict validator, which is what decides whether the change saves.
	fillPolicyScopes(p)
	live := rowIndex(p.base)
	next := rowIndex(p.next)
	for _, stage := range []func() ([]Problem, error){
		func() ([]Problem, error) { return shapeProblems(p.change, live), nil },
		func() ([]Problem, error) { return bindingProblems(p.change, live), nil },
		func() ([]Problem, error) { return s.capabilityProblems(p.change), nil },
		// Before the profiles, which are checked against their credential's type.
		func() ([]Problem, error) {
			problems, err := s.storeFacts(ctx, p, live)
			next = rowIndex(p.next)
			return problems, err
		},
		func() ([]Problem, error) { return s.profileProblems(p, live, next), nil },
		func() ([]Problem, error) { return s.recreatedProblems(ctx, p, live) },
		func() ([]Problem, error) { return s.proxyHostProblems(p), nil },
		func() ([]Problem, error) { return s.takenNameProblems(ctx, p, live, next) },
		func() ([]Problem, error) { return s.needsProxyProblems(p), nil },
		func() ([]Problem, error) { return s.policyProblems(p, next), nil },
		func() ([]Problem, error) { return unconvertedProblems(p, live), nil },
		func() ([]Problem, error) {
			return append(credentialProblems(p.change, next, s.services()), strandedProblems(p.change, live, next)...), nil
		},
		func() ([]Problem, error) { return proxyFloor(p.change, live), nil },
	} {
		problems, err := stage()
		if err != nil {
			return err
		}
		if len(problems) > 0 {
			return invalid(problems...)
		}
	}
	return s.carryProvenance(p, live)
}

// index is the rows of one revision by key.
type index struct {
	credentials map[string]policyrev.CredentialRow
	profiles    map[string]policyrev.ProfileRow
	policies    map[string]policyrev.PolicyRow
}

func rowIndex(rows policyrev.Rows) index {
	i := index{
		credentials: make(map[string]policyrev.CredentialRow, len(rows.Credentials)),
		profiles:    make(map[string]policyrev.ProfileRow, len(rows.Profiles)),
		policies:    make(map[string]policyrev.PolicyRow, len(rows.Policies)),
	}
	for _, row := range rows.Credentials {
		i.credentials[row.Name] = row
	}
	for _, row := range rows.Profiles {
		i.profiles[row.Name] = row
	}
	for _, row := range rows.Policies {
		i.policies[row.ID] = row
	}
	return i
}

// shapeProblems refuses a change whose items are not a change of this store's rows at all: a row
// with no key, one key put twice, and a removal of a key the revision does not hold. That no
// person's file names the conversion's provenance is changeOfFile's rule and not one of these: a
// recorded change holds the provenance carryProvenance gave it, and is validated again when its
// author confirms it.
func shapeProblems(change policyrev.PolicyChange, live index) []Problem {
	var problems []Problem
	seen := func(kind string, keys []string) {
		for _, key := range keys {
			if key == "" {
				problems = append(problems, problem(kind, "(unnamed)", ReasonFileInvalid, "a %s needs its name", kind))
			}
		}
		sorted := slices.Sorted(slices.Values(keys))
		for i := 1; i < len(sorted); i++ {
			if sorted[i] == sorted[i-1] {
				problems = append(problems, problem(kind, sorted[i], ReasonFileInvalid, "the file holds %s %s twice", kind, sorted[i]))
			}
		}
	}
	credentials := make([]string, len(change.Put.Credentials))
	for i, row := range change.Put.Credentials {
		credentials[i] = row.Name
	}
	seen("credential", credentials)
	profiles := make([]string, len(change.Put.Profiles))
	for i, row := range change.Put.Profiles {
		profiles[i] = row.Name
	}
	seen("profile", profiles)
	policies := make([]string, len(change.Put.Policies))
	for i, row := range change.Put.Policies {
		policies[i] = row.ID
	}
	seen("policy", policies)
	written := map[string][]string{"credential": credentials, "profile": profiles, "policy": policies}
	for _, key := range change.Removed {
		if slices.Contains(written[key.Item], key.Key) {
			problems = append(problems, problem(key.Item, key.Key, ReasonFileInvalid,
				"the file both writes and removes %s %s, and one item takes one answer", key.Item, key.Key))
			continue
		}
		held := false
		switch key.Item {
		case "credential":
			_, held = live.credentials[key.Key]
		case "profile":
			_, held = live.profiles[key.Key]
		case "policy":
			_, held = live.policies[key.Key]
		default:
			problems = append(problems, problem(key.Item, key.Key, ReasonUnknownItem,
				"a change removes a credential, a profile or a policy, and %q is none of them", key.Item))
			continue
		}
		if !held {
			problems = append(problems, problem(key.Item, key.Key, ReasonUnknownItem, "this revision holds no %s %s", key.Item, key.Key))
		}
	}
	return problems
}

// bindingProblems keeps the binding profiles of App operations to the converter: a person neither
// writes one, nor edits or removes one, nor gives another profile a binding App id.
func bindingProblems(change policyrev.PolicyChange, live index) []Problem {
	var problems []Problem
	reserved := func(name, why string) {
		problems = append(problems, problem("profile", name, ReasonBindingProfileReserved, "%s", why))
	}
	for _, row := range change.Put.Profiles {
		if row.BindingAppID != "" {
			reserved(row.Name, "a binding App id is written by the conversion of App operations alone")
		}
		if held, ok := live.profiles[row.Name]; ok && held.BindingAppID != "" {
			reserved(row.Name, "this is a binding profile of App operations, which the conversion owns")
		}
	}
	for _, key := range change.Removed {
		if key.Item != "profile" {
			continue
		}
		if held, ok := live.profiles[key.Key]; ok && held.BindingAppID != "" {
			reserved(key.Key, "this is a binding profile of App operations, which the conversion owns")
		}
	}
	return problems
}

// profileProblems runs today's profile checks against the credential rows and proxy kinds of the
// proposed revision, on every profile the change writes and on every profile of a credential the
// change writes, since a changed source changes what its profiles are held to.
//
// Two rows the change does not write are not held to the checks of a served profile. A binding
// profile of App operations serves no grant and no set serves it, and the converter writes it with
// a name, a credential and a binding App id alone, so the checks of a served profile refuse every
// one of them: it is held instead to the one thing about its credential that can break it, that
// the credential is still a GitHub App. And a profile the change does not write is weighed by the
// rules the credential can move alone (policy.CheckProfileRowAgainstCredential), against the
// credential as it stands now and as it stood: a fault the row already carried is not this
// change's doing, and every rule the change can break is still weighed. Otherwise one profile
// nobody touched would freeze every later edit of its credential.
//
// A profile the change writes is always checked in full. A row the exemption lets through serves
// nobody of itself: the conversion writes no use permit for a profile it could not serve, and
// Cedar decides by permits, which no rule here writes.
func (s *Service) profileProblems(p *proposal, live, next index) []Problem {
	var problems []Problem
	// The proxy kind a written row is held to is read first, and the row is left holding that
	// kind as this store writes it, so that two files of one meaning leave one revision.
	for i, row := range p.change.Put.Profiles {
		credential, held := next.credentials[row.Credential]
		if !held {
			continue
		}
		fixed, kindProblems := s.privateKind(row, credential, live)
		problems = append(problems, kindProblems...)
		// A written row that means what the live one means leaves that row as it stands, down to
		// its spelling (policy.SameProfileMeaning): a revision that moved a spelling no reader
		// sees would end every live grant of the profile and change nothing else.
		if was, ok := live.profiles[fixed.Name]; ok && policy.SameProfileMeaning(fixed, was) {
			fixed = was
		}
		p.change.Put.Profiles[i] = fixed
	}
	if len(problems) != 0 {
		return problems
	}
	p.next = applyChange(p.base, p.change)
	next = rowIndex(p.next)
	checked := map[string]bool{}
	check := func(row policyrev.ProfileRow, written bool) {
		if checked[row.Name] {
			return
		}
		checked[row.Name] = true
		credential, held := next.credentials[row.Credential]
		if !held {
			problems = append(problems, problem("profile", row.Name, ReasonCredentialNotConverted,
				"its credential %s has no row in the policy store; its owner writes one first", row.Credential))
			return
		}
		if written && row.Name != row.Credential {
			if _, clash := next.credentials[row.Name]; clash {
				problems = append(problems, problem("profile", row.Name, ReasonProfileNameIsCredential,
					"the revision holds a credential of that name, and this is a profile of %s: a name that is both means one row or the other, by the action asked", row.Credential))
				return
			}
		}
		if written && !s.hooks.SkipProfileMoved {
			if held, ok := live.profiles[row.Name]; ok && held.Credential != row.Credential {
				problems = append(problems, problem("profile", row.Name, ReasonProfileMoved,
					"it is a profile of %s, and a profile of another source is a new profile: write it under its own name", held.Credential))
				return
			}
		}
		if row.BindingAppID != "" && !written {
			if secretType := cmp.Or(credential.Attributes.Legacy[policy.TagType], credential.Attributes.Kind); !policy.ActsAsGitHubApp(secretType) {
				problems = append(problems, problem("profile", row.Name, ReasonProfileInvalid,
					"it binds App operations to %s, which is a %s credential and no GitHub App", row.Credential, secretType))
			}
			return
		}
		if !s.hooks.SkipProfileChecks {
			if written {
				if fault := policy.CheckProfileRow(row, credential, s.kinds(), 0); fault.Reason != "" {
					problems = append(problems, problem("profile", row.Name, ReasonProfileInvalid, "%s: %s", fault.Reason, fault.Detail))
					return
				}
			} else if added := s.addedFaults(row, credential, live); len(added) != 0 {
				problems = append(problems, problem("profile", row.Name, ReasonProfileInvalid, "%s: %s", added[0].Reason, added[0].Detail))
				return
			}
		}
		if err := cedarpolicy.CheckProfileEntity(row, credential); err != nil {
			problems = append(problems, problem("profile", row.Name, ReasonProfileInvalid, "%s", err.Error()))
		}
	}
	for _, row := range p.change.Put.Profiles {
		check(row, true)
	}
	for _, written := range p.change.Put.Credentials {
		for _, row := range p.next.Profiles {
			if row.Credential == written.Name {
				check(row, false)
			}
		}
	}
	return problems
}

// capabilityProblems refuses each profile the change writes under the name of a capability that Cipher
// mints and holds (policy.Profiles.Mints). The load serves such a row to nobody, so it would only stand
// in the policy as access that is not there. A removal is not refused: a row from before this rule, or
// from before its name became a capability's, can be taken away.
func (s *Service) capabilityProblems(change policyrev.PolicyChange) []Problem {
	var problems []Problem
	file := s.kinds()
	for _, row := range change.Put.Profiles {
		if file.Mints(row.Name) {
			problems = append(problems, problem("profile", row.Name, ReasonProfileNameMinted,
				"Cipher mints and holds a capability of this name, so no profile can have it, in this spelling or another: choose another name"))
		}
	}
	return problems
}

// fillPolicyScopes writes each put policy's effect and the credentials its scope covers, read
// without the strict validation so that a policy the validator will refuse still says whose
// credentials it touches. A text that does not parse at all names nobody and is left as the file
// sent it; the policy stage refuses it.
func fillPolicyScopes(p *proposal) {
	if len(p.change.Put.Policies) == 0 {
		return
	}
	next := rowIndex(p.next)
	every := credentialNames(next)
	for i, row := range p.change.Put.Policies {
		parsed, err := cedarpolicy.ParsePolicyUnchecked(row.ID, row.Text)
		if err != nil {
			continue
		}
		row.Effect, row.Credentials = parsed.Effect(), scopeCredentials(parsed, next, every)
		p.change.Put.Policies[i] = row
	}
	p.next = applyChange(p.base, p.change)
}

// credentialNames is every credential name of a revision, sorted: the scope of a policy that names
// no one entity.
func credentialNames(next index) []string {
	every := make([]string, 0, len(next.credentials))
	for name := range next.credentials {
		every = append(every, name)
	}
	slices.Sort(every)
	return every
}

// policyProblems reads each policy the change writes through the pinned Cedar validator and
// Cipher's annotation rules, and fills in the policy's effect and the credentials its scope
// covers under that validation, which fillPolicyScopes has already read without it.
func (s *Service) policyProblems(p *proposal, next index) []Problem {
	var problems []Problem
	every := credentialNames(next)
	for i, row := range p.change.Put.Policies {
		parse := cedarpolicy.ParsePolicy
		if s.hooks.SkipCedarValidation {
			parse = cedarpolicy.ParsePolicyUnchecked
		}
		parsed, err := parse(row.ID, row.Text)
		if err != nil {
			problems = append(problems, problem("policy", row.ID, ReasonPolicyInvalid, "%s", err.Error()))
			continue
		}
		if !s.hooks.SkipCedarValidation {
			if err := cedarpolicy.CheckAnnotations(parsed); err != nil {
				problems = append(problems, problem("policy", row.ID, ReasonPolicyInvalid, "%s", err.Error()))
				continue
			}
		}
		action := parsed.ActionScope()
		// An account principal is given placeholder project facts on the account actions — no projects,
		// listsPrivate false, the project state "none" — and never resolved ones. A policy naming
		// several actions, or none, may be one of those actions, so the rule holds there too.
		resolved := action == string(policy.ActionUse) || action == "approve"
		if !resolved && parsed.ReadsProjectFacts() {
			problems = append(problems, problem("policy", row.ID, ReasonProjectFactsUnresolved,
				"it reads a project fact, and on %s Cipher fills a placeholder for one instead of resolving it", actionNamed(action)))
			continue
		}
		row.Effect = parsed.Effect()
		row.Credentials = scopeCredentials(parsed, next, every)
		p.change.Put.Policies[i] = row
	}
	if len(problems) == 0 {
		p.next = applyChange(p.base, p.change)
	}
	return problems
}

// scopeCredentials is the credentials a policy's scope covers: the one it names, the credential
// of the profile it names, and every credential row where it names no one entity. A policy that can
// decide on Cipher's own authority alone covers none, though it may name no resource.
func scopeCredentials(parsed cedarpolicy.Policy, next index, every []string) []string {
	if !parsed.ConfersAccess() {
		return nil
	}
	switch entityType, id := parsed.ResourceScope(); entityType {
	case "Credential":
		return []string{id}
	case "Profile":
		if row, held := next.profiles[id]; held {
			return []string{row.Credential}
		}
		return nil
	default:
		return slices.Clone(every)
	}
}

// covers is the credentials a policy's scope covers in the revision i holds, read from its text. A
// policy that names no one resource covers every credential there is, those added since it was
// written among them. PolicyRow.Credentials holds what that was on the day of the write, so nothing
// that decides whose word a change needs may read it. A text nobody can parse covers them all.
func (i index) covers(row policyrev.PolicyRow) []string {
	every := credentialNames(i)
	parsed, err := cedarpolicy.ParsePolicyUnchecked(row.ID, row.Text)
	if err != nil {
		return every
	}
	return scopeCredentials(parsed, i, every)
}

// coversHeld is covers without a credential the policy names and i does not hold.
func (i index) coversHeld(row policyrev.PolicyRow) []string {
	return slices.DeleteFunc(i.covers(row), func(name string) bool {
		_, held := i.credentials[name]
		return !held
	})
}

// credentialsOf is the credentials one item of a change concerns, on the side of the change i holds.
func (i index) credentialsOf(key policyrev.RowKey) []string {
	switch key.Item {
	case "credential":
		return []string{key.Key}
	case "profile":
		if row, held := i.profiles[key.Key]; held {
			return []string{row.Credential}
		}
	case "policy":
		if row, held := i.policies[key.Key]; held {
			return i.covers(row)
		}
	}
	return nil
}

// holds is whether the side of the change i holds has the item.
func (i index) holds(key policyrev.RowKey) (held bool) {
	switch key.Item {
	case "credential":
		_, held = i.credentials[key.Key]
	case "profile":
		_, held = i.profiles[key.Key]
	case "policy":
		_, held = i.policies[key.Key]
	}
	return held
}

// confers is what a stored policy can decide on: Cipher's own authority, and access to a credential. A
// text nobody can parse is read as one on credentials, as covers reads it.
func confers(row policyrev.PolicyRow) (authority, access bool) {
	parsed, err := cedarpolicy.ParsePolicyUnchecked(row.ID, row.Text)
	if err != nil {
		return false, true
	}
	return parsed.ConfersAuthority(), parsed.ConfersAccess()
}

// actionNamed is the action a refusal names, worded for a policy that names none or several.
func actionNamed(action string) string {
	if action == "" {
		return "the actions it names"
	}
	return action
}

// adminRules holds an admin credential to the two rules of policy.TagRules that no row can carry,
// and which policy.CheckProfileRow therefore answers no fault for: the conversion moved the
// requesters list and the grant cap out of the tags and into the credential's permits, so a row of
// an admin credential has an empty requesters list and no cap of its own, and the rules are read
// over the permits here. Who may ask for an administrator's credential is named, never left to
// owner and tier alone (ReasonAdminRequesters), and such a grant is reviewed while it is live, so
// it lasts an hour at most (ReasonMaxGrantRequired).
//
// They are read over the revision the change leaves, on every admin credential the change
// touches, so a change that leaves one of them broken is refused whichever item broke it.
func (s *Service) adminRules(p *proposal) error {
	if s.hooks.SkipAdminRules {
		return nil
	}
	var problems []Problem
	next, touched := rowIndex(p.next), p.touched()
	for _, credential := range p.next.Credentials {
		if !credential.Attributes.Admin || !touched[credential.Name] {
			continue
		}
		for _, row := range p.next.Policies {
			if row.Effect != "permit" || !slices.Contains(next.covers(row), credential.Name) {
				continue
			}
			parsed, err := cedarpolicy.ParsePolicyUnchecked(row.ID, row.Text)
			if err != nil || parsed.ActionScope() != string(policy.ActionUse) || parsed.NamesPrincipals() {
				continue
			}
			problems = append(problems, problem("policy", row.ID, ReasonAdminRequesters,
				"%s is an administrator's credential, and this permit names no principal, so it admits everyone", credential.Name))
		}
		names := append([]string{credential.Name}, profileNamesOf(p.next, credential.Name)...)
		for _, name := range names {
			switch cap := p.snapshot.MaxGrant(name); {
			case cap <= 0:
				problems = append(problems, problem("credential", name, ReasonMaxGrantRequired,
					"%s is an administrator's credential, and its permits carry no grant cap", credential.Name))
			case cap > time.Hour:
				problems = append(problems, problem("credential", name, ReasonMaxGrantRequired,
					"%s is an administrator's credential, and its grant cap %s is over an hour", credential.Name, cap))
			}
		}
	}
	if len(problems) > 0 {
		return invalid(problems...)
	}
	return nil
}

// touched is the credentials the items of the change concern, on either side of it. No answer about
// a name of any other credential can change.
func (p *proposal) touched() map[string]bool {
	touched := map[string]bool{}
	for _, side := range []index{rowIndex(p.base), rowIndex(p.next)} {
		for _, key := range p.items {
			for _, name := range side.credentialsOf(key) {
				touched[name] = true
			}
		}
	}
	return touched
}

// strandedProblems refuses a change that leaves a policy covering no credential. Who may change a
// policy is read from the credentials it covers, so nobody could change that one or remove it again,
// and a profile written later under the name it holds would come under it. The withheld floor is
// changed by nobody whatever it covers, and so is a policy on Cipher's own authority, which covers no
// credential by design and holds nothing up. A new policy on a name that neither side holds covers
// nothing before the change either, and is refused as one nobody administers.
func strandedProblems(change policyrev.PolicyChange, live, next index) []Problem {
	var problems []Problem
	for _, id := range slices.Sorted(maps.Keys(next.policies)) {
		row := next.policies[id]
		if _, access := confers(row); id == WithheldFloorID || !access || len(next.coversHeld(row)) != 0 {
			continue
		}
		before := live.coversHeld(row)
		if old, held := live.policies[id]; held {
			before = append(before, live.coversHeld(old)...)
		}
		slices.Sort(before)
		before = slices.Compact(before)
		named := false
		for _, credential := range before {
			if slices.Contains(change.Removed, policyrev.RowKey{Item: "credential", Key: credential}) {
				named = true
				problems = append(problems, problem("credential", credential, ReasonCredentialRowReferenced,
					"the policy %s covers no other credential, and a policy that covers none is administered by nobody; remove that policy in the same change", id))
			}
		}
		if len(before) != 0 && !named {
			problems = append(problems, problem("policy", id, ReasonPolicyCoversNothing,
				"the change leaves it on a profile that does not exist, where nobody administers it; remove it in the same change, or name a profile there is"))
		}
	}
	return problems
}

// profileNamesOf is every profile of credential in rows.
func profileNamesOf(rows policyrev.Rows, credential string) []string {
	var names []string
	for _, row := range rows.Profiles {
		if row.Credential == credential {
			names = append(names, row.Name)
		}
	}
	return names
}

// credentialProblems reads each credential row the change writes as the Credential entity the
// schema declares, and holds its owner to a person or a person group.
func credentialProblems(change policyrev.PolicyChange, next index, services []string) []Problem {
	var problems []Problem
	for _, row := range change.Put.Credentials {
		if err := cedarpolicy.CheckCredentialEntity(row); err != nil {
			problems = append(problems, problem("credential", row.Name, ReasonCredentialInvalid, "%s", err.Error()))
			continue
		}
		if why := ownerFault(row.Attributes.Owner, services); why != "" {
			problems = append(problems, problem("credential", row.Name, ReasonOwnerNotPersonOrGroup, "%s", why))
		}
	}
	for _, key := range change.Removed {
		if key.Item != "credential" {
			continue
		}
		for _, row := range next.profiles {
			if row.Credential == key.Key {
				problems = append(problems, problem("credential", key.Key, ReasonCredentialRowReferenced,
					"the profile %s still names it; remove that profile in the same change", row.Name))
			}
		}
	}
	return problems
}

// ownerFault says why an owner is no owner, and is "" for a person's email or group:<email>. A
// credential nobody can be asked about is a credential nobody can answer for, so shared, a
// registered service and an empty owner are each refused.
func ownerFault(owner string, services []string) string {
	owner = record.CanonicalLogin(strings.TrimSpace(owner))
	switch {
	case owner == "":
		return "an owner is a person's email or group:<email>, and this row names none"
	case owner == policy.OwnerShared:
		return "shared is no owner: a policy change waits for an owner who can answer for it"
	case policy.ValidGroupOwner(owner), policy.ValidPersonOwner(owner):
		return ""
	case slices.Contains(services, owner):
		return "the service " + owner + " is no owner: an owner is a person or a group of people"
	default:
		return "an owner is a person's email or group:<email>, and " + owner + " is neither"
	}
}

// carryProvenance keeps a converted profile's pre-conversion fingerprint on a row whose effective
// content the change leaves equal, and drops it where the change moves it, so an equivalent
// rewrite of a converted profile ends none of its live grants and a real edit ends the grants
// decided under what it replaced. The pair is read only together, and no file sets either.
func (s *Service) carryProvenance(p *proposal, live index) error {
	if len(p.change.Put.Profiles) == 0 {
		return nil
	}
	snapshot, err := cedarpolicy.NewSnapshot(0, p.next)
	if err != nil {
		return invalid(Problem{Item: "file", Reason: ReasonPolicyInvalid, Detail: err.Error()})
	}
	next := rowIndex(p.next)
	for i, row := range p.change.Put.Profiles {
		// A recorded change validated again starts from no provenance, so what it carries is
		// always what this pass decided and never what an earlier one left.
		row.ConvertedDigest, row.ConvertedContent = "", ""
		p.change.Put.Profiles[i] = row
		held, ok := live.profiles[row.Name]
		if !ok || held.ConvertedDigest == "" || held.ConvertedContent == "" {
			continue
		}
		credential, held2 := next.credentials[row.Credential]
		if !held2 {
			continue
		}
		judge, _ := snapshot.JudgeSeconds(row.Name)
		content, err := policy.ProfileContent(row, credential.Attributes, s.kinds(), judge)
		if err != nil || content != held.ConvertedContent {
			continue
		}
		row.ConvertedDigest, row.ConvertedContent = held.ConvertedDigest, held.ConvertedContent
		p.change.Put.Profiles[i] = row
	}
	p.next = applyChange(p.base, p.change)
	return nil
}

// addedFaults is every fault the credential rules give a profile the change does not write that
// the credential did not give it before. The whole lists are compared, never the first fault of
// each: a row that already carried one fault would otherwise hide behind it every fault the
// change adds, since both lists are answered in serve's order and the first of the new list would
// equal the first of the old. A row of a credential the revision does not hold yet has nothing to
// be compared against, so every fault it has is the change's.
func (s *Service) addedFaults(row policyrev.ProfileRow, credential policyrev.CredentialRow, live index) []policy.ProfileFault {
	now := policy.CheckProfileRowCredentialFaults(row, credential, s.kinds(), 0)
	if len(now) == 0 {
		return nil
	}
	before, held := live.credentials[row.Credential]
	if !held {
		return now
	}
	carried := map[policy.ProfileFault]int{}
	for _, fault := range policy.CheckProfileRowCredentialFaults(row, before, s.kinds(), 0) {
		carried[fault]++
	}
	var added []policy.ProfileFault
	for _, fault := range now {
		if carried[fault] > 0 {
			carried[fault]--
			continue
		}
		added = append(added, fault)
	}
	return added
}

// proxyHostProblems refuses a change whose written rows would bind a host that no live profile of
// the same credential binds. Where the proxy decrypts a host it holds that credential's token for
// it, so without this rule one App's owner writes another App's host into their own kind and the
// broker sends their token there.
//
// The set a host is weighed against is read from the revision the change is made on, never from
// history and never from another credential: each host of the kind a written row resolves to must
// already be bound by a live profile of that row's credential. There is no other way in: a proxy
// tag that somebody writes after the conversion is not trusted, so a kind the credential's own tag
// names is weighed like any other.
//
// There is no exception for a profile that is behind no kind today. Putting one behind a kind
// narrows what the session holds, but it newly authorizes the broker to send that secret to
// another service, and those are not the same permission. A new profile has no live row and is
// weighed the same way.
//
// So a host stays removed: once no live profile of the credential binds it, the row that bound it
// cannot be proposed again. A removal is never refused, since taking an access away is a person's
// to do.
func (s *Service) proxyHostProblems(p *proposal) []Problem {
	if len(p.change.Put.Profiles) == 0 {
		return nil
	}
	live, next := rowIndex(p.base), rowIndex(p.next)
	declared := s.kinds().Kinds()
	var problems []Problem
	for _, written := range p.change.Put.Profiles {
		// The row in the form this store would hold it, after the profile stage has written in
		// the kind a credential's tag names: the kind weighed here is the kind saved.
		row, held := next.profiles[written.Name]
		if !held || row.BindingAppID != "" {
			continue
		}
		credential, ok := next.credentials[row.Credential]
		if !ok {
			continue
		}
		kind, err := row.Kind(credential.Attributes.Legacy[policy.TagProxy], declared)
		if err != nil {
			// A kind nobody can resolve is weighed against nothing, so it is refused rather than
			// passed over: this is the one stage that says where a credential may be sent.
			problems = append(problems, problem("profile", row.Name, ReasonProxyHostNotApproved,
				"its proxy kind cannot be read, so the hosts it would bind cannot be weighed: %s", err.Error()))
			continue
		}
		if kind == nil {
			continue
		}
		// AddedHosts, the comparison the scope report uses, so that a host the report does not
		// call new is not refused here: it knows a wildcard that binds a name already.
		for _, host := range scopediff.AddedHosts(s.hostsBoundNow(p.base, live, row.Credential, declared), kind.Hosts) {
			problems = append(problems, problem("profile", row.Name, ReasonProxyHostNotApproved,
				"its proxy kind binds the host %s, and no live profile of %s binds it: the broker would send that credential to a service it does not send it to now",
				host, row.Credential))
		}
	}
	return problems
}

// hostsBoundNow is every host the live revision binds for one credential, read through the same
// resolver the load reads a row's kind with.
func (s *Service) hostsBoundNow(rows policyrev.Rows, live index, credential string, declared []proxyrules.Kind) []string {
	var bound []string
	source, held := live.credentials[credential]
	if !held {
		return nil
	}
	tag := source.Attributes.Legacy[policy.TagProxy]
	for _, row := range rows.Profiles {
		if row.BindingAppID != "" || row.Credential != credential {
			continue
		}
		kind, err := row.Kind(tag, declared)
		if err != nil || kind == nil {
			continue
		}
		bound = append(bound, kind.Hosts...)
	}
	return bound
}
