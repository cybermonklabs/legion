package main

import (
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

func sessionEntryFromSubscribe(body listenerwire.SubscribeRequest, machineID string, delivery sessionDeliveryOutcome, projects session.TokenProjects, brokerToken bool, retained session.SessionEntry) session.SessionEntry {
	if projects.Named == nil {
		projects.Named = []string{}
	}
	entry := retained
	entry.Port, entry.MachineID = 0, machineID
	entry.Dir, entry.Title = body.Dir, body.Title
	entry.BrokerToken, entry.CredentialAt = brokerToken, 0
	entry.SetTokenProjects(projects)
	if entry.Capabilities == nil || !slices.Equal(entry.Capabilities, body.Capabilities) {
		entry.Capabilities = append([]string{}, body.Capabilities...)
	}
	entry.SelfSubscribed, entry.Host, entry.TmuxPlace = body.SelfSubscribed, body.Host, body.TmuxPlace
	entry.MachineLabel = strings.Clone(strings.TrimSpace(body.MachineLabel))
	entry.Plugin, entry.PluginVersion = strings.Clone(strings.TrimSpace(body.Plugin)), strings.Clone(strings.TrimSpace(body.PluginVersion))
	entry.ClientInstanceID = strings.Clone(strings.TrimSpace(body.ClientInstanceID))
	entry.Delivery, entry.Epoch, entry.ConsumerStart, entry.ConsumerCreatedAt, entry.ConfirmsGap = "", "", 0, time.Time{}, false
	entry.ConsumerUnconfirmed, entry.ConsumerStay = "", 0
	entry.TaskReceiveKeyHash, entry.TaskReceiveProofKey = "", ""
	if delivery.relayed() {
		entry.Delivery = session.DeliveryConsumer
		entry.Epoch = delivery.epoch
		entry.ConsumerStart, entry.ConsumerCreatedAt, entry.ConsumerStay = delivery.answer.ConsumerStart, delivery.consumerCreatedAt, delivery.stay
		entry.ConfirmsGap = subscribeDelivery(body).ConfirmsGap
		entry.TaskReceiveKeyHash, entry.TaskReceiveProofKey = body.TaskReceiveKeyHash, body.TaskReceiveProofKey
		if delivery.toldResume != nil {
			entry.ToldResumeGap = delivery.toldResume
		}
		if delivery.pastEnd {
			entry.EndDoubt = id.New()
		}
	}
	return entry
}
