//go:build envoyharnessfault

package main

import "github.com/sjawhar/envoy/eventline"

// The load harness's count_at_send fault (packages/envoy/loadtest/envoyload/README.md, "The event
// catalogue"): a listener built with the tag envoyharnessfault counts a frame received where its
// relay counts it sent, so its delivered count runs ahead of the distinct receipts the harness's
// sessions record, and the harness's check of that count must catch it. No build a deployment runs
// carries the tag (fault_count_at_send_prod.go).

// faultCountAtSendEnabled says this build plants the count_at_send fault.
const faultCountAtSendEnabled = true

// faultCountReceivedAtSend counts one received beside the copy the relay sent, and writes no line.
func faultCountReceivedAtSend(o *deliveryOutcomes) { o.count(eventline.DeliveryReceived, 1) }
