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

// TestRedactDispatchActorsEmptiesTheSessionThatRepeatsAHiddenActor: a check result holds its recorder as an actor and,
// beside it, that session's id as text.
func TestRedactDispatchActorsEmptiesTheSessionThatRepeatsAHiddenActor(t *testing.T) {
	t.Parallel()
	const (
		hidden = `{"kind":"session","id":"private-writer","project":"PRIV"}`
		shown  = `{"kind":"session","id":"public-writer","project":"PUB"}`
		system = `{"kind":"system","id":"dispatch"}`
	)
	sees := func(project string) bool { return project == "PUB" }
	for _, row := range []struct{ name, stored, want string }{
		{"before the actor", `{"results":[{"session":"private-writer","actor":` + hidden + `,"verdict":"pass"}]}`,
			`{"results":[{"session":"","actor":` + system + `,"verdict":"pass"}]}`},
		{"after the actor", `{"actor":` + hidden + `, "session" : "private-writer"}`, `{"actor":` + system + `, "session" : ""}`},
		{"an escaped id", `{"session":"private\u002dwriter","actor":` + hidden + `}`, `{"session":"","actor":` + system + `}`},
		{"an actor that gives no id", `{"session":"private-writer","actor":{"kind":"session","id":7}}`, `{"session":"","actor":` + system + `}`},
		{"the text of a visible actor beside a hidden one", `{"session":"public-writer","actor":` + shown + `,"requested_by":` + hidden + `}`,
			`{"session":"public-writer","actor":` + shown + `,"requested_by":` + system + `}`},
		{"a session in an object around the actor's own", `{"session":"private-writer","result":{"actor":` + hidden + `}}`,
			`{"session":"private-writer","result":{"actor":` + system + `}}`},
		{"no session", `{"session":null,"actor":` + hidden + `}`, `{"session":null,"actor":` + system + `}`},
	} {
		got, changed, err := RedactDispatchActors([]byte(row.stored), "", sees)
		if err != nil || !changed || string(got) != row.want {
			t.Errorf("%s: changed=%t (%v)\n got %s\nwant %s", row.name, changed, err, got, row.want)
		}
	}
	for name, stored := range map[string]string{
		"a visible recorder": `{"session":"public-writer","actor":` + shown + `}`,
		"a person's result":  `{"session":"","actor":{"kind":"user","id":"alice"}}`,
	} {
		payload := []byte(stored)
		if got, changed, err := RedactDispatchActors(payload, "", sees); err != nil || changed || &got[0] != &payload[0] {
			t.Errorf("%s: changed=%t (%v) %s, want the bytes themselves", name, changed, err, got)
		}
	}
}
