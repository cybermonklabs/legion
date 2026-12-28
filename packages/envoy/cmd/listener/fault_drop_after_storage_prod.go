//go:build !envoyharnessdrop

package main

import "github.com/sjawhar/envoy/internal/bus"

const faultDropAfterStorageEnabled = false

func faultDropAfterStorage(*sessionRelays, string, string, bus.SessionMessage) bool { return false }
