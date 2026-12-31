// Package cicopy finds the event behind a reference to a CI event. The log holds the reference on the repository's CI
// topic, and the store cievidence.CopiesStream the event, at the number that the reference names.
package cicopy

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleframe"
)

// Event is the event that reference names, and false where stored, which the store of the events holds at that number,
// is another one: a store that was made anew gives its numbers a second time. subject is that of the reference under the
// repository's present name, and storedAt when the log took the reference, which is never before its event.
func Event(reference contracts.GitHubCIReceipt, subject string, storedAt time.Time, stored bus.StreamValue) (contracts.Envelope, bool) {
	var event contracts.Envelope
	lane := contracts.GitHubCICopyReferenceStreamSubject(subject)
	if lane == "" || stored.Subject != lane || stored.Seq != reference.RawSequence || stored.StoredAt.After(storedAt) ||
		json.Unmarshal(stored.Data, &event) != nil || event.Source != "github" || event.Topic != lane ||
		event.SourceEventID != reference.DeliveryGUID || event.DedupeKey != contracts.GithubCICopyDedupeKey(reference.DeliveryGUID) {
		return contracts.Envelope{}, false
	}
	repository, named, err := Repository([]byte(event.Payload))
	if err != nil || !named || !strings.EqualFold(repository, reference.Repository.FullName) {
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
