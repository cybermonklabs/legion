//go:build !testhooks

package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// addTestSettingCases adds no case: the production build's settings table lists none of
// dispatchd-test's settings, and TestTheProductionBuildRefusesEachTestSetting holds its refusal of
// each.
func addTestSettingCases(map[string]func(t *testing.T)) {}

// requireDocumentCap reads nothing: the production build has no reader of the document service's
// caps (RoomCapsForTest is the testhooks build's). TestDocumentDepsCarryEveryBootSetting holds
// their hand-off to the service's dependencies.
func requireDocumentCap(*testing.T, *docs.Service, func(rooms, connections int) int, string, string, int) {
}
