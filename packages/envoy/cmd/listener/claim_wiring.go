package main

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

// sessionEntryFromSubscribe is the session entry a registration writes: the body's fields, the
// registering listener's machine id, the projects of the token that made the registration
// (registeringProjects, [] for none) and whether that token was a broker token, and, when delivery
// says the listener holds the session's consumer for it, consumer delivery, the plugin's epoch,
// the sequence that consumer starts at and the resume point whose gap the answer tells
// (sessionDeliveryOutcome.toldResume). The entry's Port is left 0: a registration naming one is
// refused before it reaches here (subscribeHandler).
// retained, the zero entry for none, supplies only the unknown JSON keys, the repository gap mark
// and the told resume point of the entry a registration wrote before; every other registration
// field is built from the current body and delivery, the credential among them: the entry records
// no credential time (CredentialAt 0), which the write that lands stamps (PutWithin's stampClaim,
// PutAt). A delivery that tells no gap leaves the retained told point, as
// session.SessionRegistry.PutWithin leaves the stored one, so neither the full path nor the
// unchanged path's write (session.SessionRegistry.PutAt) forgets a point told.
func sessionEntryFromSubscribe(body listenerwire.SubscribeRequest, machineID string, delivery sessionDeliveryOutcome, projects []string, brokerToken bool, retained session.SessionEntry) session.SessionEntry {
	if projects == nil {
		projects = []string{}
	}
	entry := retained
	entry.Port, entry.MachineID = 0, machineID
	entry.Dir, entry.Title = body.Dir, body.Title
	entry.BrokerToken, entry.CredentialAt = brokerToken, 0
	if entry.Capabilities == nil || !slices.Equal(entry.Capabilities, body.Capabilities) {
		entry.Capabilities = append([]string{}, body.Capabilities...)
	}
	entry.SelfSubscribed, entry.Host, entry.TmuxPlace = body.SelfSubscribed, body.Host, body.TmuxPlace
	// Trimmed, each would hold the whole string the body decoded for as long as the entry is kept.
	entry.MachineLabel = strings.Clone(strings.TrimSpace(body.MachineLabel))
	entry.Plugin, entry.PluginVersion = strings.Clone(strings.TrimSpace(body.Plugin)), strings.Clone(strings.TrimSpace(body.PluginVersion))
	entry.ClientInstanceID, entry.Projects = strings.Clone(strings.TrimSpace(body.ClientInstanceID)), projects
	entry.Delivery, entry.Epoch, entry.ConsumerStart = "", "", 0
	if delivery.relayed() {
		entry.Delivery = session.DeliveryConsumer
		entry.Epoch = delivery.epoch
		// The start comes off the answer, as the mode does (sessionDeliveryOutcome.relayed), so
		// the entry the registration writes and the answer the session reads name one sequence.
		entry.ConsumerStart = delivery.answer.ConsumerStart
		if delivery.toldResume != nil {
			entry.ToldResumeGap = delivery.toldResume
		}
	}
	return entry
}
