// Package githubauthorityevents reads the webhook listener's GitHub authority events for a Go
// module or a tree that cannot import this module's internal/contracts: the Legion daemon and
// Dispatch.
package githubauthorityevents

import (
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// Event is one GitHub authority event, as contracts.GitHubAuthorityEvent describes it: its kind,
// action and delivery, and the repositories, installation or user it names. Grants tells an event
// that gives the App authority from one that ends or changes it. ForAnotherApp tells an
// installation event that came through another App's webhook (its AppID) from one for the
// reader's own App; a reader acts on such an event only for its own App.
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
