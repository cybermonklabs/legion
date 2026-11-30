package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// baseAnswersWorld is one state the reads of TestEveryReadWithoutTheOptionAnswersAsTheBaseServer
// are sent on: a server of this build over a database of its own, and a server of the base (the
// binary DISPATCH_BASE_BINARY names) over a clone of that database, made once the state was
// written, each reading the same stand-in listener. issue is the issue the reads name, and cut a
// moment after every write of the state.
type baseAnswersWorld struct {
	head  http.Handler
	base  *baseServer
	issue string
	cut   asof.Cut
}

// newBaseAnswersWorld writes the state of project ACME through this build's server: issue, with a
// spec, an open ask, a child and an issue it blocks, which comments on another issue cite. With
// stored, this build's process holds its count definition (Deps.BacklinkCounts), and its worker
// has counted every issue but for one last comment citing issue, so issue's stored count is one
// below its Q(NULL) with a mark owed, which the world requires before it clones; without, the
// process holds no definition and the store no stored count.
func newBaseAnswersWorld(t *testing.T, binary string, stored bool) *baseAnswersWorld {
	t.Helper()
	ctx := context.Background()
	raw := storetest.Open(t)
	listener := driveListener(t, driveSessionsJSON, map[string][]string{})
	var identity *refs.BacklinkIdentity
	if stored {
		identity = refs.NewBacklinkIdentity(raw.Pool, "backlink-base-answers", slog.New(slog.DiscardHandler))
		if err := identity.Refresh(ctx); err != nil {
			t.Fatalf("register the count definition: %v", err)
		}
	}
	handler, _, _ := newTestServer(t, testServerOptions{store: raw, envoyURL: listener, backlinkCounts: identity})
	createReferenceAPIProject(t, handler, "ACME")
	// Each title shares no word with another, so no create is refused as a possible duplicate.
	issue := func(fields map[string]any) string {
		t.Helper()
		fields["project"] = "ACME"
		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", fields, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create the issue %v: status=%d body=%s", fields["title"], created.Code, created.Body.String())
		}
		return decodeBody[model.Issue](t, created).Key
	}
	world := &baseAnswersWorld{head: handler}
	world.issue = issue(map[string]any{"title": "Counted target", "spec": "# Counted target\n\n- [ ] A task the others wait on\n"})
	issue(map[string]any{"title": "A child of the target", "parent": world.issue})
	blocked := issue(map[string]any{"title": "Waits behind the target"})
	if patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+blocked, map[string]any{"blocked_by": []string{world.issue}}, "alice"); patched.Code != http.StatusOK {
		t.Fatalf("block an issue on the target: status=%d body=%s", patched.Code, patched.Body.String())
	}
	createIssueAsk(t, handler, world.issue, "Which reader goes first?")
	host := issue(map[string]any{"title": "Discussion host"})
	createThreadComment(t, handler, host, map[string]any{"body": "Waits on dispatch://" + world.issue + "."}, "alice")
	awaitSettledDocuments(t, raw)
	if stored {
		definition, ok := identity.Current()
		if !ok {
			t.Fatal("the process registered no count definition over a database its own build migrated")
		}
		worker := &refs.BacklinkWorker{Pool: raw.Pool, Definition: definition.ID, Process: "backlink-base-answers", Logger: slog.New(slog.DiscardHandler)}
		refstest.SettleBacklinks(t, raw.Pool, func(ctx context.Context) error {
			_, err := worker.Pass(ctx)
			return err
		}, definition.ID)
		// The worker is paused from here: this comment's mark stays owed.
		createThreadComment(t, handler, host, map[string]any{"body": "Still waits on dispatch://" + world.issue + "."}, "alice")
		awaitSettledDocuments(t, raw)
		q := refstest.BacklinkCount(t, raw.Pool, world.issue, nil)
		if read, err := refs.ReadStoredBacklinkCount(ctx, raw.Pool, world.issue, definition.ID, model.Actor{}); err != nil || !read.Stored || read.Count != q-1 {
			t.Fatalf("the stored read of %s answers %+v, %v and its Q(NULL) is %d, want a stored count one below it", world.issue, read, err, q)
		}
		if untaken, issueMarks := refstest.BacklinkOwed(t, raw.Pool, definition.ID); untaken+issueMarks == 0 {
			t.Fatal("the last comment left no mark owed")
		}
	}
	var now time.Time
	if err := raw.Pool.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
		t.Fatalf("read the database's time: %v", err)
	}
	world.cut = asof.CutAt(now)
	tokenFile := filepath.Join(t.TempDir(), "envoy-account-token")
	if err := os.WriteFile(tokenFile, []byte("dispatch-test-account-token\n"), 0o600); err != nil {
		t.Fatalf("write the base's account token: %v", err)
	}
	world.base = startBaseServer(t, binary, cloneDatabase(t, raw),
		"DISPATCH_SERVER_URL="+testServerURL, "ENVOY_URL="+listener, "ENVOY_ACCOUNT_TOKEN_FILE="+tokenFile)
	return world
}

// cloneDatabase is a copy of database on the test server, dropped after t ends: pg_dump of it
// while its server serves, restored with pg_restore into a database that held nothing, as
// packages/envoy/scripts/restore-dispatch-dump.sh restores one.
func cloneDatabase(t *testing.T, database *store.Store) *store.Store {
	t.Helper()
	for _, tool := range []string{"pg_dump", "pg_restore"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s is not on PATH: the check clones its database for the base's server with pg_dump and pg_restore", tool)
		}
	}
	ctx := context.Background()
	var name string
	if err := database.Pool.QueryRow(ctx, `select current_database()`).Scan(&name); err != nil {
		t.Fatalf("read the database's name: %v", err)
	}
	source, err := url.Parse(os.Getenv(storetest.DatabaseURLEnv))
	if err != nil || source.Scheme == "" {
		t.Fatalf("read %s as a URL", storetest.DatabaseURLEnv)
	}
	source.Path = "/" + name
	target := storetest.Empty(t)
	copied, err := url.Parse(target)
	if err != nil {
		t.Fatal("the URL of the copy does not parse")
	}
	dump := filepath.Join(t.TempDir(), "head.dump")
	if out, err := postgresCommand(source, "pg_dump", "--format=custom", "--file="+dump).CombinedOutput(); err != nil {
		t.Fatalf("pg_dump: %v\n%s", err, out)
	}
	// --no-comments skips COMMENT ON EXTENSION statements (such as pgvector's), which fail for a
	// non-superuser test login that does not own the pre-installed extension.
	if out, err := postgresCommand(copied, "pg_restore", "--no-owner", "--no-privileges", "--no-comments", dump).CombinedOutput(); err != nil {
		t.Fatalf("pg_restore: %v\n%s", err, out)
	}
	clone, err := store.Open(ctx, target)
	if err != nil {
		t.Fatalf("open the copy: %v", err)
	}
	t.Cleanup(clone.Pool.Close)
	return clone
}

// postgresCommand is a command of tool, a PostgreSQL client, over the database at, which it is
// given as --dbname without the URL's password, and the password in PGPASSWORD, so no argument
// shows it; args follow.
func postgresCommand(at *url.URL, tool string, args ...string) *exec.Cmd {
	withoutPassword := *at
	var environment []string
	if password, ok := at.User.Password(); ok {
		withoutPassword.User = url.User(at.User.Username())
		environment = append(environment, "PGPASSWORD="+password)
	}
	command := exec.Command(tool, append([]string{"--dbname=" + withoutPassword.String()}, args...)...)
	command.Env = append(os.Environ(), environment...)
	return command
}

// baseAnswer is one answer compared: its status, the headers of a read at a cut and of its body,
// and its body.
type baseAnswer struct {
	status                    int
	contentType, asOf, absent string
	body                      string
}

// answerOf reads what a comparison compares of an answer.
func answerOf(status int, header http.Header, body []byte) baseAnswer {
	return baseAnswer{
		status: status, contentType: header.Get("Content-Type"),
		asOf: header.Get(contracts.DispatchAsOfHeader), absent: header.Get(contracts.DispatchAsOfAbsentHeader),
		body: string(body),
	}
}

// read sends GET path as alice, with Dispatch-Trees: 1 where trees is true, to this build's server
// and to the base's, and answers each answer.
func (w *baseAnswersWorld) read(t *testing.T, path string, trees bool) (head, base baseAnswer) {
	t.Helper()
	request := newDispatchRequest(t, http.MethodGet, path, nil, "alice")
	if trees {
		request.Header.Set(displayTreesHeader, "1")
	}
	recorded := httptest.NewRecorder()
	w.head.ServeHTTP(recorded, request)
	head = answerOf(recorded.Code, recorded.Header(), recorded.Body.Bytes())

	sent, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(w.base.port)+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	sent.Header.Set("X-Dispatch-User", "alice")
	if trees {
		sent.Header.Set(displayTreesHeader, "1")
	}
	response, err := w.base.client.Do(sent)
	if err != nil {
		t.Fatalf("GET %s on the base's server: %v", path, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the base's answer to GET %s: %v", path, err)
	}
	return head, answerOf(response.StatusCode, response.Header, body)
}

// TestEveryReadWithoutTheOptionAnswersAsTheBaseServer holds R3's "a read that does not ask for the
// stored count gets the answer that the base gives on the same data": each read below, sent with
// no form of the count to a server of this build and to a server of the base over a clone of its
// database, answers the same status, the same body, byte for byte, and the same headers of a read
// at a cut, on a state with stored counts, whose issue's stored count is one below its Q(NULL)
// with the worker paused and a mark owed (stored), and on one with none (none):
//
//   - v1, v1-trees: GET /api/v1/issues/{key}, without and with Dispatch-Trees: 1;
//   - v2-count, v2-count-trees: GET /api/v2/issues/{key}?include=referenced_by_count, without and
//     with Dispatch-Trees: 1;
//   - v2-no-count: GET /api/v2/issues/{key} with every other member include= names but legion,
//     which reads a Legion daemon neither server has;
//   - as-of: GET /api/v1/issues/{key} at a cut after every write;
//   - open-ask-counts: GET /api/v1/issues/{key}/asks, each open ask with its count;
//   - issue-list, inbox, agents: GET /api/v1/issues?project=ACME, GET /api/v1/inbox and GET
//     /api/v1/agents, which both servers read the one stand-in listener for.
//
// It skips where DISPATCH_BASE_BINARY is unset, as the issue pod and CI leave it (database-skips.sh
// names it); the check's Job sets it.
func TestEveryReadWithoutTheOptionAnswersAsTheBaseServer(t *testing.T) {
	t.Parallel()
	binary := os.Getenv(baseServerBinary)
	if binary == "" {
		t.Skipf("%s is unset: it names the Dispatch server binary of the base this check compares this build's answers with", baseServerBinary)
	}
	worlds := map[string]*baseAnswersWorld{
		"stored": newBaseAnswersWorld(t, binary, true),
		"none":   newBaseAnswersWorld(t, binary, false),
	}
	for _, read := range []struct {
		name  string
		path  func(t *testing.T, w *baseAnswersWorld) string
		trees bool
	}{
		{name: "v1", path: func(_ *testing.T, w *baseAnswersWorld) string { return "/api/v1/issues/" + w.issue }},
		{name: "v1-trees", path: func(_ *testing.T, w *baseAnswersWorld) string { return "/api/v1/issues/" + w.issue }, trees: true},
		{name: "v2-count", path: func(_ *testing.T, w *baseAnswersWorld) string {
			return "/api/v2/issues/" + w.issue + "?include=referenced_by_count"
		}},
		{name: "v2-count-trees", path: func(_ *testing.T, w *baseAnswersWorld) string {
			return "/api/v2/issues/" + w.issue + "?include=referenced_by_count"
		}, trees: true},
		{name: "v2-no-count", path: func(_ *testing.T, w *baseAnswersWorld) string {
			return "/api/v2/issues/" + w.issue + "?include=blocks,comment_count,open_asks,children,progress,design_gates,reach"
		}},
		{name: "as-of", path: func(t *testing.T, w *baseAnswersWorld) string { return withAsOf(t, "/api/v1/issues/"+w.issue, w.cut) }},
		{name: "open-ask-counts", path: func(_ *testing.T, w *baseAnswersWorld) string { return "/api/v1/issues/" + w.issue + "/asks" }},
		{name: "issue-list", path: func(*testing.T, *baseAnswersWorld) string { return "/api/v1/issues?project=ACME" }},
		{name: "inbox", path: func(*testing.T, *baseAnswersWorld) string { return "/api/v1/inbox" }},
		{name: "agents", path: func(*testing.T, *baseAnswersWorld) string { return "/api/v1/agents" }},
	} {
		t.Run(read.name, func(t *testing.T) {
			for _, counts := range []string{"stored", "none"} {
				t.Run(counts, func(t *testing.T) {
					world := worlds[counts]
					path := read.path(t, world)
					head, base := world.read(t, path, read.trees)
					if head.status != http.StatusOK {
						t.Errorf("this build answered GET %s %d %s, want 200", path, head.status, cutBody(head.body))
					}
					if head != base {
						t.Errorf("GET %s (trees %v): this build answered %d %q (as of %q, absent %q)\n%s\nand the base %d %q (as of %q, absent %q)\n%s",
							path, read.trees, head.status, head.contentType, head.asOf, head.absent, head.body,
							base.status, base.contentType, base.asOf, base.absent, base.body)
					}
				})
			}
		})
	}
}
