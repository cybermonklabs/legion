//go:build serverchange

package main

import natsgo "github.com/nats-io/nats.go"

func consumerDrained(info *natsgo.ConsumerInfo) bool {
	defaultState := info.Delivered.Stream == 0 && info.AckFloor.Stream == 0
	return !defaultState && info.NumPending == 0 && info.NumAckPending == 0
}
