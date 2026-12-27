// Package codexacp is Codex's profile for the ACP client: how a launch prepares Codex before its adapter starts, what
// the client declares to that adapter, and how the adapter's answers and updates read.
//
// The client in packages/envoy/acpclient speaks ACP version 1 and knows no agent program. testdata holds what the
// pinned adapter sent over the pinned Codex, so a new adapter whose shapes differ fails this package's tests.
package codexacp

// Pinned is the release of @agentclientprotocol/codex-acp whose shapes testdata holds.
// packages/daemon/docker/codex-acp installs the same release.
const Pinned = "2.18.0"
