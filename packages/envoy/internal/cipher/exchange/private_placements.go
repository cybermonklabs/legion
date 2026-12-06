package exchange

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// placementKey is what a private-placement namespace pattern holds once, in place of a project's
// key in lower case.
const placementKey = "{key}"

// namespaceLabel is a Kubernetes namespace name: a DNS label of at most 63 lower-case letters,
// digits and hyphens, opening and closing with a letter or a digit.
var namespaceLabel = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

// placementSamples are the shortest and the longest project key in lower case, as a pattern's
// {key} stands for them: a key is an upper-case letter and then 1 to 9 upper-case letters or
// digits (contracts.ProjectKeyPattern), so a pattern under which both make a namespace name makes
// one for every key.
var placementSamples = []string{"a0", "a000000000"}

// PrivatePlacements is BROKER_PRIVATE_PLACEMENT_NAMESPACES: the namespace patterns of every
// project's private placement, each holding {key} once, which stands for the project's key in
// lower case (legion-{key} is legion-acme for the project ACME). A Kubernetes account in a
// namespace a pattern gives a project, whose entry names that project, is one of that project's own
// identities (oauth's ownProject), and a BROKER_POD_REGISTRARS pair whose pod account is in such a
// namespace is refused unless its registrar is that project's daemon (config). Its zero value
// names no namespace, which is what a configuration that leaves the setting unset reads as: no
// namespace is a private placement. It is immutable once parsed, so one copied into several
// readers answers each of them the same way.
type PrivatePlacements struct {
	// patterns is each pattern split at {key}: the text before it and the text after it, in the
	// order the setting gives them.
	patterns [][2]string
}

// ParsePrivatePlacements reads setting as BROKER_PRIVATE_PLACEMENT_NAMESPACES spells it:
// namespace patterns separated by white space. An empty or blank setting names no namespace. It
// refuses, naming the pattern: one with no {key} or with two, one that is no namespace name for
// some project key (a character a namespace cannot hold, a hyphen at either end, or more than 63
// characters with the longest key), and one named twice.
func ParsePrivatePlacements(setting string) (PrivatePlacements, error) {
	texts := strings.Fields(setting)
	var placements PrivatePlacements
	for i, text := range texts {
		if n := strings.Count(text, placementKey); n != 1 {
			return PrivatePlacements{}, fmt.Errorf("the pattern %q holds %s %d times, and each pattern holds it once, where the project's key in lower case goes", text, placementKey, n)
		}
		for _, sample := range placementSamples {
			if namespace := strings.Replace(text, placementKey, sample, 1); !namespaceLabel.MatchString(namespace) {
				return PrivatePlacements{}, fmt.Errorf("the pattern %q makes %q of the key %s, which is no namespace name: a namespace is at most 63 lower-case letters, digits and hyphens, opening and closing with a letter or a digit", text, namespace, strings.ToUpper(sample))
			}
		}
		if slices.Contains(texts[:i], text) {
			return PrivatePlacements{}, fmt.Errorf("the pattern %q is named twice, and the list names each pattern once", text)
		}
		before, after, _ := strings.Cut(text, placementKey)
		placements.patterns = append(placements.patterns, [2]string{before, after})
	}
	return placements, nil
}

// Holds reports whether namespace is one of project's private-placement namespaces: a pattern
// with {key} in place of project's key in lower case spells it.
func (p PrivatePlacements) Holds(project, namespace string) bool {
	key := strings.ToLower(project)
	for _, pattern := range p.patterns {
		if pattern[0]+key+pattern[1] == namespace {
			return true
		}
	}
	return false
}

// Projects is every project whose private-placement namespace namespace is, sorted, each once:
// the key in upper case that a pattern's {key} stands for in namespace, where that is a project
// key. A key matches ^[A-Z][A-Z0-9]{1,9}$, which holds no hyphen, so one pattern reads at most one
// key in a namespace. Nil for none.
func (p PrivatePlacements) Projects(namespace string) []string {
	var projects []string
	for _, pattern := range p.patterns {
		rest, opens := strings.CutPrefix(namespace, pattern[0])
		key, closes := strings.CutSuffix(rest, pattern[1])
		if !opens || !closes {
			continue
		}
		project := strings.ToUpper(key)
		if key != strings.ToLower(project) || oauthwire.ValidProjects([]string{project}) != nil || slices.Contains(projects, project) {
			continue
		}
		projects = append(projects, project)
	}
	slices.Sort(projects)
	return projects
}
