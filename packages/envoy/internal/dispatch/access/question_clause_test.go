package access

import "testing"

func TestAQuestionOutsideAnyProjectPassesItsPersonAtTheSignInAndTheSessionThatAsked(t *testing.T) {
	database := seedAccess(t)
	const (
		bySession = `{"kind": "session", "id": "ses-asked"}`
		byPerson  = `{"kind": "user", "id": "alice@example.com"}`
		listsNone = `{"person": "alice@example.com", "open": true, "sees": ["PUB"], "private": true, "lists": []}`
	)
	for _, reader := range []struct {
		name, kind, madeBy, viewer string
		passes                     bool
	}{
		{"the person at the sign-in", "interaction", bySession, `{"person": "alice@example.com", "own_sign_in": true, "open": true, "sees": ["PUB"], "private": true}`, true},
		{"the session that asked", "interaction", bySession, `{"person": "alice@example.com", "session": "ses-asked", "open": true, "sees": ["PUB"], "private": true, "lists": ["PUB"]}`, true},
		{"the session that asked, whose list names a project that it doesn't see,", "interaction", bySession, `{"person": "alice@example.com", "session": "ses-asked", "open": true, "sees": ["PUB"], "private": true, "lists": ["PRIV", "PUB"]}`, false},
		{"the session that asked, whose list names a project that nobody made,", "interaction", bySession, `{"person": "alice@example.com", "session": "ses-asked", "open": true, "sees": ["PUB"], "private": true, "lists": ["NOPE", "PUB"]}`, true},
		{"the session that asked, whose token lost a project that it doesn't see,", "interaction", bySession, `{"person": "alice@example.com", "session": "ses-asked", "open": true, "sees": ["PUB"], "private": true, "lists": ["PUB"], "issued": ["PUB", "PRIV"]}`, false},
		{"the session that asked, whose token lost no project,", "interaction", bySession, `{"person": "alice@example.com", "session": "ses-asked", "open": true, "sees": ["PUB"], "private": true, "lists": ["PRIV", "PUB"], "issued": null}`, false},
		{"another session", "interaction", bySession, `{"person": "alice@example.com", "session": "ses-other", "open": true, "sees": ["PUB"], "private": true, "lists": ["PUB"]}`, false},
		{"a session that is named like the login of the person who asked", "interaction", byPerson, `{"person": "alice@example.com", "session": "alice@example.com", "open": true, "sees": ["PUB"], "private": true, "lists": ["PUB"]}`, false},
		{"a token that lists nothing", "interaction", bySession, listsNone, false},
		{"a token that lists nothing, of a node that is no question,", "lens", bySession, listsNone, true},
		{"a restricted member's token while every project is public", "interaction", bySession, `{"person": "bob@other.example", "open": false, "sees": ["PUB"], "private": false, "lists": ["PUB"]}`, false},
		{"a full member's token while every project is public", "interaction", bySession, `{"person": "alice@example.com", "open": true, "sees": ["PUB"], "private": false, "lists": []}`, true},
		{"the server", "interaction", bySession, `{"all": true, "sees": [], "private": true}`, true},
		{"a viewer that says nothing", "interaction", bySession, `{}`, false},
	} {
		var passes bool
		if err := database.Pool.QueryRow(t.Context(), `select `+StoreNodeClause("node", "$1")+`
			from (select $2::text as kind, null::text as project_key, null::text[] as parties, $3::jsonb as made_by) node`,
			reader.viewer, reader.kind, reader.madeBy).Scan(&passes); err != nil {
			t.Fatalf("%s: %v", reader.name, err)
		}
		if passes != reader.passes {
			t.Errorf("%s reads the node: %t, want %t", reader.name, passes, reader.passes)
		}
	}
}
