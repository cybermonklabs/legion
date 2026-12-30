package main

import "testing"

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_MAX_LIVE_ROOMS": func(t *testing.T) {
		documentCapReachesTheService(t, "DISPATCH_MAX_LIVE_ROOMS", func(rooms, _ int) int { return rooms })
	},
	"DISPATCH_MAX_DOC_CONNECTIONS": func(t *testing.T) {
		documentCapReachesTheService(t, "DISPATCH_MAX_DOC_CONNECTIONS", func(_, connections int) int { return connections })
	},
})
