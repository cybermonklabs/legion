// packages/envoy/internal/cipher/record/service_patterns.go
// Service-name patterns that stand for one service of each Dispatch project: the form of
// BROKER_SESSION_PRESERVE_SERVICES, read once at load (internal/cipher/config) and matched against
// a session's services at each release (internal/cipher/requests).
package record

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// ServicePatternKey is what a service-name pattern holds once, in place of a project's key in
// lower case.
const ServicePatternKey = "{key}"

// servicePatternSamples are the shortest and the longest project key in lower case, as a
// pattern's {key} stands for them: a key is an upper-case letter and then 1 to 9 upper-case
// letters or digits (contracts.ProjectKeyPattern), so a pattern under which both make a service
// name (ValidService) makes one for every key.
var servicePatternSamples = []string{"a0", "a000000000"}

// ServicePatterns is a list of service-name patterns, each holding {key} once, which stands for a
// Dispatch project's key in lower case (legion-{key}-session-preserve is
// legion-acme-session-preserve for the project ACME): BROKER_SESSION_PRESERVE_SERVICES. Its zero
// value names no service, which is what a configuration that leaves the setting unset reads as. It
// is immutable once parsed, so one copied into several readers answers each of them the same way.
type ServicePatterns struct {
	// patterns is each pattern split at {key}: the text before it and the text after it, in the
	// order the setting gives them.
	patterns [][2]string
}

// ParseServicePatterns reads setting as service-name patterns separated by white space. An empty
// or blank setting names no service. It refuses, naming the pattern, one with no {key} or with
// two, and one that makes no service name of some project key (ValidService: a character a
// service name cannot hold, or more than 64 characters with the longest key).
func ParseServicePatterns(setting string) (ServicePatterns, error) {
	var parsed ServicePatterns
	for _, text := range strings.Fields(setting) {
		if n := strings.Count(text, ServicePatternKey); n != 1 {
			return ServicePatterns{}, fmt.Errorf("the pattern %q holds %s %d times, and each pattern holds it once, where the project's key in lower case goes", text, ServicePatternKey, n)
		}
		for _, sample := range servicePatternSamples {
			if service := strings.Replace(text, ServicePatternKey, sample, 1); !ValidService(service) {
				return ServicePatterns{}, fmt.Errorf("the pattern %q makes %q of the key %s, which is no service name: a service name is 1 to 64 lower-case letters, digits and hyphens", text, service, strings.ToUpper(sample))
			}
		}
		before, after, _ := strings.Cut(text, ServicePatternKey)
		parsed.patterns = append(parsed.patterns, [2]string{before, after})
	}
	return parsed, nil
}

// Empty reports whether the patterns name no service at all: the setting was unset or blank.
func (p ServicePatterns) Empty() bool { return len(p.patterns) == 0 }

// Match reports whether service is one the patterns name (matched: a pattern's text before and
// after {key} holds it, whatever stands between), and the one project it is that project's service
// for: the key in upper case that {key} stands for in service. The project is "" for a service
// one pattern matches with no project key in {key}'s place (empty, not lower case, or no key
// contracts.ProjectKeyPattern admits), and for one two patterns read as two projects' services: a
// matched service names one project or none, never a guess between two.
func (p ServicePatterns) Match(service string) (project string, matched bool) {
	for _, pattern := range p.patterns {
		rest, opens := strings.CutPrefix(service, pattern[0])
		key, closes := strings.CutSuffix(rest, pattern[1])
		if !opens || !closes {
			continue
		}
		matched = true
		read := strings.ToUpper(key)
		if key != strings.ToLower(read) || oauthwire.ValidProjects([]string{read}) != nil {
			return "", true
		}
		if project != "" && project != read {
			return "", true
		}
		project = read
	}
	return project, matched
}
