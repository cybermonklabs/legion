// Package readprofiles parses the CodeGraph scheduler's GitHub read profiles: for each GitHub
// owner, the broker profile, held behind the airlock proxy, through which the scheduler reads that
// owner's repositories. It also holds the form of a source repository the profiles cover. Dispatch's
// startup and the deployment component hold the setting and the sources to these rules.
package readprofiles

import (
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
)

// Setting is the scheduler setting that holds the profiles.
const Setting = "DISPATCH_CODEGRAPH_GITHUB_READ_BROKER_PROFILES"

// Parse reads value, comma-separated owner=PROFILE entries, into a map from owner to profile.
// Each owner is a GitHub login in lower case and is named once. The scheduler asks for each grant
// with no target, which the broker refuses for a token profile of more than one account, so each
// owner needs a profile of its own account; the broker, not Parse, holds that rule. Parse checks
// only the form of each profile name: the caller holds the names to its own broker rules. An empty
// value is an empty map.
func Parse(value string) (map[string]string, error) {
	profiles := map[string]string{}
	if strings.TrimSpace(value) == "" {
		return profiles, nil
	}
	for entry := range strings.SplitSeq(value, ",") {
		owner, profile, found := strings.Cut(strings.TrimSpace(entry), "=")
		owner, profile = strings.TrimSpace(owner), strings.TrimSpace(profile)
		switch {
		case !found || owner == "" || profile == "":
			return nil, errors.New("each entry must be owner=PROFILE, with a GitHub owner and a broker profile")
		case owner != strings.ToLower(owner) || !githubname.ValidLogin(owner):
			return nil, fmt.Errorf("owner %q must be a GitHub login in lower case", owner)
		}
		if _, named := profiles[owner]; named {
			return nil, fmt.Errorf("owner %q is named more than once", owner)
		}
		profiles[owner] = profile
	}
	return profiles, nil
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
