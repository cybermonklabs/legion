//go:build envoyharnessfault

package main

import "github.com/sjawhar/envoy/eventline"

const faultCountAtSendEnabled = true

func faultCountReceivedAtSend(o *deliveryOutcomes) { o.count(eventline.DeliveryReceived, 1) }
