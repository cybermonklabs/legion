// Package scopediff compares what two revisions of a profile reach, and says what got wider. It
// is the one answer to that question: the policy write path reports it to the person confirming a
// change, and `broker profiles check` prints it for two profiles files, and two answers would
// drift apart.
package scopediff

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

// Scope is everything one profile reaches, after every default and limit is applied. It is read
// from the rows through the load's own reader, never from a file's raw JSON, so a missing
// repositories list, an empty one and a removed one each read as what they mean.
type Scope struct {
	// Accounts are the GitHub logins the profile's token is for.
	Accounts []string `json:"accounts"`
	// Repositories are the repositories it is cut to; nil is every repository of the
	// installation, which is wider than any list and is never written as [].
	Repositories []string `json:"repositories"`
	// Permissions maps each permission to the level the profile asks for.
	Permissions map[string]string `json:"permissions"`
	// Allow is the profile's own allow in words; nil is no limit and an empty list is nothing,
	// which are opposites (proxyrules).
	Allow []string `json:"allow"`
	// Released says what a token of this profile is, in words: a token minted for it and decided
	// request by request, one installation's token chosen once at release, or the App's own JSON
	// Web Token. It is the widest thing a profile can change and no other member shows it.
	Released string `json:"released"`
	// Tier is the tier the profile is served at, its own where its row names one and its
	// credential's otherwise. It is read outside Cedar — the default lifetime of a grant of a
	// human-tier name (requests' release) and the mint's HumanTier, which an azure-login and an
	// anthropic-federation value are held to — so the replayed decisions do not cover it.
	Tier string `json:"tier"`
	// Placement says where the credential goes, in words, because most profiles are behind no
	// proxy at all.
	Placement string `json:"placement"`
	// Kind is the proxy kind it is served behind, or nil for a profile behind none.
	Kind *Kind `json:"kind"`

	value     string
	allow     []proxyrules.Allow
	kindAllow []proxyrules.Allow
	hosts     []string
	headers   []string
	ways      []string
}

// Kind is the proxy kind's own limits.
type Kind struct {
	Name    string   `json:"name"`
	Hosts   []string `json:"hosts"`
	Headers []string `json:"headers"`
	Ways    []string `json:"ways"`
	Allow   []string `json:"allow"`
}

// The words a scope is written in. A profile behind no proxy hands its token to the session, and
// many are, so the report says that rather than leaving an empty kind to be read. AnyPath is what
// an allow of nil reaches and NothingAllowed what an empty one reaches: they are opposites, and
// both callers use these words.
const (
	AnyPath         = "any method and path"
	NothingAllowed  = "nothing"
	BehindTheProxy  = "behind the proxy kind "
	HandedToSession = "handed to the session, with no host limiting it"
)

// Of is the effective scope of one profile row under one credential row. A row that cannot be
// read, or whose kind cannot be resolved, answers its error: a scope nobody can read is never
// reported as a scope that reaches nothing.
func Of(row policyrev.ProfileRow, credential policyrev.CredentialRow, kinds policy.Profiles, judge uint32) (*Scope, error) {
	profile, _, err := policy.ProfileServedAs(row, credential.Attributes, kinds, judge)
	if err != nil {
		return nil, fmt.Errorf("profile %s: %w", row.Name, err)
	}
	scope := &Scope{Permissions: map[string]string{}, Placement: HandedToSession, Released: releasedWords(""),
		Tier: cmp.Or(profile.Tier, credential.Attributes.Tier)}
	if profile.GitHub != nil {
		// A stored row is already in the canonical form the file reader leaves, so the decoded
		// block is read as it stands. An empty repositories list cannot reach a row: the file
		// refuses it and says to leave it out (policy's checkRepositories), so nil, and nil
		// alone, means every repository of the installation.
		scope.Accounts = profile.GitHub.Accounts
		scope.Repositories = profile.GitHub.Repositories
		for name, level := range profile.GitHub.Permissions {
			scope.Permissions[name] = level
		}
		// A block with no value is served as installations are (GitHubBlock.Value), so it is
		// compared as that.
		scope.value = cmp.Or(profile.GitHub.Value, ValueInstallations)
		scope.Released = releasedWords(scope.value)
	}
	if scope.Accounts == nil {
		scope.Accounts = []string{}
	}
	scope.allow = profile.Allow
	scope.Allow = rowWords(profile.Allow)
	kind, err := row.Kind(credential.Attributes.Legacy[policy.TagProxy], kinds.Kinds())
	if err != nil {
		return nil, fmt.Errorf("profile %s: %w", row.Name, err)
	}
	if kind != nil {
		scope.Placement = BehindTheProxy + kind.Name
		// HeaderNames reads a kind that names no header as the one header the proxy swaps
		// (proxyrules), so both sides are compared and reported on that footing.
		scope.kindAllow, scope.hosts, scope.headers, scope.ways = kind.Allow, kind.Hosts, kind.HeaderNames(), kind.Ways
		scope.Kind = &Kind{Name: kind.Name, Hosts: kind.Hosts, Headers: kind.HeaderNames(), Ways: kind.Ways, Allow: rowWords(kind.Allow)}
	}
	return scope, nil
}

// handedBare is said of every profile that comes to have no proxy, a new one included: its token
// leaves Cipher, which then holds no request of it to any limit.
const handedBare = "the token is handed to the session, and no host limits it"

// newlySent is said of every profile that comes to have a proxy: from then on Cipher itself carries
// the credential to these hosts, which is a permission of its own and not a limit alone.
func newlySent(after *Scope) string {
	return "Cipher starts to send the credential to " + strings.Join(after.hosts, ", ")
}

// Wider is every way after reaches more than before, one sentence each, so that a person
// approving a change reads what grows without comparing two documents. It is empty where nothing
// grew, a narrower change included.
func Wider(before, after *Scope) []string {
	switch {
	case after == nil:
		return nil
	case before == nil:
		wider := []string{"the profile is new, and everything it reaches is newly reachable"}
		if after.Kind == nil {
			return append(wider, handedBare)
		}
		return append(wider, newlySent(after))
	}
	var wider []string
	for _, account := range after.Accounts {
		if !slices.Contains(before.Accounts, account) {
			wider = append(wider, "the account "+account+" is added")
		}
	}
	if sentence := widerTier(before.Tier, after.Tier); sentence != "" {
		wider = append(wider, sentence)
	}
	if sentence := widerRelease(before.value, after.value); sentence != "" {
		wider = append(wider, sentence)
	}
	switch {
	case before.Repositories != nil && after.Repositories == nil:
		wider = append(wider, "its repositories list is removed: every repository of the installation is reachable")
	case before.Repositories != nil:
		for _, repository := range after.Repositories {
			if !slices.Contains(before.Repositories, repository) {
				wider = append(wider, "the repository "+repository+" is added")
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(after.Permissions)) {
		level := after.Permissions[name]
		was, held := before.Permissions[name]
		switch {
		case !held:
			wider = append(wider, fmt.Sprintf("the permission %s is added at %s", name, level))
		case githubname.LevelRank(level) > githubname.LevelRank(was):
			wider = append(wider, fmt.Sprintf("the permission %s is raised from %s to %s", name, was, level))
		}
	}
	for _, row := range WidenedRows(before.allow, after.allow) {
		wider = append(wider, "its allow reaches "+row)
	}
	if before.Kind != nil && after.Kind == nil {
		wider = append(wider, handedBare)
	}
	// A profile that was behind no kind and is behind one is narrower for the session, which held
	// the token and could send it anywhere, so none of the kind's own limits is read as added. It is
	// wider for Cipher, which sent the credential nowhere and now sends it to the kind's hosts.
	if before.Kind == nil && after.Kind != nil {
		wider = append(wider, newlySent(after))
	}
	if before.Kind != nil && after.Kind != nil {
		for _, row := range WidenedRows(before.kindAllow, after.kindAllow) {
			wider = append(wider, "its proxy kind allows "+row)
		}
		for _, host := range AddedHosts(before.hosts, after.hosts) {
			wider = append(wider, "the host "+host+" is added")
		}
		for _, header := range after.headers {
			if !slices.Contains(before.headers, header) {
				wider = append(wider, "the header "+header+" is added")
			}
		}
		for _, way := range after.ways {
			if !slices.Contains(before.ways, way) {
				wider = append(wider, "the way "+way+" is added")
			}
		}
	}
	return wider
}

// WidenedRows is each row of is that was outside was, in words, and the whole of any method and
// path where is holds no allow at all and was held one.
func WidenedRows(was, is []proxyrules.Allow) []string {
	if is == nil {
		if was == nil {
			return nil
		}
		return []string{AnyPath}
	}
	var rows []string
	for _, row := range proxyrules.Outside(was, is) {
		rows = append(rows, policy.RowWords(row))
	}
	return rows
}

// AddedHosts is each host of is that was bound by none of was.
func AddedHosts(was, is []string) []string {
	var added []string
	for _, host := range is {
		if !proxyrules.HostBound(was, host) {
			added = append(added, host)
		}
	}
	return added
}

func rowWords(rows []proxyrules.Allow) []string {
	if rows == nil {
		return nil
	}
	words := make([]string, 0, len(rows))
	for _, row := range rows {
		words = append(words, policy.RowWords(row))
	}
	return words
}

// The GitHub values a profile releases, and what each one means to the person reading a change.
// An absent value is installations (policy's GitHubBlock), so a profile that names none is
// compared as that and never as nothing.
const (
	ValueInstallations = "installations"
	ValueToken         = "token"
	ValueApp           = "app"

	releasedInstallations = "a token minted for this profile, and Cipher decides each request"
	releasedToken         = "one installation's token, chosen once when the grant is released; Cipher does not decide each request"
	releasedApp           = "the App's own JSON Web Token, which is the whole App's"
)

// releasedWords is what a profile hands out, for the value its block names.
func releasedWords(value string) string {
	switch value {
	case ValueToken:
		return releasedToken
	case ValueApp:
		return releasedApp
	default:
		return releasedInstallations
	}
}

// widerRelease is the sentence for a change of what a profile hands out, and "" where it hands
// out no more than it did. Moving to the App itself is the widest change a profile can have, and
// moving from a token the proxy decides request by request to one chosen once at release takes
// every later request out of Cedar's reach (proxy's bound request: a value slot of a token
// profile selects nothing, and its grant, its scope and the proxy's own rules hold it).
func widerRelease(before, after string) string {
	switch {
	case before == after:
		return ""
	case after == ValueApp:
		return "it hands out the App's own JSON Web Token, which is the whole App's and not a token cut to this profile"
	case before == ValueInstallations && after == ValueToken:
		return "its token is chosen once when the grant is released, so Cipher no longer decides each request"
	default:
		return ""
	}
}

// widerTier is the sentence for a change of the tier a profile is served at, and "" where it is
// served no more loosely. The human tier is a limit held outside Cedar, so losing it is a
// widening the replayed decisions never show.
func widerTier(before, after string) string {
	if before == policy.TierHuman && after != policy.TierHuman {
		return "it moves from the human tier to the agent tier, so the limits the human tier carries outside Cedar no longer hold it: the default lifetime of a grant of it, and the mint's human-tier requirement"
	}
	return ""
}
