package ghconfig

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/yamlerr"
)

// AirlockKey is the key of hosts.yml's github.com entry that names the broker grant a role's
// `legion gh` sends its REST calls through. gh ignores a key it does not know, and every worker
// image reads hosts.yml without strictness, so an old image reads the file as it always did. The
// marker is in hosts.yml rather than an item of its own because a pod's projected items are fixed
// for the pod's life, while a key of an existing item reaches every running pod at the next
// refresh.
const AirlockKey = "legion_airlock"

// Airlock is the marker: the broker profile the role's keeper asks a grant of for this owner,
// and the targets it narrows that grant to, each an owner or an owner/repository, lowercased and
// sorted.
type Airlock struct {
	Profile string   `yaml:"profile"`
	Targets []string `yaml:"targets"`
}

// airlockProfile is a profile name agent-secrets takes as its first argument and a shell takes
// as a variable's name, so the keeper never hands it an option or a word a shell splits.
var airlockProfile = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// airlockTarget is an owner or an owner/repository as GitHub spells them, lowercased.
var airlockTarget = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*(/[a-z0-9._-]+)?$`)

// airlockHostsFile is hosts.yml with the marker beside the fields host reads.
type airlockHostsFile struct {
	GitHub struct {
		OAuthToken  string          `yaml:"oauth_token"`
		User        string          `yaml:"user"`
		GitProtocol string          `yaml:"git_protocol"`
		Users       map[string]user `yaml:"users,omitempty"`
		Airlock     *Airlock        `yaml:"legion_airlock,omitempty"`
	} `yaml:"github.com"`
}

// RenderAirlock is rendered with a's marker under hosts.yml's github.com entry, its targets
// lowercased, sorted and each once. The token and every other field stay as they are.
func RenderAirlock(rendered Rendered, a Airlock) Rendered {
	var hosts airlockHostsFile
	if err := yaml.Unmarshal([]byte(rendered.Hosts), &hosts); err != nil {
		// Rendered.Hosts is Hosts' own output, which always parses; a failure is a bug.
		panic(fmt.Sprintf("read the rendered %s: %v", HostsFile, err))
	}
	targets := make([]string, len(a.Targets))
	for i, target := range a.Targets {
		targets[i] = strings.ToLower(target)
	}
	slices.Sort(targets)
	hosts.GitHub.Airlock = &Airlock{Profile: a.Profile, Targets: slices.Compact(targets)}
	var buf bytes.Buffer
	encoder := yaml.NewEncoder(&buf)
	encoder.SetIndent(4)
	if err := encoder.Encode(hosts); err != nil {
		panic(fmt.Sprintf("render %s: %v", HostsFile, err))
	}
	rendered.Hosts = buf.String()
	return rendered
}

// AirlockOf reads the marker of a hosts.yml, and false where it carries none. A marker whose
// profile is no profile name, or that names no target or a target of no owner's shape, is an
// error, since the keeper would hand it to agent-secrets.
func AirlockOf(hosts []byte) (Airlock, bool, error) {
	var file airlockHostsFile
	if err := yaml.Unmarshal(hosts, &file); err != nil {
		return Airlock{}, false, fmt.Errorf("parse %s: %s", HostsFile, yamlerr.Reason(err))
	}
	marker := file.GitHub.Airlock
	if marker == nil {
		return Airlock{}, false, nil
	}
	if !airlockProfile.MatchString(marker.Profile) {
		return Airlock{}, false, fmt.Errorf("%s's %s names the profile %q, which is no profile name", HostsFile, AirlockKey, marker.Profile)
	}
	if len(marker.Targets) == 0 {
		return Airlock{}, false, fmt.Errorf("%s's %s names no target", HostsFile, AirlockKey)
	}
	for _, target := range marker.Targets {
		if !airlockTarget.MatchString(target) {
			return Airlock{}, false, fmt.Errorf("%s's %s names the target %q, which is no owner or owner/repository", HostsFile, AirlockKey, target)
		}
	}
	return *marker, true, nil
}
