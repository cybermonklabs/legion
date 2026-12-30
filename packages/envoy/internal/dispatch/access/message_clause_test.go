package access

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestADirectMessageIsReadByTheProjectOfItsSessionAndElseByItsParties(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `
		insert into agent_sessions (id, project_key, placed_by_broker, person, target_project_keys) values
			('ses_priv', 'PRIV', true, 'carol@example.com', '{PRIV}'), ('ses_pub', 'PUB', true, 'carol@example.com', '{PUB}');
		insert into messages (target, author, body) values
			('session:ses_priv', '{"kind":"user","id":"carol@example.com"}', 'private'),
			('session:ses_pub', '{"kind":"user","id":"carol@example.com"}', 'public'),
			('session:ses_unplaced', '{"kind":"user","id":"carol@example.com"}', 'of no project'),
			('session:ses_unplaced', '{"kind":"user","id":"bob@other.example"}', 'of no project, by the limited member')`); err != nil {
		t.Fatal(err)
	}
	storetest.AsFilled(t, database)
	viewers := map[string]model.Viewer{"the server": *model.ServerViewer}
	for name, actor := range map[string]model.Actor{"outside": cookie(alice), "limited, inside": cookie(bob), "inside": cookie(carol)} {
		viewer, err := Resolve(ctx, database.Pool, actor)
		if err != nil {
			t.Fatal(err)
		}
		viewers[name] = viewer
	}
	for _, message := range []struct {
		body, project string
		readers       map[string]bool
	}{
		{"private", "PRIV", map[string]bool{"the server": true, "inside": true, "limited, inside": true}},
		{"public", "PUB", map[string]bool{"the server": true, "inside": true, "outside": true}},
		{"of no project", "", map[string]bool{"the server": true, "inside": true, "outside": true}},
		{"of no project, by the limited member", "", map[string]bool{"the server": true, "inside": true, "outside": true, "limited, inside": true}},
	} {
		for name, viewer := range viewers {
			var project string
			var passes bool
			if err := database.Pool.QueryRow(ctx, `select coalesce(m.project_key, ''), `+MessageClause("m", "$1")+` from messages m where m.body = $2`,
				viewerArg(t, viewer), message.body).Scan(&project, &passes); err != nil {
				t.Fatalf("%s reads the message %q: %v", name, message.body, err)
			}
			if project != message.project {
				t.Fatalf("the message %q is stored under the project %q, want %q", message.body, project, message.project)
			}
			if passes != message.readers[name] {
				t.Errorf("%s reads the message %q: %t, want %t", name, message.body, passes, message.readers[name])
			}
		}
	}
}
