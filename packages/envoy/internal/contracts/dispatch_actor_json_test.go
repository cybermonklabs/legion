package contracts

import (
	"strings"
	"testing"
)

func TestRedactDispatchActorsHidesEveryNestedSessionActorAndNothingElse(t *testing.T) {
	t.Parallel()
	const (
		system    = `{"kind":"system","id":"dispatch"}`
		hidden    = `{"kind":"session","id":"private-writer","project":"PRIV","owner":"private-owner","origin":{"cwd":"/private","session_title":"Private title"},"act":{"session":"private-writer"}}`
		spaced    = `{"id": "private-writer", "kind" : "session", "project": "PRIV"}`
		delegated = `{"kind":"session","id":"public-writer","project":"PUB","act":{"session":"legion-daemon:PRIV"}}`
		nested    = `{"kind":"session","project":"PRIV","act":{"session":"x","by":{"kind":"session","project":"PRIV"}}}`
		unread    = `{"kind":"session","id":7}`
		visible   = `{"kind":"session","id":"public-writer","project":"PUB"},{"kind":"session","id":"unplaced"},{"kind":"user","id":"alice","project":"PRIV"}`
		quoted    = `"Readable \"text\" {\"kind\":\"session\",\"project\":\"PRIV\"} \\"`
		escaped   = `{"\u006bind":"\u0073ession","id":"private-writer","project":"PRIV"}`
	)
	conceal := strings.NewReplacer(hidden, system, spaced, system, delegated, system, nested, system, unread, system)
	escapedActor, changed, err := RedactDispatchActors([]byte(escaped), "", func(project string) bool { return project != "PRIV" })
	if err != nil || !changed || string(escapedActor) != system {
		t.Fatalf("escaped actor changed=%t (%v): %s", changed, err, escapedActor)
	}
	for _, event := range []struct{ kind, payload string }{
		{"comment.created", `{"id":"c","body":` + quoted + `,"author":` + hidden + `,"resolved_by":null,"deleted_by":` + spaced + `}`},
		{"comment.edited", `{"id":"c","author":` + hidden + `,"reply_block":{"text":` + quoted + `,"deleted_by":` + delegated + `}}`},
		{"ask.opened", `{"id":"a","kind":"question","question":` + quoted + `,"author":` + hidden + `}`},
		{"ask.answered", `{"id":"a","kind":"question","author":` + hidden + `,"answer":{"actor":` + nested + `,"text":` + quoted + `}}`},
		{"message.created", `{"id":"m","body":` + quoted + `,"author":` + hidden + `,"seen":[` + visible + `]}`},
		{"suggestion.accepted", `{"id":"s","body":` + quoted + `,"author":` + delegated + `,"resolved_by":` + hidden + `}`},
		{"issue.created", `{"key":"PUB-1","title":` + quoted + `,"created_by":` + hidden + `,"claim":{"actor":` + spaced + `}}`},
		{"artifact.updated", `{"artifact":{"name":` + quoted + `,"created_by":` + hidden + `,"versions":[{"witnesses":[` + hidden + `,` + visible + `,` + unread + `]}]}}`},
	} {
		t.Run(event.kind, func(t *testing.T) {
			t.Parallel()
			sees := func(project string) bool { return project == "PUB" }
			got, changed, err := RedactDispatchActors([]byte(event.payload), "PUB", sees)
			if want := conceal.Replace(event.payload); err != nil || !changed || string(got) != want {
				t.Fatalf("changed=%t (%v)\n got %s\nwant %s", changed, err, got, want)
			}
			if again, changed, err := RedactDispatchActors(got, "PUB", sees); err != nil || changed || string(again) != string(got) {
				t.Fatalf("a second pass changed the answer: changed=%t (%v) %s", changed, err, again)
			}
		})
	}
	for name, sees := range map[string]func(string) bool{
		"a reader of the private project": func(string) bool { return true },
		"an event of the private project": func(project string) bool { return project != "PRIV" },
	} {
		payload := []byte(`{"author":` + hidden + `,"seen":[` + visible + `]}`)
		if got, changed, err := RedactDispatchActors(payload, "PRIV", sees); err != nil || changed || &got[0] != &payload[0] {
			t.Errorf("%s: changed=%t (%v) %s, want the bytes themselves", name, changed, err, got)
		}
	}
	for _, malformed := range []string{`{"author":{"kind":"session"`, `{"author":{"kind":"session"}}}`} {
		if got, _, err := RedactDispatchActors([]byte(malformed), "", func(string) bool { return true }); err == nil {
			t.Errorf("malformed JSON was answered: %s", got)
		}
	}
}
