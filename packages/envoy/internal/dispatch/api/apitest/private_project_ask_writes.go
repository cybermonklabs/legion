//go:build testhooks

package apitest

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

const (
	MissingAsk         = "0f8fad5b-d9cb-469f-a165-70867728950e"
	AskFollowerSession = "abcdef0123456789"
)

type AskWrite struct {
	Route, Path, Body, Accept                                 string
	Answered, Followed, Snoozed, Replied, OnFile, Short, Twin bool
}

func (write AskWrite) Name() string {
	name := write.Route + " at " + write.Path
	if write.Body != "" {
		name += " with " + write.Body
	}
	if write.Accept != "" {
		name += " accepting " + write.Accept
	}
	for _, held := range []struct {
		name  string
		holds bool
	}{
		{"answered", write.Answered}, {"followed", write.Followed}, {"snoozed", write.Snoozed}, {"replied", write.Replied},
		{"on a conversation's file", write.OnFile}, {"by its short id", write.Short}, {"beside a second ask of that short id", write.Twin},
	} {
		if held.holds {
			name += ", " + held.name
		}
	}
	return name
}

type AskCaller struct {
	Name            string
	Hidden, Control func(*http.Request)
	Refuses         map[string]apicode.Code
}
