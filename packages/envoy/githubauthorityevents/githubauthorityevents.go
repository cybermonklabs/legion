// Package githubauthorityevents reads the webhook listener's GitHub authority events for a Go
// module or a tree that cannot import this module's internal/contracts: the Legion daemon and
// Dispatch.
package githubauthorityevents

import (
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

// Event is one GitHub authority event, as contracts.GitHubAuthorityEvent describes it: its kind,
// action and delivery, and the repositories, installation or user it names. Grants tells an event
// that gives the App authority from one that ends or changes it.
type Event = contracts.GitHubAuthorityEvent

// The kinds of GitHub delivery that an authority event comes from.
const (
	KindRepository               = contracts.GitHubAuthorityKindRepository
	KindInstallation             = contracts.GitHubAuthorityKindInstallation
	KindInstallationRepositories = contracts.GitHubAuthorityKindInstallationRepositories
	KindAuthorization            = contracts.GitHubAuthorityKindAuthorization
)

// IsKind reports whether kind is one of the kinds above.
func IsKind(kind string) bool { return contracts.IsGitHubAuthorityKind(kind) }

// Decode reads envelope as a GitHub authority event. It answers false and no error for an
// envelope that is no authority event, and an error for an authority event whose payload it
// cannot read.
func Decode(envelope listenerwire.Envelope) (Event, bool, error) {
	return contracts.DecodeGitHubAuthorityEvent(envelope)
}
