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
// says the listener holds the session's consumer for it, consumer delivery, the plugin's epoch and
// the sequence that consumer starts at. The entry's Port is left 0: a registration naming one is
// refused before it reaches here (subscribeHandler).
// retained, the zero entry for none, supplies only the unknown JSON keys and the repository gap
// mark of the entry a registration wrote before; every registration field is built from the
// current body and delivery, the credential among them: the entry records no credential time
// (CredentialAt 0), which the write that lands stamps (PutWithin's stampClaim, PutAt).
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
	entry.MachineLabel = strings.TrimSpace(body.MachineLabel)
	entry.Plugin, entry.PluginVersion = strings.TrimSpace(body.Plugin), strings.TrimSpace(body.PluginVersion)
	entry.ClientInstanceID, entry.Projects = strings.TrimSpace(body.ClientInstanceID), projects
	entry.Delivery, entry.Epoch, entry.ConsumerStart = "", "", 0
	if delivery.relayed() {
		entry.Delivery = session.DeliveryConsumer
		entry.Epoch = delivery.epoch
		// The start comes off the answer, as the mode does (sessionDeliveryOutcome.relayed), so
		// the entry the registration writes and the answer the session reads name one sequence.
		entry.ConsumerStart = delivery.answer.ConsumerStart
	}
	return entry
}
