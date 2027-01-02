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
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
	entry.ClientInstanceID = strings.Clone(strings.TrimSpace(body.ClientInstanceID))
	entry.Delivery, entry.Epoch, entry.ConsumerStart, entry.ConsumerCreatedAt, entry.ConfirmsGap = "", "", 0, time.Time{}, false
	entry.ConsumerUnconfirmed, entry.ConsumerStay = "", 0
=======
	entry.ClientInstanceID, entry.Projects = strings.Clone(strings.TrimSpace(body.ClientInstanceID)), projects
	entry.Delivery, entry.Epoch, entry.ConsumerStart, entry.ConfirmsGap = "", "", 0, false
	entry.TaskReceiveKeyHash, entry.TaskReceiveProofKey = "", ""
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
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
