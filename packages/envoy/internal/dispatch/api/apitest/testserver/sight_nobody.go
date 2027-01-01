//go:build testhooks

package testserver

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

const (
	sightNobodysID   = "00000000-0000-4000-8000-0000000000fe"
	sightNobodysLink = "acme/nobodys#1"
)

// NextNobody gives the made-up names an agent that no earlier call of the walk has named.
func (f *SightFixture) NextNobody() {
	f.nobodysAgents++
	f.nobodys, f.nobodysEach = nil, nil
}

func (f *SightFixture) nobodysAgent() string {
	return fmt.Sprintf("session-of-nobody-%04d", f.nobodysAgents+1)
}

func (f *SightFixture) NobodysCall(call apitest.SightCall) apitest.SightCall {
	other := call
	other.Target, other.Held = f.NobodysText(call.Target), f.NobodysText(call.Held)
	other.Sent = make([]string, len(call.Sent))
	for at, sent := range call.Sent {
		other.Sent[at] = f.NobodysText(sent)
	}
	const eventPath = "/api/v2/events/"
	if target, ok := strings.CutPrefix(other.Target, eventPath); ok {
		event, _, _ := strings.Cut(target, "?")
		if id, err := strconv.ParseInt(event, 10, 64); err == nil && id > 0 {
			const missingEvent = "9223372036854775807"
			other.Target = eventPath + missingEvent + strings.TrimPrefix(target, event)
			if call.Held == event {
				other.Held = missingEvent
			}
			for at, sent := range call.Sent {
				if sent == event {
					other.Sent[at] = missingEvent
				}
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
			pairs = append(pairs, id, sightNobodysID)
		}
	}
	for _, id := range ids {
		if strings.Count(id, "-") == 4 && len(id) == len(sightNobodysID) {
			pairs = append(pairs, apitest.SightPrefix(id), apitest.SightPrefix(sightNobodysID))
		}
	}
	for _, run := range f.OwnRuns {
		pairs = append(pairs, run, sightNobodysID)
	}
	for _, link := range f.HiddenLinks {
		pairs = append(pairs, link, sightNobodysLink, url.QueryEscape(link), url.QueryEscape(sightNobodysLink))
	}
	pairs = append(pairs, SightHiddenAgentSession, f.nobodysAgent(), apitest.SightHidden, "ZNOPE")
	return strings.NewReplacer(pairs...)
}
