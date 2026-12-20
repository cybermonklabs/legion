package policy

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/rulehost"
)

// Profiles is the deployment's profiles file, BROKER_PROFILES_FILE, as ParseProfiles read it: the
// kinds a secret behind Cipher's proxy is served under, the names a caller asks for, each naming
// the stored secret it is made from, the scope it is cut to and, with an allow of its own, where
// at the proxy its credential may go within its kind, and the namespaces the deployment holds as
// its own. It is immutable once read, and the zero value is a deployment with no profiles file,
// which declares no kind and no namespace and holds no profile.
type Profiles struct {
	list []Profile
	// digests is Digest of each profile of list, at the same index, computed once as the file is
	// read, since every set Current makes live carries it (apply).
	digests []string
	// index is the index in list of the profile of each name, the first where the file repeats a
	// name (only DecodeProfiles reads such a file), so Lookup, Digest and SourceOf read a name
	// without walking the file.
	index map[string]int
	// of is, for each source a profile of another name uses, those profiles' names in the file's
	// order (Of). index and of are built once as the file is read, since every set Current makes
	// live and every reread reads them.
	of map[string][]string
	// fileRules is FileRules: the file's kinds, and an inline binding for each dpop block, built
	// once as the file is read, since every set the policy builds starts from it (Set.ProxyRules).
	// In a file that declares no kinds, its kinds are the kinds of its own each proxy block of kind
	// "", aws or azure is served behind (readsBlocks), which Kinds leaves out.
	fileRules proxyrules.Rules
	// declared is how many of fileRules' kinds the file declares, the first ones (Kinds): all of
	// them, except in a file that declares none, where none of them is.
	declared int
	// kindAllow is, for each kind of the file that has an allow, that allow in its one written
	// form (allowForm), built once as the file is read: every fingerprint of a name behind the kind
	// holds it (proxyDigest, digestOf), and the load writes one for each such name at each load.
	kindAllow map[string]string
	// legacy is, at each index of list, the proxy block an old file gives that profile in a form the
	// kinds replaced (LegacyProxy), and nil where it gives none. ParseProfiles' answer holds one only
	// for a file that declares no kinds (readsBlocks), and refuses such a block in any other. It is
	// transitional: it goes, with LegacyProxy, once no profiles file in force before the kinds is
	// left for the broker or `profiles check --against` to read, which is once every deployment's
	// file in force declares kinds.
	legacy []*ProxyBlock
	// namespaces is Namespaces: the namespaces the file declares, sorted and each once, nil for a
	// file that declares none. A dotted name's namespace the file does not declare is a person's
	// (namespaceFault).
	namespaces []string
	// fileDigest is FileDigest: the SHA-256, in hex, of the exact bytes either reader read, and ""
	// for the zero Profiles alone, a deployment with no file. ProfilesAppliedMessage writes it.
	fileDigest string
	// generation is Generation: the file's generation, zero for a file that writes none and for
	// the zero Profiles.
	generation int64
}

// Profile is one entry of the profiles file. A field the file leaves out is the source's: Source
// is the profile's own name, and Tier, Requesters and MaxGrant are empty. Its blocks are nil when
// the file has none.
type Profile struct {
	Name   string `json:"name"`
	Source string `json:"source"`
	// Tier is agent or human, or "" for the source's.
	Tier string `json:"tier,omitempty"`
	// Requesters is the people, groups and services that may ask for it, sorted and each once, or
	// nil for the source's.
	Requesters []string `json:"requesters,omitempty"`
	// MaxGrant is the longest grant of it, or 0 for the source's.
	MaxGrant time.Duration `json:"maxGrant,omitempty"`
	GitHub   *GitHubBlock  `json:"github,omitempty"`
	Google   *GoogleBlock  `json:"google,omitempty"`
	// Serves is the GitHub repositories the profile serves when the airlock proxy chooses the
	// secret per request (a routed profile): "owner/*" or "owner/repo", lower-cased, sorted and
	// each once; nil for a profile that is not routed. Its fingerprint holds it, so a change of it
	// ends the profile's grants; a profile without it fingerprints as it did before the field.
	Serves []string `json:"serves,omitempty"`
	// Proxy is the profile's proxy block of kind dpop, the one block a kinds file still serves (a
	// capability the broker mints for a grant of its own and holds), and nil for every other
	// profile. It is transitional: it goes, with each branch that reads it, once the broker's
	// minted capabilities are a kind of the file whose grants name the kind (the dispatch kind),
	// so that no profile holds a block.
	Proxy *ProxyBlock `json:"proxy,omitempty"`
	// ProxyKind is the kind the profile's proxy key names as a string, and "" for none: the
	// profile is served behind that kind until its source carries a proxy tag (TagProxy).
	// digestOf writes the kind the profile is served behind, which is this or its source's tag, so
	// it is no field of the JSON a Profile marshals to. The string is transitional: it goes, with
	// each branch that reads it, once every source a profile names carries its own proxy tag, so
	// that no file needs the string and ParseProfiles can refuse it.
	ProxyKind string `json:"-"`
	// Allow is the profile's own allow: the rows its source's credential may travel on at the
	// proxy, within its kind's (proxyrules.Covers), each row a method, a path prefix and, where it
	// narrows the kind's hosts to one, a host. nil is no allow of its own, and a present empty list
	// allows nothing. digestOf writes it, a present empty list included, so it is no field of the
	// JSON a Profile marshals to, whose omitempty would drop that list.
	Allow []proxyrules.Allow `json:"-"`
	// blockKind and block are, in a file that declares no kinds, the name of the kind of its own
	// that the profile's proxy block of kind "", aws or azure is served behind (readsBlocks,
	// blockKindName), and that block; "" and nil for every other profile. ProfileKind answers the
	// name, since in such a file neither a source's proxy tag nor a proxy string can name a kind,
	// and digestOf fingerprints the block whole, as the broker before the kinds did. Neither is a
	// field of the JSON a Profile marshals to, and both go with readsBlocks.
	blockKind string
	block     *ProxyBlock
}

// GitHubBlock is a GitHub App profile's scope: its installations, repositories and permissions,
// or the operations the proxy admits for the App's own token.
type GitHubBlock struct {
	// Accounts are GitHub logins, lowercased, as GitHub compares them, and sorted.
	Accounts []string `json:"accounts"`
	// Repositories are "account/name", the account lowercased, sorted and each once; nil is
	// every repository the installation reaches, or, with project, the ones each request names.
	Repositories []string `json:"repositories,omitempty"`
	// Permissions maps each GitHub App permission to its level: read, write or admin.
	Permissions map[string]string `json:"permissions"`
	// Value is githubname.ValueInstallations, the default, githubname.ValueToken, or
	// githubname.ValueApp, the App's own JSON Web Token.
	Value string `json:"value"`
	// Operations selects githubname.OperationsWebhookDeliveries for an app value in place of
	// the default GET and HEAD scope under /app. Empty keeps that default.
	Operations string `json:"operations,omitempty"`
	// project is github.repositories written as RepositoriesProject (ProjectRepositories).
	project bool
}

// RepositoriesProject is github.repositories written as a string in place of a list: the
// repositories of the profile's accounts that each request names in its target, each one a
// repository the issues of a project the requesting credential names resolve to, as Dispatch
// answers it at the request, at its approval and at each release (requests' gitHubScope).
const RepositoriesProject = "project"

// ProjectRepositories reports whether the block's repositories are RepositoriesProject.
func (b *GitHubBlock) ProjectRepositories() bool {
	return b.project
}

// MarshalJSON writes the block as the profiles file writes it: repositories as the string
// RepositoriesProject for a block of that form, and every other block as encoding/json writes its
// fields, byte for byte, so a block of a list, or of none, keeps the fingerprint it had before the
// form existed (digestOf) and no grant made under it ends.
func (b GitHubBlock) MarshalJSON() ([]byte, error) {
	type plain GitHubBlock
	if !b.project {
		return json.Marshal(plain(b))
	}
	return json.Marshal(struct {
		plain
		Repositories string `json:"repositories"`
	}{plain(b), RepositoriesProject})
}

// GoogleBlock is a google-service-account profile's scope: the scopes its token carries, each the
// part after https://www.googleapis.com/auth/ (ParseScopes), sorted.
type GoogleBlock struct {
	Scopes []string `json:"scopes"`
}

// ProxyBlock is a proxy block as a profile's proxy key writes it: the hosts, headers and allow of
// one name behind the proxy, and its kind. A kinds file serves a block of kind dpop alone
// (Profile.Proxy), which the proxy reads as an inline binding of the profile's name (FileRules);
// a block of kind "", aws or azure is the form the kinds replaced, which a file that declares no
// kinds serves behind a kind of its own (readsBlocks) and DecodeProfiles reads in any file
// (LegacyProxy). Who decides a request for the credential is no part of it: that is the source
// key's own judge and guidance tags (TagJudge, TagGuidance). The type goes when both its readers
// have: the dpop block once the minted capabilities are a kind of the file, and the old blocks
// once no file before the kinds is left for the broker or `profiles check --against` to read.
type ProxyBlock struct {
	Hosts   []string           `json:"hosts"`
	Headers []string           `json:"headers"` // nil: the default ["authorization"]; empty: no header
	Allow   []proxyrules.Allow `json:"allow"`   // nil: any method and path; empty: nothing allowed
	Kind    string             `json:"kind"`    // ProxyBlockKindDPoP; in an old file also "", "aws" or "azure"
}

// ProxyBlockKindDPoP is the value of ProxyBlock.Kind for a dpop block: the proxy block of a
// capability the broker mints and holds, the one kind of block a kinds file serves. It names a kind
// of block, not a way, and not the kind of its own a file of no kinds serves an old block behind
// (blockKindName): the block's binding takes the dpop way (proxyrules.WayDPoP), and a block's kind
// is compared with this constant, never with the way.
const ProxyBlockKindDPoP = "dpop"

// proxyEntry is a proxy block as the file writes it: the block, and the judge and guidance a block
// held before they became the source key's own tags (TagJudge, TagGuidance). The two are read
// only so that ParseProfiles refuses a dpop block that sets either, rather than as a field it does
// not know, and so that DecodeProfiles reads a file in force written before the move, without
// them.
type proxyEntry struct {
	ProxyBlock
	Judge    json.RawMessage `json:"judge"`
	Guidance json.RawMessage `json:"guidance"`
}

// profileEntry is one profile as the file writes it, which Profile is but for maxGrant, a Go
// duration in the file and a time.Duration once read, for proxy, whose two forms Profile reads
// into Proxy and ProxyKind, and for serves, which Profile holds case-folded, sorted and each once
// (servesForm). The other fields' tags are Profile's.
type profileEntry struct {
	Name       string             `json:"name"`
	Source     string             `json:"source"`
	Tier       string             `json:"tier"`
	Requesters []string           `json:"requesters"`
	MaxGrant   string             `json:"maxGrant"`
	GitHub     *GitHubBlock       `json:"github"`
	Google     *GoogleBlock       `json:"google"`
	Proxy      *proxyField        `json:"proxy"`
	Allow      []proxyrules.Allow `json:"allow"`
	Serves     []string           `json:"serves"`
}

// ParseProfiles reads a profiles file and refuses one the broker would not serve. It decodes the
// file strictly (decodeProfiles: a field the broker does not know, and anything after the file's
// one object, are refused), then holds its kinds to what the proxy serves (checkKinds), its
// namespaces to labels, each given once (checkNamespaces), and then each profile, in the file's
// order, to the file's shape: a name a caller can ask for, held once;
// a source of that form; a tier of agent or human; requesters of a person's, a group's or a
// service's shape, and never an empty list, which would serve the profile to nobody; a maxGrant of
// at least a second; a github block of GitHub logins, repositories of those accounts, at most
// githubname.MaxNarrowedRepositories of them and, where it names any, one of each account at
// least, and permissions at levels GitHub gives, metadata at read among them; a google block of
// scope names; never both; the minted shape (checkMinted): the results capability's profile,
// oauthwire.AirlockResultsName, held to a proxy block of kind dpop in every file, and no source,
// tier, requesters, maxGrant, github, google, allow or serves on a profile whose proxy block is of
// kind dpop; a proxy key that names one of the file's kinds, or is a proxy block of kind dpop whose
// hosts are in the one grammar a rules host is written in (rulehost.Refusal), which
// proxyrules.Validate, the Lean model's answer, accepts, and which sets no judge and no guidance.
// A proxy block of another kind is refused, naming kinds, which replaced it, in a file that
// declares a kind; a file that declares none reads it as the broker before the kinds did
// (readsBlocks, checkBlock). A serves list (checkServes) is held to a profile of no github value but
// the installations form, and to at least one entry, each OWNER/* or OWNER/REPO of an account the
// profile's github block names.
// Who decides a request, and the guidance the judge reads whole, are the source key's tags, not
// fields of the block. Each refusal names the kind or the profile by its index and name and the
// field it refuses. Then it holds the routed profiles, those with serves, to one another
// (checkRouted): each names requesters of its own, and no two whose requesters intersect serve one
// repository, a refusal that names both and the repository. A profile with no serves is held to
// neither.
//
// It reads no secret: whether a profile fits its source, and is no looser than it, is the policy
// load's question, and so is whether a profile's allow fits its kind, since the kind of a profile
// with no proxy string is its source's tag. Nor does it read the deployment's services:
// CheckRequesters does, at the boot.
func ParseProfiles(data []byte) (Profiles, error) {
	file, err := decodeProfiles(data)
	if err != nil {
		return Profiles{}, err
	}
	kinds, entries, namespaces := file.Kinds, *file.Profiles, file.Namespaces
	if err := checkKinds(kinds); err != nil {
		return Profiles{}, err
	}
	if err := checkNamespaces(namespaces); err != nil {
		return Profiles{}, err
	}
	seen := make(map[string]int, len(entries))
	for i, e := range entries {
		if err := e.check(i, seen, kinds); err != nil {
			return Profiles{}, err
		}
		seen[e.Name] = i
	}
	profiles, err := readProfiles(kinds, entries, namespaces)
	if err != nil {
		return Profiles{}, err
	}
	if err := profiles.checkRouted(); err != nil {
		return Profiles{}, err
	}
	profiles.fileRead(data, file)
	return profiles, nil
}

// DecodeProfiles reads a profiles file as ParseProfiles does, into the same form, and holds it to
// none of the file's shape rules. It exists for `profiles check --against`, which reports what a
// change does to the file in force: that file may be one a stricter rule of this broker refuses,
// and a report that refused it would also refuse the pull request that fixes it. So it reads a file
// in either form, kinds or the proxy blocks they replaced, whose blocks LegacyProxy answers, and a
// proxy block's judge and guidance, which a file written before they became the source key's tags
// still sets, and drops them; and it reads each namespace as written, a label or not. It still
// refuses a file that is not JSON or holds a field the broker does not know, and a maxGrant that is
// no duration, since such a file has no profiles to compare. It keeps the file's generation and
// digest as ParseProfiles does, which profiles check orders the change by.
func DecodeProfiles(data []byte) (Profiles, error) {
	file, err := decodeProfiles(data)
	if err != nil {
		return Profiles{}, err
	}
	profiles, err := readProfiles(file.Kinds, *file.Profiles, file.Namespaces)
	if err != nil {
		return Profiles{}, err
	}
	profiles.fileRead(data, file)
	return profiles, nil
}

// fileRead keeps what both readers keep of the file as a whole: the SHA-256 of its exact bytes and
// its generation.
func (p *Profiles) fileRead(data []byte, file *profilesFile) {
	sum := sha256.Sum256(data)
	p.fileDigest = hex.EncodeToString(sum[:])
	p.generation = file.generation
}

// Generation is the file's activation generation, which orders the profiles files a deployment
// activates: zero for a file that writes none, the legacy baseline, and for no file. It activates
// nothing by itself; profiles check holds a changed file to a greater one.
func (p Profiles) Generation() int64 { return p.generation }

// FileDigest is the SHA-256, in bare hex, of the exact bytes of the file, and "" with no file.
func (p Profiles) FileDigest() string { return p.fileDigest }

// checkNamespaces holds the file's namespaces list to the form a namespace has, the second label
// of a dotted name (labelPattern), and to each namespace once, each refusal naming the namespace
// by its index and as written: a namespace that is no label is the namespace of no name, and one
// given twice says the file means something it does not.
func checkNamespaces(namespaces []string) error {
	seen := make(map[string]int, len(namespaces))
	for i, namespace := range namespaces {
		if !labelPattern.MatchString(namespace) {
			return fmt.Errorf("namespaces[%d] %q: is not a label (a lowercase letter, then lowercase letters, digits and single hyphens, not ending in a hyphen), so it is the second label of no dotted name", i, namespace)
		}
		if j, ok := seen[namespace]; ok {
			return fmt.Errorf("namespaces[%d] %q: repeats namespaces[%d]: declare each namespace once", i, namespace, j)
		}
		seen[namespace] = i
	}
	return nil
}

// readProfiles answers each entry in the one form the broker serves it in, under the file's kinds,
// with the file's namespaces sorted and each once. The entries have been checked when
// ParseProfiles calls it, so the forms it falls back to for a value the rules refuse (a login as
// written, a proxy block of a kind the kinds replaced in a file of kinds, a namespace given twice
// held once) are DecodeProfiles' alone; a maxGrant that is no duration has no form. In a file that
// declares no kinds, each proxy block of kind "", aws or azure is served behind a kind of its own,
// named for its profile (readsBlocks), which the rules hold after the file's kinds.
func readProfiles(kinds []proxyrules.Kind, entries []profileEntry, namespaces []string) (Profiles, error) {
	list := make([]Profile, 0, len(entries))
	var legacy []*ProxyBlock
	declared, blocks := len(kinds), readsBlocks(kinds)
	for i, e := range entries {
		p := Profile{
			Name:       e.Name,
			Source:     cmp.Or(e.Source, e.Name),
			Tier:       e.Tier,
			Requesters: sortedOnce(e.Requesters),
			GitHub:     e.GitHub.read(),
			Google:     e.Google.read(),
			Serves:     servesForm(e.Serves),
			Allow:      e.Allow,
		}
		switch {
		case e.Proxy == nil:
		case e.Proxy.block == nil:
			p.ProxyKind = e.Proxy.kind
		case e.Proxy.block.Kind == ProxyBlockKindDPoP:
			p.Proxy = &e.Proxy.block.ProxyBlock
		default:
			if legacy == nil {
				legacy = make([]*ProxyBlock, len(entries))
			}
			legacy[i] = &e.Proxy.block.ProxyBlock
			if blocks {
				p.blockKind, p.block = blockKindName(e.Name), legacy[i]
				kinds = append(kinds, legacy[i].kindOf(p.blockKind))
			}
		}
		if e.MaxGrant != "" {
			maxGrant, err := ParseMaxGrant(e.MaxGrant)
			if err != nil {
				return Profiles{}, refusal(i, e.Name, "maxGrant", fmt.Sprintf("%q: %v", e.MaxGrant, err))
			}
			p.MaxGrant = maxGrant
		}
		list = append(list, p)
	}
	profiles := Profiles{list: make([]Profile, 0, len(list)), digests: make([]string, 0, len(list)), index: make(map[string]int, len(list)), declared: declared, namespaces: sortedOnce(namespaces)}
	profiles.fileRules.Kinds = kinds
	for _, k := range kinds {
		if k.Allow != nil {
			if profiles.kindAllow == nil {
				profiles.kindAllow = map[string]string{}
			}
			profiles.kindAllow[k.Name] = allowForm(k.Allow)
		}
	}
	for i := range list {
		var block *ProxyBlock
		if legacy != nil {
			block = legacy[i]
		}
		profile := &list[i]
		profiles.add(*profile, digestOf(*profile, profiles.fileServed(profile)), block)
		if profile.Proxy != nil {
			profiles.fileRules.Names = append(profiles.fileRules.Names, profile.Proxy.binding(profile.Name))
		}
	}
	return profiles, nil
}

// add appends entry to p.list, with its fingerprint digest (digestOf) and its legacy block, nil
// for none, and registers it (register). p.legacy stays nil until an entry has a block, and then
// holds one for each entry, so it is nil exactly where LegacyProxy has nothing to answer.
// readProfiles reads the file's entries through it, and withWords the entries it derives and the
// file's it keeps, so the two build list, digests, legacy, index and of alike.
func (p *Profiles) add(entry Profile, digest string, block *ProxyBlock) {
	i := len(p.list)
	p.list = append(p.list, entry)
	p.digests = append(p.digests, digest)
	if block != nil && p.legacy == nil {
		p.legacy = make([]*ProxyBlock, i, cap(p.list))
	}
	if p.legacy != nil {
		p.legacy = append(p.legacy, block)
	}
	p.register(i)
}

// legacyAt is the legacy block of the entry at index i of p.list (LegacyProxy), nil for none.
func (p Profiles) legacyAt(i int) *ProxyBlock {
	if p.legacy == nil {
		return nil
	}
	return p.legacy[i]
}

// register records the profile at index i of p.list in p.index and p.of: its name's index, the
// first where the file repeats a name, and, where its source is another name, its name among that
// source's profiles, in the file's order. add registers every entry it appends through it.
func (p *Profiles) register(i int) {
	profile := &p.list[i]
	if _, repeated := p.index[profile.Name]; !repeated {
		p.index[profile.Name] = i
	}
	if profile.Source != profile.Name {
		if p.of == nil {
			p.of = map[string][]string{}
		}
		p.of[profile.Source] = append(p.of[profile.Source], profile.Name)
	}
}

// read is a github block in the form the broker serves: logins lowercased and sorted, each
// repository's account lowercased, the repositories sorted and each once, the project form kept,
// and the value's default written out. A login ParseGitHubLogin refuses is kept as written, for
// DecodeProfiles.
func (b *GitHubBlock) read() *GitHubBlock {
	if b == nil {
		return nil
	}
	read := &GitHubBlock{Permissions: maps.Clone(b.Permissions), Value: cmp.Or(b.Value, githubname.ValueInstallations), Operations: b.Operations, project: b.project}
	for _, account := range b.Accounts {
		read.Accounts = append(read.Accounts, loginOrAsWritten(account))
	}
	slices.Sort(read.Accounts)
	if b.Repositories != nil {
		read.Repositories = make([]string, 0, len(b.Repositories))
		for _, repository := range b.Repositories {
			if account, name, ok := githubname.SplitEntry(repository); ok {
				repository = githubname.Entry(loginOrAsWritten(account), name)
			}
			read.Repositories = append(read.Repositories, repository)
		}
		slices.Sort(read.Repositories)
		read.Repositories = slices.Compact(read.Repositories)
	}
	return read
}

// loginOrAsWritten is ParseGitHubLogin's lowercased login, or the text as written when it is no
// login.
func loginOrAsWritten(raw string) string {
	if login, err := ParseGitHubLogin(raw); err == nil {
		return login
	}
	return raw
}

// read is a google block with its scopes sorted.
func (b *GoogleBlock) read() *GoogleBlock {
	if b == nil {
		return nil
	}
	scopes := slices.Clone(b.Scopes)
	slices.Sort(scopes)
	return &GoogleBlock{Scopes: scopes}
}

// sortedOnce is values sorted and each once, nil for nil.
func sortedOnce(values []string) []string {
	if values == nil {
		return nil
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	return slices.Compact(sorted)
}

// refusal is ParseProfiles' refusal of one field of the profile at index i: the profile by its
// index and name, the field, and why.
func refusal(i int, name, field, why string) error {
	return fmt.Errorf("profiles[%d] %q: %s %s", i, name, field, why)
}

// check holds the entry at index i to the file's shape (ParseProfiles), with seen the index of
// each name an earlier entry holds and kinds the file's kinds, which a proxy string names one of.
// It reads the fields in the file's order and answers the first refusal.
func (e profileEntry) check(i int, seen map[string]int, kinds []proxyrules.Kind) error {
	refuse := func(field, why string) error { return refusal(i, e.Name, field, why) }
	switch _, err := NameToSlug(e.Name); {
	case e.Name == "":
		return refuse("name", "is required: it is the name a caller asks for")
	case err != nil:
		return refuse("name", fmt.Sprintf("is %v, so no caller can ask for it", err))
	}
	if j, ok := seen[e.Name]; ok {
		return refuse("name", fmt.Sprintf("repeats profiles[%d]'s name, and a caller asks for one profile by it", j))
	}
	if e.Source != "" {
		if _, err := NameToSlug(e.Source); err != nil {
			return refuse("source", fmt.Sprintf("%q is %v, so it names no stored secret", e.Source, err))
		}
	}
	if e.Tier != "" && e.Tier != TierAgent && e.Tier != TierHuman {
		return refuse("tier", fmt.Sprintf("%q is neither %s nor %s", e.Tier, TierAgent, TierHuman))
	}
	if err := e.checkRequesters(refuse); err != nil {
		return err
	}
	if e.MaxGrant != "" {
		if _, err := ParseMaxGrant(e.MaxGrant); err != nil {
			return refuse("maxGrant", fmt.Sprintf("%q: %v", e.MaxGrant, err))
		}
	}
	if e.GitHub != nil && e.Google != nil {
		return refuse("github and google", "are both set: a profile scopes one source, a github-app secret or a google-service-account one, never both")
	}
	if err := e.GitHub.check(refuse); err != nil {
		return err
	}
	if err := e.Google.check(refuse); err != nil {
		return err
	}
	if err := e.checkMinted(refuse); err != nil {
		return err
	}
	if err := e.checkProxy(kinds, refuse); err != nil {
		return err
	}
	for j, row := range e.Allow {
		// A row's operation, which the decision does not read and the proxy holds the body to.
		if err := proxyrules.CheckRow(row); err != nil {
			return refuse(fmt.Sprintf("allow[%d]", j), strings.TrimPrefix(err.Error(), "allow row "))
		}
	}
	return e.checkServes(refuse)
}

// checkKinds holds the file's kinds to what the proxy serves, each refusal naming the kind by its
// index and name: each host in the one grammar a rules host is written in (rulehost.Refusal), whose
// refusal names the host's reason; then the kinds together to proxyrules.Validate, the Lean model's
// validate (a name repeated or not one lowercase word, a kind of no host); then each kind's fields
// the decision does not read to proxyrules.CheckKind (its ways, a row that names a host, max_grant,
// variables). The grammar serves a host only where Validate's proxyrules.HostShapeOK accepts it,
// so Validate refuses no host the grammar served.
func checkKinds(kinds []proxyrules.Kind) error {
	for i, k := range kinds {
		for j, host := range k.Hosts {
			if why := rulehost.Refusal(host); why != "" {
				return fmt.Errorf("kinds[%d] %q: hosts[%d] %s", i, k.Name, j, why)
			}
		}
	}
	if err := proxyrules.Validate(proxyrules.Rules{Kinds: kinds}); err != nil {
		return err
	}
	for i, k := range kinds {
		if err := proxyrules.CheckKind(k); err != nil {
			return fmt.Errorf("kinds[%d] %q: %w", i, k.Name, err)
		}
	}
	return nil
}

// checkProxy holds the entry's proxy key to the two forms a kinds file serves: a string naming one
// of kinds, which serves the profile behind that kind until its source carries a proxy tag; or a
// proxy block of kind dpop, which sets no judge and no guidance and binds what the airlock serves
// (ProxyBlock.check). A block of any other kind is the form the kinds replaced, and is refused
// naming them, so a file written before them is not served with its names' rules missing; but a
// file that declares no kind at all is one written before them, and its block is held to what the
// broker before the kinds held it to (readsBlocks, checkBlock). Both forms a kinds file serves are
// transitional: the string goes once every source a profile names carries its own proxy tag, and
// the dpop block once the minted capabilities are a kind of the file; then the key goes too, and
// the file's strict read refuses it as a field it does not know.
func (e profileEntry) checkProxy(kinds []proxyrules.Kind, refuse func(field, why string) error) error {
	switch {
	case e.Proxy == nil:
		return nil
	case e.Proxy.block == nil:
		if !slices.ContainsFunc(kinds, func(k proxyrules.Kind) bool { return k.Name == e.Proxy.kind }) {
			return refuse("proxy", fmt.Sprintf("names the kind %q, which the file's kinds do not declare", e.Proxy.kind))
		}
		return nil
	case e.Proxy.block.Kind != ProxyBlockKindDPoP && readsBlocks(kinds):
		return e.Proxy.block.checkBlock(e.Name, cmp.Or(e.Source, e.Name), refuse)
	case e.Proxy.block.Kind != ProxyBlockKindDPoP:
		return refuse("proxy", fmt.Sprintf("is a proxy block, and a proxy block is no longer read: declare the kind under kinds and tag the source, %s, proxy=<kind>", cmp.Or(e.Source, e.Name)))
	}
	if err := e.Proxy.block.judgeFields(refuse); err != nil {
		return err
	}
	return e.Proxy.block.ProxyBlock.check(e.Name, refuse)
}

// checkBlock holds a proxy block of a kind the kinds replaced, the block of the profile of name in
// a file that declares no kind (readsBlocks), to what the broker before the kinds held it to: a
// kind of "", aws or azure (blockWays), since checkProxy has read dpop already; and then what
// ProxyBlock.check holds every block to. A judge or guidance in the block is refused, naming the
// tag of the profile's source that holds it now: a key's judge seconds and guidance are its own
// tags (TagJudge, TagGuidance), and a block's would decide nothing. It goes with readsBlocks.
func (e *proxyEntry) checkBlock(name, source string, refuse func(field, why string) error) error {
	if _, took := blockWays[e.Kind]; !took {
		return refuse("proxy.kind", fmt.Sprintf("is %q, and a proxy block's kind is \"\", aws, azure or dpop", e.Kind))
	}
	switch {
	case e.Judge != nil:
		return refuse("proxy.judge", fmt.Sprintf("is no field of a proxy block: a key's judge seconds are its own %s tag, so set that tag on the source, %s", TagJudge, source))
	case e.Guidance != nil:
		return refuse("proxy.guidance", fmt.Sprintf("is no field of a proxy block: a key's guidance is its own %s tag, so set that tag on the source, %s", TagGuidance, source))
	}
	return e.ProxyBlock.check(name, refuse)
}

// checkMinted holds a profile whose proxy block is of kind dpop to a name and that block alone:
// the broker mints its credential for a grant of its own (requests.MintedKind) and holds it, so it
// is made from no stored secret and its grant is decided by the kind, not by the tag policy. A
// field that scopes or limits a stored secret's grant would read as a limit that holds nothing, and
// an allow of the profile's own beside the block's would be a second list the block's binding
// never reads. It goes with the dpop block, once the minted capabilities are a kind of the file.
//
// The results capability's profile, oauthwire.AirlockResultsName, is one such profile in every
// file, whatever kinds it declares, so it is held to a proxy block of kind dpop before checkProxy
// reads any block: the broker mints and holds its credential and releases it to nobody, which is
// what that block binds. With no block it has no inline binding in the airlock's rules
// (FileRules), so a stored secret of that name could be served by it and released as its value,
// and a block of another kind would serve the capability's name as a kind of its own. That result
// entries need the profile at all is the start check's (config.ResultsEntryRules).
func (e profileEntry) checkMinted(refuse func(field, why string) error) error {
	dpop := e.Proxy != nil && e.Proxy.block != nil && e.Proxy.block.Kind == ProxyBlockKindDPoP
	if e.Name == oauthwire.AirlockResultsName && !dpop {
		return refuse("proxy", "must be a proxy block of kind "+ProxyBlockKindDPoP+": "+e.Name+" is the results capability the broker mints and holds for a CI run's result grant, a name and a proxy block of kind "+ProxyBlockKindDPoP)
	}
	if !dpop {
		return nil
	}
	for _, f := range []struct {
		field string
		set   bool
	}{
		{"source", e.Source != ""}, {"tier", e.Tier != ""}, {"requesters", e.Requesters != nil},
		{"maxGrant", e.MaxGrant != ""}, {"github", e.GitHub != nil}, {"google", e.Google != nil},
		{"allow", e.Allow != nil}, {"serves", e.Serves != nil},
	} {
		if f.set {
			return refuse(f.field, "is set on a profile of kind dpop, a capability the broker mints and holds from no stored secret")
		}
	}
	return nil
}

// judgeFields refuses a dpop block that sets judge or guidance, a JSON null among them: a block of
// kind dpop is made from no stored secret and its kind decides its grant (checkMinted), so it has
// no judge, and its refusal names no tag to set.
func (e *proxyEntry) judgeFields(refuse func(field, why string) error) error {
	const minted = "is no field of a proxy block, and a profile of kind dpop has no judge: the broker mints and holds its capability, and its kind decides its grant"
	switch {
	case e.Judge != nil:
		return refuse("proxy.judge", minted)
	case e.Guidance != nil:
		return refuse("proxy.guidance", minted)
	}
	return nil
}

// checkRequesters holds the requesters list to a requesters tag's shape (ParseRequesterShapes),
// one entry per person, group or service, and refuses an empty list, which would serve the profile
// to nobody where leaving it out takes the source's.
func (e profileEntry) checkRequesters(refuse func(field, why string) error) error {
	if e.Requesters == nil {
		return nil
	}
	if len(e.Requesters) == 0 {
		return refuse("requesters", "is empty, which serves the profile to nobody; leave it out to take the source's")
	}
	for j, entry := range e.Requesters {
		field := fmt.Sprintf("requesters[%d]", j)
		if _, err := ParseRequesterShapes(entry); err != nil {
			return refuse(field, fmt.Sprintf("is refused: %v", err))
		}
		if fields := strings.Fields(entry); len(fields) != 1 || fields[0] != entry {
			return refuse(field, fmt.Sprintf("%q is not one entry: write each person, group and service as an entry of its own", entry))
		}
	}
	return nil
}

// check holds a github block to its shape: accounts that are GitHub logins, each once whatever
// its case; repositories, when a list, at least one and at most
// githubname.MaxNarrowedRepositories, each account/name of an account the block names, and at
// least one of each account it names; permissions, at least one, each a permission's name at a
// level GitHub gives it, and metadata at read among them (githubname.MetadataPermission); and a
// value of one of the three forms, where an app value names no repositories, as a list or as
// RepositoriesProject, since the App's JSON Web Token is the whole App's and reaches no repository
// of its own.
func (b *GitHubBlock) check(refuse func(field, why string) error) error {
	if b == nil {
		return nil
	}
	if len(b.Accounts) == 0 {
		return refuse("github.accounts", "is required, with at least one GitHub login of the source's github-owners tag")
	}
	accounts := make([]string, 0, len(b.Accounts))
	for j, raw := range b.Accounts {
		field := fmt.Sprintf("github.accounts[%d]", j)
		login, err := ParseGitHubLogin(raw)
		if err != nil {
			return refuse(field, fmt.Sprintf("is refused: %v", err))
		}
		if slices.Contains(accounts, login) {
			return refuse(field, fmt.Sprintf("names %s twice: GitHub compares logins without regard to case", login))
		}
		accounts = append(accounts, login)
	}
	if err := checkRepositories(b.Repositories, accounts, refuse); err != nil {
		return err
	}
	if len(b.Permissions) == 0 {
		return refuse("github.permissions", "is required, with at least one permission: a token request always names the permissions it asks for")
	}
	for _, permission := range slices.Sorted(maps.Keys(b.Permissions)) {
		level := b.Permissions[permission]
		field := "github.permissions." + permission
		switch {
		case !githubname.ValidPermissionName(permission):
			return refuse("github.permissions", fmt.Sprintf("names %q, which is no GitHub App permission's name: lowercase letters and underscores", permission))
		case githubname.LevelRank(level) == 0:
			return refuse(field, fmt.Sprintf("is %q, not a level GitHub gives: read, write or admin", level))
		case githubname.WriteOnlyPermission(permission) && level != "write":
			return refuse(field, fmt.Sprintf("is %q, but GitHub grants %s at write alone", level, permission))
		}
	}
	switch level, named := b.Permissions[githubname.MetadataPermission]; {
	case !named:
		return refuse("github.permissions", `names no metadata: GitHub grants "metadata": "read" with every installation token, and the broker refuses a token holding a permission its profile does not name, so a profile that leaves it out never mints; add "metadata": "read"`)
	case level != "read":
		return refuse("github.permissions."+githubname.MetadataPermission, fmt.Sprintf("is %q, but metadata is read alone: every endpoint it covers needs read, and GitHub grants it at read with every installation token", level))
	}
	switch b.Value {
	case "", githubname.ValueInstallations, githubname.ValueToken:
	case githubname.ValueApp:
		if b.Repositories != nil || b.project {
			return refuse("github.repositories", "is refused beside the value app: the App's JSON Web Token is the whole App's and reaches no repository of its own")
		}
	default:
		return refuse("github.value", fmt.Sprintf("%q is none of %s, %s and %s", b.Value, githubname.ValueInstallations, githubname.ValueToken, githubname.ValueApp))
	}
	if b.Operations != "" {
		if b.Operations != githubname.OperationsWebhookDeliveries {
			return refuse("github.operations", fmt.Sprintf("%q is unknown: the only selector is %s", b.Operations, githubname.OperationsWebhookDeliveries))
		}
		if b.Value != githubname.ValueApp {
			return refuse("github.operations", "requires github.value app")
		}
	}
	return nil
}

// checkRepositories holds github.repositories to its shape. Absent names none, so the token
// reaches every repository of the installation; present but empty is refused, since a list that
// matched nothing would otherwise get that widest token. Present, it names a repository of every
// account the block names: a token cut to repositories is minted only on the accounts they are
// of, so an account none of them is of would never be minted, and a target on it would be refused
// as outside the profile.
func checkRepositories(repositories, accounts []string, refuse func(field, why string) error) error {
	switch {
	case repositories == nil:
		return nil
	case len(repositories) == 0:
		return refuse("github.repositories", "is empty; leave it out for every repository the installation reaches")
	case len(repositories) > githubname.MaxNarrowedRepositories:
		return refuse("github.repositories", fmt.Sprintf("names %d repositories; a token takes at most %d", len(repositories), githubname.MaxNarrowedRepositories))
	}
	named := make([]string, 0, len(repositories))
	for j, repository := range repositories {
		field := fmt.Sprintf("github.repositories[%d]", j)
		account, name, ok := githubname.SplitEntry(repository)
		if !ok {
			return refuse(field, fmt.Sprintf("%q is not account/name", repository))
		}
		login, err := ParseGitHubLogin(account)
		if err != nil {
			return refuse(field, fmt.Sprintf("%q is not account/name: %v", repository, err))
		}
		if !slices.Contains(accounts, login) {
			return refuse(field, fmt.Sprintf("%q is a repository of %s, which github.accounts does not name", repository, login))
		}
		if !githubname.ValidRepositoryName(name) {
			return refuse(field, fmt.Sprintf("%q names a repository GitHub cannot hold: a name is ASCII letters, digits, '.', '-' and '_', and neither . nor ..", repository))
		}
		named = append(named, login)
	}
	for j, login := range accounts {
		if !slices.Contains(named, login) {
			return refuse(fmt.Sprintf("github.accounts[%d]", j), fmt.Sprintf("names %s, but github.repositories names no repository of it, so no token would ever be minted on it: name a repository of it, or leave it out", login))
		}
	}
	return nil
}

// checkServes holds a profile's serves, the GitHub repositories the airlock proxy chooses it for
// (Profile.Serves), to what a routed profile is. A present empty list is refused, since it would
// route the profile to no repository where leaving it out leaves the profile unrouted. A github
// block's value must be the installations form: a value token is one account's token and the App's
// JSON Web Token is no installation's, where a routed App's airlock holds a slot for each account,
// which the proxy chooses among. Each entry is OWNER/* or OWNER/REPO, OWNER a GitHub login and
// REPO a name GitHub can hold. For a profile with a github block (an App's) OWNER is one of its
// accounts, since no token of the App reaches a repository of another, and each entry is OWNER/*:
// an installation's token reaches every repository the installation reaches on its account, and
// the broker does not narrow it to fewer, so serves names each account whole. A block that lists
// its repositories mints tokens of those alone, so OWNER/* beside a list is refused too: it would
// route to the profile a call its token cannot reach, which GitHub answers 404 where the proxy
// refuses an unserved repository by name. A stored token's profile, of no github block, may serve
// one repository. Each refusal names the entry by its index and as written. Whether the profile
// is behind a kind, which only a routed profile behind the proxy can be chosen by, is the policy
// load's to refuse (ProxyFaults), since the kind is often its source's proxy tag, which no file
// holds; checkMinted has refused serves on a dpop block.
func (e profileEntry) checkServes(refuse func(field, why string) error) error {
	if e.Serves == nil {
		return nil
	}
	if len(e.Serves) == 0 {
		return refuse("serves", "is empty, which routes the profile to no repository; leave it out for a profile the airlock proxy does not choose per request")
	}
	var accounts []string
	if e.GitHub != nil {
		if value := cmp.Or(e.GitHub.Value, githubname.ValueInstallations); value != githubname.ValueInstallations {
			return refuse("serves", fmt.Sprintf("is set beside github.value %s: a routed App profile is of the value %s, whose airlock holds a slot for each account, which the proxy chooses among by the repository a request names", value, githubname.ValueInstallations))
		}
		for _, account := range e.GitHub.Accounts {
			accounts = append(accounts, loginOrAsWritten(account))
		}
	}
	for j, entry := range e.Serves {
		field := fmt.Sprintf("serves[%d]", j)
		owner, name, ok := githubname.SplitEntry(entry)
		login, err := ParseGitHubLogin(owner)
		if !ok || err != nil || name != "*" && !githubname.ValidRepositoryName(name) {
			return refuse(field, fmt.Sprintf("%q is neither OWNER/* nor OWNER/REPO: OWNER is a GitHub login, and REPO a repository name GitHub can hold, or * for every repository of OWNER", entry))
		}
		if e.GitHub != nil && !slices.Contains(accounts, login) {
			return refuse(field, fmt.Sprintf("%q is a repository of %s, which github.accounts does not name", entry, login))
		}
		if e.GitHub != nil && name != "*" {
			return refuse(field, fmt.Sprintf("%q names one repository of %s: an App's serves names each account as OWNER/*, since its installation token reaches every repository of the account the installation reaches; write %s/*", entry, login, owner))
		}
		if e.GitHub != nil && len(e.GitHub.Repositories) > 0 {
			return refuse(field, fmt.Sprintf("%q is beside github.repositories, the repositories this profile's tokens are minted for, so the proxy would send it calls its token cannot reach; route a profile of no repository list", entry))
		}
	}
	return nil
}

// servesForm is a serves list in the form the broker serves it (Profile.Serves): each entry
// lower-cased, since GitHub compares logins and repository names without regard to case, sorted
// and each once; nil for nil.
func servesForm(serves []string) []string {
	if serves == nil {
		return nil
	}
	folded := make([]string, len(serves))
	for i, entry := range serves {
		folded[i] = strings.ToLower(entry)
	}
	slices.Sort(folded)
	return slices.Compact(folded)
}

// checkRouted holds the routed profiles, those with serves, to one another, which the airlock
// proxy's choice rests on: it uses the one secret of a grant whose serves covers the repository a
// request names, so no principal may hold two secrets that serve one repository. A routed
// profile's principals are its own requesters, and a routed profile that names none is refused:
// the principals one that leaves them out is served to are its source's requesters tag, which the
// file does not hold, so the load could not see whom it serves. Profiles that declare no serves are
// held to nothing here, so a file of none loads as it did before routed profiles. Then each two
// routed profiles whose serves overlap (servesOverlap) and whose principals intersect
// (sharedRequester) refuse the file, naming both, the repository they serve alike and a principal
// they share. A principal of both only through a group, which the file cannot tell, is the proxy's
// to refuse at the request (GITHUB_REPOSITORY_SERVED_TWICE).
func (p Profiles) checkRouted() error {
	var routed []int
	for i, profile := range p.list {
		if profile.Serves == nil {
			continue
		}
		if profile.Requesters == nil {
			return refusal(i, profile.Name, "serves", "needs requesters of the profile's own: the load checks that no two secrets serve one repository for one principal, and a profile with none is served to its source "+profile.Source+"'s requesters tag, which the file does not hold")
		}
		for _, j := range routed {
			other := p.list[j]
			entry, overlap := servesOverlap(other.Serves, profile.Serves)
			requester, shared := sharedRequester(other.Requesters, profile.Requesters)
			if overlap && shared {
				return fmt.Errorf("profiles[%d] %q and profiles[%d] %q: serves both cover %s for the requester %s: the airlock proxy uses the one secret of a grant that serves a repository, so two secrets one principal may hold serve no repository alike; narrow one's serves, or keep their requesters apart", j, other.Name, i, profile.Name, entry, requester)
			}
		}
		routed = append(routed, i)
	}
	return nil
}

// servesOverlap is a repository two serves lists, each in servesForm, both cover, and true; "" and
// false where they cover none alike. Two entries overlap where they are the same, or where one is
// OWNER/*, every repository of the other's owner; the repository it answers is the narrower one.
func servesOverlap(a, b []string) (string, bool) {
	for _, x := range a {
		for _, y := range b {
			switch {
			case x == y || everyOf(x, y):
				return y, true
			case everyOf(y, x):
				return x, true
			}
		}
	}
	return "", false
}

// everyOf reports whether entry, in servesForm, is OWNER/*, every repository of the owner of other.
func everyOf(entry, other string) bool {
	owner, name, _ := githubname.SplitEntry(entry)
	return name == "*" && strings.HasPrefix(other, owner+"/")
}

// sharedRequester is a requester of a that b names too, compared without regard to case as an
// email address is, and true; "" and false where the two name none alike. A group and a person in
// it are not alike here: the file does not say who a group holds.
func sharedRequester(a, b []string) (string, bool) {
	for _, requester := range a {
		if slices.ContainsFunc(b, func(other string) bool { return strings.EqualFold(other, requester) }) {
			return requester, true
		}
	}
	return "", false
}

// check holds a google block to its shape: at least one scope, each a scopes tag's entry
// (ParseScopes), each once.
func (b *GoogleBlock) check(refuse func(field, why string) error) error {
	if b == nil {
		return nil
	}
	if len(b.Scopes) == 0 {
		return refuse("google.scopes", "is required, with at least one scope of the source's scopes tag")
	}
	for j, scope := range b.Scopes {
		field := fmt.Sprintf("google.scopes[%d]", j)
		if got, err := ParseScopes(scope); err != nil || got != scope {
			return refuse(field, fmt.Sprintf("%q is not one scope: %v", scope, cmp.Or(err, ErrScopesEntry)))
		}
		if slices.Contains(b.Scopes[:j], scope) {
			return refuse(field, fmt.Sprintf("names %s twice", scope))
		}
	}
	return nil
}

// check holds a proxy block, a dpop block or one a file of no kinds reads (checkBlock), to what
// the airlock serves, in the order the boot always has: a block names at least one host, since a
// block binds its credential to the hosts it names; then each host in the one grammar a rules host
// is written in (rulehost.Refusal), whose refusal names the host's reason and repeats no text of
// it but the form to write; then proxyrules.Validate's answer for the block as an inline binding
// of the profile's name (binding), which is the Lean model's; and last proxyrules.CheckKind's for
// its inline kind, which refuses an allow row that names a host, since a block's rows bind every
// host it names. The grammar serves a host only where Validate's proxyrules.HostShapeOK accepts
// it, so Validate refuses no host here.
func (b *ProxyBlock) check(name string, refuse func(field, why string) error) error {
	if len(b.Hosts) == 0 {
		return refuse("proxy.hosts", "is required, with at least one host: a proxy block binds its credential to the hosts it names")
	}
	for j, host := range b.Hosts {
		if why := rulehost.Refusal(host); why != "" {
			return refuse(fmt.Sprintf("proxy.hosts[%d]", j), why)
		}
	}
	binding := b.binding(name)
	if err := proxyrules.Validate(proxyrules.Rules{Names: []proxyrules.Binding{binding}}); err != nil {
		// Validate names the binding as the one rules file it read: index 0 of a file of one.
		// The profile is named already, so its words follow the field's.
		return refuse("proxy", strings.TrimPrefix(err.Error(), fmt.Sprintf("names[0] %q: ", name)))
	}
	if err := proxyrules.CheckKind(*binding.Inline); err != nil {
		return refuse("proxy", err.Error())
	}
	return nil
}

// binding is this dpop block as the airlock reads it: an inline binding of the profile's name,
// whose rule is the block's hosts, headers and allow under the one way dpop. The kind it holds is
// the block's own and names no kind of the file.
func (b *ProxyBlock) binding(name string) proxyrules.Binding {
	return proxyrules.Binding{Name: name, Way: proxyrules.WayDPoP, Inline: &proxyrules.Kind{
		Hosts: b.Hosts, Headers: b.Headers, Allow: b.Allow, Ways: []string{proxyrules.WayDPoP},
	}}
}

// readsBlocks reports whether a profiles file whose kinds are kinds reads a proxy block of kind "",
// aws or azure, the form the kinds replaced, as the broker before the kinds read it: as its
// profile's name behind the block's hosts, headers and allow, in the way the block's kind took,
// which is a kind of its own (kindOf, blockKindName) that no proxy tag names (Kinds). Only a file
// that declares no kind does: every deployment's file was one before the kinds, and a broker that
// refused it could not start against it. A file that declares a kind never does, and ParseProfiles
// refuses such a block there, naming kinds. It is transitional: it goes, with each branch that
// reads it, once every deployment's file declares kinds, and a block of those kinds is then
// refused in every file.
func readsBlocks(kinds []proxyrules.Kind) bool {
	return len(kinds) == 0
}

// blockWays is, for each kind a proxy block took before the kinds but dpop, the ways its credential
// went into a call, as the ways of the kind a file that declares no kinds serves such a block
// behind (readsBlocks); a block of any other kind is refused (checkBlock). A block of no kind
// swapped its value into its headers, a stored value as it is and a token the broker mints alike
// (a GitHub App's, Google's, Anthropic's); a block of kind aws signed the call with a stored key
// pair; a block of kind azure exchanged an azure-login secret's federated token at the token
// endpoint. The policy load reads each source's way among them (WayOf), as for any kind.
var blockWays = map[string][]string{
	"":      {proxyrules.WaySwap, proxyrules.WayMint},
	"aws":   {proxyrules.WaySign},
	"azure": {proxyrules.WayExchange},
}

// kindOf is this block, of a kind the kinds replaced, as the kind of name it is served behind in a
// file that declares no kinds (readsBlocks): the block's hosts, headers and allow, and the ways of
// its kind (blockWays).
func (b *ProxyBlock) kindOf(name string) proxyrules.Kind {
	return proxyrules.Kind{Name: name, Hosts: b.Hosts, Headers: b.Headers, Allow: b.Allow, Ways: blockWays[b.Kind]}
}

// blockKindName is the name of the kind of its own that a file of no kinds serves the proxy block
// of the profile of name behind (readsBlocks): one lowercase word, as every kind's name is
// (proxyrules.Validate), and another one for each name a profile may hold, of either form
// (NameToSlug), so no two blocks share a kind. A letter is itself lowercased, but q; an underscore
// is x; and q, x, each digit, a dot and a hyphen are q and one letter after it (qq, qx, qa for 0
// to qj for 9, qk for a dot and ql for a hyphen), so DEEL_API_KEY is deelxapixkey, TOKEN_2 is
// tokenxqc and github.a-b is githubqkaqlb. No uppercase name holds a dot or a hyphen, so no dotted
// name's kind is an uppercase name's. A character no name holds, which only a file DecodeProfiles
// reads may give a name, is left out.
func blockKindName(name string) string {
	var b strings.Builder
	b.Grow(len(name) + 2)
	for _, c := range name {
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		switch {
		case c == 'q' || c == 'x':
			b.WriteByte('q')
			b.WriteRune(c)
		case c >= 'a' && c <= 'z':
			b.WriteRune(c)
		case c == '_':
			b.WriteByte('x')
		case c >= '0' && c <= '9':
			b.WriteByte('q')
			b.WriteRune('a' + c - '0')
		case c == '.':
			b.WriteString("qk")
		case c == '-':
			b.WriteString("ql")
		}
	}
	return b.String()
}

// CheckRequesters reads each profile's requesters against the deployment's registered services
// (ParseRequesters), as the loader reads a requesters tag. ParseProfiles holds a requester to its
// shape alone, since `profiles check` runs where no services setting is; the boot, which holds
// that setting, calls this too, so a profile naming a service the deployment does not register
// refuses the start rather than serving the profile to nobody of that name.
func (p Profiles) CheckRequesters(services []string) error {
	for i, profile := range p.list {
		if profile.Requesters == nil {
			continue
		}
		if _, err := ParseRequesters(strings.Join(profile.Requesters, " "), services); err != nil {
			return refusal(i, profile.Name, "requesters", fmt.Sprintf("is refused: %v", err))
		}
	}
	return nil
}

// Lookup finds the profile a caller asks for by name, or nil. The profile points into p, so
// every Lookup of one name answers the one profile the file was read into.
func (p Profiles) Lookup(name string) *Profile {
	if i, held := p.index[name]; held {
		return &p.list[i]
	}
	return nil
}

// SourceOf is the name of what name is served from, and whether p holds a profile of that name:
// the source of that profile, as the file names it, whether the broker serves or refuses it; and
// name itself, with false, for a name p holds no profile of, which is a stored secret served by
// its own name, a source asked for by its own name, or a name the broker has never heard of. It
// is the one reading of a profile's source: a reread reads the stored secret it names, a refused
// value refuses it, and a withhold of one name of a source withholds each (Set.Withholds).
func (p Profiles) SourceOf(name string) (string, bool) {
	if i, held := p.index[name]; held {
		return p.list[i].Source, true
	}
	return name, false
}

// Of is the names of the profiles of other names made from source, in the file's order, whether
// the broker serves or refuses them, and nil for a source no profile of another name uses: a
// source only a profile of its own name uses, a profile's name, which is never a source, and a
// name p holds nothing of. Such a source is served only through them (Set.ProfilesOf). The answer
// is p's own and is never changed.
func (p Profiles) Of(source string) []string {
	return p.of[source]
}

// Names is each profile's name in the file's order. It exists for `profiles check`, whose report
// walks the names two files hold; a reader of one profile asks Lookup.
func (p Profiles) Names() []string {
	names := make([]string, len(p.list))
	for i, profile := range p.list {
		names[i] = profile.Name
	}
	return names
}

// Kinds is the file's kinds, in the file's order: where a credential of each may go, and how,
// for every secret whose proxy tag names it. A file that declares none has none, the kinds its
// proxy blocks are served behind (readsBlocks) among them, so no proxy tag names one. The answer
// is p's own and is never changed.
func (p Profiles) Kinds() []proxyrules.Kind {
	return p.fileRules.Kinds[:p.declared]
}

// Namespaces is the namespaces the file declares, sorted and each once: the second labels of
// dotted names the deployment holds as its own, whose secrets keep any owner infrastructure code
// gives them, where every other namespace is a person's (namespaceFault). A file that declares
// none, and the zero Profiles, has none. The answer is p's own and is never changed.
func (p Profiles) Namespaces() []string {
	return p.namespaces
}

// FileRules is the airlock's rules as the file alone gives them, before any secret's tags are
// read: the file's kinds, or in a file that declares none the kind each proxy block of kind "",
// aws or azure is served behind (readsBlocks); and one inline binding (way dpop) for each proxy
// block of kind dpop, under its profile's name, in the file's order. It binds no stored secret's
// name, since a name is behind the proxy by its secret's proxy tag or its profile's kind, which
// the policy load reads (Set.ProxyRules). The boot reads it for the hosts the proxy's certificate
// authority signs leaves for. For a file ParseProfiles accepted, proxyrules.Validate accepts it.
// The answer is p's own and is never changed.
func (p Profiles) FileRules() proxyrules.Rules {
	return p.fileRules
}

// proxyRules is FileRules with one binding more for each name of secrets behind the proxy
// (Secret.Proxy), in name order, after the file's inline bindings: its kind, its way and its
// profile's own allow. A name a dpop profile holds is that profile's inline binding alone: the
// profiles' apply serves no secret by it, and a set built before the apply binds it once all the
// same, so the rules hold each name once. The answer shares the file's kinds and allocates only
// where some name is behind the proxy.
func (p Profiles) proxyRules(secrets map[string]Secret) proxyrules.Rules {
	rules := p.fileRules
	var names []string
	for name, secret := range secrets {
		if secret.Proxy == "" {
			continue
		}
		if held := p.Lookup(name); held != nil && held.Proxy != nil {
			continue
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return rules
	}
	slices.Sort(names)
	bindings := make([]proxyrules.Binding, 0, len(rules.Names)+len(names))
	bindings = append(bindings, rules.Names...)
	for _, name := range names {
		secret := secrets[name]
		bindings = append(bindings, proxyrules.Binding{Name: name, Kind: secret.Proxy, Way: secret.Way, Allow: secret.ProxyAllow()})
	}
	rules.Names = bindings
	return rules
}

// LegacyProxy is the proxy block an old file gives the profile of name in a form the kinds
// replaced, of kind "", aws or azure, and nil for any other profile and for a name p holds no
// profile of. ParseProfiles' answer holds one only for a file that declares no kinds, which serves
// it behind a kind of its own (readsBlocks); DecodeProfiles' holds one in any file, so `profiles
// check --against` reads a file in force written before the kinds through it. It is transitional:
// it goes once no profiles file in force before the kinds is left for the broker or `--against`
// to read, which is once every deployment's file in force declares kinds.
func (p Profiles) LegacyProxy(name string) *ProxyBlock {
	if i, held := p.index[name]; held {
		return p.legacyAt(i)
	}
	return nil
}

// Digest is the fingerprint of one profile as the file writes it, "" when p holds none of that
// name. It is the SHA-256, in hex, of the profile's JSON as encoding/json marshals a Profile, in
// the form ParseProfiles answers it, with its own proxy string as the kind it is behind
// (digestOf): two spellings of one profile fingerprint alike, and every field that decides what a
// grant of it may do is in the fingerprint. The served profile's fingerprint (Secret.ProfileDigest)
// is its served one (servedDigest), which is this while the profile is served behind no kind, or
// behind its own proxy string's alone. The broker folds the served one into its policy version, so
// an edit of a profile's entry ends that profile's grants and no others.
func (p Profiles) Digest(name string) string {
	if i, held := p.index[name]; held {
		return p.digests[i]
	}
	return ""
}

// servedAs is what a profile is served as beyond its entry: the kind it is behind, its source's
// proxy tag or else its own proxy string ("" for none), and that kind's allow in its one written
// form (allowForm, "" for a kind with none); whether its source is tagged proxy-narrowed; its
// source's judge seconds (Secret.Judge, 0 for none); and its source's scopes tag where the profile
// has no google block of its own and so mints at that tag's scopes (Secret.Scopes, "" for none or
// for a profile whose google block names its scopes). digestOf reads the judge only for a profile
// behind the proxy, where a proxy block once held it.
type servedAs struct {
	kind      string
	kindAllow string
	narrowed  bool
	judge     uint32
	scopes    string
}

// fileServed is how profile, an entry of p, is served by its file alone: behind the kind its own
// proxy string names, or the kind its proxy block is served behind in a file of no kinds
// (ProfileKind), with that kind's allow, under no proxy-narrowed tag, no judge tag and no scopes
// tag. Its fingerprint is the file's own (Digest).
func (p Profiles) fileServed(profile *Profile) servedAs {
	kind := ProfileKind(profile, "")
	return servedAs{kind: kind, kindAllow: p.kindAllow[kind]}
}

// servedDigest is the fingerprint the profile at index i is served with, as served: digestOf of it
// served so, which is its file's own fingerprint (Digest), computed once, while it is served as its
// file alone serves it (fileServed).
func (p Profiles) servedDigest(i int, served servedAs) string {
	if served == p.fileServed(&p.list[i]) {
		return p.digests[i]
	}
	return digestOf(p.list[i], served)
}

// allowForm is a kind's allow in the one form its fingerprint writes: its rows sorted, as JSON, so
// two orders of one list are one form; "[]" for a present empty list, which allows nothing; and ""
// for no allow, which allows every method and path, so the two never meet.
func allowForm(allow []proxyrules.Allow) string {
	if allow == nil {
		return ""
	}
	rows := slices.Clone(allow)
	slices.SortFunc(rows, func(a, b proxyrules.Allow) int {
		return cmp.Or(strings.Compare(a.Method, b.Method), strings.Compare(a.PathPrefix, b.PathPrefix), strings.Compare(a.Host, b.Host), strings.Compare(a.Operation, b.Operation))
	})
	// Marshal cannot fail for a slice of proxyrules.Allow, a struct of strings.
	encoded, _ := json.Marshal(rows)
	return string(encoded)
}

// kindAllowForm is the allow of rules' kind of name in its one written form (allowForm), read
// once as the file was (kindAllow) where p is the file rules came from, and "" for a kind with
// none or no kind of that name.
func (p Profiles) kindAllowForm(name string) string {
	return p.kindAllow[name]
}

// digestOf is the fingerprint of profile served as served. Its JSON is the Profile's, and then,
// for a profile behind the proxy, how it is: a dpop block, and a block of kind "", aws or azure a
// file of no kinds serves (Profile.block), is marshalled under "proxy" with a "judge" field after
// the block's own fields, the source's judge seconds or null for none, which are the bytes such a
// block wrote while the judge was a field of it, so a minted grant's entry digest
// (config.MintedEntryDigest), and the grant of a name behind such a block that the broker before
// the kinds decided, stays the one it was made under; a profile behind a kind writes that kind's
// name under "proxy", the kind it is served behind and not the file's spelling of it, so a proxy
// string dropped for its source's tag of the same kind moves no digest, then its source's judge
// seconds under "judge" where it has any, as its block held them; then "proxyNarrowed": true where
// the source carries that tag, the profile's own allow under "allow", a present empty list
// included, its kind's allow under "kindAllow" where the kind has one (allowForm), and the
// source's scopes tag under "scopes" where the profile mints at it (servedAs). A profile neither
// behind the proxy, under that tag, with an allow nor minting at its source's scopes writes the
// bytes it wrote before the kinds existed.
//
// Each request records the digest of the profile it was decided under
// (request_secrets.airlock_digest), and a release ends a grant whose profile's digest moved, so a
// change of the kind a profile is behind, of that kind's allow, of its source's proxy-narrowed
// tag, of its allow, of the scopes it mints at, or, for a profile behind the proxy, of its source's
// judge tag, ends the profile's grants. A kind's hosts and headers are in no fingerprint: a kind
// that only gains one ends no grant, and the release ends a grant whose kind lost one by the hosts
// and headers its request recorded. A block's are, with its allow and its kind, which is the way
// its credential goes into a call: each change of the block ends the grants of its name, as it did
// before the kinds. The guidance is in no fingerprint, as it never was: it decides nothing a live
// grant may do.
func digestOf(profile Profile, served servedAs) string {
	type digestProxy struct {
		ProxyBlock
		Judge *uint32 `json:"judge"`
	}
	// Proxy, at the top level, takes the place of the Profile's own: encoding/json writes the
	// shallower field and keeps the field order, so the block is still the last field a profile
	// written before the kinds wrote, and the fields after it are new.
	form := struct {
		Profile
		Proxy     any                 `json:"proxy,omitempty"`
		Judge     *uint32             `json:"judge,omitempty"`
		Narrowed  bool                `json:"proxyNarrowed,omitempty"`
		Allow     *[]proxyrules.Allow `json:"allow,omitempty"`
		KindAllow json.RawMessage     `json:"kindAllow,omitempty"`
		Scopes    string              `json:"scopes,omitempty"`
	}{Profile: profile, Narrowed: served.narrowed, Scopes: served.scopes}
	var judge *uint32
	if served.judge != 0 {
		judge = &served.judge
	}
	switch {
	case profile.Proxy != nil:
		form.Proxy = &digestProxy{ProxyBlock: *profile.Proxy, Judge: judge}
	case profile.block != nil:
		form.Proxy = &digestProxy{ProxyBlock: *profile.block, Judge: judge}
	case served.kind != "":
		form.Proxy, form.Judge = served.kind, judge
		if served.kindAllow != "" {
			form.KindAllow = json.RawMessage(served.kindAllow)
		}
	}
	if profile.Allow != nil {
		form.Allow = &profile.Allow
	}
	// Marshal cannot fail for this form: every field is a string, a bool, a duration, a slice or
	// map of strings, a slice of proxyrules.Allow, a *uint32, JSON allowForm wrote, or a pointer
	// to a struct of those.
	encoded, _ := json.Marshal(form)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// proxyDigest is the fingerprint of a stored secret served by its own name behind the proxy (its
// Secret.ProfileDigest): the SHA-256, in hex, of {"proxy": kind}, with "proxyNarrowed": true
// beside it where the secret carries that tag, "kindAllow" and its kind's allow in its one written
// form (allowForm) where the kind has one, and "scopes" and its scopes tag where it has one (a
// google-service-account secret's, which its minted token carries). Each request records it as it
// records a profile's (request_secrets.airlock_digest), so a change of the secret's proxy tag, its
// proxy-narrowed tag, or of either one off, any change of its kind's allow, a widening most of
// all, or of its scopes tag ends the grants of its name; a kind that only gains a host or a header
// changes none of it. A secret behind no proxy has scopesDigest's.
func proxyDigest(kind string, narrowed bool, kindAllow, scopes string) string {
	form := struct {
		Proxy     string          `json:"proxy"`
		Narrowed  bool            `json:"proxyNarrowed,omitempty"`
		KindAllow json.RawMessage `json:"kindAllow,omitempty"`
		Scopes    string          `json:"scopes,omitempty"`
	}{Proxy: kind, Narrowed: narrowed, Scopes: scopes}
	if kindAllow != "" {
		form.KindAllow = json.RawMessage(kindAllow)
	}
	encoded, _ := json.Marshal(form)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// scopesDigest is the fingerprint of a stored secret served by its own name behind no proxy (its
// Secret.ProfileDigest): the SHA-256, in hex, of {"scopes": scopes}, its scopes tag as ParseScopes
// answers it, which only a google-service-account secret carries and its minted token carries;
// and "" for a secret with no scopes tag, which writes the "" it wrote before the tag was in any
// fingerprint. A request records it (request_secrets.airlock_digest), so a change of the tag,
// one added or taken off among them, ends the grants of the name: a grant decided under one
// scopes tag never mints at another.
func scopesDigest(scopes string) string {
	if scopes == "" {
		return ""
	}
	encoded, _ := json.Marshal(struct {
		Scopes string `json:"scopes"`
	}{Scopes: scopes})
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}
