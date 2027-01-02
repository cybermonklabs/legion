// Package cicopy reads CI references for the read service and the listener's session relay. The read service also uses
// Reference.Event to check the referenced event; the relay checks that event itself. The log holds each reference on
// the repository's CI topic, and cievidence.CopiesStream holds the event at the number that the reference names.
package cicopy

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ghrename"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleframe"
)

// Reference is a reference that ReferenceIn has found good.
type Reference struct {
	contracts.GitHubCIReceipt
	// Envelope is the message itself, with Subject as its topic.
	Envelope contracts.Envelope
	// Subject is the topic under the name that the reference itself gives the repository. The event and its receipt lie
	// under that name.
	Subject string
	// Present is the topic under the repository's present name, by which the rights go.
	Present string
}

// Finding is what ReferenceIn has found in a message.
type Finding uint8

const (
	// None is a message that is no reference: no topic of CI events, or no text of the listener's own.
	None Finding = iota
	// Good is a reference whose event Reference.Event can tell.
	Good
	// FormerUnknown is a reference on the topic of another repository than its own, which is no former name in the settings.
	FormerUnknown
	// Broken is a reference that contradicts itself or its topic.
	Broken
)

// ReferenceIn reads the message with the text data that the log holds on subject. A repository with a new name has
// references of two kinds on its former topic: those from before, which give the former name, and copies of later ones,
// which give the present name. So the name in the log is tried first, and then the present one.
func ReferenceIn(renames ghrename.Renames, subject string, data []byte) (Reference, Finding) {
	present := renames.CanonicalTopic(subject)
	if contracts.GitHubCICopyReferenceStreamSubject(present) == "" {
		return Reference{}, None
	}
	envelope, err := roleframe.DecodeEnvelope(data)
	if err != nil || envelope.Source != "envoy" {
		return Reference{}, None
	}
	if envelope.Topic != subject {
		return Reference{}, Broken
	}
	for _, name := range [...]string{subject, present} {
		envelope.Topic = name
		if receipt, is := contracts.DecodeGitHubCICopyReference(name, envelope); is {
			return Reference{GitHubCIReceipt: receipt, Envelope: envelope, Subject: name, Present: present}, Good
		}
	}
	var receipt contracts.GitHubCIReceipt
	if json.Unmarshal([]byte(envelope.Payload), &receipt) != nil {
		return Reference{}, Broken
	}
	owner, name, _ := strings.Cut(receipt.Repository.FullName, "/")
	envelope.Topic = contracts.GithubSubject(owner, name, strings.SplitN(present, ".", 5)[4])
	if _, is := contracts.DecodeGitHubCICopyReference(envelope.Topic, envelope); is {
		return Reference{}, FormerUnknown
	}
	return Reference{}, Broken
}

// Event is the event that r names, and false where stored, which the store of the events holds at that number, is
// another one: a store that was made anew gives its numbers a second time. storedAt is when the log took the reference,
// which is never before its event.
func (r Reference) Event(storedAt time.Time, stored bus.StreamValue) (contracts.Envelope, bool) {
	lane := contracts.GitHubCICopyReferenceStreamSubject(r.Subject)
	if lane == "" || stored.Subject != lane || stored.Seq != r.RawSequence || stored.StoredAt.After(storedAt) {
		return contracts.Envelope{}, false
	}
	event, err := roleframe.DecodeEnvelope(stored.Data)
	if err != nil || event.Source != "github" || event.Topic != lane ||
		event.SourceEventID != r.DeliveryGUID || event.DedupeKey != contracts.GithubCICopyDedupeKey(r.DeliveryGUID) {
		return contracts.Envelope{}, false
	}
	repository, named, err := copyrules.CIRepository([]byte(event.Payload))
	if err != nil || !named || !strings.EqualFold(repository, r.Repository.FullName) {
		return contracts.Envelope{}, false
	}
	return event, true
}
