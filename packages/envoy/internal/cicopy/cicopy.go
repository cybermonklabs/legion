// Package cicopy reads a reference to a CI event and finds the event behind it. The log holds the reference on the
// repository's CI topic, and the store cievidence.CopiesStream the event, at the number that the reference names.
package cicopy

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/roleframe"
)

// Reference is a reference that ReferenceIn has found good.
type Reference struct {
	contracts.GitHubCIReceipt
	EventID string
	// Subject is the topic under the name that the reference itself gives the repository. The event lies under that name.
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
	var envelope contracts.Envelope
	present := renames.CanonicalTopic(subject)
	if contracts.GitHubCICopyReferenceStreamSubject(present) == "" || json.Unmarshal(data, &envelope) != nil || envelope.Source != "envoy" {
		return Reference{}, None
	}
	if envelope.Topic != subject {
		return Reference{}, Broken
	}
	for _, name := range [...]string{subject, present} {
		envelope.Topic = name
		if receipt, is := contracts.DecodeGitHubCICopyReference(name, envelope); is {
			return Reference{GitHubCIReceipt: receipt, EventID: envelope.EventID, Subject: name, Present: present}, Good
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
	var event contracts.Envelope
	lane := contracts.GitHubCICopyReferenceStreamSubject(r.Subject)
	if lane == "" || stored.Subject != lane || stored.Seq != r.RawSequence || stored.StoredAt.After(storedAt) ||
		json.Unmarshal(stored.Data, &event) != nil || event.Source != "github" || event.Topic != lane ||
		event.SourceEventID != r.DeliveryGUID || event.DedupeKey != contracts.GithubCICopyDedupeKey(r.DeliveryGUID) {
		return contracts.Envelope{}, false
	}
	repository, named, err := Repository([]byte(event.Payload))
	if err != nil || !named || !strings.EqualFold(repository, r.Repository.FullName) {
		return contracts.Envelope{}, false
	}
	return event, true
}

// Repository is the repository that the payload of a CI event names, as owner/name. The payload is the body that GitHub
// signed, or the marker that stands for a body that was too large.
func Repository(payload []byte) (string, bool, error) {
	repository, found, err := roleframe.JSONField(payload, "repository")
	if err != nil || !found {
		return "", false, err
	}
	var markerRepo string
	if err := json.Unmarshal(repository, &markerRepo); err == nil && markerRepo != "" {
		_, marker, err := roleframe.JSONString(payload, "body_omitted")
		return markerRepo, marker, err
	}
	fullName, found, err := roleframe.JSONString(repository, "full_name")
	if err != nil || found {
		return fullName, found, err
	}
	holder, found, err := roleframe.JSONField(repository, "owner")
	if err != nil || !found {
		return "", false, err
	}
	owner, found, err := roleframe.JSONString(holder, "login")
	if err != nil || !found {
		return "", false, err
	}
	name, found, err := roleframe.JSONString(repository, "name")
	if err != nil || !found {
		return "", false, err
	}
	return owner + "/" + name, true, nil
}
