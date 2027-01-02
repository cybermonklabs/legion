package main

import (
	"github.com/cybermonklabs/legion/internal/contracts"
)

func formSession(subject string) (session string, underForm bool) {
	if !contracts.UnderPerSessionFormPrefix(subject) {
		return "", false
	}
	form, _ := contracts.PerSessionFormOf(subject)
	return form.Session, true
}

func formDelivery(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, session string) {
	agentSubjectDelivery(cfg, message, item, session)
}
