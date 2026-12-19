package agenthistory

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// movedSeanceSession is a seance consult of the session sourceID at sourcePath after it followed
// its parent session's lease loss under SQL storage, as the pinned Oh My Pi writes it
// (session-manager.ts at v18.18.6-sami.20261127-055727, #runParentMoveFollow and
// #moveOffSessionFile): when the parent session parentID does not go on in this process — an
// OMP_SESSION_EXCLUSIVE=1 parent, which every Legion resume is, stops instead of moving off
// (#stopExclusive), and its holder lookup may take 2 s against the follow's 1 s wait — the
// consult forks to a session of its own beside the parent's file, with a new id and parentSession
// naming the parent, and carries the rest of its header, the consulted session's title and
// seanceSource among them, and every entry it held, the consulted session's envoy-role-claim
// among them.
func movedSeanceSession(id, parentID, sourceID, sourcePath, title, claimed string) string {
	header := fmt.Sprintf(`{"type":"session","id":%q,"timestamp":%q,"parentSession":%q,"version":3,"cwd":"/work","title":%q,"titleSource":"auto","seanceSource":%q}`,
		id, headerTime.Add(72*time.Hour).Format("2006-01-02T15:04:05.000Z"), parentID, title, sourcePath)
	return header + "\n" +
		`{"type":"message","id":"m1","parentId":null,"message":{"role":"user","content":"Go."}}` + "\n" +
		fmt.Sprintf(`{"type":"custom","customType":"envoy-role-claim","data":{"role":%q,"session_id":%q,"client_instance_id":"ci-source"},"id":"c1","parentId":"m1"}`, claimed, sourceID) + "\n" +
		`{"type":"message","id":"m2","parentId":"c1","message":{"role":"user","content":"What did this session decide about the retry?"}}` + "\n"
}

// Under Oh My Pi's session table, a seance consult forked beside its parent session's file after
// the parent lost its lease lies in no session's directory, and still carries the consulted
// agent's title, role claim and its own seanceSource: it is the consulting architect's subagent,
// never the consulted tester's own conversation, so the backfill skips it with one log line naming
// its path, and still records the consulted session. Under session files no subagent follows its
// parent (only a store that claims a subagent's transcript under its parent's lease does), so this
// layout is the table's alone.
func TestBackfillSkipsASeanceConsultThatMovedBesideItsParentSession(t *testing.T) {
	tester := string(token(t, "LEGION-7", claim.RoleTester))
	architect := string(token(t, "LEGION-1", claim.RoleArchitect))
	const title = "Legion tester · LEGION-7"
	st, dsn := migratedStore(t)
	ctx := context.Background()
	const root = "/home/legion/.omp/agent/sessions/--work--/"
	sourcePath := root + "ses-tester.jsonl"
	architectPath := root + "ses-architect.jsonl"
	movedPath := root + "ses-seance-moved.jsonl"
	conn, err := ompsessions.ConnectURL(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	for path, content := range map[string]string{
		sourcePath:    ompSession("ses-tester", title, "", tester),
		architectPath: ompSession("ses-architect", "Legion architect · LEGION-1", "", architect),
		movedPath:     movedSeanceSession("ses-seance-moved", "ses-architect", "ses-tester", sourcePath, title, tester),
	} {
		if _, err := ompsessions.Import(ctx, conn, path, []byte(content), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	log := &logs{}
	b := Backfill{Project: legionProject, Store: st, Now: func() time.Time { return backfillNow }, Log: log.logger()}
	if err := b.Table(ctx, conn); err != nil {
		t.Fatal(err)
	}
	if got, found, err := st.AgentConversation(ctx, "ses-seance-moved"); err != nil {
		t.Fatal(err)
	} else if found {
		t.Errorf("the seance consult that moved beside its parent session was recorded as the tester's conversation, %+v; want it skipped as the architect's subagent", got)
	}
	if lines := log.lines("path="+movedPath, "skipped a session"); len(lines) != 1 {
		t.Errorf("log lines skipping %s = %d, want one:\n%s", movedPath, len(lines), strings.Join(log.lines(), "\n"))
	}
	got, found, err := st.AgentConversation(ctx, "ses-tester")
	if err != nil {
		t.Fatal(err)
	}
	if !found || got.Source != store.ConversationScanned || got.Location != sourcePath || string(got.Token) != tester {
		t.Errorf("the consulted tester session: %+v (found %t), want it recorded as the tester's scanned conversation at %s", got, found, sourcePath)
	}
}
