//go:build !envoyharnessdrop

package main

import "github.com/sjawhar/envoy/internal/bus"

func faultDropAfterStorage(*sessionRelays, string, string, bus.SessionMessage) bool { return false }
