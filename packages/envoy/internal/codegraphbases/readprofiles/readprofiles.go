// Package readprofiles parses the CodeGraph scheduler's GitHub read profiles: for each GitHub
// owner, the broker profile, held behind the airlock proxy, through which the scheduler reads that
// owner's repositories. It also holds the form of a source repository the profiles cover. Dispatch's
// startup and the deployment component hold the setting and the sources to these rules.
package readprofiles

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
)

// Setting is the scheduler setting that holds the profiles.
const Setting = "DISPATCH_CODEGRAPH_GITHUB_READ_BROKER_PROFILES"

// Entry is one owner=PROFILE entry of the setting and its position in the setting, from 1.
type Entry struct {
	Position       int
	Owner, Profile string
}

// Parse reads value, comma-separated owner=PROFILE entries, into its entries in order. Each owner
// is a GitHub login in lower case and is named once. The scheduler asks for each grant with no
// target, which the broker refuses for a token profile of more than one account, so each owner
// needs a profile of its own account: Parse refuses a profile named for two owners, and the broker
// holds each profile to one account. Parse checks only the form of each profile name: the caller
// holds the names to its own broker rules, and names an entry by its position, as Parse does, for a
// value pasted into the setting may be a credential. An empty value has no entries.
func Parse(value string) ([]Entry, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	var entries []Entry
	owners, profiles := map[string]int{}, map[string]int{}
	for text := range strings.SplitSeq(value, ",") {
		n := len(entries) + 1
		owner, profile, found := strings.Cut(strings.TrimSpace(text), "=")
		owner, profile = strings.TrimSpace(owner), strings.TrimSpace(profile)
		switch {
		case !found || owner == "" || profile == "":
			return nil, fmt.Errorf("entry %d must be owner=PROFILE, with a GitHub owner and a broker profile (not echoed)", n)
		case owner != strings.ToLower(owner) || !githubname.ValidLogin(owner):
			return nil, fmt.Errorf("the owner of entry %d must be a GitHub login in lower case (not echoed)", n)
		}
		if first, named := owners[owner]; named {
			return nil, fmt.Errorf("entry %d names the owner of entry %d again: each owner is named once (not echoed)", n, first)
		}
		if first, named := profiles[profile]; named {
			return nil, fmt.Errorf("entries %d and %d name the same profile: each owner needs a profile of its own account, as the broker refuses a grant with no target for a profile of more than one account (not echoed)", first, n)
		}
		owners[owner], profiles[profile] = n, n
		entries = append(entries, Entry{Position: n, Owner: owner, Profile: profile})
	}
	return entries, nil
}

// Owner is the owner of repo, a github.com/owner/name, in lower case as Parse holds owners, or ""
// when repo names no owner.
func Owner(repo string) string {
	path, ok := strings.CutPrefix(repo, "github.com/")
	owner, name, found := strings.Cut(path, "/")
	if !ok || !found || owner == "" || name == "" {
		return ""
	}
	return strings.ToLower(owner)
}

// ValidSource reports whether repo is a source repository in the form the scheduler reads:
// github.com/owner/name in lower case, with a GitHub login, one GitHub repository name and no .git
// suffix.
func ValidSource(repo string) bool {
	path, ok := strings.CutPrefix(repo, "github.com/")
	owner, name, _ := strings.Cut(path, "/")
	return ok && repo == strings.ToLower(repo) && githubname.ValidLogin(owner) && githubname.ValidRepositoryName(name) && !strings.HasSuffix(name, ".git")
}
