//go:build testhooks

package routedrives

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

const (
	sightNobodysID   = "00000000-0000-4000-8000-000000000000"
	sightNobodysLink = "acme/nobodys#1"
)

// NextNobody gives the made-up names an agent and an id that no earlier call of the walk has named, so that no answer depends on
// the order of the calls.
func (f *SightFixture) NextNobody() {
	f.nobodysAgents++
	f.nobodys, f.nobodysEach = nil, nil
}

func (f *SightFixture) nobodysAgent() string {
	return fmt.Sprintf("session-of-nobody-%04d", f.nobodysAgents)
}

func (f *SightFixture) nobodysID() string {
	return fmt.Sprintf("%s%04d", strings.TrimSuffix(sightNobodysID, "0000"), f.nobodysAgents)
}

func (f *SightFixture) NobodysCall(call apitest.SightCall) apitest.SightCall {
	other := call
	other.Target, other.Held = f.NobodysText(call.Target), f.NobodysText(call.Held)
	other.Sent = make([]string, len(call.Sent))
	for at, sent := range call.Sent {
		other.Sent[at] = f.NobodysText(sent)
	}
	if id, err := strconv.ParseInt(call.Held, 10, 64); err == nil && id > 0 && strings.HasPrefix(call.Target, "/api/v2/events/"+call.Held+"?") {
		const missingEvent = "9223372036854775807"
		other.Target = strings.Replace(other.Target, "/api/v2/events/"+call.Held+"?", "/api/v2/events/"+missingEvent+"?", 1)
		other.Held = missingEvent
		for at, sent := range call.Sent {
			if sent == call.Held {
				other.Sent[at] = missingEvent
			}
		}
	}
	return other
}

func (f *SightFixture) NobodysText(text string) string {
	if f.nobodys == nil {
		f.nobodys = f.nobodysNames(func(string) string { return "ZNOPE-1" })
	}
	return f.nobodys.Replace(text)
}

func (f *SightFixture) NobodysEach(text string) string {
	if f.nobodysEach == nil {
		f.nobodysEach = f.nobodysNames(func(issue string) string { return strings.Replace(issue, apitest.SightHidden, "ZNOPE", 1) })
	}
	return f.nobodysEach.Replace(text)
}

func (f *SightFixture) nobodysNames(name func(issue string) string) *strings.Replacer {
	issues, ids := f.hiddenIDs()
	slices.SortFunc(issues, func(a, b string) int { return len(b) - len(a) })
	var pairs []string
	for _, issue := range issues {
		pairs = append(pairs, issue, name(issue))
	}
	for _, id := range ids {
		switch {
		case strings.HasPrefix(id, "session-"):
			pairs = append(pairs, id, f.nobodysAgent())
		default:
			pairs = append(pairs, id, f.nobodysID())
		}
	}
	for _, id := range ids {
		if strings.Count(id, "-") == 4 && len(id) == len(sightNobodysID) {
			pairs = append(pairs, apitest.SightPrefix(id), apitest.SightPrefix(sightNobodysID))
		}
	}
	for _, run := range f.OwnRuns {
		pairs = append(pairs, run, f.nobodysID())
	}
	for _, link := range f.HiddenLinks {
		pairs = append(pairs, link, sightNobodysLink, url.QueryEscape(link), url.QueryEscape(sightNobodysLink))
	}
	pairs = append(pairs, testserver.SightHiddenAgentSession, f.nobodysAgent(), apitest.SightHidden, "ZNOPE")
	return strings.NewReplacer(pairs...)
}
