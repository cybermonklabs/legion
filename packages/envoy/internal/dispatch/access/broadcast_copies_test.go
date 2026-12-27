package access

import (
	"context"
	"testing"
)

// A broadcast is one person's post to many sessions, a conversation of no project with each, so a
// viewer that is not open reads it only where it sees every session it went to (BroadcastClause).
// Release 1 writes a broadcast's copies as comments, each the post of its recipient's direct
// conversation, and a base process writes them as messages, which the mirror carries to comments
// under the same ids. bob, the restricted member, sees ses_priv, which acted in PRIV, and not
// ses_pub, which acted in PUB alone: he reads his broadcast to ses_priv in either form, and neither
// form of his broadcast to ses_priv and ses_pub, whose copy to ses_pub he cannot see.
func TestARestrictedViewerSeesNoBroadcastWhoseCopiesItCannotSee(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into session_projects_filled default values;
		insert into session_projects (session_id, project_key) values ('ses_priv', 'PRIV'), ('ses_pub', 'PUB');
	`); err != nil {
		t.Fatalf("seed the sessions' projects: %v", err)
	}
	const bobActor = `{"kind":"user","id":"bob@other.example"}`
	writes := map[string]string{
		"release 1": `insert into comments (author, body, direct_session_id, broadcast_id, broadcast_position, send_key_form)
			values ($1, 'Stand down.', $2, $3, $4, 'message')`,
		"the base": `insert into messages (author, body, target, broadcast_id, broadcast_position)
			values ($1, 'Stand down.', 'session:' || $2, $3, $4)`,
	}
	viewer, err := Resolve(ctx, database.Pool, cookie(bob))
	if err != nil {
		t.Fatalf("resolve bob: %v", err)
	}
	for writer, write := range writes {
		for _, broadcast := range []struct {
			recipients []string
			sees       bool
		}{
			{[]string{"ses_priv"}, true},
			{[]string{"ses_priv", "ses_pub"}, false},
		} {
			var id string
			if err := database.Pool.QueryRow(ctx, `insert into broadcasts (author, body, delivery) values ($1, 'Stand down.', 'btw') returning id`,
				bobActor).Scan(&id); err != nil {
				t.Fatalf("write bob's broadcast: %v", err)
			}
			for position, recipient := range broadcast.recipients {
				if _, err := database.Pool.Exec(ctx, write, bobActor, recipient, id, position); err != nil {
					t.Fatalf("write %s's copy of bob's broadcast to %s: %v", writer, recipient, err)
				}
			}
			var sees bool
			if err := database.Pool.QueryRow(ctx, `select `+BroadcastClause("$2::uuid", "$1"), viewerArg(t, viewer), id).Scan(&sees); err != nil {
				t.Fatalf("read bob's broadcast: %v", err)
			}
			if sees != broadcast.sees {
				t.Errorf("bob reads his broadcast to %v that %s wrote = %t, want %t", broadcast.recipients, writer, sees, broadcast.sees)
			}
		}
	}
}
