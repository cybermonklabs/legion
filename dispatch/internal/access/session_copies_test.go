package access

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func seedLoginSessions(t *testing.T) *store.Store {
	t.Helper()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into agent_sessions (id, person, target_project_keys) values
			('in-pub', 'carol@example.com', '{PUB}'), ('in-other', 'carol@example.com', '{NOPE,OTHER}'), ('in-none', 'carol@example.com', '{}')
	`); err != nil {
		t.Fatalf("use three sessions: %v", err)
	}
	return database
}

func TestALimitedMembersCopyIsOutOfSightOfASessionOfWhichNoLoginNamedItsProject(t *testing.T) {
	database := seedLoginSessions(t)
	for _, test := range []struct {
		name, project string
		login         native.LoginEntry
		out           []string
	}{
		{name: "a full member's, in a project", project: "PUB"},
		{name: "a full member's, in no project"},
		{name: "a limited member's, in a project", project: "PUB", login: "login:PUB", out: []string{"in-none", "in-other", "unknown"}},
		{name: "a limited member's, in no project", login: "login:OTHER,PRIV", out: []string{"in-none", "in-pub", "unknown"}},
		{name: "a limited member's, for nobody", login: "login:", out: []string{"in-none", "in-other", "in-pub", "unknown"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var copies []SessionCopy
			for _, session := range []string{"in-pub", "in-other", "in-none", "unknown"} {
				copies = append(copies, SessionCopy{Session: session, Project: test.project, Login: test.login})
			}
			unseen, err := CopiesOutOfSight(t.Context(), database.Pool, copies)
			if err != nil {
				t.Fatalf("ask which copies are out of sight: %v", err)
			}
			var out []string
			for asked := range unseen {
				out = append(out, asked.Session)
			}
			slices.Sort(out)
			if !slices.Equal(out, test.out) {
				t.Errorf("out of sight are %q, want %q", out, test.out)
			}
		})
	}
}

func TestALimitedMemberReachesOnlyASessionOfWhichALoginNamedAProjectTheySee(t *testing.T) {
	database := seedLoginSessions(t)
	for login, want := range map[string][]string{
		carol: {"in-none", "in-other", "in-pub", "unknown"},
		bob:   {"in-other"},
	} {
		viewer, err := Resolve(t.Context(), database.Pool, cookie(login))
		if err != nil {
			t.Fatalf("resolve %s: %v", login, err)
		}
		var passed []string
		if err := database.Pool.QueryRow(t.Context(), `
			select array_agg(session.id order by session.id collate "C") from unnest('{in-pub,in-other,in-none,unknown}'::text[]) session (id)
			where `+SessionLoginClause("session.id", "$1"), VisibilityArgument(viewer)).Scan(&passed); err != nil {
			t.Fatalf("ask which sessions %s reaches: %v", login, err)
		}
		if !slices.Equal(passed, want) {
			t.Errorf("%s reaches %q, want %q", login, passed, want)
		}
	}
}
