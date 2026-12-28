//go:build envoyharnessfault

package main

func faultCountReceivedAtSend(o *deliveryOutcomes) { o.count(outcomeReceived) }
