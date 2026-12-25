//go:build !storeaudit

package main

import (
	"time"

	"github.com/nats-io/nats.go"
)

func controlCreate(nc *nats.Conn) {
	if js, err := nc.JetStream(nats.MaxWait(500 * time.Millisecond)); err == nil {
		_, _ = js.AddStream(&nats.StreamConfig{Name: "STOREAUDIT_CONTROL", Subjects: []string{"storeaudit.control"}})
	}
}
