package main

import (
	"slices"
	"strings"
	"time"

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
	entry.Delivery, entry.Epoch, entry.ConsumerStart, entry.ConsumerCreatedAt, entry.ConfirmsGap = "", "", 0, time.Time{}, false
	entry.ConsumerUnconfirmed = ""
	if delivery.relayed() {
		entry.Delivery = session.DeliveryConsumer
		entry.Epoch = delivery.epoch
		entry.ConsumerStart, entry.ConsumerCreatedAt = delivery.answer.ConsumerStart, delivery.consumerCreatedAt
		entry.ConfirmsGap = subscribeDelivery(body).ConfirmsGap
		if delivery.toldResume != nil {
			entry.ToldResumeGap = delivery.toldResume
		}
	}
	return entry
}
