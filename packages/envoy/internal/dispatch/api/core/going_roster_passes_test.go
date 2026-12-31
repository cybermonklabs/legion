package core

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
)

func rosterAnswer(t *testing.T, total int, ids ...string) agentwire.CallAnswer {
	t.Helper()
	page := Page[AgentResponse]{Items: make([]AgentResponse, len(ids)), Total: total}
	for at, id := range ids {
		page.Items[at] = AgentResponse{Session: envoy.Session{SessionID: id, State: envoy.StateLive}}
	}
	body, err := json.Marshal(page)
	if err != nil {
		t.Fatal(err)
	}
	return agentwire.CallAnswer{Status: http.StatusOK, Body: body}
}

func rosterIDs(from, count int) []string {
	ids := make([]string, count)
	for at := range ids {
		ids[at] = fmt.Sprintf("s-%03d", from+at)
	}
	return ids
}

func TestTheRosterIsWholeOnlyWhenOnePassReadEveryRowOfAnUnchangedTotal(t *testing.T) {
	t.Parallel()
	withA := append([]string{"s-a"}, rosterIDs(1, MaxListLimit-1)...)
	withoutA := append(rosterIDs(1, MaxListLimit-1), "s-x")
	for _, c := range []struct {
		name         string
		pages        func(pass, offset int) agentwire.CallAnswer
		whole        bool
		holds, lacks string
		reads        int
	}{
		{
			name: "a session of the first page ends before the second",
			pages: func(pass, offset int) agentwire.CallAnswer {
				switch {
				case pass == 0 && offset == 0:
					return rosterAnswer(t, MaxListLimit+1, withA...)
				case pass == 0:
					return rosterAnswer(t, MaxListLimit)
				}
				return rosterAnswer(t, MaxListLimit, withoutA...)
			},
			whole: true, holds: "s-x", lacks: "s-a", reads: 3,
		},
		{
			name: "the roster moves on every pass",
			pages: func(pass, offset int) agentwire.CallAnswer {
				if offset == 0 {
					return rosterAnswer(t, MaxListLimit+1+pass, rosterIDs(pass, MaxListLimit)...)
				}
				return rosterAnswer(t, MaxListLimit+pass)
			},
			whole: false, reads: 2 * goingRosterTries,
		},
		{
			name: "a list that grows by a page at each read",
			pages: func(pass, offset int) agentwire.CallAnswer {
				return rosterAnswer(t, offset+2*MaxListLimit, rosterIDs(offset, MaxListLimit)...)
			},
			whole: false, reads: goingRosterTries * goingRosterPages,
		},
		{
			name: "an unchanged roster of two pages",
			pages: func(_, offset int) agentwire.CallAnswer {
				if offset == 0 {
					return rosterAnswer(t, MaxListLimit+1, rosterIDs(0, MaxListLimit)...)
				}
				return rosterAnswer(t, MaxListLimit+1, "s-x")
			},
			whole: true, holds: "s-x", reads: 2,
		},
	} {
		reads, pass, last := 0, 0, -1
		listed, whole, answer, err := goingRosterPasses(func(offset int) agentwire.CallAnswer {
			if offset == 0 && last >= 0 {
				pass++
			}
			reads, last = reads+1, offset
			return c.pages(pass, offset)
		})
		if err != nil || answer.Status != http.StatusOK {
			t.Fatalf("%s: %v, %+v", c.name, err, answer)
		}
		ids := make([]string, len(listed))
		for at, agent := range listed {
			ids[at] = agent.SessionID
		}
		if whole != c.whole || reads != c.reads {
			t.Errorf("%s: whole %t after %d reads, want %t after %d", c.name, whole, reads, c.whole, c.reads)
		}
		if c.holds != "" && !slices.Contains(ids, c.holds) {
			t.Errorf("%s: the roster lacks the live session %s", c.name, c.holds)
		}
		if c.lacks != "" && slices.Contains(ids, c.lacks) {
			t.Errorf("%s: the roster holds %s, which ended", c.name, c.lacks)
		}
	}
}
