package nodelist

import (
	"errors"
	"net/url"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const (
	byAddress = "ref"
	ofIssue   = "issue"
	onNode    = "on"
	ofPerson  = "person"
)

var besideWay = []struct{ key, way string }{
	{"kind", ofIssue}, {"state", ofIssue}, {"view", ofIssue}, {"project", ofPerson}, {"offset", ofPerson},
}

func selectedWay(sent url.Values) (string, error) {
	var ways []string
	for _, way := range []string{byAddress, ofIssue, onNode, ofPerson} {
		if sent.Has(way) {
			ways = append(ways, way)
		}
	}
	switch len(ways) {
	case 0:
		return "", refused(byAddress, "name one of ref, issue, on and person: the request names none of them")
	case 1:
	default:
		return "", refused(ways[1], "name one of ref, issue, on and person: the request names %s and %s", ways[0], ways[1])
	}
	way := ways[0]
	for _, beside := range besideWay {
		if sent.Has(beside.key) && way != beside.way {
			return "", refused(beside.key, "%s goes with %s alone, and the request names %s", beside.key, beside.way, way)
		}
	}
	if sent.Has("offset") && sent.Has("page_token") {
		return "", refused("offset", "offset and page_token each name a page: send one of them")
	}
	if way != ofIssue {
		return way, nil
	}
	switch kind, state := sent.Has("kind"), sent.Has("state"); {
	case !kind && !state:
		return "", refused("kind", "issue needs beside it the kind of the nodes to list, or state=proposed")
	case kind && state:
		return "", refused("state", "issue takes kind or state beside it, and the request names both")
	case sent.Has("view") && sent.Get("kind") != "decision":
		return "", refused("view", "view goes with kind=decision alone")
	}
	return way, nil
}

func misread(input string, err error) error {
	var refusal *apicode.Refused
	if errors.As(err, &refusal) && refusal.Code == apicode.InvalidReference {
		return refused(input, "%s", refusal.Message)
	}
	return err
}

func refused(input, format string, args ...any) error {
	return apicode.RefuseInput(input, apicode.InvalidInput, format, args...)
}
