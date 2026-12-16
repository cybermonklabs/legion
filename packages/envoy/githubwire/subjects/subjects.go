// Package subjects names the NATS streams and subjects of GitHub's delivery log and change feed, so
// the listener's ingest, the topology, the grants and the github module's readers agree on one
// spelling. A delivery's message id is keyed by the listener's signing key, so it lives with the
// signer, not here.
package subjects

import "github.com/sjawhar/envoy/internal/contracts"

const (
	DeliveriesStream = "GITHUB_DELIVERIES"
	DeliverySubjects = "github.delivery.>"
	BodiesBucket     = "github_delivery_bodies"
	ChangesStream    = "GITHUB_CHANGES"
	ChangeSubjects   = "github.change.>"
	ProjectorDurable = "github-facts-projector"
	EnvelopesDurable = "envoy-github-envelopes"
)

// Segment makes a value one subject token as the listener's other GitHub subjects do; "_" stands
// for an empty value, such as the repository of a delivery that names none.
func Segment(s string) string {
	if s == "" {
		return "_"
	}
	return contracts.SanitizeSubjectSegment(s)
}

// Delivery is the subject of a delivery of event on owner/repo: github.delivery.<owner>.<repo>.<event>.
func Delivery(owner, repo, event string) string {
	return "github.delivery." + Segment(owner) + "." + Segment(repo) + "." + Segment(event)
}

// Change is the subject of a change of kind on owner/repo: github.change.<kind>.<owner>.<repo>.
func Change(kind, owner, repo string) string {
	return "github.change." + Segment(kind) + "." + Segment(owner) + "." + Segment(repo)
}
