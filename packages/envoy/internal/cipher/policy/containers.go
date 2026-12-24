package policy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// ContainerKind is one kind of a person's container that the deployment declares
// (BROKER_PERSON_CONTAINERS): the broker writes a container of it, named <Kind>.<the local part of
// the person's email>, for the person signed in on their own machine, with the person as owner
// (api's PUT /v1/operator/containers/{name}). The deployment declares the kinds so that its code
// names no person: who stores what is the person's, and only the shape of each kind is the
// deployment's.
type ContainerKind struct {
	// Kind is the first label of each container of the kind and the airlock kind the container is
	// served behind, its proxy tag: a dotted name's first label must be its proxy tag's kind
	// (ReasonNameKindMismatch), and a kind's name is one lowercase word. A github-app kind is
	// github, since only a dotted App of that first label is served, through its access words.
	Kind string `json:"kind"`
	// Type is the container's type tag, "" for a stored value, TypeGitHubApp or TypeGoogleLogin.
	Type string `json:"type"`
	// Tiers are the tiers a person may store the container at, the first the one a write that
	// names none gets.
	Tiers []string `json:"tiers"`
	// Scopes is a google-login kind's scopes tag as ParseScopes answers it, the scopes each login of
	// the kind is consented for, which the minter holds every token of it to (TagScopes); "" for
	// every other type.
	Scopes string `json:"scopes"`
	// GitHubOwners is a github-app kind's github-owners tag as ParseGitHubOwners answers it; "" for
	// every other type.
	GitHubOwners string `json:"github_owners"`
}

// containerKindFields are a ContainerKind's JSON names, the only ones an entry may hold.
var containerKindFields = []string{"kind", "type", "tiers", "scopes", "github_owners"}

// containerTypes are the types a container kind may name: a stored value and the two types a
// person's own credential takes, an App's key and a Google login. Every other type is a
// deployment's own (a service account bound by setting, an Azure identity, an Anthropic
// federation, a minter's stored tokens), which no person stores.
var containerTypes = []string{"", TypeGitHubApp, TypeGoogleLogin}

// ParseContainerKinds reads BROKER_PERSON_CONTAINERS: a JSON list of objects, each holding exactly
// the fields of ContainerKind, kind, type and tiers required and scopes and github_owners as their
// type needs. It refuses a kind that is no lowercase word or that two entries name, a type outside
// containerTypes, tiers that are empty, repeat one or name anything but TierAgent and TierHuman,
// scopes on any type but google-login or none on one, github_owners on any type but github-app or
// none on one, and either list in a form ParseScopes or ParseGitHubOwners refuses. It answers the
// kinds with their lists as those parsers answer them, so a write puts each tag as the broker
// serves it. "" is no kinds.
func ParseContainerKinds(setting, value string) ([]ContainerKind, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	var entries []json.RawMessage
	if err := json.Unmarshal([]byte(value), &entries); err != nil || strings.TrimSpace(value)[0] != '[' {
		return nil, fmt.Errorf("%s must be a JSON list of objects with the fields %s", setting, strings.Join(containerKindFields, ", "))
	}
	kinds := make([]ContainerKind, 0, len(entries))
	for i, raw := range entries {
		kind, err := parseContainerKind(raw)
		if err != nil {
			return nil, fmt.Errorf("%s entry %d: %w", setting, i+1, err)
		}
		if slices.ContainsFunc(kinds, func(k ContainerKind) bool { return k.Kind == kind.Kind }) {
			return nil, fmt.Errorf("%s entry %d: the kind %s is declared twice", setting, i+1, kind.Kind)
		}
		kinds = append(kinds, kind)
	}
	return kinds, nil
}

// parseContainerKind reads one entry of ParseContainerKinds.
func parseContainerKind(raw json.RawMessage) (ContainerKind, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return ContainerKind{}, fmt.Errorf("must be an object with the fields %s", strings.Join(containerKindFields, ", "))
	}
	for name := range fields {
		if !slices.Contains(containerKindFields, name) {
			return ContainerKind{}, fmt.Errorf("holds the field %q, which is none of %s", name, strings.Join(containerKindFields, ", "))
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var kind ContainerKind
	if err := decoder.Decode(&kind); err != nil {
		return ContainerKind{}, fmt.Errorf("each field must be a JSON string, and tiers a list of them: %w", err)
	}
	if _, named := fields["type"]; !named {
		return ContainerKind{}, fmt.Errorf("names no type: write \"\" for a stored value, or %s or %s", TypeGitHubApp, TypeGoogleLogin)
	}
	if kind.Kind == "" || strings.Trim(kind.Kind, "abcdefghijklmnopqrstuvwxyz") != "" {
		return ContainerKind{}, fmt.Errorf("the kind %q is not one lowercase word, a to z alone, as an airlock kind's name is", kind.Kind)
	}
	if !slices.Contains(containerTypes, kind.Type) {
		return ContainerKind{}, fmt.Errorf("the kind %s names the type %q, and a person's container is a stored value (\"\"), %s or %s", kind.Kind, kind.Type, TypeGitHubApp, TypeGoogleLogin)
	}
	if len(kind.Tiers) == 0 {
		return ContainerKind{}, fmt.Errorf("the kind %s names no tiers", kind.Kind)
	}
	for i, tier := range kind.Tiers {
		if tier != TierAgent && tier != TierHuman {
			return ContainerKind{}, fmt.Errorf("the kind %s names the tier %q, which is neither %s nor %s", kind.Kind, tier, TierAgent, TierHuman)
		}
		if slices.Contains(kind.Tiers[:i], tier) {
			return ContainerKind{}, fmt.Errorf("the kind %s names the tier %s twice", kind.Kind, tier)
		}
	}
	switch {
	case kind.Type == TypeGitHubApp && kind.Kind != accessWordKind:
		return ContainerKind{}, fmt.Errorf("the kind %s is a %s, and only a dotted App whose first label is %s is served, through its access words (ReasonGitHubAppByName): name the kind %s", kind.Kind, TypeGitHubApp, accessWordKind, accessWordKind)
	case kind.Type == TypeGoogleLogin && kind.Scopes == "":
		return ContainerKind{}, fmt.Errorf("the kind %s is a %s and names no scopes, the ones each login of it is consented for", kind.Kind, TypeGoogleLogin)
	case kind.Type != TypeGoogleLogin && kind.Scopes != "":
		return ContainerKind{}, fmt.Errorf("the kind %s names scopes, which only a %s kind holds", kind.Kind, TypeGoogleLogin)
	case kind.Type == TypeGitHubApp && kind.GitHubOwners == "":
		return ContainerKind{}, fmt.Errorf("the kind %s is a %s and names no github_owners", kind.Kind, TypeGitHubApp)
	case kind.Type != TypeGitHubApp && kind.GitHubOwners != "":
		return ContainerKind{}, fmt.Errorf("the kind %s names github_owners, which only a %s kind holds", kind.Kind, TypeGitHubApp)
	}
	var err error
	if kind.Scopes != "" {
		if kind.Scopes, err = ParseScopes(kind.Scopes); err != nil {
			return ContainerKind{}, fmt.Errorf("the kind %s's scopes: %w", kind.Kind, err)
		}
	}
	if kind.GitHubOwners != "" {
		if kind.GitHubOwners, err = ParseGitHubOwners(kind.GitHubOwners); err != nil {
			return ContainerKind{}, fmt.Errorf("the kind %s's github_owners: %w", kind.Kind, err)
		}
	}
	return kind, nil
}

// Tags are the tags a container of k carries, owned by owner at tier: the owner, the tier, k as
// its proxy tag, k's type, scopes and github-owners where k has them, and the requesters tag
// requesters, which a container never names anyone in but holds the kinds' rollback guard
// (WithGuards), since a broker from before the kinds would release a container behind the proxy as
// its value. requesters is the tag the container holds already, "" for a new one, so a guard or a
// list already written there is kept.
func (k ContainerKind) Tags(owner, tier, requesters string) map[string]string {
	rest, project, _ := SplitGuards(requesters)
	tags := map[string]string{
		TagOwner:      owner,
		TagTier:       tier,
		TagProxy:      k.Kind,
		TagRequesters: WithGuards(rest, project, true),
	}
	if k.Type != "" {
		tags[TagType] = k.Type
	}
	if k.Scopes != "" {
		tags[TagScopes] = k.Scopes
	}
	if k.GitHubOwners != "" {
		tags[TagGitHubOwners] = k.GitHubOwners
	}
	return tags
}
