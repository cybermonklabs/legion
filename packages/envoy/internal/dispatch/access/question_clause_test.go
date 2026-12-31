package access

import "testing"

func TestAQuestionOutsideAnyProjectPassesItsPersonAtTheSignInAndTheSessionThatAsked(t *testing.T) {
	database := seedAccess(t)
	for _, reader := range []struct {
		name, viewer string
		passes       bool
	}{
		{"the person at the sign-in", `{"person": "alice@example.com", "at_sign_in": true, "open": true, "sees": ["PUB"], "private": true}`, true},
		{"the session that asked", `{"person": "alice@example.com", "session": "ses-asked", "open": true, "sees": ["PUB"], "private": true, "lists": ["PUB"]}`, true},
		{"another session", `{"person": "alice@example.com", "session": "ses-other", "open": true, "sees": ["PUB"], "private": true, "lists": ["PUB"]}`, false},
		{"a token that lists nothing", `{"person": "alice@example.com", "open": true, "sees": ["PUB"], "private": true, "lists": []}`, false},
		{"a restricted member's token while every project is public", `{"person": "bob@other.example", "open": false, "sees": ["PUB"], "private": false, "lists": ["PUB"]}`, true},
		{"the server", `{"all": true, "sees": [], "private": true}`, true},
		{"a viewer that says nothing", `{}`, false},
	} {
		var passes bool
		if err := database.Pool.QueryRow(t.Context(), `select `+QuestionClause("question", "$1")+`
			from (select null::text as project_key, null::text[] as parties, '{"kind": "session", "id": "ses-asked"}'::jsonb as made_by) question`, reader.viewer).Scan(&passes); err != nil {
			t.Fatalf("%s: %v", reader.name, err)
		}
		if passes != reader.passes {
			t.Errorf("%s reads the question: %t, want %t", reader.name, passes, reader.passes)
		}
	}
}
