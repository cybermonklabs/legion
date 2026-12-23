//go:build testhooks

package api

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// leavingDecisionSpec is the spec of
// TestAWithdrawnAskWhoseBlockLeftWhileClosedIsRestoredAtTheReopen: a decision whose block alice's
// browser deletes while the issue is closed.
const leavingDecisionSpec = "Context\n\n" +
	":::ask{#leaving-decision urgency=\"med\" multiple=\"false\"}\nWill it stay?\n\n- Yes: Now.\n- No: Later.\n:::\n"

// rewordedDecisionSpec is the spec of
// TestAWithdrawnAsksBlockRewordedInsideTheCloseMarginRewordsItsAskAtTheReopen: a decision whose
// question alice's browser rewords while the issue is closed.
const rewordedDecisionSpec = "Context\n\n" +
	":::ask{#rewording-decision urgency=\"med\" multiple=\"false\"}\nShip it on Friday?\n\n- Yes: Now.\n- No: Later.\n:::\n"

// askedQuestion and rewordedQuestion are the question rewordedDecisionSpec's decision asks and the
// one alice's browser rewords it to while the issue is closed.
const askedQuestion, rewordedQuestion = "Ship it on Friday?", "Ship it on Monday instead?"

// rewordedWhileClosed is an issue whose spec holds rewordedDecisionSpec's decision, closed through
// PATCH, whose ask block alice's browser reworded once the close had withdrawn its ask, and
// whose document a settlement saved on the closed issue. settles is the fake clock its document
// service's timers run on (newClosedSettlementHandler).
type rewordedWhileClosed struct {
	handler   http.Handler
	database  *store.Store
	documents *docs.Service
	settles   *clocktest.Fake
	issue     string
	spec      string
	ask       string
}

// awaitRewordedAsk waits until the settlement after f's reopen has taken the block's question into
// the restored ask: open, asking rewordedQuestion, moving f's clock through every settlement armed
// within reach meanwhile (awaitSettledOn). Its failure prints the ask's state and question as last
// read.
func awaitRewordedAsk(t *testing.T, f rewordedWhileClosed) {
	t.Helper()
	awaitSettledOn(t, fmt.Sprintf("the reopened issue's settlement to take the block's question into ask %s: open, asking %q (its state and question)", f.ask, rewordedQuestion), func() (string, bool) {
		restored := readBlockAsk(t, f.handler, f.ask)
		return fmt.Sprintf("%s asking %q", restored.State, restored.Question), restored.State == "open" && restored.Question == rewordedQuestion
	}, f.settles)
}

// openAskLists are the open-ask lists openAskListsHolding reads: the issue's own open asks, the
// person's Inbox, and the project's open asks (dispatch open-asks).
var openAskLists = []string{"the issue's open asks", "alice's Inbox", "the project TEST's open asks"}

// openAskListsHolding names each of openAskLists that lists ask, an ask of issue.
func openAskListsHolding(t *testing.T, handler http.Handler, issue, ask string) []string {
	t.Helper()
	var lists []string
	if slices.Contains(openAskIDs(readIssueDetail(t, handler, issue)), ask) {
		lists = append(lists, openAskLists[0])
	}
	if slices.Contains(inboxAskIDs(t, handler), ask) {
		lists = append(lists, openAskLists[1])
	}
	for _, listed := range listProjectOpenAsks(t, handler, "TEST").Asks {
		if listed.ID == ask {
			lists = append(lists, openAskLists[2])
			break
		}
	}
	return lists
}
