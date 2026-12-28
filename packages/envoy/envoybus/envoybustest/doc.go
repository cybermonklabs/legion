// Package envoybustest publishes Envoy's bus client (internal/bus), its test fixtures
// (internal/bus/bustest) and its key-value scans and watch kit (internal/kvwatch,
// internal/kvwatch/kvwatchtest) to the tests of code outside Envoy's tree that run against the
// bus, such as Dispatch's: its client, its stream, durable and bucket names, its errors and its
// connect options. It holds only aliases of those packages' types and forwarders of their names, so
// those packages stay the one place each is described and changed, and an alias keeps a value's
// type, so errors.Is, a type switch and a test's own Sender still work.
//
// Its Bazel library is testonly: its Client hands out the raw NATS connection and JetStream
// context that envoybus keeps from every caller, so only a test may depend on it.
package envoybustest
