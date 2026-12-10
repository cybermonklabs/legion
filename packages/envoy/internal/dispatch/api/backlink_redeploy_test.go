package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// baseServerBinary is the setting that names a Dispatch server binary built from the base the
// count kept in the background is compared with (the plan's pinned base), which a check runs over
// a database this build migrated.
const baseServerBinary = "DISPATCH_BASE_BINARY"

// baseServerAgentToken is the agent token the base's server is started with: a fixed value of the
// test's own, since the check signs in by the trusted header and never sends it.
const baseServerAgentToken = "base-server-agent"

// baseServer is a Dispatch server of the base, its own process, over a database of the check, on a
// loopback port the check held for it, and the client the check sends to it with: a transport of
// its own, so no test server's Close drops its connections (docs/testing.md).
type baseServer struct {
	process *cmdtest.Process
	port    int
	client  *http.Client
}

// startBaseServer starts binary over database with header sign-in, no NATS and the test hooks, as
// cmd/dispatch's process tests start a build, and the settings of settings beside them, each
// NAME=value, and waits until it serves.
func startBaseServer(t *testing.T, binary string, database *store.Store, settings ...string) *baseServer {
	t.Helper()
	home := t.TempDir()
	held := cmdtest.HoldPort(t)
	cmd := exec.Command(binary)
	cmd.Dir = home
	cmd.Env = append([]string{
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + home,
		"XDG_DATA_HOME=" + home,
		"DATABASE_URL=" + database.Pool.Config().ConnString(),
		"DISPATCH_AGENT_TOKEN=" + baseServerAgentToken,
		"DISPATCH_IDENTITY=header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED=1",
		"DISPATCH_LISTEN_HOST=127.0.0.1",
		"DISPATCH_PORT=" + strconv.Itoa(held.Port),
		"DISPATCH_NATS_DISABLED=1",
		"DISPATCH_TEST_HOOKS=1",
		"DISPATCH_WEB_DIST=" + home,
	}, settings...)
	held.Pass(cmd, "DISPATCH_LISTEN_FD")
	transport := &http.Transport{}
	testcleanup.Add(t, transport.CloseIdleConnections)
	server := &baseServer{process: cmdtest.Start(t, "the base's Dispatch server", cmd), port: held.Port, client: &http.Client{Transport: transport}}
	server.process.WaitForOutput(t, `msg="dispatch: listening" addr=127.0.0.1:`+strconv.Itoa(held.Port))
	testwait.Until(t, "the base's Dispatch server to answer /healthz", func() (string, bool) {
		status, body, err := server.send(http.MethodGet, "/healthz", nil)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%d %s", status, body), status == http.StatusOK
	})
	return server
}

// send sends body, as JSON where it is not nil, to path as alice, and answers the status and body.
func (s *baseServer) send(method, path string, body any) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = strings.NewReader(string(encoded))
	}
	request, err := http.NewRequest(method, "http://127.0.0.1:"+strconv.Itoa(s.port)+path, reader)
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	response, err := s.client.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	return response.StatusCode, answer, err
}

// call is send, failing t unless the base answers status.
func (s *baseServer) call(t *testing.T, method, path string, body any, status int) []byte {
	t.Helper()
	got, answer, err := s.send(method, path, body)
	if err != nil {
		t.Fatalf("%s %s on the base's server: %v", method, path, err)
	}
	if got != status {
		t.Fatalf("%s %s on the base's server: status %d, want %d: %s\nits output:\n%s", method, path, got, status, answer, s.process.Output.String())
	}
	return answer
}

// TestTheBaseServersWritesAreCountedAfterRedeploy holds R8's "a rollback is a deploy of the base,
// which sends no option and reads the live count; the triggers keep marking, and the next deploy's
// worker counts the marks": over a database this build migrated, whose definition a process of
// this build registered and filled, with that process's worker stopped, a server of the base (the
// binary DISPATCH_BASE_BINARY names) posts a comment that names a counted issue. The base's own
// read of that issue answers the new count through its live statement while the stored count is
// still the old one and a mark is owed; then a worker of this build over the same database takes
// that mark and stores Q(NULL), the count the base answered. It skips where DISPATCH_BASE_BINARY
// is unset, as the issue pod leaves it; the check's Job sets it.
func TestTheBaseServersWritesAreCountedAfterRedeploy(t *testing.T) {
	t.Parallel()
	binary := os.Getenv(baseServerBinary)
	if binary == "" {
		t.Skipf("%s is unset: it names the Dispatch server binary of the base this check runs over this build's database", baseServerBinary)
	}
	ctx := context.Background()
	handler, database, _ := newTestServer(t, testServerOptions{})
	createReferenceAPIProject(t, handler, "ACME")
	// Each title shares no word with another, so no create is refused as a possible duplicate.
	issue := func(title string) string {
		t.Helper()
		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{"project": "ACME", "title": title}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create the issue %q: status=%d body=%s", title, created.Code, created.Body.String())
		}
		return decodeBody[model.Issue](t, created).Key
	}
	target, host := issue("Counted target"), issue("Discussion host")

	logger := slog.New(slog.DiscardHandler)
	identity := refs.NewBacklinkIdentity(database.Pool, "backlink-head", logger)
	if err := identity.Refresh(ctx); err != nil {
		t.Fatalf("register this build's definition: %v", err)
	}
	definition, ok := identity.Current()
	if !ok {
		t.Fatal("this build's process registered no definition over a database its own build migrated")
	}
	fillContext, stopFill := context.WithCancel(ctx)
	filled := make(chan struct{})
	go func() {
		defer close(filled)
		refs.RunBacklinkFill(fillContext, identity)
	}()
	testwait.Eventually(t, "this build's fill to end", func() bool {
		var ended bool
		if err := database.Pool.QueryRow(ctx, `select fill_ended_at is not null from backlink_count_definitions where id = $1`, definition.ID).Scan(&ended); err != nil {
			t.Fatalf("read the fill: %v", err)
		}
		return ended
	})
	stopFill()
	testwait.Receive(t, "this build's fill loop to stop", filled)
	worker := &refs.BacklinkWorker{Pool: database.Pool, Definition: definition.ID, Process: "backlink-head", Logger: logger}
	settle := func() {
		t.Helper()
		refstest.SettleBacklinks(t, database.Pool, func(ctx context.Context) error {
			_, err := worker.Pass(ctx)
			return err
		}, definition.ID)
	}
	settle()
	before, err := refs.ReadStoredBacklinkCount(ctx, database.Pool, target, definition.ID, model.Actor{})
	if err != nil || !before.Stored {
		t.Fatalf("before the base serves, the stored read of %s answers %+v, %v: want the filled count", target, before, err)
	}

	base := startBaseServer(t, binary, database)
	base.call(t, http.MethodPost, "/api/v1/issues/"+host+"/comments", map[string]string{"body": "This waits on dispatch://" + target + "."}, http.StatusCreated)
	q := refstest.BacklinkCount(t, database.Pool, target, nil)
	if q == before.Count {
		t.Fatalf("the base's comment left %s's Q(NULL) at %d: the check would hold nothing the write moved", target, q)
	}
	var read struct {
		ReferencedByCount int `json:"referenced_by_count"`
	}
	if err := json.Unmarshal(base.call(t, http.MethodGet, "/api/v1/issues/"+target, nil, http.StatusOK), &read); err != nil {
		t.Fatalf("decode the base's read of %s: %v", target, err)
	}
	if read.ReferencedByCount != q {
		t.Errorf("the base's read of %s answers referenced_by_count %d, want its live count Q(NULL) = %d", target, read.ReferencedByCount, q)
	}
	stored, err := refs.ReadStoredBacklinkCount(ctx, database.Pool, target, definition.ID, model.Actor{})
	if err != nil {
		t.Fatal(err)
	}
	if stored != before {
		t.Errorf("with this build's worker stopped the stored read of %s answers %+v, want the count stored before the base's write, %+v", target, stored, before)
	}
	if untaken, _ := refstest.BacklinkOwed(t, database.Pool, definition.ID); untaken == 0 {
		t.Error("the base's comment left no mark owed")
	}

	settle()
	stored, err = refs.ReadStoredBacklinkCount(ctx, database.Pool, target, definition.ID, model.Actor{})
	if err != nil {
		t.Fatal(err)
	}
	if !stored.Stored || stored.Count != q || stored.Count != read.ReferencedByCount {
		t.Errorf("once this build's worker took the base's mark the stored read of %s answers %+v, want Q(NULL) = %d, the count the base answered", target, stored, q)
	}
	refstest.RequireBacklinkCountsAreQ(t, database.Pool, refstest.BacklinkReads[model.Actor]{
		Credential: refs.VisibilityArg,
		Stored: func(ctx context.Context, issue, definition string, who model.Actor) (int, bool, error) {
			read, err := refs.ReadStoredBacklinkCount(ctx, database.Pool, issue, definition, who)
			return read.Count, read.Stored, err
		},
	}, definition.ID, []model.Actor{{}, {Kind: "user", ID: "alice"}})
}
