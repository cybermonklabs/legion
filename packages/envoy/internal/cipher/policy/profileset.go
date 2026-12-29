package policy

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

// profileKeyPrefix opens the key a refused profile has in Set.Refused (profileKey). No secret's
// whole name in the store holds a colon after a prefix that ends in "/" or "-", so the two kinds
// of key never meet.
const profileKeyPrefix = "profile:"

// profileKey is the key a refused profile has in Set.Refused and the name its RefusedMessage line
// carries: "profile:" and the profile's name.
func profileKey(name string) string { return profileKeyPrefix + name }

// ApplyProfiles derives the served profiles without replacing the raw sources the conversion needs.
func (l Loader) ApplyProfiles(set *Set) *Set {
	return l.Profiles.apply(set, l.Configuration.Prefix, l.Configuration.UppercaseNamesOff)
}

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
//   - a source profiles of other names use (Set.ProfilesOf) is served by its own name only where
//     a profile holds that name, and otherwise only through them, unless every such profile is a
//     login alias that leaves its source's name (Profile.LoginAlias, ReplacesSource): such an
//     alias leaves its source served by its own name, and one written with replacesSource
//     (Profile.ReplacesSourceName) takes that name from it, and keeps it while the load refuses
//     the alias, withheld for its name (withWords) as for any other fault;
//   - each served dotted github-app or github-app-kms secret (ActsAsGitHubApp) whose first label is
//     github (accessWordKind) and that does not carry proxy-narrowed=true gets five access-word
//     profiles (withWords, AccessWords) with its github-owners accounts, the word's permissions
//     and value token; its own name is refused in profileRefused alone (ReasonGitHubAppByName,
//     naming the five words) and never enters Set.Refused. A file profile whose name is a word's
//     name (WordName) is refused in Set.Refused under profileKey with ReasonNameIsAccessWord (not
//     in profileRefused) while the word is served; one whose name is a dotted App's own name is
//     refused under profileKey with ReasonGitHubAppByName. A word skips the profile-name-taken
//     rule, since no stored secret can hold its name;
//   - an uppercase github-app or github-app-kms secret, a dotted one whose first label is not
//     github, and a github-installations secret of either form, gets no access words and keeps
//     the rule that refuses it by its own id when no profile names it (ReasonGitHubAppByName,
//     ReasonGitHubInstallationsNoProfile);
//   - a secret tagged proxy-narrowed=true (TagProxyNarrowed) gets no access words and is served
//     through exactly one profile, which has an allow: where no profile names it, as its source
//     or by its name, it is refused by its own id, and where the one profile that names it has no
//     allow, or more than one does, it is refused so and each of those profiles is too
//     (ReasonProxyNarrowedProfiles), since each would put its credential on its kind's hosts with
//     the kind's allow alone;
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
		if derived.Lookup(source) == nil && derived.ReplacesSource(source) {
			delete(served, source)
			delete(versions, source)
		}
	}
	for _, profile := range p.list {
		if _, withheld := rejected[profileKey(profile.Name)]; withheld && profile.ReplacesSourceName && derived.Lookup(profile.Source) == nil {
			delete(served, profile.Source)
			delete(versions, profile.Source)
		}
	}
	for name, secret := range set.Secrets {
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

// hasAccessWords reports whether secret gets the five generated GitHub access words: a served
// github-app or github-app-kms secret (ActsAsGitHubApp) whose name is dotted and has the first
// label github (accessWordKind), which is the shape WordName reserves a word's name by, and that
// does not carry proxy-narrowed=true. No word's value is app, so a github-app-kms secret's words
// release installation tokens alone.
func hasAccessWords(secret Secret) bool {
	kind, _, dotted := strings.Cut(secret.Name, ".")
	return ActsAsGitHubApp(secret.Type()) && dotted && kind == accessWordKind && !secret.ProxyNarrowed
}

// ProfileNameFault is the fault for which the policy load refuses a file profile by its name
// alone, before it holds the profile to its source (withWords), and the zero ProfileFault for a
// name it does not refuse: a name of an access word's shape (WordName) is ReasonNameIsAccessWord,
// whether or not an App of that name is stored, and the own name of a dotted github-app or
// github-app-kms secret that stored holds is ReasonGitHubAppByName, which names the App's five
// access words where it gets them (hasAccessWords). stored is the stored secrets by name: the load
// passes the secrets it serves, and `envoy-broker profiles check` the secrets its store list reads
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
	if !held || !ActsAsGitHubApp(app.Type()) {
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
		for _, w := range accessWordList {
			entry := Profile{
				Name:   appName + "." + w.word,
				Source: appName,
				GitHub: &GitHubBlock{Accounts: accounts, Permissions: maps.Clone(w.permissions), Value: githubname.ValueToken},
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
		if !p.list[i].LoginAlias && (p.list[i].Source == name || p.list[i].Name == name) {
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
// mint, so only Cipher's proxy scopes it: a stored token (no type), a google-login, an azure-login,
// an anthropic-federation or a slack-login secret's.
func scopedOnlyByProxy(secretType string) bool {
	switch secretType {
	case "", TypeGoogleLogin, TypeAzureLogin, TypeAnthropicFederation, TypeSlackLogin:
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
// tags. Both refuse a source with no owner tag before this rule (ownerTag), so the one source
// here with no owner is one whose owner tag is empty: the load refuses it
// (ReasonOwnerTagMalformed), and the check, which lists no registered service, does not. Such a
// source takes no rule here.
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
	// The source's dispatch-project and project-channels tags are the profile's whatever its
	// name, and no profile field can change them: a profile never widens what its source
	// allows, so every reader of a served Secret's project — Evaluate, the release, the airlock,
	// the judge and the person rule — holds a profile to its source's project, and the profile's
	// line in Version moves when the source is tagged. So are its judge and guidance tags, which
	// say who decides a request for the source's credential, under whichever name it is asked for;
	// behind the proxy its judge seconds are in its fingerprint too, where its proxy block once
	// held them (proxied, servedDigest).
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
		Judge:           source.Judge,
		Guidance:        source.Guidance,
		SessionDefault:  source.SessionDefault,
		Profile:         profile,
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
	// The binding of a google-service-account source to an account is the source's, and its
	// requesters rule already held for the source's list, of which a profile's is a subset
	// (looser), so the tag set carries no BoundAccount.
	if reason := TagRules(TagSet{
		Type:       secret.Type(),
		Owner:      secret.Owner,
		Tier:       secret.Tier,
		Requesters: secret.Requesters,
		Scopes:     secret.Scopes,
		Admin:      secret.Admin,
		MaxGrant:   secret.MaxGrant,
		Guidance:   secret.Guidance,
	}); reason != "" {
		return refuse(reason, "the tag rules refuse the profile's tags, its own over its source's")
	}
	if detail := looser(profile, source); detail != "" {
		return refuse(ReasonProfileLooser, detail)
	}
	if reason, detail := p.proxied(i, source, &secret); reason != "" {
		return refuse(reason, detail)
	}
	return secret, Refusal{}
}

// proxied holds the profile at index i, served from source as secret, to Cipher's proxy
// (ProxyFaults), refusing it for the first fault, and otherwise writes into secret the kind it is
// behind, its way, its source's proxy-narrowed tag and its fingerprint (servedDigest), which holds
// its source's scopes tag where the profile mints at it, having no google block of its own.
func (p Profiles) proxied(i int, source Secret, secret *Secret) (reason, detail string) {
	profile := &p.list[i]
	if faults := p.ProxyFaults(profile, &source); len(faults) > 0 {
		return faults[0].Reason, faults[0].Detail
	}
	var scopes string
	if profile.Google == nil {
		scopes = source.Scopes
	}
	kind := p.fileRules.Kind(ProfileKind(profile, source.Proxy))
	if kind == nil {
		secret.ProfileDigest = p.servedDigest(i, servedAs{scopes: scopes})
		return "", ""
	}
	way, _ := WayOf(*kind, source.Type())
	secret.Proxy, secret.Way, secret.ProxyNarrowed = kind.Name, way, source.ProxyNarrowed
	secret.ProfileDigest = p.servedDigest(i, servedAs{kind: kind.Name, kindAllow: p.kindAllowForm(kind.Name), narrowed: source.ProxyNarrowed, judge: source.Judge, scopes: scopes})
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
// string, whose kind is its source's tag, is held to no kind at all. A login alias
// (Profile.LoginAlias) is held to the alias rule alone (aliasFault), which answers at most one
// fault, ReasonProfileBlockMismatch. Every other profile's faults:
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
	var faults []ProfileFault
	fault := func(reason, detail string) { faults = append(faults, ProfileFault{reason, detail}) }
	if profile.LoginAlias {
		if detail := p.aliasFault(profile, source); detail != "" {
			fault(ReasonProfileBlockMismatch, detail)
		}
		return faults
	}
	var tag, sourceType string
	if source != nil {
		tag = source.Proxy
		sourceType = source.Type()
		if why := blockTypeMismatch(profile, sourceType); why != "" {
			fault(ReasonProfileBlockMismatch, why)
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

// aliasFault says why profile, a login alias of p (Profile.LoginAlias), cannot be served from its
// source, and is "" where it can. source is the source as the load reads it, and nil where its
// tags were not read, which leaves out each fault a tag decides. The alias is a second name of a
// person's own login, and the load hands it the release of its source's stored value. So its
// source must be a stored secret, not another profile's name, and no profile of another name that
// is no login alias may use it (proxiesSource); an alias written with replacesSource takes its
// source's name itself (ReplacesSource). The source must also be a
// slack-login or google-login secret, owned by a person, and behind no kind and not narrowed. An
// alias is never held behind the proxy (proxied), so it must not reach a credential that only the
// proxy may put into a call. The source's requesters tag decides nothing here. serve copies the
// source's requesters, tier, owner and so its approver (Secret.approver) into the alias, and
// Evaluate reads only those for a person's secret. So every identity gets the same decision under
// both names, whatever the list: an identity that is not listed is denied, the owner's own session
// at agent tier is served at once, and any other request is sent to the owner.
func (p Profiles) aliasFault(profile *Profile, source *Secret) string {
	switch {
	case p.Lookup(profile.Source) != nil:
		return fmt.Sprintf("a login alias is a second name of a stored secret, and %s is a profile's name", profile.Source)
	case p.proxiesSource(profile.Source):
		return fmt.Sprintf("a login alias shares its source with other login aliases alone, and a profile of another name that is no login alias uses %s", profile.Source)
	case source == nil:
		return ""
	case source.Type() != TypeSlackLogin && source.Type() != TypeGoogleLogin:
		return fmt.Sprintf("a login alias's source is a %s or %s secret, and %s is a %s secret", TypeSlackLogin, TypeGoogleLogin, profile.Source, kindOf(source.Type()))
	case source.ownership != ownerPerson || !ValidPersonOwner(source.Owner):
		return fmt.Sprintf("a login alias's source is a login a person owns, and no person owns %s", profile.Source)
	case source.Proxy != "" || source.ProxyNarrowed:
		return fmt.Sprintf("a login alias is served directly, and its source %s is behind the proxy", profile.Source)
	}
	return ""
}

// RowWords is the description policy refusals and the profiles command use for an allow row.
func RowWords(row proxyrules.Allow) string {
	words := row.Method + " " + row.PathPrefix
	if row.PathExact != "" {
		words = fmt.Sprintf("%s exact path %q", row.Method, row.PathExact)
		if query, set := row.QueryExact.Value(); set {
			words += fmt.Sprintf(" with raw query %q", query)
		}
	}
	if row.Host != "" {
		words += " on " + row.Host
	}
	switch row.Operation {
	case proxyrules.OperationQuery:
		words += " of a GraphQL query"
	case proxyrules.OperationLegionFullSuiteStatus:
		words += " for the legion/full-suite context"
	}
	return words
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
func blockTypeMismatch(profile *Profile, sourceType string) string {
	switch {
	case profile.GitHub != nil && !ServesGitHubTokens(sourceType):
		return "a github block on a " + kindOf(sourceType) + " source"
	case profile.GitHub != nil && profile.GitHub.Value == githubname.ValueApp && sourceType == TypeGitHubAppKMS:
		return "github.value app on a " + sourceType + " source, whose key is in Cloud KMS: no App JSON Web Token leaves the broker"
	case profile.GitHub != nil && profile.GitHub.Value == githubname.ValueApp && sourceType != TypeGitHubApp:
		return "github.value app on a " + sourceType + " source, which holds no App key to sign the App's JSON Web Token with"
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

// looser says how profile is looser than source, and is "" when it is not: agent tier on a
// human-tier source; a requester the source's requesters tag does not name, where a source with no
// tag serves every session and pod, so any list on the profile narrows it; or a maxGrant above the
// source's max-grant, where a source with none bounds nothing a profile's could exceed.
func looser(profile *Profile, source Secret) string {
	if profile.Tier == TierAgent && source.Tier == TierHuman {
		return "tier agent on a human-tier source"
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
// sent to a name it would be refused again for; or ErrUnknownSecret, its words led by name, so a
// session that asked for several names is told which one no secret carries.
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
		return fmt.Errorf("%s: %w", name, ErrUnknownSecret)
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

// ProfileServedAs is the profile a row is served as and the facts beyond it that its fingerprint
// reads: the kind it is served behind, that kind's allow and, for a kind of the row's own, that
// kind whole; its credential's proxy-narrowed mode and its judge seconds. The kind comes from the
// row and the credential's converted proxy tag (rowKind), never from a live tag read and never
// from the profiles file's entry for the name. A kind the row names and nothing defines refuses
// the row: a credential behind the proxy whose limits cannot be read goes nowhere, rather than
// being handed over as a raw token.
func ProfileServedAs(row policyrev.ProfileRow, a policyrev.CredentialAttributes, kinds Profiles, judge uint32) (Profile, servedAs, error) {
	profile, err := profileOfRow(row)
	if err != nil {
		return Profile{}, servedAs{}, err
	}
	kind, err := rowKind(row, a, kinds)
	if err != nil {
		return Profile{}, servedAs{}, err
	}
	served := servedAs{narrowed: a.Legacy[TagProxyNarrowed] == ProxyNarrowedTrue}
	if kind != nil {
		served.kind, served.kindAllow, served.judge = kind.Name, allowForm(kind.Allow), judge
		if own := privateKindOf(kind, kinds); own != nil {
			whole, err := policyrev.EncodePrivateKind(*own)
			if err != nil {
				return Profile{}, servedAs{}, fmt.Errorf("its own proxy kind is not one this broker can serve: %w", err)
			}
			served.privateKind = string(whole)
		}
	}
	return profile, served, nil
}

// ProfileContent is the hash of every effective input a profile's fingerprint reads, in canonical
// form (CanonicalDigest), read from the row and its credential and never from raw column bytes,
// whose member order and whitespace a jsonb column may change: the row's scope, allow, proxy kind,
// tier and binding App id, and the kind it is served behind with that kind's allow, its
// proxy-narrowed mode and its judge seconds. A change of any of them must end the grants decided
// under the old one, so a change of any of them changes this hash.
//
// The conversion records it with the pre-conversion fingerprint (policyrev.ProfileRow's
// ConvertedContent and ConvertedDigest). ProfileFingerprint compares this hash with the recorded one:
// equal means the row still holds what was converted, so the recorded fingerprint is the one to
// serve; different means a real change, and the profile is fingerprinted from its own inputs.
func ProfileContent(row policyrev.ProfileRow, a policyrev.CredentialAttributes, kinds Profiles, judge uint32) (string, error) {
	profile, served, err := ProfileServedAs(row, a, kinds, judge)
	if err != nil {
		return "", err
	}
	_, digest, err := CanonicalDigest(struct {
		Name         string             `json:"name"`
		Credential   string             `json:"credential"`
		GitHub       *GitHubBlock       `json:"github"`
		Allow        []proxyrules.Allow `json:"allow"`
		ProxyKind    string             `json:"proxyKind"`
		Tier         string             `json:"tier"`
		BindingAppID string             `json:"bindingAppId"`
		Kind         string             `json:"kind"`
		KindAllow    string             `json:"kindAllow"`
		PrivateKind  string             `json:"privateKind"`
		Narrowed     bool               `json:"proxyNarrowed"`
		Judge        uint32             `json:"judge"`
	}{profile.Name, profile.Source, profile.GitHub, profile.Allow, profile.ProxyKind, profile.Tier,
		row.BindingAppID, served.kind, served.kindAllow, served.privateKind, served.narrowed, served.judge})
	return strings.TrimPrefix(digest, "sha256:"), err
}

// ProfileFingerprint is the fingerprint a profile row is served with: the one the conversion
// recorded, while the row's effective inputs still hash to the one it recorded beside it, and
// otherwise the profile's own (digestOf, the fingerprint the profiles file writes for the same
// profile). So an equivalent conversion ends no live grant of the profile, and every later change
// of its scope, allow, tier, proxy kind, kind allow, narrowed mode or judge seconds moves the
// fingerprint and ends the grants decided under what it replaced, as a file edit does. The pair is
// read only together: a row that carries one without the other is fingerprinted from its own
// inputs.
func ProfileFingerprint(row policyrev.ProfileRow, a policyrev.CredentialAttributes, kinds Profiles, judge uint32) (string, error) {
	profile, served, err := ProfileServedAs(row, a, kinds, judge)
	if err != nil {
		return "", err
	}
	content, err := ProfileContent(row, a, kinds, judge)
	if err != nil {
		return "", err
	}
	if row.ConvertedDigest != "" && row.ConvertedContent != "" && row.ConvertedContent == content {
		return row.ConvertedDigest, nil
	}
	return digestOf(profile, served), nil
}

// profileOfRow is the Profile a profile row is served as: its name, its credential, its tier, and
// the GitHub scope, allow and proxy kind its columns hold. It reads no profiles-file entry: the
// conversion writes the requesters and the grant cap of one into the policies.
func profileOfRow(row policyrev.ProfileRow) (Profile, error) {
	profile := Profile{Name: row.Name, Source: row.Credential, Tier: row.Tier, ProxyKind: row.ProxyKind}
	github, err := scopeOfRow(row)
	if err != nil {
		return Profile{}, err
	}
	if github == nil {
		return Profile{}, errors.New("its row holds no GitHub scope")
	}
	profile.GitHub = github
	if profile.Allow, err = allowOfRow(row); err != nil {
		return Profile{}, err
	}
	return profile, nil
}

// scopeOfRow is the GitHub scope the row's github column holds, and nil for a column that is null
// or absent. It reads the column as the profiles file's parser reads the same member
// (decodeColumn): a name the member does not declare refuses the row, at any depth, rather than
// being dropped. A row holding "repository" where "repositories" belongs would otherwise be
// served as the scope the store does not hold — every repository of the installation — so the
// name is refused and its profile is served to nobody.
func scopeOfRow(row policyrev.ProfileRow) (*GitHubBlock, error) {
	var github *GitHubBlock
	if err := decodeColumn("github", row.GitHub, &github); err != nil {
		return nil, fmt.Errorf("its GitHub scope is not the scope its row holds: %w", err)
	}
	return github, nil
}

// allowOfRow is the proxy allow the row's allow column holds, read as scopeOfRow reads the scope:
// nil for a column that is null or absent, which allows every method and path, and an empty list
// for one holding [], which allows none, so the two are never one.
func allowOfRow(row policyrev.ProfileRow) ([]proxyrules.Allow, error) {
	var allow []proxyrules.Allow
	if err := decodeColumn("allow", row.Allow, &allow); err != nil {
		return nil, fmt.Errorf("its proxy allow is not the allow its row holds: %w", err)
	}
	return allow, nil
}

// rowKind is the proxy kind the row is served behind, and nil for a profile behind no proxy: the
// row's own private kind or the kind of the deployment's declared kinds its proxy kind names
// (policyrev.ProfileRow.Kind), weighed against its credential's converted proxy tag. The kinds
// are those the profiles file declares (Profiles.Kinds) and never those it makes from a proxy
// block, which go when the profile's entry leaves the file: a row carries its own copy of such a
// kind, so what it is served behind does not change with the file.
//
// A binding profile serves no credential, so it asks for no kind; a row that both binds an App and
// names a kind is refused, since nothing says which of the two it is.
func rowKind(row policyrev.ProfileRow, a policyrev.CredentialAttributes, kinds Profiles) (*proxyrules.Kind, error) {
	if row.BindingAppID != "" {
		if row.ProxyKind != "" {
			return nil, fmt.Errorf("it binds the GitHub App %s and names the proxy kind %q, and a binding profile serves no credential", row.BindingAppID, row.ProxyKind)
		}
		return nil, nil
	}
	return row.Kind(a.Legacy[TagProxy], kinds.Kinds())
}

// privateKindOf is kind where it is the row's own — one the profiles file does not declare, so
// nothing outside the row holds it — and nil where the file declares it or the row is behind no
// proxy. The row's column is not read for this: a column holding null, or holding a kind the file
// also declares, is refused or read as none by the resolver (policyrev.ProfileRow.Kind), so one
// row never means two things here either.
func privateKindOf(kind *proxyrules.Kind, kinds Profiles) *proxyrules.Kind {
	if kind == nil || slices.ContainsFunc(kinds.Kinds(), func(k proxyrules.Kind) bool { return k.Name == kind.Name }) {
		return nil
	}
	return kind
}
