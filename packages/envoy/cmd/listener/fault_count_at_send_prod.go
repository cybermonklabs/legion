//go:build !envoyharnessfault

package main

const faultCountAtSendEnabled = false

func faultCountReceivedAtSend(*deliveryOutcomes) {}
