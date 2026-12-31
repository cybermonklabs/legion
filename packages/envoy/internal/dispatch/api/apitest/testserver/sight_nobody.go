//go:build testhooks

package testserver

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

const sightNobodysID = "00000000-0000-4000-8000-0000000000fe"

func (f *SightFixture) NobodysCall(call apitest.SightCall) apitest.SightCall {
	other := call
	other.Target, other.Held = f.NobodysText(call.Target), f.NobodysText(call.Held)
	other.Sent = make([]string, len(call.Sent))
	for at, sent := range call.Sent {
		other.Sent[at] = f.NobodysText(sent)
	}
	return other
}

func (f *SightFixture) NobodysText(text string) string {
	if f.nobodys == nil {
		f.nobodys = f.nobodysNames()
	}
	return f.nobodys.Replace(text)
}

func (f *SightFixture) nobodysNames() *strings.Replacer {
	var issues, ids []string
	for kind, planted := range f.PlantedIDs {
		switch kind {
		case "issue":
			issues = append(issues, planted...)
		default:
			ids = append(ids, planted...)
		}
	}
	issues = append(issues, f.Hidden.Issue, f.HiddenChild)
	slices.SortFunc(issues, func(a, b string) int { return len(b) - len(a) })
	var pairs []string
	for _, issue := range issues {
		pairs = append(pairs, issue, strings.Replace(issue, apitest.SightHidden, "ZNOPE", 1))
	}
	ids = append(ids, f.Hidden.Document, f.Hidden.Ask, f.Hidden.Comment, f.Hidden.Message, f.Hidden.Result, f.HiddenFile, f.HiddenHandoff,
		f.DriveValues["nearCopy"], f.DriveValues["broadcast"], f.DriveValues["definition"])
	for _, id := range ids {
		switch {
		case strings.HasPrefix(id, "session-"):
			pairs = append(pairs, id, "session-of-nobody-0001")
		case id != "":
			pairs = append(pairs, id, sightNobodysID)
		}
	}
	for _, id := range ids {
		if strings.Count(id, "-") == 4 && len(id) == len(sightNobodysID) {
			pairs = append(pairs, apitest.SightPrefix(id), apitest.SightPrefix(sightNobodysID))
		}
	}
	pairs = append(pairs, SightHiddenAgentSession, "session-of-nobody-0001", f.HiddenSession, "session-of-nobody-0001", apitest.SightHidden, "ZNOPE")
	return strings.NewReplacer(pairs...)
}
