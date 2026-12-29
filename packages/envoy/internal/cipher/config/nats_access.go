package config

import "github.com/sjawhar/envoy/accesswire"

// NATSAccessKeysVariable names Dispatch's public keys, by which the auth service verifies Dispatch's
// list of who may see which project. Without it the stack follows no Dispatch.
const NATSAccessKeysVariable = "BROKER_NATS_ACCESS_LIST_KEYS"

func parseDispatchAccessKeys(string) (*accesswire.Keys, error) { return nil, nil }
