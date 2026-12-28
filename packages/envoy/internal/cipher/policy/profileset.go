package policy

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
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
//     login alias (Profile.LoginAlias, ReplacesSource): an alias leaves its source served by its
//     own name;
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
	return p.proxyFaultsUnder(profile, source, nil)
}

// proxyFaultsUnder is ProxyFaults where the kind the profile is served behind is already known:
// a profile row's own (rowKind), which no profiles file holds and which p therefore cannot look
// up. nil leaves the kind to the file, which is what ProxyFaults passes for a file's entry.
func (p Profiles) proxyFaultsUnder(profile *Profile, source *Secret, known *proxyrules.Kind) []ProfileFault {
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
	kind := known
	if kind == nil {
		kind = p.fileRules.Kind(name)
	}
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
	// A kind of the profile's own is no label of its name, as the kind a file of no kinds makes
	// from a proxy block is not (blockKind): the conversion writes that kind's name into the
	// row's proxy kind, so a dotted profile that carried such a block would otherwise take a
	// kind rule after its conversion that it never took before.
	own := known != nil && known.Name == policyrev.PrivateKindName(profile.Name)
	if label, mismatch := kindMismatch(profile.Name, cmp.Or(tag, profile.ProxyKind)); mismatch && !own {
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
// source must be a stored secret, not another profile's name, and no profile of another name may
// serve it in its own name's place (ReplacesSource). The source must also be a slack-login or
// google-login secret, owned by a person, and behind no kind and not narrowed. An alias is never
// held behind the proxy (proxied), so it must not reach a credential that only the proxy may put
// into a call. The source's requesters tag decides nothing here. serve copies the source's
// requesters, tier, owner and so its approver (Secret.approver) into the alias, and Evaluate reads
// only those for a person's secret. So every identity gets the same decision under both names,
// whatever the list: an identity that is not listed is denied, the owner's own session at agent
// tier is served at once, and any other request is sent to the owner.
func (p Profiles) aliasFault(profile *Profile, source *Secret) string {
	switch {
	case p.Lookup(profile.Source) != nil:
		return fmt.Sprintf("a login alias is a second name of a stored secret, and %s is a profile's name", profile.Source)
	case p.ReplacesSource(profile.Source):
		return fmt.Sprintf("a login alias leaves its source served by its own name, and a profile of another name serves %s in that name's place", profile.Source)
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
	return s.WithholdsServedFrom(nil, r, name)
}

// WithholdsServedFrom is Withholds where credentials says which credential a name is served from, and
// the set says it only of a name credentials does not hold. A withhold gives it the committed rows
// (store.ReadServedCredentials), since the set of a process behind the committed head can still serve a
// name from the credential it has left.
func (s *Set) WithholdsServedFrom(credentials map[string]string, r Requester, name string) bool {
	if len(r.Withheld) == 0 {
		return false
	}
	sourceOf := func(name string) string {
		if credential, held := credentials[name]; held {
			return credential
		}
		return s.sourceOf(name)
	}
	source := sourceOf(name)
	for _, withheld := range r.Withheld {
		if sourceOf(withheld) == source {
			return true
		}
	}
	return false
}

// sourceOf is the credential the set serves name from: the credential of its row where the policy
// store serves it, and the profiles file's source otherwise, which is name itself for a name that
// is no profile (Profiles.SourceOf).
func (s *Set) sourceOf(name string) string {
	if credential, held := s.cedarSourceOf(name); held {
		return credential
	}
	source, _ := s.profiles.SourceOf(name)
	return source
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

// ReasonBindingProfile is why a request by name for a binding profile is refused: a profile row
// that carries a BindingAppID binds a GitHub App for the App-operations route, so the set serves
// it to no grant and it signs no App JSON Web Token; only that route reads it.
const ReasonBindingProfile = "binding-profile"

// ReasonCredentialNotInPolicyStore is why a stored secret of a GitHub App type is refused once the
// policy store holds the GitHub App credentials: a credential's policy is its row, written through
// the checked write path, and a secret with no row has none. The store holds no row before the
// github-apps conversion commits, so this refuses nothing then.
const ReasonCredentialNotInPolicyStore = "credential-not-in-policy-store"

// ReasonProfileNotInPolicyStore is why a name whose credential the policy store serves is served
// to nobody: the credential's row is there and no profile row holds this name, because the
// change that removed it left the credential in place. The profiles-file entry that used to
// answer the name is superseded and answers nothing, so without this refusal the name would stop
// being served with nothing written down to say so.
const ReasonProfileNotInPolicyStore = "profile-not-in-policy-store"

// ReasonCredentialNotGitHubApp is why a credential of the policy store is served to nobody though
// the store holds a secret of its name: that secret's own type is no GitHub App's. The type is the
// store's to say and never the row's (credentialLocation), so the row's type is no way round it.
const ReasonCredentialNotGitHubApp = "credential-not-github-app"

// ReasonProfileRowUnreadable is why a profile row of the policy store serves nothing: its GitHub
// scope or its allow is not the JSON its column holds. The write path writes neither, so the name
// is refused rather than served with a scope the store did not state.
const ReasonProfileRowUnreadable = "profile-row-unreadable"

// SupersededProfileMessage is the line Current writes, at INFO, once for each profiles-file entry
// whose source the policy store serves: that credential's policy is its rows now, so the entry
// decides nothing and the deployment drops it with the file. It names profile and credential.
const SupersededProfileMessage = "broker: a profiles-file entry is superseded by the policy store"

// cedarIndex is the policy store's rows of one revision, indexed once when the set is built: each
// credential row by its name, each profile row by its name, and each credential's profile names in
// row order. Every reader of a served name goes through it, so no decision clones the snapshot's
// rows.
type cedarIndex struct {
	credentials map[string]policyrev.CredentialRow
	profiles    map[string]policyrev.ProfileRow
	of          map[string][]string
	// locations is where the store keeps each credential's secret, by credential name, in
	// Secret.Source form (credentialLocation): what every name of that credential is served from,
	// and what the App-operations route signs as that App from (Set.CredentialSource). A
	// credential whose only profile is a binding profile is served to no grant, so no served
	// Secret records its location. serveFromRows fills it, on the index it builds for each set it
	// publishes, for every credential row the listing holds one GitHub App for and for no other:
	// a credential missing here is read by nobody.
	locations map[string]string
	// rows is how many rows the revision holds in all, which is zero for every revision before
	// the github-apps conversion commits: a set of one of those folds no Cedar digest into its
	// Version (withCedarVersion), so it is the Version the profiles file and the tags alone give.
	rows int
}

func newCedarIndex(rows policyrev.Rows) *cedarIndex {
	index := &cedarIndex{
		credentials: make(map[string]policyrev.CredentialRow, len(rows.Credentials)),
		profiles:    make(map[string]policyrev.ProfileRow, len(rows.Profiles)),
		of:          make(map[string][]string, len(rows.Credentials)),
		locations:   make(map[string]string, len(rows.Credentials)),
		rows:        len(rows.Credentials) + len(rows.Profiles) + len(rows.Policies),
	}
	for _, row := range rows.Credentials {
		index.credentials[row.Name] = row
	}
	for _, row := range rows.Profiles {
		index.profiles[row.Name] = row
		index.of[row.Credential] = append(index.of[row.Credential], row.Name)
	}
	return index
}

// credentialRowOf is the credential row the policy store serves name from, and false where it
// serves name from none: the row of name itself, or the row of the credential of the profile row
// of that name.
func (s *Set) credentialRowOf(name string) (policyrev.CredentialRow, bool) {
	if s.cedar == nil {
		return policyrev.CredentialRow{}, false
	}
	if row, held := s.cedar.credentials[name]; held {
		return row, true
	}
	if profile, held := s.cedar.profiles[name]; held {
		row, credential := s.cedar.credentials[profile.Credential]
		return row, credential
	}
	return policyrev.CredentialRow{}, false
}

// cedarSourceOf is the credential the policy store serves name from, and false for a name it
// serves from none.
func (s *Set) cedarSourceOf(name string) (string, bool) {
	if s.cedar == nil {
		return "", false
	}
	if profile, held := s.cedar.profiles[name]; held {
		return profile.Credential, true
	}
	if _, held := s.cedar.credentials[name]; held {
		return name, true
	}
	return "", false
}

// cedarProfilesOf is the profile rows of credential by name, in row order, and nil where the
// policy store holds no row of it.
func (s *Set) cedarProfilesOf(credential string) []string {
	if s.cedar == nil {
		return nil
	}
	return s.cedar.of[credential]
}

// credentialLocation is the Source of every name a credential row serves, its type and its address
// both: what the listing says of the one secret that holds the credential's name. The row decides
// neither. One that records another type, or the address of another owner's secret, changes nothing,
// and its credential goes on being served from its own. why is the reason the credential is served to
// nobody, and its rows' addresses are read for none of these:
//
//   - the listing holds no secret of the name, or more than one, so there is nothing to read or no
//     saying which;
//   - the row's name is no secret's name (NameToSlug), which slugOf would fold onto the slug of
//     another;
//   - the secret is no GitHub App (ReasonCredentialNotGitHubApp).
//
// Where a secret is kept is a fact about the store and not policy. A deployment that moves its
// store to another prefix lists the same credential under the new one, and a release reads the
// served source and never the grant's frozen one (requests' readSource). A move with no second
// prefix ends the grants made before it, since their frozen source no longer counts as the served
// one (sourceRule.counts), and so does a secret that becomes the other type of GitHub App. A
// profile's fingerprint reads no location (ProfileContent takes the credential's attributes alone),
// so a move ends no grant that a second prefix carries.
//
// It reads the listing's observations and not raw's served secrets, which hold no secret a tag
// rule refused: a moved credential's stale tags decide nothing, and its location least of all.
func credentialLocation(raw *Set, file Profiles, row policyrev.CredentialRow, prefix string) (location string, why Refusal) {
	entry := Profile{Name: row.Name, Source: row.Name}
	slug, err := NameToSlug(row.Name)
	if err != nil {
		fault := file.SourceMissingFault(&entry, "", "")
		return "", Refusal{Reason: fault.Reason, Owner: row.Attributes.Owner, Detail: fault.Detail}
	}
	listed := raw.observed[prefix+slug]
	if listed == nil || len(listed.Duplicates) != 0 {
		return "", file.sourceMissing(&entry, raw, prefix)
	}
	kind := TypeFromTags(listed.Tags)
	if !ActsAsGitHubApp(kind) {
		return "", Refusal{Reason: ReasonCredentialNotGitHubApp, Owner: row.Attributes.Owner,
			Detail: fmt.Sprintf("the policy store holds %s as a GitHub App, and its stored secret has the type %q", row.Name, kind)}
	}
	return TypeSource(kind, listed.Source), Refusal{}
}

// serveFromRows is applied, the set the profiles file left, with every name the policy store
// serves taken from its rows instead:
//
//   - each profile row of a credential row is served as a Secret of that credential's attributes
//     and the row's own scope, tier and proxy kind, at its credential's value version;
//   - a binding profile (a row carrying BindingAppID) is served to no grant and refused
//     ReasonBindingProfile;
//   - a row under the name of a capability the broker mints (Profiles.Mints) is served to nobody and
//     refused ReasonProfileMinted, whichever of the two was there first, and the file's binding of
//     that capability stays as it is (rowRules);
//   - a credential's own name is served to nobody: an uppercase one is served only through its
//     rows (ErrServedOnlyAsProfiles) and a dotted one with access-word rows names them
//     (ReasonGitHubAppByName), as each is answered before the conversion;
//   - a stored secret of a GitHub App type with no credential row is refused
//     ReasonCredentialNotInPolicyStore, and so is each profile of it;
//   - a profiles-file entry of a moved credential is served no longer and is named in
//     supersededProfiles, which Current logs once.
//
// A moved credential's own tags decide nothing once its row is written: its policy is the row,
// and the loader's tag rules read the stored secret for its value alone, so a tag the rules
// refuse (valueUnreadable names the refusals that are not tag rules) leaves its rows serving and
// writes no refusal of its id. The rows carry what the tags said at the conversion, so a retag
// after it changes no decision, no bound and no refused line. The type tag is the exception: it is
// no policy but what the stored secret is, and it is read from the store alone (credentialLocation).
//
// raw is the set before the profiles were applied, whose versions are keyed by each stored
// secret's own name: a profile row takes its credential's value version, as a file profile takes
// its source's, so a value the decoder refuses refuses every name of that credential.
//
// The policy store holds no row until the github-apps conversion commits, so until then this
// changes nothing the profiles file left, and that file and the tag rules decide. converted is what
// decides that, and not the revision's row count: a deployment whose profiles file states that it
// has no App commits a conversion that moves none, and an owner's change can take every row out of
// a converted store, so a revision of no rows may be of either side. The two must answer
// differently: after a conversion, a GitHub App secret with no credential row is refused
// credential-not-in-policy-store until its owner writes one with agent-secrets policy propose;
// before one, every name is the profiles file's and the tag rules' to decide.
//
// A revision that holds any row has converted, whatever converted says (hasConverted), so a change
// that removes the last credential row still refuses that credential's App names rather than
// handing them back to the tag rules.
func serveFromRows(raw, applied *Set, file Profiles, policies CredentialPolicies, prefix string, judge, converted bool) *Set {
	rows := policies.Rows()
	index := newCedarIndex(rows)
	converted = hasConverted(converted, rows)
	if !converted {
		with := *applied
		with.policies, with.cedar, with.judgeEnabled, with.converted = policies, index, judge, false
		withCedarVersion(&with, index, policies)
		return &with
	}
	served, versions := maps.Clone(applied.Secrets), maps.Clone(applied.versions)
	refused, byName := maps.Clone(applied.Refused), maps.Clone(applied.profileRefused)
	if versions == nil {
		versions = map[string]string{}
	}
	if refused == nil {
		refused = map[string]Refusal{}
	}
	if byName == nil {
		byName = map[string]Refusal{}
	}
	// moved is the Source of each stored secret whose name a credential row holds, as the loader
	// serves it: what the profiles file served from one of those is the policy store's now. A row
	// is matched to its secret by name, so no row takes another secret's names away.
	moved := make(map[string]bool, len(index.credentials))
	unserved := make(map[string]Refusal)
	for name, row := range index.credentials {
		if secret, listed := raw.Secrets[name]; listed {
			moved[secret.Source] = true
		}
		if location, why := credentialLocation(raw, file, row, prefix); why.Reason == "" {
			index.locations[name] = location
		} else {
			unserved[name] = why
		}
	}
	var superseded []string
	for name, secret := range applied.Secrets {
		if !moved[secret.Source] {
			continue
		}
		delete(served, name)
		delete(versions, name)
		if file.Lookup(name) != nil {
			superseded = append(superseded, name)
		}
		if _, row := index.profiles[name]; !row {
			// Its credential moved and the policy store holds no profile row of this name, so
			// nothing serves it: the entry that did is superseded and the row that would have
			// replaced it is gone. A name that stops being served says why, here as everywhere.
			refusal := Refusal{Reason: ReasonProfileNotInPolicyStore, Owner: secret.Owner, SupersededBy: secret.SupersededBy,
				Detail: "the policy store serves " + secret.Source + " and holds no profile row named " + name}
			refused[profileKey(name)] = refusal
			byName[name] = refusal
		}
	}
	// private is the kind of its own each served row carries (policyrev.ProfileRow.PrivateKind),
	// in name order. The profiles file declares none of them, so without this the set's rules
	// would bind such a profile to a kind they do not hold: the proxy would find no hosts for it
	// and the broker would hand the caller the credential itself. They are the set's rules' alone
	// and are not Set.Kinds, which is what the file declares and GET /v1/settings lists.
	var private []proxyrules.Kind
	for _, name := range slices.Sorted(maps.Keys(index.profiles)) {
		row := index.profiles[name]
		credential, held := index.credentials[row.Credential]
		if !held {
			continue
		}
		delete(served, name)
		delete(versions, name)
		owner := credential.Attributes.Owner
		if file.Mints(name) {
			byName[name] = Refusal{Reason: ReasonProfileMinted, Owner: owner,
				Detail: "the broker mints and holds the capability of this name, so no profile of the policy store is served by it"}
			continue
		}
		if row.BindingAppID != "" {
			byName[name] = Refusal{Reason: ReasonBindingProfile, Owner: owner,
				Detail: "it binds a GitHub App for App operations and is served to no grant"}
			continue
		}
		refusal, unreadable := unserved[row.Credential]
		if !unreadable {
			refusal, unreadable = credentialValueRefusal(raw, file, row.Credential, prefix)
		}
		if unreadable {
			// The listing holds no one GitHub App under the credential's name (credentialLocation),
			// this process refuses its value, or the store holds no value of it to read: its rows are
			// refused with that reason, as a file profile of it is (Profiles.serve). Every other refusal of
			// the stored secret is a tag rule the row replaced.
			byName[name] = refusal
			continue
		}
		secret, err := secretOfRows(credential, row, file, policies, index.locations[row.Credential])
		if err != nil {
			byName[name] = Refusal{Reason: ReasonProfileRowUnreadable, Owner: owner, Detail: err.Error()}
			continue
		}
		served[name] = secret
		if own := ownKindOf(row, credential.Attributes, file); own != nil {
			private = append(private, *own)
		}
		if version, listed := raw.versions[credential.Name]; listed {
			versions[name] = version
		}
		delete(byName, name)
		delete(refused, profileKey(name))
	}
	for _, name := range slices.Sorted(maps.Keys(index.credentials)) {
		// A credential is served through its profile rows alone, so its own name is served only
		// where a profile row holds that name, which is the shape every uppercase App the broker
		// releases is served in (policytest.AppProfile, Profiles.serve's own exemption). A bare
		// credential — one no profile row names — is served to nobody.
		if _, profile := index.profiles[name]; !profile {
			delete(served, name)
			delete(versions, name)
		}
		// Its own id loses the refusal a tag rule left, which the row replaced; a refusal of the
		// value itself stays, so a credential whose value this process cannot read keeps its
		// RefusedMessage line and its broker_unservable_secrets series. So does one the listing
		// holds as no GitHub App, whose stored secret the loader may have found no fault with. A
		// grant that stops working must never do so with no refusal recorded anywhere.
		if why, nowhere := unserved[name]; nowhere {
			if why.Reason == ReasonCredentialNotGitHubApp {
				refused[prefix+slugOf(name)] = why
			}
		} else if _, unreadable := credentialValueRefusal(raw, file, name, prefix); !unreadable {
			delete(refused, prefix+slugOf(name))
		}
		owner := index.credentials[name].Attributes.Owner
		switch rows := index.of[name]; {
		case len(rows) == 0:
			byName[name] = Refusal{Reason: ReasonGitHubAppByName, Owner: owner, Detail: "the policy store holds no profile of it"}
		case hasWordRows(index, name):
			byName[name] = Refusal{Reason: ReasonGitHubAppByName, Owner: owner, Detail: appWordsDetail(name)}
		default:
			// A profile of the credential's own name keeps the refusal its row earned above.
			if _, profile := index.profiles[name]; !profile {
				delete(byName, name)
			}
		}
	}
	for name, secret := range applied.Secrets {
		if !ActsAsGitHubApp(secret.Type()) {
			continue
		}
		credential, key := name, prefix+slugOf(name)
		if secret.Profile != nil {
			credential, key = secret.Profile.Source, profileKey(name)
		}
		if _, held := index.credentials[credential]; held {
			continue
		}
		delete(served, name)
		delete(versions, name)
		refusal := Refusal{Reason: ReasonCredentialNotInPolicyStore, Owner: secret.Owner, SupersededBy: secret.SupersededBy,
			Detail: "the policy store holds no credential row for " + credential + "; its owner writes one with agent-secrets policy propose"}
		refused[key] = refusal
		byName[name] = refusal
	}
	// The loop above reaches only what the profiles file left served. A stored App that no profile
	// names was already taken out by Profiles.apply, refused github-app-by-name, so its owner would
	// be told that no profile names it when what is missing is its policy row. After the
	// conversion every stored App with no credential row is refused for that, under its own id.
	// An App already refused under the profile key of its own name keeps that one refusal, so
	// broker_unservable_secrets counts it once, and a name a profile row holds is the policy
	// store's to serve.
	for name, secret := range raw.Secrets {
		if !ActsAsGitHubApp(secret.Type()) {
			continue
		}
		if _, held := index.credentials[name]; held {
			continue
		}
		if _, row := index.profiles[name]; row {
			continue
		}
		if _, asProfile := refused[profileKey(name)]; asProfile {
			continue
		}
		refusal := Refusal{Reason: ReasonCredentialNotInPolicyStore, Owner: secret.Owner, SupersededBy: secret.SupersededBy,
			Detail: "the policy store holds no credential row for " + name + "; its owner writes one with agent-secrets policy propose"}
		refused[prefix+slugOf(name)] = refusal
		byName[name] = refusal
	}
	next := *applied
	next.Secrets, next.Refused, next.versions = served, refuseTaken(refused, raw, index, file, prefix), versions
	out := setOf(applied.profiles, &next)
	out.rules = rowRules(applied.profiles, served, index.profiles, private)
	slices.Sort(superseded)
	out.profiles, out.profileRefused, out.redundantProxy = applied.profiles, byName, applied.redundantProxy
	out.policies, out.cedar, out.supersededProfiles = policies, index, superseded
	out.judgeEnabled, out.converted = judge, converted
	withCedarVersion(out, index, policies)
	return out
}

// hasConverted is the one statement of whether a revision has converted: the store records its
// conversion, or the revision holds any row at all, since only a conversion and the changes after
// it write rows. A set (Set.Unconverted), a load (cedarFor) and the identity a revision commits
// under (revisionCandidate, inputs.over) all read it here, so no two of them can disagree, and a
// caller that read no record cannot make a revision with rows answer unconverted, which would
// bring the tag rules back beside those rows.
func hasConverted(recorded bool, rows policyrev.Rows) bool {
	return recorded || len(rows.Credentials) != 0 || len(rows.Profiles) != 0 || len(rows.Policies) != 0
}

// rowRules is the set's proxy rules where the policy store serves profiles of its own: the file's
// rules, with the kind that an entry's proxy block made (policyrev.PrivateKindName) taken out for each
// name a profile row holds, and the rows' own kinds and bindings in its place. Nothing of such a name
// comes from the file: an entry left in the file beside its row must not widen it, narrow it or bind it
// another way, and a kind the file made and a kind the row carries must never both be here under one
// name, which an order alone would hide. Every other kind of the file stays as it was: the kinds it
// declares and the blocks of entries that did not move.
//
// So does every binding of the file, each of which is a capability's: the broker mints that credential,
// and a row under its name would otherwise send a stored one in its place. Such a row (Profiles.Mints)
// gives nothing here and takes nothing out.
func rowRules(file Profiles, served map[string]Secret, rows map[string]policyrev.ProfileRow, private []proxyrules.Kind) proxyrules.Rules {
	ofRows := make(map[string]bool, len(rows))
	for name := range rows {
		if !file.Mints(name) {
			ofRows[policyrev.PrivateKindName(name)] = true
		}
	}
	rules := proxyrules.Rules{Kinds: make([]proxyrules.Kind, 0, len(file.fileRules.Kinds)+len(private))}
	for i, kind := range file.fileRules.Kinds {
		// The kinds the file declares are the deployment's own and stay whatever moved; the
		// kinds after them are the ones its entries' proxy blocks made (readsBlocks).
		if i >= file.declared && ofRows[kind.Name] {
			continue
		}
		rules.Kinds = append(rules.Kinds, kind)
	}
	rules.Kinds = append(rules.Kinds, private...)
	rules.Names = append(rules.Names, file.fileRules.Names...)
	for _, name := range slices.Sorted(maps.Keys(served)) {
		secret := served[name]
		if secret.Proxy == "" {
			continue
		}
		if _, row := rows[name]; !row {
			// A name the file serves behind a dpop block is that block's inline binding alone,
			// as it is for a set the profiles' apply built (Profiles.proxyRules).
			if held := file.Lookup(name); held != nil && held.Proxy != nil {
				continue
			}
		}
		rules.Names = append(rules.Names, proxyrules.Binding{Name: name, Kind: secret.Proxy, Way: secret.Way, Allow: secret.ProxyAllow()})
	}
	return rules
}

// KindsOnly is this profiles file's declared kinds and its capabilities' bindings, with none of its
// entries that a stored credential is served through. That is what the change that follows a conversion
// leaves: the conversion moves each such entry's profile into a row, and the next file deletes the
// entry. The rows a conversion would commit are checked against this rather than against the file as it
// stands, so a profile the file still covers today is weighed by what will hold it tomorrow
// (Loader.CheckRows).
func (p Profiles) KindsOnly() Profiles {
	declared := p.Kinds()
	return Profiles{fileRules: proxyrules.Rules{Kinds: declared, Names: p.fileRules.Names}, declared: len(declared), kindAllow: p.kindAllow}
}

// RulesWith is the rules a broker starts its proxy on, before any secret is listed: the file's
// (FileRules) and, for the profiles of rows, each row's own kind in place of all the file gives its
// name (rowRules). It binds no stored secret's name. stored is the profiles whose own kind is
// there, in rows' order.
//
// A row the set would serve to nobody for what the row holds, or for having a capability's name
// (Mints), gives no kind, so the hosts the proxy's certificate signs for are never wider than what is
// served. One refused for its stored secret still does: that secret can be served later without a
// restart. Rows of no profile, which is a deployment that has not converted, answer the file's rules as
// they are.
func (p Profiles) RulesWith(rows policyrev.Rows) (rules proxyrules.Rules, stored []string) {
	if len(rows.Profiles) == 0 {
		return p.fileRules, nil
	}
	credentials := make(map[string]policyrev.CredentialAttributes, len(rows.Credentials))
	for _, credential := range rows.Credentials {
		credentials[credential.Name] = credential.Attributes
	}
	profiles := make(map[string]policyrev.ProfileRow, len(rows.Profiles))
	var private []proxyrules.Kind
	for _, row := range rows.Profiles {
		profiles[row.Name] = row
		if p.Mints(row.Name) {
			continue
		}
		a, held := credentials[row.Credential]
		if !held {
			continue
		}
		if _, _, err := ProfileServedAs(row, a, p, 0); err != nil {
			continue
		}
		if own := ownKindOf(row, a, p); own != nil {
			private, stored = append(private, *own), append(stored, row.Name)
		}
	}
	return rowRules(p, nil, profiles, private), stored
}

// credentialValueRefusal is the refusal every profile row of credential carries where this
// process cannot read that credential's stored value, and false where it can. The policy store
// holds the credential's policy, so the stored secret is read for its value alone: a refusal the
// value itself earns (valueUnreadable) refuses the rows, worded as a file profile of the source
// is worded (Profiles.sourceMissing), and every other refusal, each of which a tag earned, leaves
// the rows serving.
func credentialValueRefusal(raw *Set, file Profiles, credential, prefix string) (Refusal, bool) {
	if _, served := raw.Secrets[credential]; served {
		return Refusal{}, false
	}
	id := prefix + slugOf(credential)
	if _, waits := raw.Pending[id]; !waits {
		refusal, refused := raw.Refused[id]
		if refused && !valueUnreadable(refusal.Reason) {
			return Refusal{}, false
		}
		if !refused && raw.observed[id] != nil {
			// The store lists the secret and the load neither served nor refused it, which is a
			// classification this set does not hold: the rows decide, as for any other tag rule.
			return Refusal{}, false
		}
	}
	entry := Profile{Name: credential, Source: credential}
	return file.sourceMissing(&entry, raw, prefix), true
}

// valueUnreadable reports whether reason, a refusal of a moved credential's stored secret, is one
// this process cannot read a value under: it refuses the value itself (ReasonValueMalformed), the
// store holds no current version of it (ReasonNoCurrentValue), it cannot decrypt it
// (ReasonNotOnAgentSecretsKey), or more than one secret of the store holds the name, so none of
// them is the credential's value (ReasonNameDuplicated). Every other refusal names a tag, and a
// moved credential's tags decide nothing.
func valueUnreadable(reason string) bool {
	switch reason {
	case ReasonValueMalformed, ReasonNoCurrentValue, ReasonNotOnAgentSecretsKey, ReasonNameDuplicated:
		return true
	}
	return false
}

// withCedarVersion folds the revision's policy rows into the set's Version: equal versions are
// equal policies, and a change of the policy store moves no secret of the secret store, so
// without this a change that removes a permit would leave every live grant of its name
// re-checked by nothing (requests' release reads the version to decide whether to re-check). A
// revision that holds no row folds nothing, so every process before the conversion computes the
// version that the same secrets give with no policy store.
func withCedarVersion(set *Set, index *cedarIndex, policies CredentialPolicies) {
	digest := policies.Digest()
	if index.rows == 0 || digest == "" {
		return
	}
	sum := sha256.Sum256([]byte(set.Version + "\tcedar=" + digest + "\n"))
	set.Version = hex.EncodeToString(sum[:])
}

// hasWordRows reports whether the policy store holds an access-word profile row of the credential
// app (AccessWords): the rows a dotted github-app credential of the first label github converts
// to, which its own name is refused in favour of.
func hasWordRows(index *cedarIndex, app string) bool {
	for _, word := range accessWordList {
		if _, held := index.profiles[app+"."+word.word]; held {
			return true
		}
	}
	return false
}

// profileOfRow is the Profile a profile row is served as: its name, its credential, its tier, and
// the GitHub scope, allow and proxy kind its columns hold. It reads no profiles-file entry: the
// requesters and the grant cap a file entry carried moved into the converted policies, and a
// profile the policy store serves takes no moved input from the file it replaced.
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

// ownKindOf is the kind of its own a row is served behind, and nil for a row behind no kind or
// behind one the profiles file declares, and for a row whose kind cannot be read.
func ownKindOf(row policyrev.ProfileRow, a policyrev.CredentialAttributes, kinds Profiles) *proxyrules.Kind {
	kind, err := rowKind(row, a, kinds)
	if err != nil {
		return nil
	}
	return privateKindOf(kind, kinds)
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

// ReasonProfileBlockInvalid is why a profile row's GitHub scope is refused: the scope its column
// holds is not a scope at all — an account that is no GitHub login, a permission at a level
// GitHub does not give, no metadata read, a repository of an account it does not name. The
// profiles file's parser holds a file entry to the same shape (GitHubBlock.check); a row reaches
// no parser, so the checked write path holds it to that shape here.
const ReasonProfileBlockInvalid = "profile-block-invalid"

// CheckProfileRow is the zero ProfileFault for a profile row the policy store can serve from its
// credential's row, and otherwise the first fault that refuses it: what Profiles.serve runs for a
// file entry, in serve's order, over a row. The checked write path runs it before it
// commits, so a row an owner proposes is held to the rules the file's entries are held to.
//
// It is not Profiles.serve and it is not the file parser. serve's first two rules read a whole
// Set — the source is a stored secret it serves, and no stored secret holds the profile's name —
// which a change of the policy store does not have and its caller checks against the rows. And a
// row must never go through ParseProfiles: a converted access word such as github.legion.read is
// exactly the name that parser reserves (ProfileNameFault, ReasonNameIsAccessWord), so every
// converted profile would be refused as invalid.
//
// Two of TagRules' rules read what the conversion moved out of the tags and into the credential's
// permits: who may ask for the name, and its grant cap. No row carries either, so those two are
// the policy text's to keep and this answers no fault for them; every other tag rule is weighed
// here, the row's own tier over its credential's.
func CheckProfileRow(row policyrev.ProfileRow, credential policyrev.CredentialRow, kinds Profiles, judge uint32) ProfileFault {
	profile, _, err := ProfileServedAs(row, credential.Attributes, kinds, judge)
	if err != nil {
		return ProfileFault{Reason: ReasonProfileRowUnreadable, Detail: err.Error()}
	}
	if err := profile.GitHub.check(func(field, why string) error { return fmt.Errorf("%s %s", field, why) }); err != nil {
		return ProfileFault{Reason: ReasonProfileBlockInvalid, Detail: err.Error()}
	}
	for i, allow := range profile.Allow {
		// A row's operation, which the decision does not read and the proxy holds the body to,
		// as the file's parser holds an entry's allow row to it (ParseProfiles).
		if err := proxyrules.CheckRow(allow); err != nil {
			return ProfileFault{Reason: ReasonProfileBlockInvalid, Detail: fmt.Sprintf("allow[%d] %s", i, strings.TrimPrefix(err.Error(), "allow row "))}
		}
	}
	kind, _ := rowKind(row, credential.Attributes, kinds)
	if faults := profileCredentialFaults(profile, credential, kinds, kind); len(faults) != 0 {
		return faults[0]
	}
	return ProfileFault{}
}

// CheckProfileRowAgainstCredential is the first fault of the part of CheckProfileRow that a
// credential row can move: every rule that reads the credential, and none that reads the profile
// row alone.
func CheckProfileRowAgainstCredential(row policyrev.ProfileRow, credential policyrev.CredentialRow, kinds Profiles, judge uint32) ProfileFault {
	if faults := CheckProfileRowCredentialFaults(row, credential, kinds, judge); len(faults) != 0 {
		return faults[0]
	}
	return ProfileFault{}
}

// CheckProfileRowCredentialFaults is every fault of those rules, not the first. The checked write
// path compares the whole list with the list the credential gave before a change: a row that
// already carried one fault must not be able to hide behind it a second that the change adds,
// which is what comparing first faults alone does. A row whose own columns do not parse answers
// the unreadable fault alone, since no rule can be weighed over a profile that cannot be built.
func CheckProfileRowCredentialFaults(row policyrev.ProfileRow, credential policyrev.CredentialRow, kinds Profiles, judge uint32) []ProfileFault {
	profile, _, err := ProfileServedAs(row, credential.Attributes, kinds, judge)
	if err != nil {
		return []ProfileFault{{Reason: ReasonProfileRowUnreadable, Detail: err.Error()}}
	}
	kind, _ := rowKind(row, credential.Attributes, kinds)
	return profileCredentialFaults(profile, credential, kinds, kind)
}

// profileCredentialFaults weighs the rules of Profiles.serve that read the credential — its
// namespace, its block against the credential's type, the tag rules over the two tag sets, the
// narrowing rule and the proxy rules — and answers every fault they give, in serve's order. kind
// is the kind the row is served behind (rowKind), which the proxy rules are weighed under: a
// kind of the row's own is in no file, so nothing else could find it.
func profileCredentialFaults(profile Profile, credential policyrev.CredentialRow, kinds Profiles, kind *proxyrules.Kind) []ProfileFault {
	var faults []ProfileFault
	// The rules read the type in a Source and never the address, which no row decides
	// (credentialLocation), so this one names no secret of the store.
	source := credentialSecret(credential, TypeSource(cmp.Or(credential.Attributes.Legacy[TagType], credential.Attributes.Kind), credential.Name))
	if fault := kinds.NamespaceFault(&profile, source); fault.Reason != "" {
		faults = append(faults, fault)
	}
	if detail := blockMismatch(&profile, source); detail != "" {
		faults = append(faults, ProfileFault{Reason: ReasonProfileBlockMismatch, Detail: detail})
	}
	switch reason := TagRules(rowTags(profile, source)); reason {
	case "", ReasonAdminRequesters, ReasonMaxGrantRequired:
	default:
		faults = append(faults, ProfileFault{Reason: reason, Detail: "the tag rules refuse the profile's tags, its own over its credential's"})
	}
	if detail := looser(&profile, source); detail != "" {
		faults = append(faults, ProfileFault{Reason: ReasonProfileLooser, Detail: detail})
	}
	return append(faults, kinds.proxyFaultsUnder(&profile, &source, kind)...)
}

// rowTags is the tag set TagRules weighs for a profile row: the credential's tags as its row
// records them, with the row's own tier and guidance over them, as serve weighs a file entry's
// own tags over its source's. Its requesters and grant cap are empty because the conversion wrote
// both into the credential's permits (CheckProfileRow).
func rowTags(profile Profile, source Secret) TagSet {
	return TagSet{
		Type:     source.Type(),
		Owner:    source.Owner,
		Tier:     cmp.Or(profile.Tier, source.Tier),
		Admin:    source.Admin,
		Guidance: source.Guidance,
	}
}

// credentialSecret is the credential's own Secret as its row records it: the Secret the loader
// read from the stored secret's tags at the conversion, which every profile row of it is served
// from (secretOfRows) and checked against (CheckProfileRow). It carries no profile and no
// fingerprint: a credential with rows is served to nobody by its own name.
func credentialSecret(credential policyrev.CredentialRow, source string) Secret {
	a := credential.Attributes
	return Secret{
		Name:            credential.Name,
		Source:          source,
		Owner:           a.Owner,
		ownership:       ownershipOf(a.Owner),
		Tier:            a.Tier,
		GitHubOwners:    strings.Join(a.Accounts, " "),
		Project:         a.Project,
		ProjectChannels: a.ProjectChannels,
		Admin:           a.Admin,
		Guidance:        a.Legacy[TagGuidance],
		SessionDefault:  a.Legacy[TagDefaultGrant] == DefaultGrantSession,
		SupersededBy:    a.Legacy[TagSupersededBy],
		Proxy:           a.Legacy[TagProxy],
		ProxyNarrowed:   a.Legacy[TagProxyNarrowed] == ProxyNarrowedTrue,
	}
}

// ProfileContent is the hash of every effective input a profile's fingerprint reads, in canonical
// form (CanonicalDigest), read from the row and its credential and never from raw column bytes,
// whose member order and whitespace a jsonb column may change: the row's scope, allow, proxy kind,
// tier and binding App id, and the kind it is served behind with that kind's allow, its
// proxy-narrowed mode and its judge seconds. A change of any of them must end the grants decided
// under the old one, so a change of any of them changes this hash.
//
// The conversion records it with the pre-conversion fingerprint (policyrev.ProfileRow's
// ConvertedContent and ConvertedDigest). A later reader compares this hash with the recorded one:
// equal means the row still holds what was converted, so the recorded fingerprint is the one to
// serve; different means a real change, and the profile is fingerprinted from its own inputs. The
// checked write path reads it the same way, to carry a live row's pair through a change that
// leaves these inputs equivalent and to drop it where they differ.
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
// fingerprint and ends the grants decided under what it replaced, as a file edit does today. The
// pair is read only together: a row that carries one without the other is fingerprinted from its
// own inputs. It governs the fingerprint alone: every other end of a grant — the Cedar
// re-evaluation, a kind that lost a host or a header, a lowered lifetime bound, a revocation —
// runs as it does for any other name.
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

// secretOfRows is the Secret a profile row of credential is served as: the credential's own
// attributes, as the conversion recorded them, under the row's name, with the row's scope, allow,
// proxy kind and tier, and the lifetime bounds the revision's policies carry for the name
// (JudgeSeconds, MaxGrant). An empty row tier inherits the credential's, so a restart with no
// profiles file recovers a profile's explicit tier and the grant lifetime that tier defaults to.
// Its requesters are empty because the converted policies hold the requesters condition and Cedar
// decides it. Its fingerprint is ProfileFingerprint, which reads the row and its credential alone.
func secretOfRows(credential policyrev.CredentialRow, row policyrev.ProfileRow, kinds Profiles, policies CredentialPolicies, source string) (Secret, error) {
	a := credential.Attributes
	judge, _ := policies.JudgeSeconds(row.Name)
	profile, served, err := ProfileServedAs(row, a, kinds, judge)
	if err != nil {
		return Secret{}, err
	}
	secret := credentialSecret(credential, source)
	secret.Name = row.Name
	secret.Tier = cmp.Or(row.Tier, a.Tier)
	secret.MaxGrant = policies.MaxGrant(row.Name)
	secret.GitHubOwners = strings.Join(profile.GitHub.Accounts, " ")
	secret.Judge = judge
	secret.ProxyNarrowed = served.narrowed
	secret.Proxy = served.kind
	secret.Profile = &profile
	kind, err := rowKind(row, a, kinds)
	if err != nil {
		return Secret{}, err
	}
	if kind != nil {
		way, carries := WayOf(*kind, secret.Type())
		if !carries {
			// The file path refuses the same profile (ReasonProxyWay, ProxyFaults): a kind whose
			// ways do not hold the way this credential's type goes into a call by can carry none
			// of its requests, so the row is served to nobody rather than bound to a kind that
			// cannot reach it.
			return Secret{}, errors.New(wayRefusal(*kind, secret.Type(), way))
		}
		secret.Way = way
	}
	if secret.ProfileDigest, err = ProfileFingerprint(row, a, kinds, judge); err != nil {
		return Secret{}, err
	}
	return secret, nil
}

// applyChange is rows with change applied: each row it puts replaces the row of its key, each key
// it removes is gone, and each list stays sorted by key. It is how a load reads the rows its own
// conversion will leave before the commit writes them, so the identity it commits covers them.
func applyChange(rows policyrev.Rows, change policyrev.PolicyChange) policyrev.Rows {
	credentials := make(map[string]policyrev.CredentialRow, len(rows.Credentials)+len(change.Put.Credentials))
	profiles := make(map[string]policyrev.ProfileRow, len(rows.Profiles)+len(change.Put.Profiles))
	policies := make(map[string]policyrev.PolicyRow, len(rows.Policies)+len(change.Put.Policies))
	for _, row := range rows.Credentials {
		credentials[row.Name] = row
	}
	for _, row := range rows.Profiles {
		profiles[row.Name] = row
	}
	for _, row := range rows.Policies {
		policies[row.ID] = row
	}
	for _, row := range change.Put.Credentials {
		credentials[row.Name] = row
	}
	for _, row := range change.Put.Profiles {
		profiles[row.Name] = row
	}
	for _, row := range change.Put.Policies {
		policies[row.ID] = row
	}
	for _, key := range change.Removed {
		switch key.Item {
		case "credential":
			delete(credentials, key.Key)
		case "profile":
			delete(profiles, key.Key)
		case "policy":
			delete(policies, key.Key)
		}
	}
	next := policyrev.Rows{
		Credentials: make([]policyrev.CredentialRow, 0, len(credentials)),
		Profiles:    make([]policyrev.ProfileRow, 0, len(profiles)),
		Policies:    make([]policyrev.PolicyRow, 0, len(policies)),
	}
	for _, name := range slices.Sorted(maps.Keys(credentials)) {
		next.Credentials = append(next.Credentials, credentials[name])
	}
	for _, name := range slices.Sorted(maps.Keys(profiles)) {
		next.Profiles = append(next.Profiles, profiles[name])
	}
	for _, id := range slices.Sorted(maps.Keys(policies)) {
		next.Policies = append(next.Policies, policies[id])
	}
	return next
}
