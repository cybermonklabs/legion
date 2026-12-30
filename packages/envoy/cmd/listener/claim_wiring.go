package main

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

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
	entry.MachineLabel = strings.Clone(strings.TrimSpace(body.MachineLabel))
	entry.Plugin, entry.PluginVersion = strings.Clone(strings.TrimSpace(body.Plugin)), strings.Clone(strings.TrimSpace(body.PluginVersion))
	entry.ClientInstanceID, entry.Projects = strings.Clone(strings.TrimSpace(body.ClientInstanceID)), projects
	entry.Delivery, entry.Epoch, entry.ConsumerStart, entry.ConfirmsGap = "", "", 0, false
	entry.TaskReceiveKeyHash, entry.TaskReceiveProofKey = "", ""
	if delivery.relayed() {
		entry.Delivery = session.DeliveryConsumer
		entry.Epoch = delivery.epoch
		entry.ConsumerStart = delivery.answer.ConsumerStart
		entry.ConfirmsGap = subscribeDelivery(body).ConfirmsGap
		entry.TaskReceiveKeyHash, entry.TaskReceiveProofKey = body.TaskReceiveKeyHash, body.TaskReceiveProofKey
		if delivery.toldResume != nil {
			entry.ToldResumeGap = delivery.toldResume
		}
	}
	return entry
}
