package main

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

// retained supplies only the gap mark and unknown keys. The credential's principal and projects
// replace both fields together even when the new registration proves no identity.
// The entry's Port is 0 because subscribeHandler refuses registrations that name a serving port.
func sessionEntryFromSubscribe(body listenerwire.SubscribeRequest, machineID string, delivery sessionDeliveryOutcome, projects []string, principal string, retained session.SessionEntry) session.SessionEntry {
	if projects == nil {
		projects = []string{}
	}
	entry := retained
	entry.Port, entry.MachineID = 0, machineID
	entry.Dir, entry.Title = body.Dir, body.Title
	if entry.Capabilities == nil || !slices.Equal(entry.Capabilities, body.Capabilities) {
		entry.Capabilities = append([]string{}, body.Capabilities...)
	}
	entry.SelfSubscribed, entry.Host, entry.TmuxPlace = body.SelfSubscribed, body.Host, body.TmuxPlace
	entry.MachineLabel = strings.TrimSpace(body.MachineLabel)
	entry.Plugin, entry.PluginVersion = strings.TrimSpace(body.Plugin), strings.TrimSpace(body.PluginVersion)
	entry.ClientInstanceID = strings.TrimSpace(body.ClientInstanceID)
	entry.Principal, entry.Projects = principal, projects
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
