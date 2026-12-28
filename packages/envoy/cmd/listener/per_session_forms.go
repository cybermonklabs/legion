package main

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

func formSession(subject string) (session string, underForm bool) {
	if !contracts.UnderPerSessionFormPrefix(subject) {
		return "", false
	}
	form, _ := contracts.PerSessionFormOf(subject)
	return form.Session, true
}

func formDelivery(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, session string) {
	if strings.HasPrefix(item.Topic, contracts.RoleTopicPrefix) {
		storedForwardDelivery(cfg, message, item, session)
		return
	}
	agentSubjectDelivery(cfg, message, item, session)
}
