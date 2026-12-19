//go:build !race

// The guards' checkers carry the guards' own build line: their bodies are in //go:build !race
// files, so an untagged export_test.go could not name them in the race build.

package api

import "testing"

// EveryKeyedWriteCommitsInsideATransactionTheMarkHooks is
// TestEveryKeyedWriteCommitsInsideATransactionTheMarkHooks's walk.
func EveryKeyedWriteCommitsInsideATransactionTheMarkHooks(t *testing.T, hooked []Route) {
	everyKeyedWriteCommitsInsideATransactionTheMarkHooks(t, composedRoutes(hooked, nil))
}

// TheKeyedWriteGuardSeesWhatItGuards is TestTheKeyedWriteGuardSeesWhatItGuards's walk.
func TheKeyedWriteGuardSeesWhatItGuards(t *testing.T, hooked []Route) {
	theKeyedWriteGuardSeesWhatItGuards(t, composedRoutes(hooked, nil))
}

// TheKeyedWriteGuardFollowsAKeyedHandlerIntoTheMentionSendersLanes is
// TestTheKeyedWriteGuardFollowsAKeyedHandlerIntoTheMentionSendersLanes's walk.
func TheKeyedWriteGuardFollowsAKeyedHandlerIntoTheMentionSendersLanes(t *testing.T, hooked []Route) {
	theKeyedWriteGuardFollowsAKeyedHandlerIntoTheMentionSendersLanes(t, composedRoutes(hooked, nil))
}

// EveryRouteThatTakesABodyRefusesADecisionBlock is
// TestEveryRouteThatTakesABodyRefusesADecisionBlock's walk.
func EveryRouteThatTakesABodyRefusesADecisionBlock(t *testing.T, hooked []Route) {
	everyRouteThatTakesABodyRefusesADecisionBlock(t, composedRoutes(hooked, nil))
}

// TheDecisionBlockGuardSeesWhatItGuards is TestTheDecisionBlockGuardSeesWhatItGuards's walk.
func TheDecisionBlockGuardSeesWhatItGuards(t *testing.T, hooked []Route) {
	theDecisionBlockGuardSeesWhatItGuards(t, composedRoutes(hooked, nil))
}

// NoV2HandlerReadsTheRawQuery is TestNoV2HandlerReadsTheRawQuery's walk.
func NoV2HandlerReadsTheRawQuery(t *testing.T, hooked []Route) {
	noV2HandlerReadsTheRawQuery(t, composedRoutes(hooked, nil))
}
