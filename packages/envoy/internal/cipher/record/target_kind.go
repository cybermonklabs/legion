// packages/envoy/internal/cipher/record/target_kind.go
// The kinds of a request's target (R12), and the one location each kind beyond GitHub's signs:
// an Azure resource group, a Google project or a Tailscale device, each one resource a target of
// that kind names alone (Resource). GitHub's locations are record.go's (parseGitHubLocation).
package record

import (
	"strings"

	"github.com/sjawhar/envoy/internal/fold"
)

// The kinds of a target (Target.Kind), as R12 names them, which a judge-tier scope declares
// (policy.TagTarget): what a request's signed locations name, and so the one thing a judged grant
// may reach.
const (
	TargetGitHubRepository   = "github-repository"
	TargetAzureResourceGroup = "azure-resource-group"
	TargetGoogleProject      = "google-project"
	TargetTailscaleDevice    = "tailscale-device"
)

// TargetKinds is every kind a target is of, in R12's order: the values a scope may declare.
var TargetKinds = []string{TargetGitHubRepository, TargetAzureResourceGroup, TargetGoogleProject, TargetTailscaleDevice}

// The location every target of a kind beyond GitHub's opens with, as R12 writes it. Each kind's
// target is one location, which names one resource (Resource.Location).
const (
	azureLocationPrefix     = "https://management.azure.com/subscriptions/"
	azureGroupSegment       = "/resourceGroups/"
	googleLocationPrefix    = "https://cloudresourcemanager.googleapis.com/projects/"
	tailscaleLocationPrefix = "https://api.tailscale.com/api/v2/device/"
)

// Resource is the one resource a target of a kind beyond GitHub's names, in the lower-case form
// its location is signed in (parseResource), so one resource is one string and two requests for it
// sign the same location and match the same grant:
//
//   - an Azure resource group: Subscription is its subscription id, a GUID in lowercase hex, and
//     Name the group's name in lowercase, since Azure compares both without regard to case;
//   - a Google project: Name is its project id, which Google holds to lowercase itself;
//   - a Tailscale device: Name is its device id, the numeric id or any other id in lowercase.
//     Tailscale's other id, the nodeId, is of mixed case, and Tailscale compares it as written, so
//     a nodeId has no lower-case form: a lowered one names no device, and matches no call.
//
// The zero Resource is none: a GitHub target, or no target.
type Resource struct {
	// Kind is TargetAzureResourceGroup, TargetGoogleProject or TargetTailscaleDevice.
	Kind string
	// Subscription is an Azure resource group's subscription id, "" for the other kinds.
	Subscription string
	// Name is the group's name, the project id or the device id.
	Name string
}

// Location is r as its target signs it, the inverse of parseResource, and "" for no resource.
func (r Resource) Location() string {
	switch r.Kind {
	case TargetAzureResourceGroup:
		return azureLocationPrefix + r.Subscription + azureGroupSegment + r.Name
	case TargetGoogleProject:
		return googleLocationPrefix + r.Name
	case TargetTailscaleDevice:
		return tailscaleLocationPrefix + r.Name
	}
	return ""
}

// parseResource reads one location of a kind beyond GitHub's, exactly as the form R12 writes it,
// and false for every other string: no other scheme or host, no trailing slash, no deeper path,
// query or fragment, and each name in its lower-case form and of the runes its kind allows, so
// that the approval page, which prints the record's target, prints nothing a person could misread:
//
//   - https://management.azure.com/subscriptions/<subscription>/resourceGroups/<group>: the
//     subscription a GUID in lowercase hex; the group 1 to 90 of a-z, 0-9, '.', '_', '-', '(' and
//     ')', not ending in '.', which is Azure's rule for a group's name but its Unicode letters and
//     its case;
//   - https://cloudresourcemanager.googleapis.com/projects/<project>: the project id, at most 30
//     of a-z, 0-9 and '-', the first a letter and the last no '-', which is Google's rule for a
//     project id, so neither the wildcard "-" nor a project number is one; Google's least length,
//     6, is not held here, since a shorter id names no project and matches no call;
//   - https://api.tailscale.com/api/v2/device/<device>: the device id, 1 to 64 of a-z, 0-9 and
//     '-', the first a letter or a digit.
func parseResource(location string) (Resource, bool) {
	if rest, ok := strings.CutPrefix(location, azureLocationPrefix); ok {
		subscription, group, ok := strings.Cut(rest, azureGroupSegment)
		if !ok || !validSubscription(subscription) || !validResourceGroup(group) {
			return Resource{}, false
		}
		return Resource{Kind: TargetAzureResourceGroup, Subscription: subscription, Name: group}, true
	}
	if project, ok := strings.CutPrefix(location, googleLocationPrefix); ok {
		if !validProject(project) {
			return Resource{}, false
		}
		return Resource{Kind: TargetGoogleProject, Name: project}, true
	}
	if device, ok := strings.CutPrefix(location, tailscaleLocationPrefix); ok {
		if !validDevice(device) {
			return Resource{}, false
		}
		return Resource{Kind: TargetTailscaleDevice, Name: device}, true
	}
	return Resource{}, false
}

// canonicalLocation is a location of a kind beyond GitHub's as a person may type it, in the form
// parseResource reads: an Azure group's location, matched without regard to case as Azure matches
// it, with its subscription and group lowered and its fixed words as R12 writes them; a Google
// project's lowered whole, since a project id is lowercase; and any other string as it is, a
// Tailscale device's among them, whose nodeId lowering would change. parseResource then holds it
// to its kind's rule.
func canonicalLocation(typed string) string {
	lowered := fold.ASCII(typed)
	switch {
	case strings.HasPrefix(lowered, fold.ASCII(azureLocationPrefix)):
		subscription, group, ok := strings.Cut(lowered[len(azureLocationPrefix):], fold.ASCII(azureGroupSegment))
		if !ok {
			return typed
		}
		return azureLocationPrefix + subscription + azureGroupSegment + group
	case strings.HasPrefix(lowered, googleLocationPrefix):
		return lowered
	case strings.HasPrefix(lowered, tailscaleLocationPrefix):
		return tailscaleLocationPrefix + typed[len(tailscaleLocationPrefix):]
	}
	return typed
}

// validSubscription is whether s is a GUID in lowercase hex, the form of an Azure subscription id.
func validSubscription(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := range len(s) {
		switch {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if s[i] != '-' {
				return false
			}
		case !lowerHex(s[i]):
			return false
		}
	}
	return true
}

// validResourceGroup is whether s is an Azure resource group's name in parseResource's form.
func validResourceGroup(s string) bool {
	if s == "" || len(s) > 90 || s[len(s)-1] == '.' {
		return false
	}
	for i := range len(s) {
		if c := s[i]; !lowerAlnum(c) && !strings.ContainsRune("._-()", rune(c)) {
			return false
		}
	}
	return true
}

// validProject is whether s is a Google project id in parseResource's form.
func validProject(s string) bool {
	if s == "" || len(s) > 30 || s[0] < 'a' || s[0] > 'z' || s[len(s)-1] == '-' {
		return false
	}
	for i := range len(s) {
		if c := s[i]; !lowerAlnum(c) && c != '-' {
			return false
		}
	}
	return true
}

// validDevice is whether s is a Tailscale device id in parseResource's form.
func validDevice(s string) bool {
	if s == "" || len(s) > 64 || !lowerAlnum(s[0]) {
		return false
	}
	for i := range len(s) {
		if c := s[i]; !lowerAlnum(c) && c != '-' {
			return false
		}
	}
	return true
}

func lowerAlnum(c byte) bool { return 'a' <= c && c <= 'z' || '0' <= c && c <= '9' }

func lowerHex(c byte) bool { return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' }
