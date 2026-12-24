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

const leavingDecisionSpec = "Context\n\n" +
	":::ask{#leaving-decision urgency=\"med\" multiple=\"false\"}\nWill it stay?\n\n- Yes: Now.\n- No: Later.\n:::\n"

const rewordedDecisionSpec = "Context\n\n" +
	":::ask{#rewording-decision urgency=\"med\" multiple=\"false\"}\nShip it on Friday?\n\n- Yes: Now.\n- No: Later.\n:::\n"

const askedQuestion, rewordedQuestion = "Ship it on Friday?", "Ship it on Monday instead?"

type rewordedWhileClosed struct {
	handler   http.Handler
	database  *store.Store
	documents *docs.Service
	settles   *clocktest.Fake
	issue     string
	spec      string
	ask       string
}

func awaitRewordedAsk(t *testing.T, f rewordedWhileClosed) {
	t.Helper()
	awaitSettledOn(t, fmt.Sprintf("the reopened issue's settlement to take the block's question into ask %s: open, asking %q (its state and question)", f.ask, rewordedQuestion), func() (string, bool) {
		restored := readBlockAsk(t, f.handler, f.ask)
		return fmt.Sprintf("%s asking %q", restored.State, restored.Question), restored.State == "open" && restored.Question == rewordedQuestion
	}, f.settles)
}

var openAskLists = []string{"the issue's open asks", "alice's Inbox", "the project TEST's open asks"}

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
