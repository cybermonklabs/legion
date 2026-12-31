// Package readprofiles parses the CodeGraph scheduler's GitHub read profiles: for each GitHub
// owner, the broker profile, held behind the airlock proxy, through which the scheduler reads that
// owner's repositories. It also holds the form of a source repository the profiles cover, the
// scheduler's two mode settings, and the settings each mode requires and refuses. Dispatch's
// startup and the deployment component hold the settings and the sources to these rules.
package readprofiles

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
)

// Setting is the scheduler setting that holds the profiles.
const Setting = "DISPATCH_CODEGRAPH_GITHUB_READ_BROKER_PROFILES"

// The scheduler's mode settings, each 1 or unset (Mode).
const (
	DiscoveryOnlySetting = "DISPATCH_CODEGRAPH_DISCOVERY_ONLY"
	TestOnlySetting      = "DISPATCH_CODEGRAPH_TEST_ONLY"
)

// ManagerKubeconfigSetting is the scheduler setting that names a kubeconfig for the build manager.
const ManagerKubeconfigSetting = "DISPATCH_CODEGRAPH_MANAGER_KUBECONFIG_FILE"

// Mode reads value, the value of the mode setting named setting: unset is false, 1 is true, and
// any other value is refused. Spaces around the value do not count.
func Mode(setting, value string) (bool, error) {
	switch strings.TrimSpace(value) {
	case "":
		return false, nil
	case "1":
		return true, nil
	}
	return false, fmt.Errorf("%s must be 1 or unset", setting)
}

// DiscoveryOnlyRefused is the settings that discovery-only mode refuses: there the scheduler
// reads no GitHub and schedules no builder Job, so each setting of either, and test-only mode, must
// be unset.
func DiscoveryOnlyRefused() []string {
	return []string{
		ManagerKubeconfigSetting, "DISPATCH_CODEGRAPH_MANAGER_CONTEXT", "DISPATCH_CODEGRAPH_NAMESPACE",
		"DISPATCH_CODEGRAPH_BUILDER_IMAGE", "DISPATCH_CODEGRAPH_BUILDER_SERVICE_ACCOUNT", "DISPATCH_CODEGRAPH_DISK_PROFILES",
		"DISPATCH_CODEGRAPH_BUILDER_GOOGLE_ACCOUNT", "DISPATCH_CODEGRAPH_QUEUE", "DISPATCH_CODEGRAPH_SPOT_CLASS",
		"DISPATCH_CODEGRAPH_ON_DEMAND_CLASS", "DISPATCH_CODEGRAPH_BUCKETS", "DISPATCH_CODEGRAPH_TEST_BUCKETS", TestOnlySetting,
		"DISPATCH_CODEGRAPH_BROKER_URL", "DISPATCH_CODEGRAPH_BROKER_PROFILE", "DISPATCH_CODEGRAPH_BROKER_EGRESS_LABEL",
		"DISPATCH_CODEGRAPH_PROBE_WORKERS", "DISPATCH_CODEGRAPH_PRIVATE_SOURCES", "DISPATCH_CODEGRAPH_SOURCE_BUNDLE_BUCKET",
		"DISPATCH_CODEGRAPH_SOURCE_BUNDLE_FALLBACK", Setting, "DISPATCH_CODEGRAPH_GITHUB_READ_BROKER_SERVICE",
	}
}

// Required is the settings the scheduler needs, each set to more than spaces: in discovery-only
// mode the build manager's project, location and cluster; otherwise the builder Jobs' settings and
// the build manager, named by a context of kubeconfig, the value of ManagerKubeconfigSetting, when
// that is set, and by its project, location and cluster when it is not.
func Required(discoveryOnly bool, kubeconfig string) []string {
	manager := []string{"DISPATCH_CODEGRAPH_MANAGER_PROJECT", "DISPATCH_CODEGRAPH_MANAGER_LOCATION", "DISPATCH_CODEGRAPH_MANAGER_CLUSTER"}
	if discoveryOnly {
		return manager
	}
	if strings.TrimSpace(kubeconfig) != "" {
		manager = []string{"DISPATCH_CODEGRAPH_MANAGER_CONTEXT"}
	}
	return append([]string{
		"DISPATCH_CODEGRAPH_NAMESPACE", "DISPATCH_CODEGRAPH_BUILDER_IMAGE", "DISPATCH_CODEGRAPH_BUILDER_SERVICE_ACCOUNT",
		"DISPATCH_CODEGRAPH_BUILDER_GOOGLE_ACCOUNT", "DISPATCH_CODEGRAPH_QUEUE", "DISPATCH_CODEGRAPH_SPOT_CLASS",
		"DISPATCH_CODEGRAPH_ON_DEMAND_CLASS", "DISPATCH_CODEGRAPH_BROKER_URL", "DISPATCH_CODEGRAPH_BROKER_PROFILE",
		"DISPATCH_CODEGRAPH_BUCKETS", "DISPATCH_CODEGRAPH_TEST_BUCKETS", "DISPATCH_CODEGRAPH_DISK_PROFILES",
		"DISPATCH_CODEGRAPH_PROBE_WORKERS",
	}, manager...)
}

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
