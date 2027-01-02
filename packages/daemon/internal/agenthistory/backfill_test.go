package agenthistory

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const legionProject = "sjawharlegion"

var (
	headerTime  = time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC)
	backfillNow = time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
)

func token(t *testing.T, issue string, role claim.Role) claim.Token {
	t.Helper()
	tok, err := claim.NewToken(legionProject, issue, role)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

type logs struct{ testlog.Buffer }

func (l *logs) lines(fragments ...string) []string {
	var found []string
	for _, line := range strings.Split(l.String(), "\n") {
		matched := line != ""
		for _, fragment := range fragments {
			matched = matched && strings.Contains(line, fragment)
		}
		if matched {
			found = append(found, line)
		}
	}
	return found
}

func (l *logs) logger() *slog.Logger { return slog.New(slog.NewTextHandler(l, nil)) }

func TestMain(m *testing.M) {
	os.Exit(testpg.Main("legion_agenthistory_test", func() int { return testwait.Run(m) }))
}

func migratedStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	pooled := testpg.Clone(t, "legion_agenthistory_test")
	st, err := store.Open(context.Background(), pooled)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	parsed, err := url.Parse(pooled)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := testdb.DatabaseURL(pooled, strings.TrimPrefix(parsed.Path, "/"))
	if err != nil {
		t.Fatal(err)
	}
	return st, plain
}

func ompSession(id, title, parent, claimed string) string {
	header := fmt.Sprintf(`{"type":"session","version":3,"id":%q,"timestamp":%q,"cwd":"/work"`, id, headerTime.Format("2006-01-02T15:04:05.000Z"))
	if title != "" {
		header += fmt.Sprintf(`,"title":%q,"titleSource":"auto"`, title)
	}
	if parent != "" {
		header += fmt.Sprintf(`,"parentSession":%q`, parent)
	}
	content := header + "}\n" + `{"type":"message","id":"m1","parentId":null,"message":{"role":"user","content":"Go."}}` + "\n"
	if claimed != "" {
		content += fmt.Sprintf(`{"type":"custom","customType":"envoy-role-claim","data":{"role":%q},"id":"c1","parentId":"m1"}`, claimed) + "\n"
	}
	return content
}

type ompCase struct {
	name, id, title, parent, claimed string
	role                             claim.Role
	issue                            string
	skip                             string
}

func ompCases(t *testing.T) []ompCase {
	tester := string(token(t, "LEGION-7", claim.RoleTester))
	return []ompCase{
		{name: "tester", id: "ses-tester", title: "Legion tester · LEGION-7", claimed: tester, role: claim.RoleTester, issue: "LEGION-7"},
		{name: "forked", id: "ses-forked", title: "Legion tester · LEGION-7", parent: "/sessions/--work--/ses-tester.jsonl", claimed: tester,
			role: claim.RoleTester, issue: "LEGION-7"},
		{name: "moved", id: "ses-moved", title: "Legion tester · LEGION-7", parent: "/sessions/--work--/ses-moved-from.jsonl", claimed: tester,
			role: claim.RoleTester, issue: "LEGION-7"},
		{name: "root-architect", id: "ses-architect", title: "Legion architect · LEGION-1", claimed: string(token(t, "LEGION-1", claim.RoleArchitect)),
			role: claim.RoleArchitect, issue: "LEGION-1"},
		{name: "controller", id: "ses-controller", title: "Legion controller · SJAWHARLEGION", claimed: "legion-sjawharlegion-controller",
			skip: "it is a controller's session"},
		{name: "subagent", id: "ses-subagent", title: "Legion tester · LEGION-7", parent: "/sessions/--work--/ses-tester.jsonl", claimed: tester,
			skip: "it is a subagent's session"},
		{name: "mismatched", id: "ses-mismatched", title: "Legion tester · LEGION-7", claimed: string(token(t, "LEGION-7", claim.RoleReviewer)),
			skip: "its envoy-role-claim " + string(token(t, "LEGION-7", claim.RoleReviewer))},
		{name: "unclaimed", id: "ses-unclaimed", title: "Legion tester · LEGION-7", skip: "its envoy-role-claim no role"},
		{name: "untitled", id: "ses-untitled", claimed: tester, skip: "it has no title"},
		{name: "foreign", id: "ses-foreign", title: "Fix the flaky test", claimed: tester, skip: "names no Legion role and issue"},
		{name: "registered", id: "ses-registered", title: "Legion tester · LEGION-7", claimed: tester, role: claim.RoleTester, issue: "LEGION-7"},
	}
}

func registerFirst(t *testing.T, st *store.Store) store.AgentConversation {
	t.Helper()
	registeredAt := backfillNow.Add(-time.Hour)
	row, err := st.RegisterConversation(context.Background(), store.AgentConversation{
		Session: "ses-registered", Project: legionProject, Issue: "LEGION-7", Role: claim.RoleTester, Token: token(t, "LEGION-7", claim.RoleTester),
		Harness: runtime.BackendOmp, Location: "/registered/where.jsonl", StartedAt: registeredAt, RecordedAt: registeredAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func checkOMPBackfill(t *testing.T, st *store.Store, log *logs, cases []ompCase, pathOf func(ompCase) string, registered store.AgentConversation) {
	t.Helper()
	ctx := context.Background()
	for _, c := range cases {
		got, found, err := st.AgentConversation(ctx, c.id)
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case c.id == "ses-registered":
			if !found || got.Source != store.ConversationRegistered || got.Location != registered.Location || !got.StartedAt.Equal(registered.StartedAt) {
				t.Errorf("%s: %+v, want the registration's row %+v untouched", c.name, got, registered)
			}
		case c.skip == "":
			want := store.AgentConversation{Session: c.id, Project: legionProject, Issue: c.issue, Role: c.role, Token: token(t, c.issue, c.role),
				Harness: runtime.BackendOmp, Location: pathOf(c), Source: store.ConversationScanned}
			gotTimes := got
			got.StartedAt, got.RecordedAt = time.Time{}, time.Time{}
			if !found || got != want || !gotTimes.StartedAt.Equal(headerTime) || !gotTimes.RecordedAt.Equal(backfillNow) {
				t.Errorf("%s: %+v (found %t), want %+v started at the header's %v", c.name, gotTimes, found, want, headerTime)
			}
		default:
			if found {
				t.Errorf("%s: recorded %+v, want it skipped", c.name, got)
			}
			if lines := log.lines("path="+pathOf(c), c.skip); len(lines) != 1 {
				t.Errorf("%s: log lines naming %s and %q = %d, want one:\n%s", c.name, pathOf(c), c.skip, len(lines), strings.Join(log.lines(), "\n"))
			}
		}
	}
}

func TestBackfillRecordsTitledOMPSessionFilesAndSkipsTheRest(t *testing.T) {
	st, _ := migratedStore(t)
	registered := registerFirst(t, st)
	dir := filepath.Join(t.TempDir(), "sessions")
	cases := ompCases(t)
	pathOf := func(c ompCase) string {
		if c.name == "subagent" {
			return filepath.Join(dir, "--work--", "ses-tester", c.id+".jsonl")
		}
		return filepath.Join(dir, "--work--", c.id+".jsonl")
	}
	for _, c := range cases {
		if err := os.MkdirAll(filepath.Dir(pathOf(c)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pathOf(c), []byte(ompSession(c.id, c.title, c.parent, c.claimed)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	log := &logs{}
	b := Backfill{Project: legionProject, Store: st, Now: func() time.Time { return backfillNow }, Log: log.logger()}
	if err := b.Files(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	checkOMPBackfill(t, st, log, cases, pathOf, registered)

	if err := b.Files(context.Background(), filepath.Join(t.TempDir(), "absent")); err != nil {
		t.Errorf("Files of a directory that does not exist = %v, want nothing to do", err)
	}
}

func TestBackfillRecordsNumberedAgentTokenAndSkipsMismatchedClaims(t *testing.T) {
	t.Parallel()
	st, _ := migratedStore(t)
	dir := t.TempDir()
	cases := []struct {
		id    string
		token claim.Token
		valid bool
	}{
		{"ses-implementer", "legion-sjawharlegion-legion-7-implementer", true},
		{"ses-implementer-2", "legion-sjawharlegion-legion-7-implementer-2", true},
		{"ses-other-role", "legion-sjawharlegion-legion-7-reviewer-2", false},
		{"ses-other-issue", "legion-sjawharlegion-legion-8-implementer-2", false},
		{"ses-other-project", "legion-otherproject-legion-7-implementer-2", false},
		{"ses-malformed", "implementer-2", false},
	}
	for _, tc := range cases {
		path := filepath.Join(dir, tc.id+".jsonl")
		if err := os.WriteFile(path, []byte(ompSession(tc.id, Title(claim.RoleImplementer, "LEGION-7"), "", string(tc.token))), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	log := &logs{}
	b := Backfill{Project: legionProject, Store: st, Now: func() time.Time { return backfillNow }, Log: log.logger()}
	ctx := context.Background()
	if err := b.Files(ctx, dir); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		got, found, err := st.AgentConversation(ctx, tc.id)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, tc.id+".jsonl")
		if !tc.valid {
			if found {
				t.Errorf("%s: recorded %+v; want the mismatched claim skipped", tc.id, got)
			}
			if lines := log.lines("path="+path, "its envoy-role-claim "+string(tc.token)); len(lines) != 1 {
				t.Errorf("%s: skip lines = %q; want one naming the mismatched claim and path", tc.id, lines)
			}
			continue
		}
		want := store.AgentConversation{
			Session: tc.id, Project: legionProject, Issue: "LEGION-7", Role: claim.RoleImplementer, Token: tc.token,
			Harness: runtime.BackendOmp, Location: path, Source: store.ConversationScanned,
		}
		gotTimes := got
		got.StartedAt, got.RecordedAt = time.Time{}, time.Time{}
		if !found || got != want || !gotTimes.StartedAt.Equal(headerTime) || !gotTimes.RecordedAt.Equal(backfillNow) {
			t.Errorf("%s: recorded %+v, found %t; want %+v under its actual claim token with the header and backfill times", tc.id, gotTimes, found, want)
		}
		conversations, err := st.RoleConversations(ctx, tc.token)
		if err != nil {
			t.Fatal(err)
		}
		if len(conversations) != 1 || conversations[0].Session != tc.id {
			t.Errorf("%s: conversations of %s = %+v; want only its own session", tc.id, tc.token, conversations)
		}
	}
}

func TestBackfillRecordsTitledOMPSessionsOfTheTableAndSkipsTheRest(t *testing.T) {
	st, dsn := migratedStore(t)
	registered := registerFirst(t, st)
	ctx := context.Background()
	conn, err := ompsessions.ConnectURL(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	cases := ompCases(t)
	pathOf := func(c ompCase) string {
		if c.name == "subagent" {
			return "/home/legion/.omp/agent/sessions/--work--/ses-tester/" + c.id + ".jsonl"
		}
		return "/home/legion/.omp/agent/sessions/--work--/" + c.id + ".jsonl"
	}
	for _, c := range cases {
		title := c.title
		if c.name == "tester" {
			title = ""
		}
		if _, err := ompsessions.Import(ctx, conn, pathOf(c), []byte(ompSession(c.id, title, c.parent, c.claimed)), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	if _, err := admin.Exec(ctx, "UPDATE omp_session_files SET title = $1, title_source = 'auto' WHERE path = $2", "Legion tester · LEGION-7", pathOf(cases[0])); err != nil {
		t.Fatal(err)
	}
	log := &logs{}
	b := Backfill{Project: legionProject, Store: st, Now: func() time.Time { return backfillNow }, Log: log.logger()}
	if err := b.Table(ctx, conn); err != nil {
		t.Fatal(err)
	}
	checkOMPBackfill(t, st, log, cases, pathOf, registered)
}

func TestBackfillSkipsASessionWhoseHeaderNamesASeanceSource(t *testing.T) {
	tester := string(token(t, "LEGION-7", claim.RoleTester))
	const title = "Legion tester · LEGION-7"
	st, _ := migratedStore(t)
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "sessions")
	work := filepath.Join(root, "--work--")
	sourcePath := filepath.Join(work, "ses-tester.jsonl")
	seancePath := filepath.Join(work, "ses-seance.jsonl")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		sourcePath: ompSession("ses-tester", title, "", tester),
		filepath.Join(work, "ses-architect.jsonl"): ompSession("ses-architect", "Legion architect · LEGION-1", "",
			string(token(t, "LEGION-1", claim.RoleArchitect))),
		seancePath: seanceSession("ses-seance", "ses-tester", sourcePath, title, tester),
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	log := &logs{}
	b := Backfill{Project: legionProject, Store: st, Now: func() time.Time { return backfillNow }, Log: log.logger()}
	if err := b.Files(ctx, root); err != nil {
		t.Fatal(err)
	}
	if got, found, err := st.AgentConversation(ctx, "ses-seance"); err != nil {
		t.Fatal(err)
	} else if found {
		t.Errorf("the session whose header names the seance source %s was recorded as the tester's conversation, %+v; want it skipped as a subagent's", sourcePath, got)
	}
	if lines := log.lines("path="+seancePath, "skipped a session: it is a subagent's session", sourcePath); len(lines) != 1 {
		t.Errorf("log lines skipping %s as a subagent's session = %d, want one:\n%s", seancePath, len(lines), strings.Join(log.lines(), "\n"))
	}
	got, found, err := st.AgentConversation(ctx, "ses-tester")
	if err != nil {
		t.Fatal(err)
	}
	if !found || got.Source != store.ConversationScanned || got.Location != sourcePath || string(got.Token) != tester {
		t.Errorf("the consulted tester session: %+v (found %t), want it recorded as the tester's scanned conversation at %s", got, found, sourcePath)
	}
}

func TestBackfillReadsTheSeanceSourceOfASessionsHeader(t *testing.T) {
	const slot = `{"type":"title","v":1,"title":"Legion tester · LEGION-7","source":"auto","updatedAt":"2026-11-20T00:00:00.000Z","pad":"   "}`
	const title, source = "Legion tester · LEGION-7", "/sessions/--work--/ses-tester.jsonl"
	seance := seanceSession("ses-seance", "ses-tester", source, title, "")
	for _, c := range []struct{ name, content, want string }{
		{name: "after a title slot", content: slot + "\n" + seance, want: source},
		{name: "after a blank line and a torn one", content: "\n" + `{"type":` + "\n" + seance, want: source},
		{name: "a header naming none", content: ompSession("ses-tester", title, "", ""), want: ""},
		{name: "a first record that is no header", content: `{"type":"message","id":"m1"}` + "\n" + seance, want: ""},
		{name: "a header past the bound", content: strings.Repeat(" ", headerBytes) + "\n" + seance, want: ""},
	} {
		if got, err := seanceSource(strings.NewReader(c.content)); err != nil || got != c.want {
			t.Errorf("%s: seanceSource = %q, %v; want %q", c.name, got, err, c.want)
		}
	}
	failed := errors.New("the disk failed")
	if got, err := seanceSource(iotest.ErrReader(failed)); !errors.Is(err, failed) {
		t.Errorf("seanceSource of a reader that fails = %q, %v; want %v", got, err, failed)
	}
}

func TestBackfillDoesNotLoseASessionWhoseFullReadFails(t *testing.T) {
	st, dsn := migratedStore(t)
	ctx := t.Context()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	// The title scan reads the header. A deliberately unreadable part after
	// that boundary makes the full-session scan fail on a different query.
	const path = "/sessions/ses-tester.jsonl"
	if _, err := admin.Exec(ctx, `create table public.omp_session_files (
		path text, title text, title_source text, content text);
		create table public.omp_session_files_parts (path text, start_offset bigint, content text);
		insert into public.omp_session_files_parts values ('/sessions/ses-tester.jsonl', 1073741824, null)`); err != nil {
		t.Fatal(err)
	}
	c := ompCases(t)[0]
	if _, err := admin.Exec(ctx, `insert into public.omp_session_files values ($1, $2, 'auto', $3)`,
		path, c.title, ompSession(c.id, c.title, "", c.claimed)); err != nil {
		t.Fatal(err)
	}
	conn, err := ompsessions.ConnectURL(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if listed, err := ompsessions.List(ctx, conn); err != nil || len(listed) != 1 || listed[0].Path != path || !listed[0].Titled || listed[0].Title != c.title {
		t.Fatalf("want the eligible session and its title in the listing: %+v, %v", listed, err)
	}
	if head, found, err := ompsessions.DescribeHead(ctx, conn, path); err != nil || !found || head.ID != c.id {
		t.Fatalf("want the same session's readable head: %+v, found=%t, error=%v", head, found, err)
	}
	_, _, readErr := ompsessions.Read(ctx, conn, path)
	if readErr == nil || !strings.Contains(strings.ToLower(readErr.Error()), "null") {
		t.Fatalf("expected the full-session scan to reject the null part: %v", readErr)
	}
	b := Backfill{Project: legionProject, Store: st, Now: time.Now, Log: (&logs{}).logger()}
	if err := b.Table(ctx, conn); err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), readErr.Error()) {
		t.Fatalf("backfill hid the failed full session read: %v", err)
	}
	if _, found, err := st.AgentConversation(ctx, c.id); err != nil || found {
		t.Fatalf("unreadable history was indexed: found=%t, error=%v", found, err)
	}
}

func TestBackfillDoesNotLoseAnUnreadableSessionFile(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "unreadable.jsonl")
	if err := os.Symlink(filepath.Join(root, "missing"), path); err != nil {
		t.Fatal(err)
	}
	b := Backfill{Project: legionProject, Now: time.Now, Log: (&logs{}).logger()}
	if err := b.Files(t.Context(), root); !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), path) {
		t.Fatalf("backfill ignored an unreadable session file: %v", err)
	}
}
