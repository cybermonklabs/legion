//go:build envoyharnessfault

package main

const faultCountAtSendEnabled = true

func faultCountReceivedAtSend(o *deliveryOutcomes) { o.count(outcomeReceived) }
