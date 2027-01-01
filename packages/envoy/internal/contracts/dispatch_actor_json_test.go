package contracts

import (
	"strings"
	"testing"
)

func everyAgent(string) bool { return true }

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
	escapedActor, changed, err := RedactDispatchActors([]byte(escaped), "", func(project string) bool { return project != "PRIV" }, everyAgent)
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
			got, changed, err := RedactDispatchActors([]byte(event.payload), "PUB", sees, everyAgent)
			if want := conceal.Replace(event.payload); err != nil || !changed || string(got) != want {
				t.Fatalf("changed=%t (%v)\n got %s\nwant %s", changed, err, got, want)
			}
			if again, changed, err := RedactDispatchActors(got, "PUB", sees, everyAgent); err != nil || changed || string(again) != string(got) {
				t.Fatalf("a second pass changed the answer: changed=%t (%v) %s", changed, err, again)
			}
		})
	}
	for name, sees := range map[string]func(string) bool{
		"a reader of the private project": func(string) bool { return true },
		"an event of the private project": func(project string) bool { return project != "PRIV" },
	} {
		payload := []byte(`{"author":` + hidden + `,"seen":[` + visible + `]}`)
		if got, changed, err := RedactDispatchActors(payload, "PRIV", sees, everyAgent); err != nil || changed || &got[0] != &payload[0] {
			t.Errorf("%s: changed=%t (%v) %s, want the bytes themselves", name, changed, err, got)
		}
	}
	for _, malformed := range []string{`{"author":{"kind":"session"`, `{"author":{"kind":"session"}}}`} {
		if got, _, err := RedactDispatchActors([]byte(malformed), "", func(string) bool { return true }, everyAgent); err == nil {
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
		got, changed, err := RedactDispatchActors([]byte(row.stored), "", sees, everyAgent)
		if err != nil || !changed || string(got) != row.want {
			t.Errorf("%s: changed=%t (%v)\n got %s\nwant %s", row.name, changed, err, got, row.want)
		}
	}
	for name, stored := range map[string]string{
		"a visible recorder": `{"session":"public-writer","actor":` + shown + `}`,
		"a person's result":  `{"session":"","actor":{"kind":"user","id":"alice"}}`,
	} {
		payload := []byte(stored)
		if got, changed, err := RedactDispatchActors(payload, "", sees, everyAgent); err != nil || changed || &got[0] != &payload[0] {
			t.Errorf("%s: changed=%t (%v) %s, want the bytes themselves", name, changed, err, got)
		}
	}
}

// TestDispatchAgentsAreHiddenWhereverATextNamesThem: a text names an agent in more places than a session actor. An answer
// that an agent gave for a person still says that an agent gave it.
func TestDispatchAgentsAreHiddenWhereverATextNamesThem(t *testing.T) {
	t.Parallel()
	const (
		hidden = `{"kind":"session","id":"private-writer"}`
		shown  = `{"kind":"session","id":"public-writer"}`
		system = `{"kind":"system","id":"dispatch"}`
	)
	hides := func(actor DispatchWorkflowActor) bool { return actor.ID == "private-writer" }
	for _, row := range []struct{ name, stored, want string }{
		{name: "the act of a person",
			stored: `{"act":{"session":"private-writer","session_proven":true,"token_id":"t1","token_name":"architect","scopes":["person"]},"origin":{"session_title":"Private","cwd":"/private"},"kind":"user","id":"alice"}`,
			want:   `{"act":{"session":"dispatch"},"kind":"user","id":"alice"}`},
		{name: "the act of an answer's user",
			stored: `{"answer":{"id":"b1","user":"bob","selected":["Yes"],"act":{"session":"private-writer","token_name":"architect"}}}`,
			want:   `{"answer":{"id":"b1","user":"bob","selected":["Yes"],"act":{"session":"dispatch"}}}`},
		{name: "the act of the answer before it",
			stored: `{"answer":{"user":"alice","selected":[]},"previous_answer":{"user":"bob","selected":[],"act":{"session":"private-writer","session_proven":true}}}`,
			want:   `{"answer":{"user":"alice","selected":[]},"previous_answer":{"user":"bob","selected":[],"act":{"session":"dispatch"}}}`},
		{name: "the session beside a person who acted through it",
			stored: `{"session":"private-writer","actor":{"kind":"user","id":"alice","act":{"session":"private-writer"}}}`,
			want:   `{"session":"","actor":{"kind":"user","id":"alice","act":{"session":"dispatch"}}}`},
		{name: "the token that an answer went through",
			stored: `{"through_token":{"session":"private-writer","token_name":"architect","scopes":[]}}`,
			want:   `{"through_token":{"session":"dispatch","token_name":"architect","scopes":[]}}`},
		{name: "the agent of a definition",
			stored: `{"agent":{"state":"waiting","session":"private-writer","question":"What is it?"}}`,
			want:   `{"agent":{"state":"waiting","session":"dispatch","question":"What is it?"}}`},
		{name: "one of a version's authors",
			stored: `{"authors":[` + shown + `, ` + hidden + `,{"kind":"user","id":"alice"}],"number":2}`,
			want:   `{"authors":[` + shown + `,{"kind":"user","id":"alice"}],"number":2}`},
		{name: "every author of a version", stored: `[{"authors":[` + hidden + `]},{"by":[` + hidden + `]}]`, want: `[{"authors":[]},{"by":[` + system + `]}]`},
		{name: "an author of a list within the list, past the outer list's end",
			stored: `{"authors":[[null,` + hidden + `],` + shown + `]}`, want: `{"authors":[` + shown + `]}`},
		{name: "an actor that holds another", stored: `{"kind":"session","id":"public-writer","for":` + hidden + `}`, want: `{"kind":"session","id":"public-writer","for":` + system + `}`},
	} {
		stored := []byte(row.stored)
		agents, err := FindDispatchAgents(stored)
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		got, changed := agents.Hide(hides)
		if !changed || string(got) != row.want {
			t.Errorf("%s: changed=%t\n got %s\nwant %s", row.name, changed, got, row.want)
		}
		if string(stored) != row.stored {
			t.Errorf("%s: hiding an agent changed the text that other readers share: %s", row.name, stored)
		}
	}
	const sent = `{"id":"f1","session_id":"private-writer","created_by":{"kind":"user","id":"alice"}}`
	files, err := FindDispatchAgents([]byte(sent))
	if err != nil {
		t.Fatal(err)
	}
	if got, changed := files.Hide(hides); changed || string(got) != sent {
		t.Errorf("a file that a person sent to a hidden agent lost its address: %t %s", changed, got)
	}
	const visible = `{"session":"public-writer","agent":{"session":"public-writer"},"authors":[` + shown + `],"user":"bob","act":{"session":"public-writer","session_proven":true}}`
	agents, err := FindDispatchAgents([]byte(visible))
	if err != nil {
		t.Fatal(err)
	}
	if got, changed := agents.Hide(hides); changed || string(got) != visible {
		t.Errorf("a text that names a visible agent alone changed: %t %s", changed, got)
	}
}

func TestAnAgentWhoseIDStandsAloneIsNamedOnlyToThoseWhoSeeIt(t *testing.T) {
	t.Parallel()
	const person = `{"kind":"user","id":"alice","act":{"session":"ID","session_proven":true,"title":"Private title","token_name":"architect","scopes":["person"]}}`
	const hidden = `{"kind":"user","id":"alice","act":{"session":"dispatch"}}`
	const through = `{"kind":"session","id":"public-writer","project":"PUB","act":{"session":"ID","session_proven":true}}`
	named := func(text, id string) string { return strings.ReplaceAll(text, "ID", id) }
	for _, row := range []struct{ name, stored, want string }{
		{"another agent for a person", named(person, "other"), hidden},
		{"the reader for a person", named(person, "reader"), named(person, "reader")},
		{"the daemon of a visible project for a person", named(person, "legion-daemon:PUB"), named(person, "legion-daemon:PUB")},
		{"the daemon of a hidden project for a person", named(person, "legion-daemon:PRIV"), hidden},
		{"another agent for a visible agent", named(through, "other"), `{"kind":"session","id":"public-writer","project":"PUB","act":{"session":"dispatch"}}`},
		{"a visible agent for itself", named(through, "public-writer"), named(through, "public-writer")},
		{"what is hidden already", hidden, hidden},
		{"a real agent named dispatch for a person", named(person, "dispatch"), hidden},
		{"a visible author with a foreign act beside a hidden author",
			`{"authors":[{"kind":"session","id":"public-writer","project":"PUB","act":{"session":"other","session_proven":true}},{"kind":"session","id":"private-writer","project":"PRIV"}]}`,
			`{"authors":[{"kind":"session","id":"public-writer","project":"PUB","act":{"session":"dispatch"}}]}`},
	} {
		got, changed, err := RedactDispatchActors([]byte(row.stored), "PUB", func(project string) bool { return project == "PUB" }, func(id string) bool { return id == "reader" })
		if err != nil || string(got) != row.want || changed != (row.stored != row.want) {
			t.Errorf("%s: changed=%t, %v\n got %s\nwant %s", row.name, changed, err, got, row.want)
		}
		if err == nil {
			again, changed, err := RedactDispatchActors(got, "PUB", func(project string) bool { return project == "PUB" }, func(id string) bool { return id == "reader" })
			if err != nil || changed || string(again) != row.want {
				t.Errorf("%s: second pass changed=%t, %v: %s", row.name, changed, err, again)
			}
		}
	}
}

func TestAHiddenAgentKeepsItsIDAndLosesItsOrigin(t *testing.T) {
	t.Parallel()
	const (
		hidden = `{"kind":"session","id":"private-writer","owner":"alice","origin":{"cwd":"/private","session_title":"Private title"},"project":"PRIV","proven":true}`
		bare   = `{"kind":"session","id":"private-writer","owner":"alice","proven":true}`
		shown  = `{"kind":"session","id":"public-writer","origin":{"cwd":"/public"},"project":"PUB"}`
	)
	hides := func(actor DispatchWorkflowActor) bool { return actor.ID == "private-writer" }
	for _, row := range []struct{ name, stored, want string }{
		{"every actor of an answer", `{"author":` + hidden + `, "body":"Read \"me\"","resolved_by":` + shown + `,"seen":[` + hidden + `,` + shown + `]}`,
			`{"author":` + bare + `, "body":"Read \"me\"","resolved_by":` + shown + `,"seen":[` + bare + `,` + shown + `]}`},
		{"an agent in an object of the payload", `{"source":{"name":"quay","created_by":` + hidden + `}}`, `{"source":{"name":"quay","created_by":` + bare + `}}`},
		{"a project alone", `{"kind":"session","id":"private-writer","project":"PRIV"}`, `{"kind":"session","id":"private-writer"}`},
		{"an actor that holds another", `{"kind":"session","id":"private-writer","origin":{"cwd":"/private"},"for":` + hidden + `}`,
			`{"kind":"session","id":"private-writer","for":` + bare + `}`},
		{"a hidden actor in a visible one", `{"kind":"session","id":"public-writer","origin":{"cwd":"/public"},"for":` + hidden + `}`,
			`{"kind":"session","id":"public-writer","origin":{"cwd":"/public"},"for":` + bare + `}`},
		{"an object that does not decode", `[{"kind":"session","id":7,"origin":{"cwd":"/private"}}]`, `[{"kind":"session","id":7}]`},
		{"an escaped name", `{"kind":"session","id":"private-writer","\u006frigin":{"cwd":"/private"}}`, `{"kind":"session","id":"private-writer"}`},
		{"a person through an agent",
			`{"act":{"session":"private-writer","session_proven":true,"title":"Private title","token_id":"t1","token_name":"architect","scopes":["person"]},"origin":{"cwd":"/private"},"kind":"user","id":"alice"}`,
			`{"act":{"session":"private-writer","session_proven":true},"kind":"user","id":"alice"}`},
		{"a visible agent through a hidden one",
			`{"kind":"session","id":"public-writer","origin":{"cwd":"/public"},"act":{"session":"private-writer","title":"Private title"}}`,
			`{"kind":"session","id":"public-writer","origin":{"cwd":"/public"},"act":{"session":"private-writer"}}`},
		{"nothing hidden", `{"author":` + shown + `}`, `{"author":` + shown + `}`},
		{"a hidden agent without an origin", `{"author":` + bare + `,"act":null}`, `{"author":` + bare + `,"act":null}`},
		{"the daemon of a hidden project", `{"author":{"kind":"session","id":"legion-daemon:PRIV","service":"legion","proven":true},"body":"Done"}`,
			`{"author":{"kind":"system","id":"dispatch"},"body":"Done"}`},
		{"the daemon of a visible project", `{"author":{"kind":"session","id":"legion-daemon:PUB"}}`, `{"author":{"kind":"session","id":"legion-daemon:PUB"}}`},
		{"a visible agent that a hidden project's daemon started",
			`{"kind":"session","id":"public-writer","origin":{"cwd":"/public"},"act":{"session":"legion-daemon:PRIV","session_proven":true}}`,
			`{"kind":"session","id":"public-writer","origin":{"cwd":"/public"},"act":{"session":"dispatch"}}`},
		{"a hidden agent that a hidden project's daemon started",
			`{"kind":"session","id":"private-writer","origin":{"cwd":"/private"},"project":"PRIV","act":{"session":"legion-daemon:PRIV"}}`,
			`{"kind":"session","id":"private-writer","act":{"session":"dispatch"}}`},
		{"a person through a hidden project's daemon", `{"kind":"user","id":"alice","act":{"session":"legion-daemon:PRIV","scopes":["person"]}}`,
			`{"kind":"user","id":"alice","act":{"session":"dispatch"}}`},
		{"a token of a hidden project's daemon", `{"through_token":{"session":"legion-daemon:PRIV","name":"runs"}}`, `{"through_token":{"session":"dispatch","name":"runs"}}`},
		{"an id beside the daemon that it repeats", `{"session":"legion-daemon:PRIV","actor":{"kind":"session","id":"legion-daemon:PRIV"}}`,
			`{"session":"","actor":{"kind":"system","id":"dispatch"}}`},
		{"the id of a daemon alone", `{"claimant":"legion-daemon:PRIV","followers":[{"session_id":"legion-daemon:PUB"},{"session":"legion-daemon:PRIV"}],"body":"legion-daemon:PRIV ended"}`,
			`{"claimant":"dispatch","followers":[{"session_id":"legion-daemon:PUB"},{"session":"dispatch"}],"body":"legion-daemon:PRIV ended"}`},
	} {
		agents, err := FindDispatchAgents([]byte(row.stored))
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		if got := agents.HideOrigins(hides, func(project string) bool { return project == "PUB" }); string(got) != row.want {
			t.Errorf("%s\n got %s\nwant %s", row.name, got, row.want)
		}
	}
}
