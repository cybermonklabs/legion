package agenthistory

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// seanceSession is a seance consult of the session sourceID at sourcePath as the pinned Oh My Pi
// writes one (packages/coding-agent/src/task/executor.ts calls SessionManager.forkFrom with
// seance: true and the subagent's own session file; session-manager.ts forkFrom, at
// v18.18.6-sami.20261127-055727): a new id, the source's title and titleSource, parentSession
// naming the source's id and seanceSource naming its path, then the source's entries as they
// stand, its envoy-role-claim among them (a seance turns only session_init entries inert), and
// last the consult's own question. pi-envoy and pi-legion return at session_start for a
// subagent's session, so the consult writes no role claim of its own.
func seanceSession(id, sourceID, sourcePath, title, claimed string) string {
	header := fmt.Sprintf(`{"type":"session","version":3,"id":%q,"timestamp":%q,"cwd":"/work","title":%q,"titleSource":"auto","parentSession":%q,"seanceSource":%q}`,
		id, headerTime.Add(48*time.Hour).Format("2006-01-02T15:04:05.000Z"), title, sourceID, sourcePath)
	return header + "\n" +
		`{"type":"message","id":"m1","parentId":null,"message":{"role":"user","content":"Go."}}` + "\n" +
		fmt.Sprintf(`{"type":"custom","customType":"envoy-role-claim","data":{"role":%q,"session_id":%q,"client_instance_id":"ci-source"},"id":"c1","parentId":"m1"}`, claimed, sourceID) + "\n" +
		`{"type":"message","id":"m2","parentId":"c1","message":{"role":"user","content":"What did this session decide about the retry?"}}` + "\n"
}

// A seance consult is a subagent's session that carries the consulted agent's title and role
// claim: Oh My Pi forks it from the consulted session, header title and entries included, and
// the consult's own turns follow. It is the consulting agent's subagent, never the consulted
// agent's own conversation, so the backfill skips it, with one log line naming its path, under
// tmux files, where it lies in the consulting agent's subagent directory, and in Oh My Pi's
// session table alike; the consulted session itself is still recorded. Before the backfill
// stopped skipping every session with a parentSession, a seance consult was skipped as a
// subagent's; a fork or a move of an agent's own session has a parentSession too, so the
// parentSession alone cannot tell the two apart.
func TestBackfillSkipsASeanceConsultOfAnAgentsSession(t *testing.T) {
	tester := string(token(t, "LEGION-7", claim.RoleTester))
	architect := string(token(t, "LEGION-1", claim.RoleArchitect))
	const title = "Legion tester · LEGION-7"
	for _, layout := range []string{"files", "table"} {
		t.Run(layout, func(t *testing.T) {
			st, dsn := migratedStore(t)
			ctx := context.Background()
			root := filepath.Join(t.TempDir(), "sessions")
			if layout == "table" {
				root = "/home/legion/.omp/agent/sessions"
			}
			sourcePath := filepath.Join(root, "--work--", "ses-tester.jsonl")
			architectPath := filepath.Join(root, "--work--", "ses-architect.jsonl")
			seancePath := filepath.Join(root, "--work--", "ses-architect", "ses-seance.jsonl")
			sessions := map[string]string{
				sourcePath:    ompSession("ses-tester", title, "", tester),
				architectPath: ompSession("ses-architect", "Legion architect · LEGION-1", "", architect),
				seancePath:    seanceSession("ses-seance", "ses-tester", sourcePath, title, tester),
			}
			log := &logs{}
			b := Backfill{Project: legionProject, Store: st, Now: func() time.Time { return backfillNow }, Log: log.logger()}
			switch layout {
			case "files":
				for path, content := range sessions {
					if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if err := b.Files(ctx, root); err != nil {
					t.Fatal(err)
				}
			case "table":
				conn, err := ompsessions.ConnectURL(ctx, dsn)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = conn.Close(context.Background()) })
				for path, content := range sessions {
					if _, err := ompsessions.Import(ctx, conn, path, []byte(content), time.Now()); err != nil {
						t.Fatal(err)
					}
				}
				if err := b.Table(ctx, conn); err != nil {
					t.Fatal(err)
				}
			}
			if got, found, err := st.AgentConversation(ctx, "ses-seance"); err != nil {
				t.Fatal(err)
			} else if found {
				t.Errorf("the seance consult of the tester's session was recorded as the tester's conversation, %+v; want it skipped as the architect's subagent", got)
			}
			if lines := log.lines("path="+seancePath, "skipped a session"); len(lines) != 1 {
				t.Errorf("log lines skipping %s = %d, want one:\n%s", seancePath, len(lines), strings.Join(log.lines(), "\n"))
			}
			got, found, err := st.AgentConversation(ctx, "ses-tester")
			if err != nil {
				t.Fatal(err)
			}
			if !found || got.Source != store.ConversationScanned || got.Location != sourcePath || string(got.Token) != tester {
				t.Errorf("the consulted tester session: %+v (found %t), want it recorded as the tester's scanned conversation at %s", got, found, sourcePath)
			}
		})
	}
}
