//go:build !envoyharnessfault

package main

// The count_at_send fault of every build but the load harness's fault build
// (fault_count_at_send.go, the tag envoyharnessfault): a frame a relay sends counts sent and
// nothing more, so the delivered count stays the relay's first receipts.

// faultCountAtSendEnabled says this build plants no count_at_send fault.
const faultCountAtSendEnabled = false

// faultCountReceivedAtSend counts nothing.
func faultCountReceivedAtSend(*deliveryOutcomes) {}
