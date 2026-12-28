package api

import (
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
)

func unreadCounts(value any) []float64 {
	var counts []float64
	switch value := value.(type) {
	case map[string]any:
		for name, member := range value {
			if count, number := member.(float64); number && name == "unread_replies" {
				counts = append(counts, count)
			}
			counts = append(counts, unreadCounts(member)...)
		}
	case []any:
		for _, member := range value {
			counts = append(counts, unreadCounts(member)...)
		}
	}
	return counts
}

// TestAnUnpinTellsNobodyOfAHiddenReply holds that neither the answer to an unpin nor its event counts a reply that the
// person may not read. The same reply counts once its project is public, so it is there to be counted.
func TestAnUnpinTellsNobodyOfAHiddenReply(t *testing.T) {
	t.Parallel()
	sender := newAgentMarkSender(t, followerReaders[0].login)
	seedDirectReply(t, sender.rig.database, sender.login, seenHidden, privateTestProject)
	check := func(state string, unread float64) {
		t.Helper()
		for _, way := range agentMarkWaysOf(map[string]any{"pinned": false}) {
			sender.seedPin(t, seenHidden)
			before := sender.markEvents(t, seenHidden)
			response := sender.send(t, way, seenHidden, state)
			requireTaken(t, state+", "+way.name+": take the pin off", response, http.StatusOK)
			counts := unreadCounts(decodeBody[any](t, response))
			// The bulk write answers how many marks it wrote, and shows none of them.
			if bulk := strings.HasPrefix(way.name, "v2 bulk"); bulk && len(counts) != 0 || !bulk && !slices.Equal(counts, []float64{unread}) {
				t.Errorf("%s, %s: the answer %s counts the unread replies %v, want %v from a write of one mark", state, way.name, response.Body, counts, unread)
			}
			want := append(before, map[string]any{"login": sender.login, "session_id": seenHidden})
			if after := sender.markEvents(t, seenHidden); !reflect.DeepEqual(after, want) {
				t.Errorf("%s, %s: the unpin leaves the events %v, want %v, which count no reply", state, way.name, after, want)
			}
		}
	}
	sender.rig.makePrivate(t)
	check("the reply is hidden", 0)
	sender.rig.makePublic(t)
	check("the reply is public", 1)
}

// TestAnUnpinBesideAnotherMarkIsRefused holds that a person's own pin on an agent that they do not see admits its
// removal and no other mark with it, and that the refusal does not tell a hidden agent from one that Dispatch has never
// seen.
func TestAnUnpinBesideAnotherMarkIsRefused(t *testing.T) {
	t.Parallel()
	sender := newAgentMarkSender(t, followerReaders[0].login)
	const ended, at = "agent-that-ended-without-a-row", "2026-01-01T10:00:00Z"
	check := func(state string, sessions ...string) {
		t.Helper()
		for _, session := range sessions {
			sender.seedPin(t, session)
		}
		for name, value := range map[string]any{"cleared_before": at, "read_through": at, "read_replies": []string{uuid.NewString()}} {
			for _, way := range agentMarkWaysOf(map[string]any{"pinned": false, name: value}) {
				attempt := state + "-" + name
				unknown := sender.requireRefused(t, way, seenNever, attempt)
				for _, session := range sessions {
					refused := sender.requireRefused(t, way, session, attempt)
					if differences := answerDifferences(refused, unknown, strings.NewReplacer(seenNever, session)); len(differences) > 0 {
						t.Errorf("%s, %s beside %s: the refusal tells %s, which the caller pinned, from an unknown agent: %s",
							state, way.name, name, session, strings.Join(differences, "; "))
					}
				}
			}
		}
		alone := agentMarkWaysOf(map[string]any{"pinned": false})[0]
		for _, session := range sessions {
			requireTaken(t, state+": take the pin off "+session+" and mark nothing else", sender.send(t, alone, session, state+"-alone"), http.StatusOK)
		}
	}
	check("every project public", ended)
	sender.rig.makePrivate(t)
	check("one project private", ended, seenHidden, seenHiddenLive)
}

// TestAMarkOnAnUnknownAgentWaitsWithEveryProjectPublic holds that Dispatch asks the listener about an agent that it has
// never seen also while nothing is private, and answers 503 and stores nothing while the listener says nothing.
func TestAMarkOnAnUnknownAgentWaitsWithEveryProjectPublic(t *testing.T) {
	t.Parallel()
	var answers atomic.Bool
	sender := newAgentMarkSender(t, followerReaders[0].login, func(w http.ResponseWriter, r *http.Request) bool {
		if answers.Load() || r.URL.Path != "/v1/sessions" {
			return false
		}
		http.Error(w, "listener restarting", http.StatusServiceUnavailable)
		return true
	})
	sender.rig.served.deps.ListenerRosterUncached = true
	for _, way := range agentMarkWays() {
		before := storedAgentMarks(t, sender.rig)
		waiting := sender.send(t, way, seenNever, "waiting")
		requireTaken(t, way.name+": wait for the listener", waiting, http.StatusServiceUnavailable)
		if code, _ := refusalOf(t, waiting); code != "ENVOY_UNAVAILABLE" {
			t.Errorf("%s: a silent listener answers %s, want ENVOY_UNAVAILABLE", way.name, code)
		}
		if after := storedAgentMarks(t, sender.rig); after != before {
			t.Errorf("%s: a mark that waits changed what is stored from %s to %s", way.name, before, after)
		}
	}
	answers.Store(true)
	for _, way := range agentMarkWays() {
		sender.requireRefused(t, way, seenNever, "waiting")
	}
}
