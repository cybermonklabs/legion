package policy

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// profileKeyPrefix opens the key a refused profile has in Set.Refused (profileKey). No secret's
// whole name in the store holds a colon after a prefix that ends in "/" or "-", so the two kinds
// of key never meet.
const profileKeyPrefix = "profile:"

// profileKey is the key a refused profile has in Set.Refused and the name its RefusedMessage line
// carries: "profile:" and the profile's name.
func profileKey(name string) string { return profileKeyPrefix + name }

// apply is set, the stored secrets a load or a reread read with the values Current refuses taken
// out (withhold), with the profiles applied, which is the set Current makes live:
//
//   - each profile that passes against its source (serve) is served by its name, as a Secret made
//     of its source, its project tags included, with its source's value version, so a mint the
//     decoder refuses refuses that source (Current.RefuseValue); each that fails is refused, keyed
//     profileKey, and serves nothing by its name, so a name a profile holds is never released as a
//     stored value;
//   - a stored secret a profile of another source names is refused too
//     (ReasonProfileNameTaken), by its own id, unless it is superseded by that profile's source
//     (supersededBy): then the profile is served by the name and the stored secret is not;
//   - a source profiles of other names use is served only through them, except preserved agent
//     sources (keepsAutomaticSource) and human sources whose types release without a profile
//     beside one decision profile (keepsHumanSource); an App gains no own-name mint scope;
//   - each served dotted github-app secret whose first label is github (accessWordKind) and that
//     does not carry proxy-narrowed=true gets five access-word profiles (withWords, AccessWords)
//     with its github-owners accounts, the word's permissions and value token; its own name is
//     normally refused in profileRefused alone (ReasonGitHubAppByName, naming the five words).
//     A human source with a decision profile and a second explicit file profile is also refused
//     by store id with ReasonGitHubAppByName, while its profiles get ReasonProxyNarrowedProfiles.
//     A file profile whose name is a word's name (WordName) is refused in Set.Refused under
//     profileKey with ReasonNameIsAccessWord (not in profileRefused) while the
//     word is served; one whose name is a dotted App's own name is refused under profileKey with
//     ReasonGitHubAppByName. A word skips the profile-name-taken rule, since no stored secret can
//     hold its name;
//   - an uppercase github-app secret, a dotted one whose first label is not github, and a
//     github-installations secret of either form, gets no access words and keeps the rule that
//     refuses it by its own id when no profile names it (ReasonGitHubAppByName,
//     ReasonGitHubInstallationsNoProfile);
//   - a secret tagged proxy-narrowed=true (TagProxyNarrowed) gets no access words and is served
//     through exactly one profile, which has an allow: where no profile names it, as its source
//     or by its name, it is refused by its own id, and where the one profile that names it has no
//     allow, or more than one does, it is refused so and each of those profiles is too
//     (ReasonProxyNarrowedProfiles). A preserved human source keeps its kind's allow alone;
//     the narrowed profile's calls use its own allow;
//   - a source whose profile is behind no kind while only the proxy scopes its credential is
//     refused by its own id too (ReasonProfileSourceNotProxied), as that profile is;
//   - with uppercaseOff, the deployment's uppercase names off (Configuration.UppercaseNamesOff),
//     each profile of an uppercase name is refused (ReasonNameMalformed), as the load refuses
//     each stored secret of one.
//
// Each profile is checked against set's stored secrets alone, never against another profile, so
// a profile is never the source of another. prefix is the namespace, from which a stored secret's
// id is formed. A set with no profiles to apply, no github-app secret to serve words for or
// refuse and no narrowed secret is answered as it is, so a deployment of none of them allocates
// nothing here and its Version stays where it was.
func (p Profiles) apply(set *Set, prefix string, uppercaseOff bool) *Set {
	if len(p.list) == 0 && !servesAny(set, func(s Secret) bool { return ServesGitHubTokens(s.Type()) || s.ProxyNarrowed }) {
		return set
	}
	derived, rejected := p.withWords(set)
	served := maps.Clone(set.Secrets)
	versions := maps.Clone(set.versions)
	refused := make(map[string]Refusal, len(set.Refused)+len(derived.list)+len(rejected))
	maps.Copy(refused, set.Refused)
	maps.Copy(refused, rejected)
	byName := map[string]Refusal{}
	narrowedProfiles, sources := derived.narrowed(set)
	var redundant []string
	for i := range derived.list {
		profile := &derived.list[i]
		delete(served, profile.Name)
		delete(versions, profile.Name)
		// The narrowed rule's refusal comes before every rule of serve that reads the profile's
		// source, and after the two that read none (sourcelessRefusal).
		secret, refusal := Secret{}, sourcelessRefusal(profile, set, uppercaseOff)
		switch narrowedRefusal, narrowed := narrowedProfiles[profile.Name]; {
		case refusal.Reason != "":
		case narrowed:
			refusal = narrowedRefusal
		default:
			secret, refusal = derived.serve(i, set, prefix)
		}
		if refusal.Reason == "" {
			served[profile.Name] = secret
			if version, listed := set.versions[profile.Source]; listed {
				versions[profile.Name] = version
			}
			// A proxy string its source's tag repeats is one the file can drop. This goes with the
			// string, once every source a profile names carries its own proxy tag.
			if profile.ProxyKind != "" && set.Secrets[profile.Source].Proxy == profile.ProxyKind {
				redundant = append(redundant, profile.Name)
			}
			continue
		}
		if refusal.Reason == ReasonProfileMinted {
			// A dpop profile is proxy configuration and no secret: it is served as nothing, a
			// stored secret of its name with it (deleted above), and it is no refusal either, so
			// it writes no refused line and counts in no broker_unservable_secrets series.
			continue
		}
		refused[profileKey(profile.Name)] = refusal
		byName[profile.Name] = refusal
		if stored, taken := set.Secrets[profile.Name]; taken && refusal.Reason == ReasonProfileNameTaken {
			refused[prefix+slugOf(profile.Name)] = Refusal{Reason: ReasonProfileNameTaken, Owner: stored.Owner, Detail: "the profile " + profile.Name + " holds this name"}
		}
		if source := set.Secrets[profile.Source]; refusal.Reason == ReasonProfileSourceNotProxied && scopedOnlyByProxy(source.Type()) {
			if _, held := sources[profile.Source]; !held {
				sources[profile.Source] = Refusal{Reason: ReasonProfileSourceNotProxied, Owner: source.Owner, Detail: "its profile " + profile.Name + " is behind no kind, and only Cipher's proxy scopes its credential"}
			}
		}
	}
	for source := range derived.of {
		if derived.Lookup(source) == nil && !derived.keepsAutomaticSource(set.Secrets[source]) && !derived.keepsHumanSource(set.Secrets[source]) {
			delete(served, source)
			delete(versions, source)
		}
	}
	for name, secret := range set.Secrets {
		if derived.keepsHumanSource(secret) {
			if current, ok := served[name]; !ok || current.Profile != nil {
				served[name] = secret
				if version, listed := set.versions[name]; listed {
					versions[name] = version
				}
				delete(byName, name)
			}
		}
		if hasAccessWords(secret) {
			delete(served, name)
			delete(versions, name)
			byName[name] = Refusal{Reason: ReasonGitHubAppByName, Owner: secret.Owner, Detail: appWordsDetail(name)}
			continue
		}
		if derived.Lookup(name) != nil || derived.Of(name) != nil || !ServesGitHubTokens(secret.Type()) {
			continue
		}
		delete(served, name)
		delete(versions, name)
		// An uppercase App, a dotted one whose first label is not github, and a dotted one tagged
		// proxy-narrowed=true have no access words (hasAccessWords): each is served through the
		// profiles that name it alone.
		reason, detail := ReasonGitHubAppByName, "no profile names it, and an uppercase name has no access words"
		if isDotted(name) {
			detail = "no profile names it, and it has no access words"
		}
		if secret.Type() == TypeGitHubInstallations {
			reason, detail = ReasonGitHubInstallationsNoProfile, "no profile names it, and every GitHub token the broker hands over is a profile's"
		}
		refusal := Refusal{Reason: reason, Owner: secret.Owner, Detail: detail}
		refused[prefix+slugOf(name)] = refusal
		byName[name] = refusal
	}
	// A source refused by its own name: by its own id, whatever profile of its name the loop above
	// refused, whose own refusal is what a request for the name reads.
	for name, refusal := range sources {
		if secret, servedAsProfile := served[name]; servedAsProfile && secret.Profile != nil {
			continue
		}
		delete(served, name)
		delete(versions, name)
		if _, held := refused[prefix+slugOf(name)]; !held {
			refused[prefix+slugOf(name)] = refusal
		}
		if _, held := byName[name]; !held {
			byName[name] = refusal
		}
	}
	applied := *set
	applied.Secrets, applied.Refused, applied.versions = served, refused, versions
	next := setOf(derived, &applied)
	next.profiles, next.profileRefused, next.redundantProxy = derived, byName, redundant
	return next
}

// keepsAutomaticSource preserves existing automatic uses when the file only adds explicitly
// requested judge profiles. It never bypasses token-type or existing profile-only narrowing.
func (p Profiles) keepsAutomaticSource(source Secret) bool {
	if source.Tier != TierAgent || source.ProxyNarrowed || ServesGitHubTokens(source.Type()) {
		return false
	}
	for _, name := range p.Of(source.Name) {
		if p.Lookup(name).Tier != TierJudge {
			return false
		}
	}
	return true
}

// keepsHumanSource leaves the whole human scope with its owner beside one narrowed profile.
func (p Profiles) keepsHumanSource(source Secret) bool {
	if source.Tier != TierHuman || ServesGitHubTokens(source.Type()) {
		return false
	}
	names := p.Of(source.Name)
	if own := p.Lookup(source.Name); own != nil && own.Proxy == nil && own.Source == source.Name {
		return len(names) == 0 && (own.Tier == TierJudge || own.candidate(source))
	}
	if len(names) != 1 {
		return false
	}
	profile := p.Lookup(names[0])
	return profile.Tier == TierJudge || profile.candidate(source)
}

// hasDecisionProfile reads explicit entries only: generated access words never count as a
// second file profile and remain at the human source's tier.
func (p Profiles) hasDecisionProfile(source Secret) bool {
	if own := p.Lookup(source.Name); own != nil && own.Proxy == nil && own.Source == source.Name &&
		(own.Tier == TierJudge || own.candidate(source)) {
		return true
	}
	for _, name := range p.Of(source.Name) {
		profile := p.Lookup(name)
		if _, _, word := WordName(name); !word && (profile.Tier == TierJudge || profile.candidate(source)) {
			return true
		}
	}
	return false
}

// humanDecisionProfileFault refuses a human source that has a judge-tier or candidate profile
// beside another explicit profile. A source tagged proxy-narrowed=true is left to the narrowed rule
// (NarrowedFaults), which already serves such a source through exactly one profile, so each case
// has one rule that refuses it.
func (p Profiles) humanDecisionProfileFault(source Secret) ProfileFault {
	if source.Tier != TierHuman || source.ProxyNarrowed || !p.hasDecisionProfile(source) {
		return ProfileFault{}
	}
	count := 0
	if own := p.Lookup(source.Name); own != nil && own.Proxy == nil && own.Source == source.Name {
		count++
	}
	for _, name := range p.Of(source.Name) {
		if _, _, word := WordName(name); !word {
			count++
		}
	}
	if count > 1 {
		return ProfileFault{Reason: ReasonProxyNarrowedProfiles, Detail: "a human source with a judge or candidate profile has exactly one explicit profile"}
	}
	return ProfileFault{}
}

func humanSourceNameFault(profile *Profile, source Secret) ProfileFault {
	if source.Tier != TierHuman || profile.Name != source.Name {
		return ProfileFault{}
	}
	if profile.Tier == TierJudge || profile.candidate(source) {
		return ProfileFault{Reason: ReasonJudgeProfileTakesSourceName, Detail: "a judge-tier or candidate profile uses a different name so its human-tier source keeps its own name"}
	}
	return ProfileFault{}
}

// hasAccessWords reports whether secret gets the five generated GitHub access words: a served
// github-app secret whose name is dotted and has the first label github (accessWordKind), which is
// the shape WordName reserves a word's name by, and that does not carry proxy-narrowed=true.
func hasAccessWords(secret Secret) bool {
	kind, _, dotted := strings.Cut(secret.Name, ".")
	return secret.Type() == TypeGitHubApp && dotted && kind == accessWordKind && !secret.ProxyNarrowed
}

// ProfileNameFault is the fault for which the policy load refuses a file profile by its name
// alone, before it holds the profile to its source (withWords), and the zero ProfileFault for a
// name it does not refuse: a name of an access word's shape (WordName) is ReasonNameIsAccessWord,
// whether or not an App of that name is stored, and the own name of a dotted github-app secret
// that stored holds is ReasonGitHubAppByName, which names the App's five access words where it
// gets them (hasAccessWords). stored is the stored secrets by name: the load passes the secrets
// it serves, and `envoy-broker profiles check` the secrets its store list reads
// (Profiles.SecretOfTags), so a name stored holds nothing of leaves the word's shape alone to
// decide. The load and the check both refuse through it, so they refuse the same names in the
// same words.
func ProfileNameFault(name string, stored map[string]Secret) ProfileFault {
	if fault := wordNameFault(name); fault.Reason != "" {
		return fault
	}
	if !isDotted(name) {
		return ProfileFault{}
	}
	app, held := stored[name]
	if !held || app.Type() != TypeGitHubApp {
		return ProfileFault{}
	}
	detail := "a dotted github-app secret is never served by its own name"
	if hasAccessWords(app) {
		detail = appWordsDetail(name)
	}
	return ProfileFault{Reason: ReasonGitHubAppByName, Detail: detail}
}

// withWords returns a derived Profiles over set: p's file entries without any whose name is a
// reserved access word (WordName) or a served dotted github-app secret's own name
// (ProfileNameFault), followed by five word entries (AccessWords) for each served secret that
// gets words (hasAccessWords). rejected holds the refusal of each withheld file entry, keyed as
// apply keys a profile's refusal (profileKey), with the owner of the entry's source, or else of
// the stored secret of its name. When no served secret gets words and p holds no entry to
// withhold, p is returned as it is, with no refusal.
func (p Profiles) withWords(set *Set) (derived Profiles, rejected map[string]Refusal) {
	var wordApps []string
	for name, secret := range set.Secrets {
		if hasAccessWords(secret) {
			wordApps = append(wordApps, name)
		}
	}
	slices.Sort(wordApps)
	for _, profile := range p.list {
		fault := ProfileNameFault(profile.Name, set.Secrets)
		if fault.Reason == "" {
			continue
		}
		if rejected == nil {
			rejected = map[string]Refusal{}
		}
		owner := cmp.Or(set.Secrets[profile.Source].Owner, set.Secrets[profile.Name].Owner)
		rejected[profileKey(profile.Name)] = Refusal{Reason: fault.Reason, Owner: owner, Detail: fault.Detail}
	}
	if len(wordApps) == 0 && rejected == nil {
		return p, nil
	}
	total := len(p.list) + len(wordApps)*len(accessWordList)
	derived = p
	derived.list = make([]Profile, 0, total)
	derived.digests = make([]string, 0, total)
	derived.index = make(map[string]int, total)
	derived.of, derived.legacy = nil, nil
	for i, profile := range p.list {
		if _, withheld := rejected[profileKey(profile.Name)]; !withheld {
			derived.add(profile, p.digests[i], p.legacyAt(i))
		}
	}
	for _, appName := range wordApps {
		accounts := set.Secrets[appName].GitHubOwnerLogins()
		target := ""
		if set.Secrets[appName].Tier == TierJudge {
			target = record.TargetGitHubRepository
		}
		for _, w := range accessWordList {
			entry := Profile{
				Name:   appName + "." + w.word,
				Source: appName,
				GitHub: &GitHubBlock{Accounts: accounts, Permissions: maps.Clone(w.permissions), Value: githubname.ValueToken},
				Target: target,
			}
			derived.add(entry, digestOf(entry, derived.fileServed(&entry)), nil)
		}
	}
	return derived, rejected
}

// narrowed is the narrowed rule over set's stored secrets tagged proxy-narrowed=true (Secret.
// ProxyNarrowed), as NarrowedFaults words it: the refusal of each profile the rule refuses, by its
// name, and of each such secret it refuses by its own name, each with the secret's owner.
func (p Profiles) narrowed(set *Set) (map[string]Refusal, map[string]Refusal) {
	profiles, sources := map[string]Refusal{}, map[string]Refusal{}
	for name, secret := range set.Secrets {
		if fault := p.humanDecisionProfileFault(secret); fault.Reason != "" {
			refusal := Refusal{Reason: fault.Reason, Owner: secret.Owner, Detail: fault.Detail}
			sources[name] = refusal
			if secret.Type() == TypeGitHubApp {
				sources[name] = Refusal{Reason: ReasonGitHubAppByName, Owner: secret.Owner, Detail: "the stored App is served only through its scoped profiles"}
			}
			if own := p.Lookup(name); own != nil && own.Proxy == nil && own.Source == name {
				profiles[name] = refusal
			}
			for _, profileName := range p.Of(name) {
				if _, _, word := WordName(profileName); !word {
					profiles[profileName] = refusal
				}
			}
			continue
		}
		if !secret.ProxyNarrowed {
			continue
		}
		own, of := p.NarrowedFaults(name)
		if own.Reason != "" {
			sources[name] = Refusal{Reason: own.Reason, Owner: secret.Owner, Detail: own.Detail}
		}
		for profile, fault := range of {
			profiles[profile] = Refusal{Reason: fault.Reason, Owner: secret.Owner, Detail: fault.Detail}
		}
	}
	return profiles, sources
}

// NarrowedFaults is the narrowed rule for the stored secret name, tagged proxy-narrowed=true: it is
// served through exactly one profile of p, which names it as its source or by its name, and which
// has an allow. It answers the secret's own fault, the zero ProfileFault where the rule serves it,
// and the fault of each profile the rule refuses, by the profile's name, nil for none; each fault
// is ReasonProxyNarrowedProfiles, worded as the policy load words it. No profile names it: the
// secret is refused. Its one profile has no allow: the secret and that profile are. More than one
// names it: the secret and each of them are, since each would put its credential on its kind's
// hosts with the kind's allow alone. The load holds every served stored secret so tagged to it
// (apply), and `envoy-broker profiles check` holds each secret its store list so tags to it.
func (p Profiles) NarrowedFaults(name string) (ProfileFault, map[string]ProfileFault) {
	var naming []string
	for i := range p.list {
		if p.list[i].Source == name || p.list[i].Name == name {
			naming = append(naming, p.list[i].Name)
		}
	}
	fault := func(detail string) ProfileFault {
		return ProfileFault{Reason: ReasonProxyNarrowedProfiles, Detail: detail}
	}
	tagged := TagProxyNarrowed + "=" + ProxyNarrowedTrue
	switch {
	case len(naming) == 0:
		return fault("it is tagged " + tagged + ", and no profile names it"), nil
	case len(naming) == 1 && p.Lookup(naming[0]).Allow != nil:
		return ProfileFault{}, nil
	case len(naming) == 1:
		return fault("it is tagged " + tagged + ", and its one profile, " + naming[0] + ", has no allow"),
			map[string]ProfileFault{naming[0]: fault("its source " + name + " is tagged " + tagged + ", and the profile has no allow")}
	}
	why := fault(fmt.Sprintf("%s is tagged %s, and %d profiles name it: %s", name, tagged, len(naming), strings.Join(naming, ", ")))
	profiles := make(map[string]ProfileFault, len(naming))
	for _, profile := range naming {
		profiles[profile] = why
	}
	return why, profiles
}

// servesAny reports whether set serves a secret match holds of.
func servesAny(set *Set, match func(Secret) bool) bool {
	for _, secret := range set.Secrets {
		if match(secret) {
			return true
		}
	}
	return false
}

// scopedOnlyByProxy reports whether a credential of secretType is one a profile cannot narrow at a
// mint, so only Cipher's proxy scopes it: a stored token (no type), a google-login, an azure-login
// or an anthropic-federation secret's.
func scopedOnlyByProxy(secretType string) bool {
	switch secretType {
	case "", TypeGoogleLogin, TypeAzureLogin, TypeAnthropicFederation:
		return true
	}
	return false
}

// sourcelessRefusal is the refusal of profile by the two rules of R2 that read no source, which
// come before every other: a profile of kind dpop is never served (ReasonProfileMinted), and with
// uppercaseOff (Configuration.UppercaseNamesOff) neither is a profile of an uppercase name
// (ReasonNameMalformed). It is the zero Refusal for any other profile.
func sourcelessRefusal(profile *Profile, set *Set, uppercaseOff bool) Refusal {
	switch {
	case profile.Proxy != nil:
		// Proxy configuration for a capability the broker mints for a grant of its own and holds:
		// no stored secret is ever its value, so a stored secret of its name is not served
		// through it, and nothing of it can be requested or approved. This branch goes with the
		// dpop block, once the minted capabilities are a kind of the file.
		return Refusal{Reason: ReasonProfileMinted, Detail: "a profile of kind " + ProxyBlockKindDPoP + " is a capability the broker mints and holds, never a secret the policy serves"}
	case uppercaseOff && !isDotted(profile.Name):
		return Refusal{Reason: ReasonNameMalformed, Owner: set.Secrets[profile.Source].Owner, Detail: "the profile's name is uppercase, and this broker serves dotted names alone"}
	}
	return Refusal{}
}

// NamespaceFault is the namespace rule for profile, a profile of p, served from source: its dotted
// name's namespace must take its owner, which is its source's (namespaceFault), so a file cannot
// serve one person's source in another's namespace. The load holds each profile to it after its
// source and its name are found servable and before its blocks (serve), and `envoy-broker profiles
// check` holds each profile to it under its source as Profiles.SecretOfTags reads the store's
// tags, which leave a secret with no owner tag no owner: such a source takes no rule here, as no
// secret the load serves lacks one.
func (p Profiles) NamespaceFault(profile *Profile, source Secret) ProfileFault {
	if source.Owner == "" {
		return ProfileFault{}
	}
	reason, detail := namespaceFault(profile.Name, source.Owner, source.ownership, p.namespaces)
	return ProfileFault{Reason: reason, Detail: detail}
}

// serve checks the profile at index i against its source among set's stored secrets and answers
// the Secret it is served as, or the refusal of the first rule it fails, in R2's order, after the
// two rules that read no source (sourcelessRefusal). Its source is no stored secret set serves;
// its name is another stored secret's; its dotted name's namespace does not take its owner, which
// is its source's (namespaceFault), so a file cannot serve one person's source in another's
// namespace; its github or google block does not fit the source; the tag rules (TagRules) refuse
// its tags, the profile's own over its source's, so a profile of an admin source is held to the
// admin rules; it is looser than its source; or it does not fit Cipher's proxy (proxied), which
// holds the first label of its dotted name to its kind too.
func (p Profiles) serve(i int, set *Set, prefix string) (Secret, Refusal) {
	profile := &p.list[i]
	source, ok := set.Secrets[profile.Source]
	if !ok {
		return Secret{}, p.sourceMissing(profile, set, prefix)
	}
	refuse := func(reason, detail string) (Secret, Refusal) {
		return Secret{}, Refusal{Reason: reason, Owner: source.Owner, Detail: detail}
	}
	if profile.Name != profile.Source && storeHolds(set, profile.Name, prefix) {
		// An entry of a word's shape that reaches serve is a generated word (withWords withholds
		// every file entry of that shape, ProfileNameFault), and no stored secret can hold its
		// name: the load refuses one that does (ReasonNameIsAccessWord).
		if _, _, word := WordName(profile.Name); !word && !supersededBy(set, profile, prefix) {
			return refuse(ReasonProfileNameTaken, "the stored secret "+profile.Name+" holds this name")
		}
	}
	if fault := p.NamespaceFault(profile, source); fault.Reason != "" {
		return refuse(fault.Reason, fault.Detail)
	}
	if detail := blockMismatch(profile, source); detail != "" {
		return refuse(ReasonProfileBlockMismatch, detail)
	}
	secret := source.asProfile(profile)
	if reason, detail := p.proxied(i, source, &secret); reason != "" {
		return refuse(reason, detail)
	}
	if fault := humanSourceNameFault(profile, source); fault.Reason != "" {
		return refuse(fault.Reason, fault.Detail)
	}
	return secret, Refusal{}
}

// asProfile applies profile overrides without changing the source identity or owner.
func (source Secret) asProfile(profile *Profile) Secret {
	secret := Secret{
		Name:            profile.Name,
		Source:          source.Source,
		Owner:           source.Owner,
		ownership:       source.ownership,
		Tier:            cmp.Or(profile.Tier, source.Tier),
		MaxGrant:        cmp.Or(profile.MaxGrant, source.MaxGrant),
		GitHubOwners:    source.GitHubOwners,
		Requesters:      source.Requesters,
		Scopes:          source.Scopes,
		Project:         source.Project,
		ProjectChannels: source.ProjectChannels,
		Admin:           source.Admin,
		ProxyNarrowed:   source.ProxyNarrowed,
		Guidance:        profile.Guidance,
		TargetKind:      profile.Target,
		SessionDefault:  source.SessionDefault,
		Profile:         profile,
	}
	if profile.Guidance == "" && source.Tier != TierHuman {
		secret.Guidance = source.Guidance
	}
	// Each list is sorted and each entry once (readProfiles), which is the form the tag parsers
	// answer a tag in, so two spellings of one profile serve one Secret.
	if profile.GitHub != nil {
		secret.GitHubOwners = strings.Join(profile.GitHub.Accounts, " ")
	}
	if profile.Requesters != nil {
		secret.Requesters = strings.Join(profile.Requesters, " ")
	}
	if profile.Google != nil {
		secret.Scopes = strings.Join(profile.Google.Scopes, " ")
	}
	return secret
}

// proxied holds the profile at index i, served from source as secret, to Cipher's proxy
// (ProxyFaults), refusing it for the first fault, and otherwise writes into secret the kind it is
// behind, its way, its source's proxy-narrowed tag and its fingerprint (servedDigest), which holds
// its source's scopes tag where the profile mints at it, having no google block of its own.
func (p Profiles) proxied(i int, source Secret, secret *Secret) (reason, detail string) {
	profile := &p.list[i]
	if faults := p.proxyFaults(profile, &source, secret); len(faults) > 0 {
		return faults[0].Reason, faults[0].Detail
	}
	var scopes string
	if profile.Google == nil {
		scopes = source.Scopes
	}
	served := servedAs{scopes: scopes}
	if source.Tier == TierJudge || secret.Tier == TierJudge {
		served.tier, served.maxGrant = secret.Tier, secret.MaxGrant
	}
	if kind := p.fileRules.Kind(ProfileKind(profile, source.Proxy)); kind != nil {
		way, _ := WayOf(*kind, source.Type())
		secret.Proxy, secret.Way, secret.ProxyNarrowed = kind.Name, way, source.ProxyNarrowed
		served.kind, served.kindAllow, served.narrowed = kind.Name, p.kindAllowForm(kind.Name), source.ProxyNarrowed
	}
	secret.ProfileDigest = p.servedDigest(i, served)
	return "", ""
}

// ProfileFault is one fault the policy load refuses a profile for at Cipher's proxy: Reason, one
// of the Reason* constants, and Detail, worded as the load's Refusal words it.
type ProfileFault struct {
	Reason string
	Detail string
}

// ProfileKind is the name of the kind profile p is served behind, where its source's proxy tag
// names sourceTag ("" for none): that tag's kind, or else the kind p's own proxy string names, or
// else, in a file that declares no kinds, the kind of its own its proxy block is served behind
// (readsBlocks), or "" for none. The tag wins because the store, not the file, says where a
// credential may go; a string that names another kind is a fault (ReasonProxyKindConflict). In a
// file that declares no kinds no tag names a kind (proxyTags) and no string does (checkProxy), so
// the block's kind is the one there.
func ProfileKind(p *Profile, sourceTag string) string {
	return cmp.Or(sourceTag, p.ProxyKind, p.blockKind)
}

// ProxyFaults is every fault for which the policy load refuses profile, a profile of p, at
// Cipher's proxy, under p's kinds, in the order the load weighs them; the load refuses profile for
// the first (proxied), and `envoy-broker profiles check` reports each. source is profile's source
// as the load reads it (Profiles.SecretOfTags reads one from its store tags), and nil where its
// tags were not read: then each fault a tag decides is left out, and a profile with no proxy
// string, whose kind is its source's tag, is held to no kind at all. The faults:
//
//   - its github or google block does not fit its source's type, or its github block has the
//     value app on a source that is not a github-app (ReasonProfileBlockMismatch), which the load
//     checks before its rules at the proxy (blockMismatch);
//   - its proxy string names another kind than its source's proxy tag (ReasonProxyKindConflict);
//     the rest are weighed under the tag's kind, which the load serves it behind when the two agree;
//   - it is behind no kind (ProfileKind), and its source's credential is one only the proxy scopes
//     (a stored token, a google-login, an azure-login or an anthropic-federation secret), it is
//     the App's own JSON Web Token (github.value app), which only the proxy puts into a call, or it
//     has an allow, which narrows only at the proxy (ReasonProfileSourceNotProxied); no fault
//     follows;
//   - the kind it is behind is no kind of p (ReasonProxyKindUnknown); no fault follows. The load
//     never meets it: ParseProfiles holds a proxy string to the file's kinds, and the load refuses
//     a source whose tag names none (SecretOfTags);
//   - it has a github or google block, and the kind's ways do not hold mint
//     (ReasonProfileBlockMismatch);
//   - its source's type takes a way the kind's ways do not hold (WayOf, ReasonProxyWay);
//   - its grant cap, its own maxGrant over its source's max-grant, is not within the kind's
//     max_grant (ReasonProxyMaxGrant); with source nil it is weighed only when profile sets a
//     maxGrant;
//   - it has an allow, and its source carries no proxy-narrowed=true tag
//     (ReasonProfileAllowNotNarrowed);
//   - a row of its allow names a host the kind does not bind (ReasonProfileAllowHost), one fault for
//     each such row;
//   - rows of its allow are outside the kind's allow, by the cover rule proxyrules.Covers
//     (ReasonProfileAllowOutsideKind), one fault naming them all;
//   - its name is dotted, and its first label is not the kind its source's proxy tag names, or
//     else its own proxy string (ReasonNameKindMismatch). With source nil it is weighed against
//     the string alone, since a tag that was not read decides nothing, and it is never weighed
//     against the kind of its own that a file of no kinds serves its proxy block behind
//     (blockKind), so a dotted profile with such a block takes no kind rule.
//
// It reads nothing but p and its arguments, and answers nil for a profile the load serves.
func (p Profiles) ProxyFaults(profile *Profile, source *Secret) []ProfileFault {
	effective := Secret{}
	if source != nil {
		effective = source.asProfile(profile)
	}
	faults := p.proxyFaults(profile, source, &effective)
	if source != nil {
		if fault := humanSourceNameFault(profile, *source); fault.Reason != "" {
			faults = append(faults, fault)
		}
	}
	return faults
}

// proxyFaults shares the already-computed effective policy on the load path.
func (p Profiles) proxyFaults(profile *Profile, source, effective *Secret) []ProfileFault {
	var faults []ProfileFault
	fault := func(reason, detail string) { faults = append(faults, ProfileFault{reason, detail}) }
	var tag, sourceType string
	if source != nil {
		tag = source.Proxy
		if own := p.humanDecisionProfileFault(*source); own.Reason != "" {
			if _, _, word := WordName(profile.Name); !word {
				fault(own.Reason, own.Detail)
			}
		}
		sourceType = source.Type()
		if why := blockTypeMismatch(profile, sourceType); why != "" {
			fault(ReasonProfileBlockMismatch, why)
		}
		if effective.Tier != "" {
			tags := effective.tagSet()
			tags.Proxy, tags.TargetKind = ProfileKind(profile, source.Proxy), profile.Target
			if reason := TagRules(tags); reason != "" {
				fault(reason, "the tag rules refuse the profile's effective policy")
			}
		}
		if profile.Guidance != "" && effective.Tier != TierJudge &&
			!(source.Tier == TierHuman && effective.Candidate() && profileNarrows(profile, *source)) {
			fault(ReasonGuidanceNotCandidate, "guidance requires a genuinely narrowed human profile with its own target")
		}
		if effective.Tier == TierJudge && source.Tier == TierHuman && profile.Allow == nil && !profileNarrows(profile, *source) {
			fault(ReasonJudgeProfileNotNarrowed, "a judge profile of a human source must genuinely narrow it")
		}
		if effective.Tier == TierJudge && profile.Target == "" {
			fault(ReasonJudgeScopeNoTarget, "a judge profile declares its own target kind")
		}
		if why := looser(profile, *source); why != "" {
			fault(ReasonProfileLooser, why)
		}
	}
	if tag != "" && profile.ProxyKind != "" && tag != profile.ProxyKind {
		fault(ReasonProxyKindConflict, fmt.Sprintf("the profile's proxy string names the kind %s, and its source %s's %s tag names %s", profile.ProxyKind, profile.Source, TagProxy, tag))
	}
	name := ProfileKind(profile, tag)
	if name == "" {
		switch {
		case source == nil:
		case scopedOnlyByProxy(sourceType):
			fault(ReasonProfileSourceNotProxied, fmt.Sprintf("a %s source's credential is scoped only by Cipher's proxy, and neither its source %s's %s tag nor the profile's proxy string names a kind", kindOf(sourceType), profile.Source, TagProxy))
		case profile.GitHub != nil && profile.GitHub.Value == githubname.ValueApp:
			fault(ReasonProfileSourceNotProxied, fmt.Sprintf("only Cipher's proxy puts the App's JSON Web Token into a call, and neither its source %s's %s tag nor the profile's proxy string names a kind", profile.Source, TagProxy))
		case profile.Allow != nil:
			fault(ReasonProfileSourceNotProxied, fmt.Sprintf("its allow narrows its source's credential only at Cipher's proxy, and neither its source %s's %s tag nor the profile's proxy string names a kind", profile.Source, TagProxy))
		}
		return faults
	}
	kind := p.fileRules.Kind(name)
	if kind == nil {
		fault(ReasonProxyKindUnknown, fmt.Sprintf("it is behind the kind %q, which is no kind of the profiles file", name))
		return faults
	}
	if (profile.GitHub != nil || profile.Google != nil) && !slices.Contains(kind.Ways, proxyrules.WayMint) {
		fault(ReasonProfileBlockMismatch, fmt.Sprintf("a service block needs the mint way, which the kind %s's ways (%s) do not hold", kind.Name, strings.Join(kind.Ways, ", ")))
	}
	if source != nil {
		if way, ok := WayOf(*kind, sourceType); !ok {
			fault(ReasonProxyWay, wayRefusal(*kind, sourceType, way))
		}
	}
	if grantCap := profile.MaxGrant; grantCap != 0 || source != nil {
		if source != nil {
			grantCap = cmp.Or(profile.MaxGrant, source.MaxGrant)
		}
		if why := kindMaxGrant(*kind, grantCap); why != "" {
			fault(ReasonProxyMaxGrant, why)
		}
	}
	if profile.Allow != nil {
		if source != nil && !source.ProxyNarrowed {
			fault(ReasonProfileAllowNotNarrowed, fmt.Sprintf("its allow narrows its source %s at the proxy, and %s carries no %s=%s tag", profile.Source, profile.Source, TagProxyNarrowed, ProxyNarrowedTrue))
		}
		for _, row := range profile.Allow {
			if row.Host != "" && !proxyrules.HostBound(kind.Hosts, row.Host) {
				fault(ReasonProfileAllowHost, fmt.Sprintf("allow row %s names the host %s, which the kind %s does not bind (%s)", RowWords(row), row.Host, kind.Name, strings.Join(kind.Hosts, ", ")))
			}
		}
		if outside := proxyrules.Outside(kind.Allow, profile.Allow); outside != nil {
			rows := make([]string, len(outside))
			for j, row := range outside {
				rows[j] = RowWords(row)
			}
			fault(ReasonProfileAllowOutsideKind, fmt.Sprintf("allow rows %s are outside the kind %s's allow, and a profile narrows its kind and never widens it", strings.Join(rows, " and "), kind.Name))
		}
	}
	if label, mismatch := kindMismatch(profile.Name, cmp.Or(tag, profile.ProxyKind)); mismatch {
		if tag != "" {
			fault(ReasonNameKindMismatch, fmt.Sprintf("the first label is %s, and its source %s's %s tag names %s", label, profile.Source, TagProxy, tag))
		} else {
			fault(ReasonNameKindMismatch, fmt.Sprintf("the first label is %s, and the profile's proxy string names %s", label, profile.ProxyKind))
		}
	}
	return faults
}

// RowWords is an allow row as a refusal names it: its method and path prefix, and " on " and its
// host where it names one. It is the one wording of a row, the load's refusals' and `envoy-broker
// profiles check`'s alike.
func RowWords(row proxyrules.Allow) string {
	if row.Host == "" {
		return row.Method + " " + row.PathPrefix
	}
	return row.Method + " " + row.PathPrefix + " on " + row.Host
}

// sourceMissing is the refusal of profile, whose source set does not serve, with the source's own
// state as its detail: the reason the policy refuses it and that refusal's own detail where it has
// one (a value refusal's decoder words, such as the shapeVersion it read), its wait for a value,
// its being another profile's name, since a profile is never the source of another, or its absence
// from the store. For a profile whose source is its own name, Lookup of that name finds the profile
// itself, so its source is absent, not another profile. It carries its source's owner where the
// store holds it, worded by SourceMissingFault from the source's state in set.
func (p Profiles) sourceMissing(profile *Profile, set *Set, prefix string) Refusal {
	source := profile.Source
	id := prefix + slugOf(source)
	var owner, reason, detail string
	if refusal, refused := set.Refused[id]; refused {
		owner, reason, detail = refusal.Owner, refusal.Reason, refusal.Detail
	} else if pending, waits := set.Pending[id]; waits {
		owner, reason = pending.Owner, ReasonPendingValue
	}
	fault := p.SourceMissingFault(profile, reason, detail)
	return Refusal{Reason: fault.Reason, Owner: owner, Detail: fault.Detail}
}

// SourceMissingFault is the fault for which the policy load refuses profile, whose stored secret
// source it does not serve (ReasonProfileSourceMissing), with the source's state as its detail.
// reason is that state: the reason the load refuses the source for, with detail that refusal's
// own detail ("" for none), such as a value refusal's decoder words; ReasonPendingValue for a
// source waiting for its value; or "" for no secret of that name under the prefix, which is worded
// as another profile, which is never the source of another, where p holds a different profile of
// that name, and as ReasonAbsent otherwise. A profile whose source is its own name finds itself,
// not another profile, so an absent source of its own name is worded as ReasonAbsent. The load
// words its refusal through it (sourceMissing), and `envoy-broker profiles check` its report of
// the same profile.
func (p Profiles) SourceMissingFault(profile *Profile, reason, detail string) ProfileFault {
	source := profile.Source
	why := reason
	switch {
	case reason != "" && detail != "":
		why += " (" + detail + ")"
	case reason == "" && source != profile.Name && p.Lookup(source) != nil:
		why = "a profile, which is never the source of another"
	case reason == "":
		why = ReasonAbsent
	}
	return ProfileFault{Reason: ReasonProfileSourceMissing, Detail: "source " + source + ": " + why}
}

// storeHolds reports whether the store holds a secret of name under prefix, as set read it:
// served, refused or waiting for its value.
func storeHolds(set *Set, name, prefix string) bool {
	if _, served := set.Secrets[name]; served {
		return true
	}
	id := prefix + slugOf(name)
	_, refused := set.Refused[id]
	_, waits := set.Pending[id]
	return refused || waits
}

// supersededBy reports whether the stored secret of profile's name is superseded by profile's
// source: its superseded-by tag (TagSupersededBy) is exactly the source's name, whether set serves
// it, refuses it or holds it waiting for its value (Secret.SupersededBy, Refusal.SupersededBy,
// Pending.SupersededBy). Such a secret gives its name up to the profile, which is how a deployment
// moves a name from a key the broker held to the minted tokens that replace it without a gap: a
// profile of the name is refused while the stored secret holds it (ReasonProfileNameTaken), and
// the stored secret is not served by its name once the profile is. The tag is honoured on a
// refused secret too, so retiring the old key (a disabled or destroyed version, an unreadable
// value) leaves the profile served; it gives nothing wider, since the tag must name the source of
// a profile the deployment's own profiles file defines.
func supersededBy(set *Set, profile *Profile, prefix string) bool {
	if stored, served := set.Secrets[profile.Name]; served {
		return stored.SupersededBy == profile.Source
	}
	id := prefix + slugOf(profile.Name)
	if refusal, refused := set.Refused[id]; refused {
		return refusal.SupersededBy == profile.Source
	}
	pending, waits := set.Pending[id]
	return waits && pending.SupersededBy == profile.Source
}

// blockTypeMismatch says why a service block does not fit the source's type, or returns "".
// A github block needs a source that serves GitHub tokens, and its value app needs a github-app
// source, since only an App's key signs the App's JSON Web Token; its RepositoriesProject form needs
// one too, since a github-installations source's tokens are minted ahead of any request and cannot
// be cut to the repositories a request names; a google block needs a google-service-account
// source. Both the load and profiles check can decide this from the type.
func blockTypeMismatch(profile *Profile, sourceType string) string {
	switch {
	case profile.GitHub != nil && !ServesGitHubTokens(sourceType):
		return "a github block on a " + kindOf(sourceType) + " source"
	case profile.GitHub != nil && profile.GitHub.Value == githubname.ValueApp && sourceType != TypeGitHubApp:
		return "github.value app on a " + sourceType + " source, which holds no App key to sign the App's JSON Web Token with"
	case profile.GitHub != nil && profile.GitHub.project && sourceType != TypeGitHubApp:
		return "github.repositories " + RepositoriesProject + " on a " + sourceType + " source, whose tokens were minted ahead of any request and cannot be cut to the repositories one names"
	case profile.Google != nil && sourceType != TypeGoogleServiceAccount:
		return "a google block on a " + kindOf(sourceType) + " source"
	}
	return ""
}

// blockMismatch says how profile's github or google block does not fit source, and is "" when
// it fits: a github block is the block of a source released as GitHub installation tokens
// (ServesGitHubTokens), which must have one, and whose value app is a github-app source's alone
// (blockTypeMismatch), on accounts the source's github-owners names; a google block is a
// google-service-account source's, on scopes the source's scopes tag names, so a profile narrows
// the account's scopes and never widens them.
func blockMismatch(profile *Profile, source Secret) string {
	sourceType := source.Type()
	if why := blockTypeMismatch(profile, sourceType); why != "" {
		return why
	}
	switch {
	case profile.GitHub != nil:
		owners := source.GitHubOwnerLogins()
		for _, account := range profile.GitHub.Accounts {
			if !slices.Contains(owners, account) {
				return fmt.Sprintf("github.accounts names %s, which the source's github-owners (%s) does not", account, source.GitHubOwners)
			}
		}
	case ServesGitHubTokens(sourceType):
		return "no github block on a " + sourceType + " source"
	}
	if profile.Google == nil {
		return ""
	}
	if source.Scopes == "" {
		return "google.scopes on a source with no scopes tag, which names no scope a profile may take"
	}
	scopes := strings.Fields(source.Scopes)
	for _, scope := range profile.Google.Scopes {
		if !slices.Contains(scopes, scope) {
			return fmt.Sprintf("google.scopes names %s, which the source's scopes (%s) does not", scope, source.Scopes)
		}
	}
	return ""
}

// looser checks the three-tier narrowing relation, requester subsets and the source cap.
func looser(profile *Profile, source Secret) string {
	if profile.Tier != "" && (source.Tier == TierHuman && profile.Tier == TierAgent ||
		source.Tier == TierJudge && profile.Tier == TierAgent) {
		return fmt.Sprintf("tier %s on a %s-tier source", profile.Tier, source.Tier)
	}
	if profile.Requesters != nil && source.Requesters != "" {
		listed := strings.Fields(source.Requesters)
		for _, requester := range profile.Requesters {
			if !slices.Contains(listed, requester) {
				return fmt.Sprintf("requesters names %s, which the source's requesters (%s) does not", requester, source.Requesters)
			}
		}
	}
	if profile.MaxGrant != 0 && source.MaxGrant != 0 && profile.MaxGrant > source.MaxGrant {
		return fmt.Sprintf("maxGrant %s is above the source's max-grant %s", profile.MaxGrant, source.MaxGrant)
	}
	return ""
}

// profileNarrows recognizes provider cuts and the existing two-sided proxy allow restriction.
func profileNarrows(profile *Profile, source Secret) bool {
	if profile.Allow != nil && source.ProxyNarrowed {
		return true
	}
	if profile.GitHub != nil && (profile.GitHub.Value == githubname.ValueInstallations || profile.GitHub.Value == githubname.ValueToken) {
		return true
	}
	return profile.Google != nil && len(profile.Google.Scopes) < len(strings.Fields(source.Scopes)) && blockMismatch(profile, source) == ""
}

// Candidate reports a human profile admitted with guidance, a target and genuine narrowing.
func (s Secret) Candidate() bool { return s.Profile.candidate(s) }

func (profile *Profile) candidate(source Secret) bool {
	if profile == nil || cmp.Or(profile.Tier, source.Tier) != TierHuman ||
		strings.TrimSpace(profile.Guidance) == "" || profile.Target == "" || source.PersonApprovesEveryRelease() {
		return false
	}
	return profile.Allow != nil && source.ProxyNarrowed ||
		profile.GitHub != nil && profile.GitHub.Value != githubname.ValueApp ||
		profile.Google != nil
}

// kindOf names a source's type for a refusal's detail: the type, or "stored-value" for a secret
// of none.
func kindOf(secretType string) string {
	return cmp.Or(secretType, "stored-value")
}

// Withholds reports whether r's withheld names withhold name: whether name's source is the source
// of any of them, since every name of one source is served from that one credential, so a
// session's operator who withholds one of them withholds each, in both directions: a source's own
// name withholds each profile of it, and a profile withholds its source's own name and each other
// profile of it, a read profile its write sibling. A name that is no profile is its own source
// (Profiles.SourceOf), so a stored secret no profile uses withholds itself alone. It is the one
// reading of Requester.Withheld: Evaluate decides by it, and so does every check of the request
// machine that asks whether a name is withheld from a session, the withhold's own ending of the
// grants it covers among them (requests' withhold).
func (s *Set) Withholds(r Requester, name string) bool {
	if len(r.Withheld) == 0 {
		return false
	}
	source, _ := s.profiles.SourceOf(name)
	for _, withheld := range r.Withheld {
		if of, _ := s.profiles.SourceOf(withheld); of == source {
			return true
		}
	}
	return false
}

// notServed is Evaluate's error for a name the set does not serve for a reason the profiles file
// gives. errors.Is matches its kind, ErrServedOnlyAsProfiles or ErrProfileRefused, and
// ErrUnknownSecret too: the name is one no secret the policy serves carries, so a caller that
// answers every such name alike - a release's re-check of a live grant, an approval's - answers
// these alike, and one that tells them apart (the request route) asks for the kind first.
type notServed struct {
	kind error
	text string
}

func (e *notServed) Error() string   { return e.text }
func (e *notServed) Unwrap() []error { return []error{e.kind, ErrUnknownSecret} }

// unservedError is Evaluate's error for name, which s does not serve: the refusal the profiles file
// gives it, with its reason and detail; the profiles of name that s serves, to ask for in its
// place, or, where s refuses each of them, that each is refused, naming them, so a caller is never
// sent to a name it would be refused again for; or ErrUnknownSecret.
func (s *Set) unservedError(name string) error {
	if refusal, refused := s.profileRefused[name]; refused {
		why := refusal.Reason
		if refusal.Detail != "" {
			why += " (" + refusal.Detail + ")"
		}
		return &notServed{kind: ErrProfileRefused, text: name + " " + ErrProfileRefused.Error() + ": " + why}
	}
	profiles := s.ProfilesOf(name)
	if len(profiles) == 0 {
		return ErrUnknownSecret
	}
	var served []string
	for _, profile := range profiles {
		if _, ok := s.Secrets[profile]; ok {
			served = append(served, profile)
		}
	}
	text := name + " " + ErrServedOnlyAsProfiles.Error() + ": ask for " + strings.Join(served, " or ")
	if len(served) == 0 {
		text = name + " " + ErrServedOnlyAsProfiles.Error() + ", and each of them is refused: " + strings.Join(profiles, ", ")
	}
	return &notServed{kind: ErrServedOnlyAsProfiles, text: text}
}
