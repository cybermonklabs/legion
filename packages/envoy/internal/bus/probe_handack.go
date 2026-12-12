package bus

import "github.com/nats-io/nats.go"

func probeHandAck(m *nats.Msg) { _ = m.Ack() }
