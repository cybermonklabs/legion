package access

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestSessionSightIntersectsCredentialWithEveryTiedPerson(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, visibility)
		 values ('PRIV', 'Private', 'alice', 'private'), ('PUB', 'Public', 'alice', 'public')`,
		`insert into people (email, member_kind)
		 values ('member@example.test', 'full'), ('outsider@example.test', 'full'),
		        ('restricted@example.test', 'restricted')`,
		`insert into project_access (project_key, principal_kind, principal, added_by)
		 values ('PRIV', 'person', 'member@example.test', '{"kind":"user","id":"alice"}')`,
		`insert into agent_sessions (id, project_key, listed_projects)
		 values ('own', 'PRIV', '{}'), ('listed', null, '{PRIV}'), ('two_people', null, '{PRIV}'),
		        ('unlisted', null, '{}'), ('restricted', null, '{}')`,
		`insert into session_owners (session_id, login)
		 values ('listed', 'member@example.test'), ('two_people', 'member@example.test'),
		        ('two_people', 'outsider@example.test'), ('unlisted', 'member@example.test'),
		        ('restricted', 'restricted@example.test')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed session sight: %v", err)
		}
	}
	sight, err := accessrule.ReadSessionSight(ctx, database.Pool,
		[]string{"own", "listed", "two_people", "unlisted", "restricted", "unknown"},
		[]string{"PRIV", "PUB", "ABSENT"})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		session, project string
		want             bool
	}{
		{"own", "PRIV", true},
		{"listed", "PRIV", true},
		{"two_people", "PRIV", false},
		{"unlisted", "PRIV", false},
		{"unknown", "PRIV", false},
		{"unknown", "PUB", true},
		{"restricted", "PUB", false},
		{"own", "ABSENT", false},
	} {
		if got := sight.Sees(test.session, test.project); got != test.want {
			t.Errorf("session %s sees project %s = %t, want %t", test.session, test.project, got, test.want)
		}
	}
}
