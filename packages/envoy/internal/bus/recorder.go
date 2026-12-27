//go:build !storeaudit

package bus

import (
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/siterecord"
)

func recorderTypedOptions(*nats.Conn, []jetstream.JetStreamOpt) []jetstream.JetStreamOpt { return nil }

func recorderReturned(siterecord.Request, error) {}

func recorderClosing(*Client) {}
