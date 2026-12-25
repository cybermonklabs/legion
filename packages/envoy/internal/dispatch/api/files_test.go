package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func fileIssue(t *testing.T, handler http.Handler) string {
	t.Helper()
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "FILES", "name": "Files",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "FILES", "title": "Issue", "spec": "# Files",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", response.Code, response.Body.String())
	}
	return decodeBody[struct {
		Key string `json:"key"`
	}](t, response).Key
}

func registerAnotherProcess(t *testing.T, mux *http.ServeMux, deps Deps) {
	t.Helper()
	served := register(mux, t.Context(), deps)
	testcleanup.Add(t, func() { waitBackgroundOf(t, served) })
}

type uploaded struct {
	Artifact struct {
		ID string `json:"id"`
	} `json:"artifact"`
	Version struct {
		Number int    `json:"number"`
		SHA256 string `json:"sha256"`
		Size   int    `json:"size"`
	} `json:"version"`
}

func versionRow(t *testing.T, database *store.Store, artifactID string, number int) []byte {
	t.Helper()
	var content []byte
	if err := database.Pool.QueryRow(context.Background(), `select content from artifact_versions where artifact_id = $1 and number = $2`, artifactID, number).Scan(&content); err != nil {
		t.Fatalf("read version row: %v", err)
	}
	return content
}

func TestUploadsGoToTheFileStoreAndAreServedFromIt(t *testing.T) {
	t.Parallel()
	memory := filestest.NewMemory()
	handler, database, _ := newTestServer(t, testServerOptions{files: memory})
	issue := fileIssue(t, handler)
	image := pngBytes(strings.Repeat("pixels", 4096))
	sha := files.SHA256(image)

	first := multipartRequest(t, handler, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": "shot.png"}, "shot.png", "image/png", image, "alice")
	if first.Code != http.StatusCreated {
		t.Fatalf("upload: status=%d body=%s", first.Code, first.Body.String())
	}
	version := decodeBody[uploaded](t, first)
	if version.Version.SHA256 != sha || version.Version.Size != len(image) {
		t.Fatalf("version = %+v, want sha %s and size %d", version.Version, sha, len(image))
	}
	if row := versionRow(t, database, version.Artifact.ID, version.Version.Number); row != nil {
		t.Fatalf("the row holds %d bytes; with a store it should hold none", len(row))
	}
	if memory.Len() != 1 || memory.MIME(sha) != "image/png" {
		t.Fatalf("store holds %d objects (mime %q), want the one image as image/png", memory.Len(), memory.MIME(sha))
	}

	second := multipartRequest(t, handler, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": "shot.png"}, "shot.png", "image/png", image, "alice")
	if second.Code != http.StatusCreated {
		t.Fatalf("second upload: status=%d body=%s", second.Code, second.Body.String())
	}
	duplicate := decodeBody[uploaded](t, second)
	if duplicate.Version.Number != 2 || duplicate.Version.SHA256 != sha {
		t.Fatalf("second version = %+v, want version 2 under sha %s", duplicate.Version, sha)
	}
	if row := versionRow(t, database, version.Artifact.ID, 2); row != nil {
		t.Fatalf("the second row holds %d bytes; with a store it should hold none", len(row))
	}

	served := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+version.Artifact.ID+"/versions/1", nil, "alice")
	if served.Code != http.StatusOK || !bytes.Equal(served.Body.Bytes(), image) {
		t.Fatalf("serve version: status=%d, %d body bytes, want 200 with the image", served.Code, served.Body.Len())
	}
	headers := served.Header()
	if headers.Get("Content-Type") != "image/png" || headers.Get("ETag") != sha || headers.Get("Content-Disposition") != `attachment; filename="shot-v1.png"; filename*=UTF-8''shot-v1.png` || headers.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("serve version headers = %v", headers)
	}
	bySlug := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/artifacts/shot-png/versions/2", nil, "alice")
	if bySlug.Code != http.StatusOK || !bytes.Equal(bySlug.Body.Bytes(), image) {
		t.Fatalf("serve version by slug: status=%d, %d body bytes", bySlug.Code, bySlug.Body.Len())
	}
}

//nolint:paralleltest // The test sets the process-wide file fixture path.
func TestBrowserFileUploadsRequireTheFileStoreFixture(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "worker")
	t.Setenv(browserFileStoreGuard, marker)

	for _, configured := range []bool{false, true} {
		memory := filestest.NewMemory()
		options := testServerOptions{testHooks: true}
		if configured {
			options.files = memory
		}
		handler, database, _ := newTestServer(t, options)
		path := "/api/v1/issues/" + fileIssue(t, handler) + "/artifacts"
		upload := func(payload string, base *string) *httptest.ResponseRecorder {
			fields := map[string]string{"name": "notes.bin"}
			if base != nil {
				fields["precondition"] = encodeUploadBase(t, map[string]string{"document": *base})
			}
			return multipartRequest(t, handler, path, fields, "notes.bin", "application/octet-stream", []byte(payload), "alice")
		}
		if refused := upload("undeclared", nil); refused.Code != http.StatusServiceUnavailable ||
			!strings.Contains(refused.Body.String(), "./file-store-test") {
			t.Fatalf("unmarked upload with store configured=%t: %d %s", configured, refused.Code, refused.Body.String())
		}
		if denial, err := os.ReadFile(marker + ".denied"); err != nil || len(denial) == 0 {
			t.Fatalf("recorded denial with store configured=%t: %q, %v", configured, denial, err)
		}
		if err := os.Remove(marker + ".denied"); err != nil {
			t.Fatal(err)
		}
		if id := artifactIDNamed(t, handler, path, "notes.bin"); id != "" || memory.Len() != 0 {
			t.Fatalf("unmarked upload with store configured=%t wrote artifact %q or %d objects", configured, id, memory.Len())
		}
		if !configured {
			continue
		}
		if err := os.WriteFile(marker, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		first := upload("first", nil)
		second := upload("second", nil)
		if first.Code != http.StatusCreated || second.Code != http.StatusCreated || memory.Len() != 2 {
			t.Fatalf("marked uploads = %d and %d, with %d stored objects; want two stored versions", first.Code, second.Code, memory.Len())
		}
		wrote := decodeBody[struct {
			Artifact model.Artifact `json:"artifact"`
			Version  model.Version  `json:"version"`
		}](t, first)
		if wrote.Version.Token == nil || versionRow(t, database, wrote.Artifact.ID, 1) != nil {
			t.Fatal("marked upload must return its token and store no bytes inline")
		}
		if err := os.Remove(marker); err != nil {
			t.Fatal(err)
		}
		if stale := upload("stale", wrote.Version.Token); stale.Code != http.StatusConflict ||
			responseCode(t, stale) != "PRECONDITION_FAILED" {
			t.Fatalf("stale unmarked upload = %d %s, want the precondition refusal", stale.Code, stale.Body.String())
		}
		if _, err := os.Stat(marker + ".denied"); !os.IsNotExist(err) || memory.Len() != 2 {
			t.Fatalf("stale upload reached the object store or its guard: %v, %d objects", err, memory.Len())
		}
	}
}

// A file version's bytes never change, so its download says a browser may keep it for a year
// without asking again, privately since the route is authenticated; a document version is the
// document's JSON read and says nothing of the kind.
func TestAFileVersionIsCachedForeverAndADocumentVersionIsNot(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{files: filestest.NewMemory()})
	issue := fileIssue(t, handler)
	if upload := multipartRequest(t, handler, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": "shot.png"}, "shot.png", "image/png", []byte("png bytes"), "alice"); upload.Code != http.StatusCreated {
		t.Fatalf("upload: status=%d body=%s", upload.Code, upload.Body.String())
	}
	for target, want := range map[string]string{
		"/api/v1/issues/" + issue + "/artifacts/shot-png/versions/1": "private, max-age=31536000, immutable",
		"/api/v1/issues/" + issue + "/artifacts/spec/versions/1":     "",
	} {
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		if got := response.Header().Get("Cache-Control"); got != want {
			t.Errorf("GET %s: Cache-Control %q, want %q", target, got, want)
		}
	}
}

func TestAnUploadTheStoreRefusesLeavesNoVersionBehind(t *testing.T) {
	t.Parallel()
	memory := filestest.NewMemory()
	memory.SetFailure(errors.New("bucket unreachable"))
	handler, database, _ := newTestServer(t, testServerOptions{files: memory})
	issue := fileIssue(t, handler)

	response := multipartRequest(t, handler, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": "notes.bin"}, "notes.bin", "application/octet-stream", []byte("payload"), "alice")
	if response.Code != http.StatusBadGateway {
		t.Fatalf("upload against a failing store: status=%d body=%s", response.Code, response.Body.String())
	}
	if code := responseCode(t, response); code != "FILE_STORE_UNAVAILABLE" {
		t.Fatalf("error code = %q, want FILE_STORE_UNAVAILABLE", code)
	}
	var artifacts int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from artifacts where issue_key = $1 and kind <> 'doc'`, issue).Scan(&artifacts); err != nil {
		t.Fatalf("count artifacts: %v", err)
	}
	if artifacts != 0 {
		t.Fatalf("%d file artifacts exist after a refused upload, want none", artifacts)
	}
}

func TestARowStillHoldingItsBytesIsServedFromTheRow(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := fileIssue(t, handler)
	legacy := multipartRequest(t, handler, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": "old.bin"}, "old.bin", "application/octet-stream", []byte("legacy bytes"), "alice")
	if legacy.Code != http.StatusCreated {
		t.Fatalf("legacy upload: status=%d body=%s", legacy.Code, legacy.Body.String())
	}
	version := decodeBody[uploaded](t, legacy)
	if versionRow(t, database, version.Artifact.ID, 1) == nil {
		t.Fatal("an upload with no store left no bytes in the row")
	}

	memory := filestest.NewMemory()
	deps, err := NewDeps(withDocumentService(t, DepsInput{
		Store: database, Identity: headerIdentity(database), AgentTokens: sharedAgentTokens(t, "agent-token"),
		ServerURL: "https://dispatch.example", Files: memory,
	}))
	if err != nil {
		t.Fatalf("new deps with a store: %v", err)
	}
	withStore := http.NewServeMux()
	registerAnotherProcess(t, withStore, deps)
	served := dispatchRequest(t, withStore, http.MethodGet, "/api/v1/artifacts/"+version.Artifact.ID+"/versions/1", nil, "alice")
	if served.Code != http.StatusOK || served.Body.String() != "legacy bytes" {
		t.Fatalf("serve a row-held version with a store configured: status=%d body=%q", served.Code, served.Body.String())
	}
	if memory.Len() != 0 {
		t.Fatalf("serving a row-held version wrote %d objects to the store", memory.Len())
	}
}

func TestAClearedRowIsAnsweredByWhatTheStoreSays(t *testing.T) {
	t.Parallel()
	memory := filestest.NewMemory()
	handler, database, _ := newTestServer(t, testServerOptions{files: memory})
	issue := fileIssue(t, handler)
	response := multipartRequest(t, handler, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": "gone.bin"}, "gone.bin", "application/octet-stream", []byte("gone bytes"), "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("upload: status=%d body=%s", response.Code, response.Body.String())
	}
	version := decodeBody[uploaded](t, response)
	route := "/api/v1/artifacts/" + version.Artifact.ID + "/versions/1"

	memory.SetFailure(errors.New("bucket unreachable"))
	served := dispatchRequest(t, handler, http.MethodGet, route, nil, "alice")
	if served.Code != http.StatusBadGateway || responseCode(t, served) != "FILE_STORE_UNAVAILABLE" {
		t.Fatalf("serve a version while the store is down: status=%d body=%s, want 502 FILE_STORE_UNAVAILABLE", served.Code, served.Body.String())
	}
	if served.Header().Get("Content-Disposition") != "" || served.Header().Get("ETag") != "" || served.Header().Get("Cache-Control") != "" {
		t.Fatalf("a failed read sent the success headers: %v", served.Header())
	}

	memory.SetFailure(nil)
	memory.Delete(version.Version.SHA256)
	missing := dispatchRequest(t, handler, http.MethodGet, route, nil, "alice")
	if missing.Code != http.StatusInternalServerError || responseCode(t, missing) != "FILE_MISSING" {
		t.Fatalf("serve a version whose object is gone: status=%d body=%s, want 500 FILE_MISSING", missing.Code, missing.Body.String())
	}
	if got := missing.Header().Get("Cache-Control"); got != "" {
		t.Fatalf("a version whose object is gone: Cache-Control %q, want none", got)
	}

	noStore, err := NewDeps(withDocumentService(t, DepsInput{
		Store: database, Identity: headerIdentity(database), AgentTokens: sharedAgentTokens(t, "agent-token"),
		ServerURL: "https://dispatch.example",
	}))
	if err != nil {
		t.Fatalf("new deps without a store: %v", err)
	}
	withoutStore := http.NewServeMux()
	registerAnotherProcess(t, withoutStore, noStore)
	unconfigured := dispatchRequest(t, withoutStore, http.MethodGet, "/api/v1/artifacts/"+version.Artifact.ID+"/versions/1", nil, "alice")
	if unconfigured.Code != http.StatusServiceUnavailable || responseCode(t, unconfigured) != "FILE_STORE_UNAVAILABLE" {
		t.Fatalf("serve a cleared row with no store: status=%d body=%s, want 503 FILE_STORE_UNAVAILABLE", unconfigured.Code, unconfigured.Body.String())
	}
}

// While a live server process stores no file in a bucket - one started without
// DISPATCH_FILE_STORE_BUCKET, or one of a build that predates the fleet columns, which registers
// no file_store - an upload to a process with a bucket keeps its bytes in its row as well as in the
// bucket, so the bucketless process serves it. A live process with a bucket, or a bucketless one
// whose row has lapsed, leaves the bytes in the bucket alone. The fixture for a build that
// predates the fleet columns leaves the schema numbers and file_store at their defaults, but
// registers the current owner lock protocol like the other fixtures. Each live row stages its
// heartbeat pastTheRun ahead of the database's now(), so processes.Bucketless reads it live at the
// upload however long the row takes to reach it, where a heartbeat of now() is live for
// processes.LiveWindow alone; the lapsed row's heartbeat lies an hour behind now(), past
// LiveWindow at its insert and only further past it at the upload.
func TestAnUploadBesideABucketlessProcessKeepsItsBytesInTheRow(t *testing.T) {
	t.Parallel()
	thisBuild := []any{store.OwnerLockProtocol}
	thisBuildLive := []any{store.OwnerLockProtocol, pastTheRun.Seconds()}
	for _, tc := range []struct {
		name, insert string
		args         []any
		keepsBytes   bool
	}{
		{"bucketless process", `insert into server_processes (instance, signing_keys, schema_version, schema_creatable, file_store, heartbeat_at, owner_lock_protocol) values (gen_random_uuid(), '{fingerprint}', 1, 1, false, now() + make_interval(secs => $2), $1)`, thisBuildLive, true},
		{"process that predates the fleet columns", `insert into server_processes (instance, signing_keys, heartbeat_at, owner_lock_protocol) values (gen_random_uuid(), '{fingerprint}', now() + make_interval(secs => $2), $1)`, thisBuildLive, true},
		{"process with a bucket", `insert into server_processes (instance, signing_keys, schema_version, schema_creatable, file_store, heartbeat_at, owner_lock_protocol) values (gen_random_uuid(), '{fingerprint}', 1, 1, true, now() + make_interval(secs => $2), $1)`, thisBuildLive, false},
		{"lapsed bucketless process", `insert into server_processes (instance, signing_keys, schema_version, schema_creatable, file_store, heartbeat_at, owner_lock_protocol) values (gen_random_uuid(), '{fingerprint}', 1, 1, false, now() - interval '1 hour', $1)`, thisBuild, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			memory := filestest.NewMemory()
			handler, database, _ := newTestServer(t, testServerOptions{files: memory})
			if _, err := database.Pool.Exec(context.Background(), tc.insert, tc.args...); err != nil {
				t.Fatalf("add the other server process: %v", err)
			}
			issue := fileIssue(t, handler)
			image := pngBytes("both places")
			response := multipartRequest(t, handler, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": "shot.png"}, "shot.png", "image/png", image, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("upload: status=%d body=%s", response.Code, response.Body.String())
			}
			version := decodeBody[uploaded](t, response)
			if memory.Len() != 1 {
				t.Fatalf("the bucket holds %d objects, want the upload", memory.Len())
			}
			row := versionRow(t, database, version.Artifact.ID, version.Version.Number)
			if !tc.keepsBytes {
				if row != nil {
					t.Fatalf("the row holds %d bytes; beside a %s it should hold none", len(row), tc.name)
				}
				return
			}
			if !bytes.Equal(row, image) {
				t.Fatalf("the row holds %d bytes; beside a %s it should hold the upload's %d", len(row), tc.name, len(image))
			}

			bucketless, err := NewDeps(withDocumentService(t, DepsInput{
				Store: database, Identity: headerIdentity(database), AgentTokens: sharedAgentTokens(t, "agent-token"),
				ServerURL: "https://dispatch.example",
			}))
			if err != nil {
				t.Fatalf("new deps without a store: %v", err)
			}
			withoutStore := http.NewServeMux()
			registerAnotherProcess(t, withoutStore, bucketless)
			served := dispatchRequest(t, withoutStore, http.MethodGet, "/api/v1/artifacts/"+version.Artifact.ID+"/versions/1", nil, "alice")
			if served.Code != http.StatusOK || !bytes.Equal(served.Body.Bytes(), image) {
				t.Fatalf("the bucketless process serves the upload: status=%d, %d body bytes, want 200 with the image", served.Code, served.Body.Len())
			}
		})
	}
}

type heldPut struct {
	*filestest.Memory
	entered chan struct{}
	release chan struct{}
}

func (h heldPut) Put(ctx context.Context, sha, mime string, body []byte) error {
	close(h.entered)
	<-h.release
	return h.Memory.Put(ctx, sha, mime, body)
}

const issueOwnerLockKey = `l.locktype = 'advisory' and l.objsubid = 2
			and l.database = (select oid from pg_database where datname = current_database())
			and l.classid = ($2::bigint & 4294967295)::oid
			and l.objid = (hashtext($1)::bigint & 4294967295)::oid`

type issueOwnerLockHolder struct {
	pid       int32
	state     string
	xactStart *time.Time
	query     string
}

func (h issueOwnerLockHolder) String() string {
	start := "null"
	if h.xactStart != nil {
		start = h.xactStart.Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("backend %d, state %q, xact_start %s, query %q", h.pid, h.state, start, h.query)
}

func readIssueOwnerLockHolder(t *testing.T, database *store.Store, issue string) *issueOwnerLockHolder {
	t.Helper()
	var holder issueOwnerLockHolder
	var state, query *string
	err := database.Pool.QueryRow(context.Background(), `
		select a.pid, a.state, a.xact_start, a.query
		from pg_locks l join pg_stat_activity a on a.pid = l.pid
		where l.granted and a.pid <> pg_backend_pid() and `+issueOwnerLockKey+`
		limit 1
	`, store.IssueOwner(issue).LockKey(), int64(store.OwnerLockNamespace)).Scan(&holder.pid, &state, &holder.xactStart, &query)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		t.Fatalf("read the holder of issue %s's owner lock: %v", issue, err)
	}
	holder.state, holder.query = deref(state), deref(query)
	return &holder
}

type uploadLockProbe struct {
	took   bool
	looked bool
	holder *issueOwnerLockHolder
}

func (p uploadLockProbe) heldBy() string {
	switch {
	case !p.looked:
		return "nothing: no attempt was refused"
	case p.holder == nil:
		return "nothing: the holding transaction had ended before the refusal could be followed up"
	}
	return p.holder.String()
}

// String is what the shared wait prints of the probe's last reading should it give up.
func (p uploadLockProbe) String() string {
	return fmt.Sprintf("took the lock: %t; the first refusal read %s", p.took, p.heldBy())
}

func (p uploadLockProbe) uploadHoldsTheLock() string {
	if p.holder == nil || !strings.Contains(p.holder.query, issueStatusRead) {
		return ""
	}
	return fmt.Sprintf("the upload holds the issue's owner lock while its bytes are in the store: %s", p.holder)
}

func probeIssueOwnerLock(t *testing.T, database *store.Store, issue string) uploadLockProbe {
	t.Helper()
	var probe uploadLockProbe
	return testwait.Until(t, "issue "+issue+"'s owner lock to be taken while its upload's bytes are in flight, or its holder named as an upload's own transaction", func() (uploadLockProbe, bool) {
		taken, err := store.TryLockOwners(context.Background(), database.Pool, store.IssueOwner(issue))
		if err != nil {
			t.Fatalf("try the issue's owner lock while its upload's bytes are in flight: %v", err)
		}
		if len(taken) == 1 {
			probe.took = true
			return probe, true
		}
		if !probe.looked {
			probe.looked = true
			probe.holder = readIssueOwnerLockHolder(t, database, issue)
			t.Logf("the issue's owner lock refused the probe; it is held by %s", probe.heldBy())
			if probe.uploadHoldsTheLock() != "" {
				return probe, true
			}
		}
		return probe, false
	})
}

// An upload writes its object before its transaction opens, so while the store takes the bytes
// the issue's owner lock is free: the transaction takes that lock (store.LockOwner), and every
// other writer of the issue (a comment, an ask, a status change) would queue behind a store
// write nothing bounds.
//
// The settlement of the spec the issue creation seeds is one of those writers - it takes the same
// row for no key update (docs.lockArtifactOwner) for the ten-odd milliseconds its transaction
// runs - so this test keeps it out of the window, as the other lock-order tests of an upload do
// (upload_lock_test.go): under the default delay it fires about twenty milliseconds after the
// issue is created, which lands inside the park here often enough to fail the nowait below on a
// loaded machine, naming a lock that is not the upload's.
//
// The upload stays in Put until this test releases it, so a lock the upload holds is held for
// every attempt of the probe below, while the issue's own setup holds that lock only for a
// moment: the spec document fileIssue wrote settles a settle delay later, and that settlement's
// transaction takes the issue's owner lock for the event it appends (lockArtifactOwner). The
// probe therefore retries, and takes the lock once that writer commits.
//
// Which of the two it met is measured rather than reasoned: the first refused attempt reads the
// holder of the lock (readIssueOwnerLockHolder) and logs it, so a run that waited names the
// writer it waited for, and a holder sitting on the statement an upload's transaction makes
// under that lock fails the test there (uploadLockProbe.uploadHoldsTheLock), where retrying
// could only wait for ever. Most runs are refused nothing and log nothing: the settlement
// usually commits while fileIssue's own request is still answering, before there is an upload to
// hold anything.
func TestAnUploadHoldsNoIssueLockWhileTheStoreWrites(t *testing.T) {
	t.Parallel()
	held := heldPut{Memory: filestest.NewMemory(), entered: make(chan struct{}), release: make(chan struct{})}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(held.release) }) }
	handler, database, _ := newTestServer(t, testServerOptions{files: held, settle: pastTheRun})
	issue := fileIssue(t, handler)

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("name", "held.bin"); err != nil {
		t.Fatalf("write name field: %v", err)
	}
	part, err := writer.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {`form-data; name="file"; filename="held.bin"`},
		"Content-Type":        {"application/octet-stream"},
	})
	if err != nil {
		t.Fatalf("create file part: %v", err)
	}
	if _, err := part.Write([]byte("held bytes")); err != nil {
		t.Fatalf("write file part: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("finish multipart body: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", &body)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	request.Header.Set("X-Dispatch-User", "alice")
	uploaded := make(chan *httptest.ResponseRecorder, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		uploaded <- response
	}()
	testcleanup.Add(t, func() {
		release()
		testwait.Receive(t, "the upload's handler to return once released", finished)
	})

	testwait.Until(t, "the upload to enter the store's Put", func() (string, bool) {
		select {
		case response := <-uploaded:
			t.Fatalf("the upload answered without writing to the store: status=%d body=%s", response.Code, response.Body.String())
		case <-held.entered:
			return "in Put", true
		default:
		}
		return "not in Put yet", false
	})
	probe := probeIssueOwnerLock(t, database, issue)
	if holding := probe.uploadHoldsTheLock(); holding != "" {
		t.Fatal(holding)
	}
	release()
	if response := testwait.Receive(t, "the upload to answer once released", uploaded); response.Code != http.StatusCreated {
		t.Fatalf("upload: status=%d body=%s", response.Code, response.Body.String())
	}
}

type tampered struct {
	files.Store
	sha   string
	bytes []byte
}

func (s tampered) Get(ctx context.Context, sha string) (*files.Object, error) {
	if sha != s.sha {
		return s.Store.Get(ctx, sha)
	}
	size := int64(len(s.bytes))
	return &files.Object{Body: files.NewVerifyingReader(io.NopCloser(bytes.NewReader(s.bytes)), sha, size), Size: size}, nil
}

// A version whose object no longer holds the row's bytes is never delivered as a whole file: the
// response is cut short of its Content-Length, which a client reports. Over a real connection,
// since the cut is the connection's.
func TestATamperedObjectIsNotDeliveredWhole(t *testing.T) {
	t.Parallel()
	original := bytes.Repeat([]byte("o"), 300_000)
	replaced := append(bytes.Repeat([]byte("o"), 299_999), 'x')
	store := tampered{Store: filestest.NewMemory(), sha: files.SHA256(original), bytes: replaced}
	handler, _, _ := newTestServer(t, testServerOptions{files: store})
	issue := fileIssue(t, handler)
	response := multipartRequest(t, handler, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": "shot.bin"}, "shot.bin", "application/octet-stream", original, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("upload: status=%d body=%s", response.Code, response.Body.String())
	}
	version := decodeBody[uploaded](t, response)

	server := httptest.NewServer(handler)
	defer server.Close()
	request, err := http.NewRequest(http.MethodGet, server.URL+"/api/v1/artifacts/"+version.Artifact.ID+"/versions/1", nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	request.Header.Set("X-Dispatch-User", "alice")
	served, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer served.Body.Close()
	if served.StatusCode != http.StatusOK || served.ContentLength != int64(len(original)) {
		t.Fatalf("status %d, Content-Length %d, want 200 and %d: the object opened, so the headers went out", served.StatusCode, served.ContentLength, len(original))
	}
	got, err := io.ReadAll(served.Body)
	if err == nil || int64(len(got)) >= int64(len(original)) {
		t.Fatalf("the client read %d of %d bytes with error %v; want fewer bytes and a read error", len(got), len(original), err)
	}
}
