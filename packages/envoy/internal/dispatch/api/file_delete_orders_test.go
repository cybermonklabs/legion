package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The bytes of a deleted file leave the file store: the tests of an upload and a removal pass in
// each order on one hash, of the passes, of the backfill beside a delete, of an upload the store
// refuses over an owed removal, of an upload under a deleted file's name, of a deleted file read
// at a past time, and of a read of a version's bytes that a delete and its removal pass race. The
// deletes' own tests are file_delete_test.go's, and the routes' file_delete_routes_test.go's.

// What a removalStore records of one hash, in the order the store took the calls.
const (
	// putWrote is a Put that wrote the object: the store did not hold the hash.
	putWrote = "put: wrote"
	// putHeld is a Put that wrote nothing: the store held the hash.
	putHeld = "put: held"
	// objectDeleted is a Delete the store took.
	objectDeleted = "delete"
	// deleteRefused is a Delete the store refused, which keeps the object.
	deleteRefused = "delete: refused"
)

// removalStore is the file store of these tests: a filestest.Memory that records, for each hash,
// each Put it took, as one that wrote the object or one that found it held, and each Delete, in
// the order it took them. Whether a Put wrote is read just before the Put, so it holds only where
// no other call on the same hash runs beside it, which the hash's lock and the tests' own stops
// see to.
type removalStore struct {
	*filestest.Memory
	mu    sync.Mutex
	calls map[string][]string
}

func newRemovalStore() *removalStore {
	return &removalStore{Memory: filestest.NewMemory(), calls: map[string][]string{}}
}

// Put is the memory store's, recorded as putWrote or putHeld when the store took it.
func (s *removalStore) Put(ctx context.Context, sha, mime string, body []byte) error {
	_, held := s.object(sha)
	err := s.Memory.Put(ctx, sha, mime, body)
	switch {
	case err != nil:
	case held:
		s.record(sha, putHeld)
	default:
		s.record(sha, putWrote)
	}
	return err
}

// Delete is the memory store's, recorded as objectDeleted, or as deleteRefused when the store
// refused it.
func (s *removalStore) Delete(ctx context.Context, sha string) error {
	err := s.Memory.Delete(ctx, sha)
	if err != nil {
		s.record(sha, deleteRefused)
	} else {
		s.record(sha, objectDeleted)
	}
	return err
}

func (s *removalStore) record(sha, call string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls[sha] = append(s.calls[sha], call)
}

// taken is the calls the store took on sha since the last forget, in order.
func (s *removalStore) taken(sha string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls[sha])
}

// forget drops what the store recorded of sha, so a test reads the calls after its setup alone.
func (s *removalStore) forget(sha string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.calls, sha)
}

// object is the bytes the store holds under sha, and false where it holds none or cannot be
// read (SetFailure).
func (s *removalStore) object(sha string) ([]byte, bool) {
	object, err := s.Memory.Get(context.Background(), sha)
	if err != nil {
		return nil, false
	}
	defer object.Body.Close()
	body, err := io.ReadAll(object.Body)
	return body, err == nil
}

// storedObject is the bytes store holds under sha, and false where it holds no object there. Any
// other failure of the read fails the test.
func storedObject(t *testing.T, store files.Store, sha string) ([]byte, bool) {
	t.Helper()
	object, err := store.Get(context.Background(), sha)
	if errors.Is(err, files.ErrNotFound) {
		return nil, false
	}
	if err != nil {
		t.Fatalf("open the object %s: %v", sha, err)
	}
	defer object.Body.Close()
	body, err := io.ReadAll(object.Body)
	if err != nil {
		t.Fatalf("read the object %s: %v", sha, err)
	}
	return body, true
}

// removalState is the row of artifact_object_removals of one hash: whether one stands at all,
// whether a pass removed the hash's object (removed_at), and the record of a failed try.
type removalState struct {
	stands, removed bool
	triedAt         *time.Time
	lastError       *string
}

// removalOf reads the removal of sha.
func removalOf(t *testing.T, database *store.Store, sha string) removalState {
	t.Helper()
	state := removalState{stands: true}
	err := database.Pool.QueryRow(context.Background(), `
		select removed_at is not null, tried_at, last_error from artifact_object_removals where sha256 = $1
	`, sha).Scan(&state.removed, &state.triedAt, &state.lastError)
	if errors.Is(err, pgx.ErrNoRows) {
		return removalState{}
	}
	if err != nil {
		t.Fatalf("read the removal of %s: %v", sha, err)
	}
	return state
}

// earlierFileRemoval is the fleet gate cmd/dispatch gives the removal pass (fileRemovalLoop): the
// read of a process of a build before the removal, in the hash's own transaction.
func earlierFileRemoval(ctx context.Context, tx pgx.Tx) (bool, error) {
	return processes.EarlierFileRemoval(ctx, tx)
}

// hashLockKey is the pg_locks predicate of the lock of the hash $1 (files.LockHash) in the test's
// own database, its namespace $2: a two-key advisory lock, read as issueOwnerLockKey reads an
// owner's. The namespace is files' own constant, so a change to it reaches this read.
const hashLockKey = `l.locktype = 'advisory' and l.objsubid = 2
			and l.database = (select oid from pg_database where datname = current_database())
			and l.classid = ($2::bigint & 4294967295)::oid
			and l.objid = (hashtext($1)::bigint & 4294967295)::oid`

// hashLockWaiters counts the backends that wait for the lock of sha, read from pg_locks through
// holder, the transaction that holds it, as storetest.WaitForLockWaiters reads through its holder.
func hashLockWaiters(t *testing.T, holder pgx.Tx, sha string) int {
	t.Helper()
	var waiting int
	if err := holder.QueryRow(context.Background(),
		`select count(*) from pg_locks l where not l.granted and `+hashLockKey,
		sha, int64(files.HashLockNamespace)).Scan(&waiting); err != nil {
		t.Fatalf("count the backends waiting for the lock of %s: %v", sha, err)
	}
	return waiting
}

// awaitQueuedOrAnswered waits until want backends queue behind a lock holder's transaction owns
// (storetest.LockWaiters), or the upload whose answer arrives on answered has answered, and
// answers that answer, nil where the upload waits. An upload that takes no lock of the holder's
// answers, so a row whose upload must wait fails there by name, where a wait for the queue alone
// would end only at the test binary's deadline.
func awaitQueuedOrAnswered(t *testing.T, holder pgx.Tx, want int, answered <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	var answer *httptest.ResponseRecorder
	testwait.Until(t, fmt.Sprintf("%d backends to queue behind the pass's transaction, or the upload to answer without waiting (the backends last read queued)", want),
		func() (int, bool) {
			select {
			case answer = <-answered:
				return 0, true
			default:
			}
			queued, err := storetest.LockWaiters(context.Background(), holder)
			if err != nil {
				t.Fatal(err)
			}
			return queued, queued >= want
		})
	return answer
}

// removalStop is one place a test of this file stops an upload or a pass at: the hook that reaches
// it waits on release until the test lets it go, which the test's end does too
// (heldUntilReleased), so a test that failed leaves nothing stopped.
type removalStop struct {
	release <-chan struct{}
	letGo   func()
}

func newRemovalStop(t *testing.T) removalStop {
	t.Helper()
	release, letGo := heldUntilReleased(t)
	return removalStop{release: release, letGo: letGo}
}

// removalRig is a server with a recording file store, an issue of its project, and what the tests
// of this file do to them: upload, delete, and run a removal pass as a process with that store
// runs it.
type removalRig struct {
	handler  http.Handler
	database *store.Store
	served   *server
	store    *removalStore
	issue    string
	owner    string
}

func newRemovalRig(t *testing.T, project string) *removalRig {
	t.Helper()
	rig := &removalRig{store: newRemovalStore()}
	rig.handler, rig.database, _, rig.served = newRegisteredTestServer(t, testServerOptions{files: rig.store})
	rig.issue = createInteractionIssue(t, rig.handler, project, "Files whose bytes leave the bucket", "The spec.\n").Key
	rig.owner = "/api/v1/issues/" + rig.issue
	return rig
}

// pass is a removal pass on the rig's database and store behind the fleet gate.
func (r *removalRig) pass() *files.RemovalPass {
	return &files.RemovalPass{DB: r.database.Pool, Store: r.store, EarlierBuild: earlierFileRemoval}
}

// remove deletes file whole, as alice.
func (r *removalRig) remove(t *testing.T, file model.Artifact) {
	t.Helper()
	requireDeleteAnswered(t, "delete "+file.Name, dispatchRequest(t, r.handler, http.MethodDelete, "/api/v1/artifacts/"+file.ID, nil, "alice"))
}

// owes uploads content as the file name of the rig's issue and deletes the file, and answers the
// file and the content's hash: the removal of the hash is owed, and its object still stands.
func (r *removalRig) owes(t *testing.T, name string, content []byte) (model.Artifact, string) {
	t.Helper()
	file := uploadVersions(t, r.handler, r.owner, name, "text/plain", content)
	r.remove(t, file)
	sha := files.SHA256(content)
	if state := removalOf(t, r.database, sha); !state.stands || state.removed {
		t.Fatalf("after the delete of %s the removal of its hash is %+v, want it owed", name, state)
	}
	if _, held := storedObject(t, r.store, sha); !held {
		t.Fatalf("after the delete of %s the store holds no object of its hash, want the delete to leave it for the pass", name)
	}
	return file, sha
}

// newUpload is the request of a multipart upload of content as name to the rig's issue by alice,
// built on the test's goroutine for a test that serves it on another (serve).
func (r *removalRig) newUpload(t *testing.T, name string, content []byte) *http.Request {
	t.Helper()
	body, bodyType, err := apitest.MultipartUpload(map[string]string{"name": name}, name, "text/plain", content)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, r.owner+"/artifacts", body)
	request.Header.Set("Content-Type", bodyType)
	request.Header.Set("X-Dispatch-User", "alice")
	return request
}

// serve serves request on a goroutine of its own, counted in actors, and sends its answer on
// answered.
func (r *removalRig) serve(actors *sync.WaitGroup, request *http.Request, answered chan<- *httptest.ResponseRecorder) {
	actors.Go(func() {
		response := httptest.NewRecorder()
		r.handler.ServeHTTP(response, request)
		answered <- response
	})
}

// requireStored fails unless answer is the 201 of an upload of content that made version number
// of its file, the row of that version is live and names the content's hash, the store holds the
// object of that hash, and the version's download answers the content: the committed upload's
// object is in the store. It answers the file.
func (r *removalRig) requireStored(t *testing.T, what string, answer *httptest.ResponseRecorder, content []byte, number int) model.Artifact {
	t.Helper()
	if answer.Code != http.StatusCreated {
		t.Fatalf("%s: the upload answered %d %s, want 201", what, answer.Code, answer.Body.String())
	}
	uploaded := decodeBody[uploadedArtifact](t, answer)
	sha := files.SHA256(content)
	if uploaded.Version.Number != number || uploaded.Version.SHA256 == nil || *uploaded.Version.SHA256 != sha {
		t.Fatalf("%s: the upload answered version %+v, want version %d holding %s", what, uploaded.Version, number, sha)
	}
	rows := fileVersionRows(t, r.database, uploaded.Artifact.ID)
	if len(rows) != number || rows[number-1].DeletedAt != nil || rows[number-1].SHA256 == nil || *rows[number-1].SHA256 != sha {
		t.Fatalf("%s: the versions of %s are %+v, want version %d live and holding %s", what, uploaded.Artifact.Name, rows, number, sha)
	}
	if object, held := storedObject(t, r.store, sha); !held || !bytes.Equal(object, content) {
		t.Fatalf("%s: the store holds %d bytes under %s (held %t), want the committed upload's object", what, len(object), sha, held)
	}
	target := fmt.Sprintf("/api/v1/artifacts/%s/versions/%d", uploaded.Artifact.ID, number)
	if served := dispatchRequest(t, r.handler, http.MethodGet, target, nil, "alice"); served.Code != http.StatusOK || !bytes.Equal(served.Body.Bytes(), content) {
		t.Fatalf("%s: GET %s answers %d with %d bytes, want 200 with the upload's bytes", what, target, served.Code, served.Body.Len())
	}
	return uploaded.Artifact
}

// passStep is one place a removal pass of an order row reached: after P1, after P2, or P3, the
// mark of the removal, before its commit, each with the pass's transaction, which holds the
// hash's lock and its owed row there; or passReturned, the pass's return.
type passStep struct {
	at string
	tx pgx.Tx
}

// passReturned is the passStep of a pass that has returned.
const passReturned = "returned"

// orderRun drives one row of TestFileDeleteOrders: one upload and one removal pass on one hash,
// each on a goroutine of its own, each stopped where a step of the other must come first. The
// upload stops between U1 and U2 at the server's own seam (server.afterUploadPut), and the pass
// after P1, after P2 and before P3's commit at the pass's (files.RemovalPass's AfterP1, AfterP2
// and BeforeP3Commit). The row's goroutine lets each go in the row's order (u1, u2, p1, p2, p3).
type orderRun struct {
	rig *removalRig
	sha string
	// uploaded receives nil once the upload stands between U1 and U2, and then its answer.
	uploaded chan *httptest.ResponseRecorder
	// passed receives each place the pass reached, and last its return.
	passed chan passStep
	// The four stops, in the order an upload and a pass meet them.
	betweenPuts, afterP1, afterP2, beforeCommit removalStop
	// held is the pass's transaction while the pass stands at a stop: nil before P1, and once the
	// pass has returned.
	held pgx.Tx
	// answer is the upload's answer, once the row has read it.
	answer *httptest.ResponseRecorder
	// waiting is whether U2 waits for the hash's lock now, waited whether it ever did, and noRow
	// whether the pass returned having reached no P1.
	waiting, waited, noRow bool
	actors                 sync.WaitGroup
}

// newOrderRun is a run of rig on sha, whose upload's seam it sets on the rig's server until the
// test ends. The rows of one rig run one after the other.
func newOrderRun(t *testing.T, rig *removalRig, sha string) *orderRun {
	t.Helper()
	run := &orderRun{rig: rig, sha: sha, uploaded: make(chan *httptest.ResponseRecorder, 2), passed: make(chan passStep, 4)}
	// Registered before the stops, so it runs after their releases: the upload and the pass end,
	// and only then is the server's seam taken off.
	testcleanup.Add(t, func() {
		testwait.Returns(t, "the row's upload and its pass to end", run.actors.Wait)
		rig.served.afterUploadPut = nil
	})
	run.betweenPuts, run.afterP1, run.afterP2, run.beforeCommit = newRemovalStop(t), newRemovalStop(t), newRemovalStop(t), newRemovalStop(t)
	rig.served.afterUploadPut = func(_ context.Context, put string) {
		if put != sha {
			return
		}
		run.uploaded <- nil
		<-run.betweenPuts.release
	}
	return run
}

// u1 starts the upload, which puts its object (U1) and stops before its transaction.
func (r *orderRun) u1(t *testing.T, request *http.Request) {
	t.Helper()
	r.rig.serve(&r.actors, request, r.uploaded)
	if answer := testwait.Receive(t, "the upload to put its object and stop before its transaction (U1)", r.uploaded); answer != nil {
		t.Fatalf("the upload answered %d %s before it stopped between U1 and U2", answer.Code, answer.Body.String())
	}
}

// u2 lets the upload go on to its transaction (U2). While the pass stands between P1 and its
// commit it holds the hash's lock, and U2 must wait for it; before P1 and after the pass's return
// nothing holds the lock, and U2 must answer.
func (r *orderRun) u2(t *testing.T) {
	t.Helper()
	r.betweenPuts.letGo()
	if r.held == nil {
		r.requireAnswered(t)
		return
	}
	r.waiting, r.waited = true, true
	r.requireWaiting(t, "once U2 began,")
}

// requireWaiting fails unless U2 waits for the hash's lock behind the pass's transaction, read
// through that transaction while the pass stands at its stop: one backend is queued behind it
// (storetest.WaitForLockWaiters), it waits for the lock of this hash (hashLockWaiters), and the
// upload has not answered.
func (r *orderRun) requireWaiting(t *testing.T, when string) {
	t.Helper()
	if r.answer == nil {
		r.answer = awaitQueuedOrAnswered(t, r.held, 1, r.uploaded)
	}
	if r.answer != nil {
		t.Fatalf("%s the upload answered %d %s while the pass held the hash's lock, want U2 to wait for the pass's commit",
			when, r.answer.Code, r.answer.Body.String())
	}
	storetest.WaitForLockWaiters(t, r.held, 1)
	if waiting := hashLockWaiters(t, r.held, r.sha); waiting != 1 {
		t.Fatalf("%s %d backends wait for the hash's lock, want U2 alone", when, waiting)
	}
}

// requireAnswered waits for the upload's answer, which must be 201, and fails unless U2 left no
// removal of the hash standing: it deleted the row it found, owed or removed.
func (r *orderRun) requireAnswered(t *testing.T) {
	t.Helper()
	if r.answer == nil {
		r.answer = testwait.Receive(t, "the upload's answer", r.uploaded)
	}
	r.waiting = false
	if r.answer.Code != http.StatusCreated {
		t.Fatalf("the upload answered %d %s, want 201", r.answer.Code, r.answer.Body.String())
	}
	if state := removalOf(t, r.rig.database, r.sha); state.stands {
		t.Fatalf("once U2 committed, the removal of the hash stands (%+v), want U2 to have deleted its row", state)
	}
}

// p1 starts the pass, which runs to its stop after P1, holding the hash's lock and its owed row,
// or returns having found no owed row to claim.
func (r *orderRun) p1(t *testing.T) {
	t.Helper()
	stopAt := func(at string, stop removalStop) func(context.Context, pgx.Tx, string) {
		return func(_ context.Context, tx pgx.Tx, sha string) {
			if sha != r.sha {
				return
			}
			r.passed <- passStep{at: at, tx: tx}
			<-stop.release
		}
	}
	pass := r.rig.pass()
	pass.AfterP1, pass.AfterP2, pass.BeforeP3Commit = stopAt("P1", r.afterP1), stopAt("P2", r.afterP2), stopAt("P3", r.beforeCommit)
	r.actors.Go(func() {
		pass.Pass(context.Background())
		r.passed <- passStep{at: passReturned}
	})
	switch step := testwait.Receive(t, "the pass to stop after P1, or to return", r.passed); step.at {
	case "P1":
		r.held = step.tx
	case passReturned:
		r.noRow = true
	default:
		t.Fatalf("the pass reached %s first, want its stop after P1 or its return", step.at)
	}
}

// reach lets the pass go from the stop it stands at and waits until it reaches want.
func (r *orderRun) reach(t *testing.T, from removalStop, want string) {
	t.Helper()
	r.held = nil
	from.letGo()
	step := testwait.Receive(t, "the pass to reach "+want, r.passed)
	if step.at != want {
		t.Fatalf("the pass reached %s, want %s", step.at, want)
	}
	r.held = step.tx
}

// p2 lets the pass delete the object (P2) and stop after it. An upload that waits for the hash's
// lock waits on.
func (r *orderRun) p2(t *testing.T) {
	t.Helper()
	if r.noRow {
		return
	}
	r.reach(t, r.afterP1, "P2")
	if r.waiting {
		r.requireWaiting(t, "after P2,")
	}
}

// p3 lets the pass mark the removal and commit (P3). An upload that waits for the hash's lock
// waits until that commit, not until the mark: it still waits where the pass stands before its
// commit, and answers once the pass has returned.
func (r *orderRun) p3(t *testing.T) {
	t.Helper()
	if r.noRow {
		return
	}
	r.reach(t, r.afterP2, "P3")
	if r.waiting {
		r.requireWaiting(t, "before P3's commit,")
	}
	r.reach(t, r.beforeCommit, passReturned)
	if r.waiting {
		r.requireAnswered(t)
	}
}

// interleavings is every order of the steps of first and second that keeps each list's own order,
// each as its steps joined by spaces, a step of first before one of second wherever either may
// come next.
func interleavings(first, second []string) []string {
	if len(first) == 0 || len(second) == 0 {
		return []string{strings.Join(slices.Concat(first, second), " ")}
	}
	var orders []string
	for _, rest := range interleavings(first[1:], second) {
		orders = append(orders, first[0]+" "+rest)
	}
	for _, rest := range interleavings(first, second[1:]) {
		orders = append(orders, second[0]+" "+rest)
	}
	return orders
}

// TestFileDeleteOrders: an upload of bytes whose removal a delete owes, and a removal pass of
// that hash, in each of the ten orders their steps can take: the upload's U1, the Put before its
// transaction, and U2, its transaction, which commits the version; the pass's P1, its read that no
// version holds the hash, P2, its delete of the object, and P3, its mark of the removal and its
// commit. The rows are every order of the five steps, each once, in the order interleavings
// writes them. Each row deletes a file, so its hash is owed and its object stands, then
// uploads the same bytes under the file's name while a pass runs, each stopped where the row's
// order has the other go first, and holds the row to what the table says: whether U2 waits for
// the hash's lock, read from the pass's own transaction while the pass holds it and again before
// the pass's commit; whether the pass found no owed row; and what the store took, in order. Each
// row ends with the upload's version committed and live, its object in the store, its bytes
// served, and no removal of the hash standing.
func TestFileDeleteOrders(t *testing.T) {
	t.Parallel()
	rig := newRemovalRig(t, "ORDR")
	rows := []struct {
		order string
		// waits is whether U2 waits for the hash's lock: it comes after P1 and before P3.
		waits bool
		// noRow is whether the pass finds no owed row to claim.
		noRow bool
		// store is what the store takes of the hash, in order.
		store []string
	}{
		// Row 1, U1 U2 P1 P2 P3: U1 writes nothing, since the object stands; U2 finds the owed
		// row, puts again, which writes nothing, and deletes the row; the pass finds no row to
		// claim.
		{order: "U1 U2 P1 P2 P3", noRow: true, store: []string{putHeld, putHeld}},
		// Row 2, U1 P1 U2 P2 P3: U2 waits for P3's commit; the pass deletes the object; U2 then
		// finds the removed row and puts again.
		{order: "U1 P1 U2 P2 P3", waits: true, store: []string{putHeld, objectDeleted, putWrote}},
		// Row 3, U1 P1 P2 U2 P3: as row 2, U2 beginning once the object is deleted.
		{order: "U1 P1 P2 U2 P3", waits: true, store: []string{putHeld, objectDeleted, putWrote}},
		// Row 4, U1 P1 P2 P3 U2: the pass deletes the object U1 found standing and commits; U2
		// finds the removed row and puts again.
		{order: "U1 P1 P2 P3 U2", store: []string{putHeld, objectDeleted, putWrote}},
		// Row 5, P1 U1 U2 P2 P3: U1 writes nothing, since the object stands; U2 waits; the pass
		// deletes the object; U2 puts again.
		{order: "P1 U1 U2 P2 P3", waits: true, store: []string{putHeld, objectDeleted, putWrote}},
		// Row 6, P1 U1 P2 U2 P3: as row 5, U2 beginning once the object is deleted.
		{order: "P1 U1 P2 U2 P3", waits: true, store: []string{putHeld, objectDeleted, putWrote}},
		// Row 7, P1 U1 P2 P3 U2: U1 writes nothing; the pass deletes the object and commits; U2
		// finds the removed row and puts again.
		{order: "P1 U1 P2 P3 U2", store: []string{putHeld, objectDeleted, putWrote}},
		// Row 8, P1 P2 U1 U2 P3: U1 writes the object again; U2 waits, then finds the removed row
		// and puts, which writes nothing.
		{order: "P1 P2 U1 U2 P3", waits: true, store: []string{objectDeleted, putWrote, putHeld}},
		// Row 9, P1 P2 U1 P3 U2: U1 writes the object again; the pass commits; U2 finds the
		// removed row and puts, which writes nothing.
		{order: "P1 P2 U1 P3 U2", store: []string{objectDeleted, putWrote, putHeld}},
		// Row 10, P1 P2 P3 U1 U2: the pass is over; U1 writes the object again; U2 finds the
		// removed row and puts, which writes nothing.
		{order: "P1 P2 P3 U1 U2", store: []string{objectDeleted, putWrote, putHeld}},
	}
	var orders []string
	for _, row := range rows {
		orders = append(orders, row.order)
	}
	if every := interleavings([]string{"U1", "U2"}, []string{"P1", "P2", "P3"}); !slices.Equal(orders, every) {
		t.Fatalf("the rows' orders are %q, want every order of U1 U2 beside P1 P2 P3, in the order interleavings writes them: %q", orders, every)
	}

	for index, row := range rows {
		t.Run(fmt.Sprintf("row %d, %s", index+1, row.order), func(t *testing.T) {
			name := fmt.Sprintf("order-%d.txt", index+1)
			content := fmt.Appendf(nil, "The bytes of row %d, in the order %s.\n", index+1, row.order)
			_, sha := rig.owes(t, name, content)
			rig.store.forget(sha)
			run := newOrderRun(t, rig, sha)
			upload := rig.newUpload(t, name, content)
			for step := range strings.FieldsSeq(row.order) {
				switch step {
				case "U1":
					run.u1(t, upload)
				case "U2":
					run.u2(t)
				case "P1":
					run.p1(t)
				case "P2":
					run.p2(t)
				case "P3":
					run.p3(t)
				}
			}
			if run.waited != row.waits {
				t.Errorf("U2 waited for the hash's lock %t, want %t", run.waited, row.waits)
			}
			if run.noRow != row.noRow {
				t.Errorf("the pass returned having read no P1 %t, want %t", run.noRow, row.noRow)
			}
			if taken := rig.store.taken(sha); !slices.Equal(taken, row.store) {
				t.Errorf("the store took %q of the hash, want %q", taken, row.store)
			}
			rig.requireStored(t, "at the row's end", run.answer, content, 2)
			if state := removalOf(t, rig.database, sha); state.stands {
				t.Errorf("at the row's end the removal of the hash stands (%+v), want none", state)
			}
		})
	}
}

// TestFileDeletePasses: the removal pass, as a process with a file store runs it. Two passes at
// once, with an upload of the same bytes between them, delete the object once and leave the
// upload's object in the store. A store that refuses the delete leaves the removal owed, with
// when it was tried and the error, writes one error line naming the hash and the error, and wakes
// no pass, and the next pass deletes the object. While a process of an earlier build, which takes
// no hash lock, is in the fleet - its heartbeat 20 s old, out of the live window and inside the
// owner lock's 10 minutes - the pass deletes nothing, and deletes once that row is past the
// window. A hash another file's live version holds is not removed: the owed row goes and the
// object stays, until the delete of that last version, after which the pass removes it. The loop
// a process runs the pass in runs it after the commit of each delete, woken through a real
// pglisten.Hub by the owed row's notification, and 5 minutes on with no wake, on a clock the test
// moves. A removed row older than 24 hours goes. And a process with no file store runs no pass:
// cmd/dispatch builds the loop only for a process that has a store (fileRemovalLoop, which its
// TestFileRemovalLoopRunsOnlyWithAFileStore holds, and which a running process's delete proves
// started in TestADeletedFilesObjectLeavesTheBucketOfARunningProcess), and a pass built with no
// store refuses to run rather than settle a removal by deleting nothing.
func TestFileDeletePasses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newRemovalRig(t, "PASS")

	t.Run("two passes at once with an upload between them", func(t *testing.T) {
		content := []byte("Bytes two passes and an upload meet on.\n")
		_, sha := rig.owes(t, "twice.txt", content)
		rig.store.forget(sha)
		var actors sync.WaitGroup
		// Registered before the stop, so it runs after the stop's release.
		testcleanup.Add(t, func() { testwait.Returns(t, "the two passes and the upload to end", actors.Wait) })
		deleted := newRemovalStop(t)
		holding := make(chan pgx.Tx, 1)
		first := rig.pass()
		first.AfterP2 = func(_ context.Context, tx pgx.Tx, removed string) {
			if removed != sha {
				return
			}
			holding <- tx
			<-deleted.release
		}
		var secondReadNoHolder atomic.Bool
		second := rig.pass()
		second.AfterP1 = func(_ context.Context, _ pgx.Tx, read string) {
			if read == sha {
				secondReadNoHolder.Store(true)
			}
		}
		firstReturned, secondReturned := make(chan struct{}), make(chan struct{})
		actors.Go(func() {
			defer close(firstReturned)
			first.Pass(ctx)
		})
		holder := testwait.Receive(t, "the first pass to delete the object and stop before it marks the removal", holding)
		if _, held := storedObject(t, rig.store, sha); held {
			t.Fatal("the store holds the object once the first pass deleted it")
		}
		// The second pass lists the hash, still owed, and queues for its lock behind the first.
		actors.Go(func() {
			defer close(secondReturned)
			second.Pass(ctx)
		})
		storetest.WaitForLockWaiters(t, holder, 1)
		// The upload writes the object the first pass deleted, and queues for the lock in turn.
		answered := make(chan *httptest.ResponseRecorder, 1)
		rig.serve(&actors, rig.newUpload(t, "twice-again.txt", content), answered)
		if answer := awaitQueuedOrAnswered(t, holder, 2, answered); answer != nil {
			t.Fatalf("the upload answered %d %s while the first pass held the hash's lock, want it to wait for that pass's commit",
				answer.Code, answer.Body.String())
		}
		storetest.WaitForLockWaiters(t, holder, 2)
		if waiting := hashLockWaiters(t, holder, sha); waiting != 2 {
			t.Fatalf("%d backends wait for the hash's lock, want the second pass and the upload", waiting)
		}
		deleted.letGo()
		testwait.Receive(t, "the first pass to return", firstReturned)
		testwait.Receive(t, "the second pass to return", secondReturned)
		rig.requireStored(t, "after both passes", testwait.Receive(t, "the upload's answer", answered), content, 1)
		if secondReadNoHolder.Load() {
			t.Error("the second pass read that no version holds the hash and went on to its delete, want it to find the removal made")
		}
		if taken, want := rig.store.taken(sha), []string{objectDeleted, putWrote, putHeld}; !slices.Equal(taken, want) {
			t.Errorf("the store took %q of the hash, want %q: one delete, the first pass's", taken, want)
		}
		if state := removalOf(t, rig.database, sha); state.stands {
			t.Errorf("after both passes and the upload the removal of the hash stands (%+v), want none", state)
		}
	})

	t.Run("a store that refuses the delete", func(t *testing.T) {
		content := []byte("Bytes the bucket will not let go at first.\n")
		_, sha := rig.owes(t, "refused.txt", content)
		rig.store.forget(sha)
		// Listening from here on, after the delete's own notification: what arrives first on
		// this connection is the first notification sent since.
		listener, err := rig.database.Pool.Listener(ctx)
		if err != nil {
			t.Fatalf("open a listening connection: %v", err)
		}
		defer listener.Close(ctx)
		if _, err := listener.Exec(ctx, "listen "+files.RemovalsOwedChannel); err != nil {
			t.Fatalf("listen on %s: %v", files.RemovalsOwedChannel, err)
		}
		refusal := errors.New("the bucket refused the delete")
		var logs logtest.Buffer
		pass := rig.pass()
		pass.Logger = slog.New(slog.NewTextHandler(&logs, nil))

		rig.store.SetFailure(refusal)
		pass.Pass(ctx)
		rig.store.SetFailure(nil)

		state := removalOf(t, rig.database, sha)
		if !state.stands || state.removed || state.triedAt == nil || state.lastError == nil || *state.lastError != refusal.Error() {
			t.Fatalf("after the refused delete the removal is %+v (last_error %q), want it owed, with tried_at and the store's error", state, deref(state.lastError))
		}
		if _, held := storedObject(t, rig.store, sha); !held {
			t.Fatal("after the refused delete the store holds no object of the hash")
		}
		line := logs.Lines(sha)
		if logged := logs.String(); strings.Count(logged, "\n") != 1 || line != logged ||
			!strings.Contains(line, "level=ERROR") || !strings.Contains(line, "sha256="+sha) || !strings.Contains(line, refusal.Error()) {
			t.Fatalf("the pass logged %q, want one error line naming the hash and the store's error", logged)
		}
		// The failed try announced nothing: the first notification on the channel since the
		// delete's is this test's own, sent after the pass returned.
		const own = "sent by the test"
		if _, err := rig.database.Pool.Exec(ctx, `select pg_notify($1, $2)`, files.RemovalsOwedChannel, own); err != nil {
			t.Fatalf("notify %s: %v", files.RemovalsOwedChannel, err)
		}
		notification, err := listener.WaitForNotification(testwait.Context(t))
		if err != nil {
			t.Fatalf("wait for a notification on %s: %v", files.RemovalsOwedChannel, err)
		}
		if notification.Payload != own {
			t.Fatalf("the first notification on %s after the failed try carries %q, want the test's own: a failed try wakes no pass",
				files.RemovalsOwedChannel, notification.Payload)
		}

		pass.Pass(ctx)
		if _, held := storedObject(t, rig.store, sha); held {
			t.Fatal("after the next pass the store still holds the object")
		}
		if state := removalOf(t, rig.database, sha); !state.stands || !state.removed {
			t.Fatalf("after the next pass the removal is %+v, want it removed", state)
		}
		if taken, want := rig.store.taken(sha), []string{deleteRefused, objectDeleted}; !slices.Equal(taken, want) {
			t.Errorf("the store took %q of the hash, want %q", taken, want)
		}
		if logged := logs.String(); strings.Count(logged, "\n") != 1 {
			t.Errorf("the pass that deleted the object logged a line of its own: %q", logged)
		}
	})

	t.Run("a process of an earlier build in the fleet", func(t *testing.T) {
		const silent = 20 * time.Second
		if silent <= processes.LiveWindow || silent >= store.OwnerLockLegacyWindow {
			t.Fatalf("a heartbeat %s old is not between the live window (%s) and the owner lock's (%s), which this row is about",
				silent, processes.LiveWindow, store.OwnerLockLegacyWindow)
		}
		content := []byte("Bytes an earlier build's upload could still name.\n")
		_, sha := rig.owes(t, "gated.txt", content)
		rig.store.forget(sha)
		// A row as a build before the removal writes it, with no row in server_process_file_removal.
		var earlier string
		if err := rig.database.Pool.QueryRow(ctx, `
			insert into server_processes (instance, commit, signing_keys, heartbeat_at)
			values (gen_random_uuid(), 'earlier0commit', '{fingerprint}', now() - make_interval(secs => $1))
			returning instance::text
		`, silent.Seconds()).Scan(&earlier); err != nil {
			t.Fatalf("add a server process of an earlier build: %v", err)
		}
		testcleanup.Add(t, func() {
			seedExec(t, rig.database, "the earlier build's process, gone", `delete from server_processes where instance::text = $1`, earlier)
		})
		pass := rig.pass()

		pass.Pass(ctx)
		if _, held := storedObject(t, rig.store, sha); !held {
			t.Fatal("the pass deleted the object while a process of an earlier build was in the fleet")
		}
		if state := removalOf(t, rig.database, sha); !state.stands || state.removed || state.triedAt != nil {
			t.Fatalf("beside the earlier build the removal is %+v, want it owed and never tried", state)
		}
		if taken := rig.store.taken(sha); len(taken) != 0 {
			t.Fatalf("beside the earlier build the store took %q of the hash, want no call", taken)
		}

		seedExec(t, rig.database, "the earlier build's process, silent past the window", `
			update server_processes set heartbeat_at = now() - make_interval(secs => $2) where instance::text = $1
		`, earlier, (store.OwnerLockLegacyWindow + time.Minute).Seconds())
		pass.Pass(ctx)
		if _, held := storedObject(t, rig.store, sha); held {
			t.Fatal("the pass left the object once the earlier build's process was past the window")
		}
		if state := removalOf(t, rig.database, sha); !state.stands || !state.removed {
			t.Fatalf("once the earlier build's process was past the window the removal is %+v, want it removed", state)
		}
	})

	t.Run("a hash another file's live version holds", func(t *testing.T) {
		content := []byte("Bytes two files hold.\n")
		sha := files.SHA256(content)
		first := uploadVersions(t, rig.handler, rig.owner, "one-of-two.txt", "text/plain", content)
		second := uploadVersions(t, rig.handler, rig.owner, "two-of-two.txt", "text/plain", content)
		rig.remove(t, first)
		rig.store.forget(sha)
		pass := rig.pass()

		pass.Pass(ctx)
		if state := removalOf(t, rig.database, sha); state.stands {
			t.Fatalf("after the pass the removal of a hash a live version holds is %+v, want its row gone", state)
		}
		if object, held := storedObject(t, rig.store, sha); !held || !bytes.Equal(object, content) {
			t.Fatal("the pass removed the object of a hash another file's live version holds")
		}
		if taken := rig.store.taken(sha); len(taken) != 0 {
			t.Fatalf("the store took %q of a hash a live version holds, want no call", taken)
		}
		if served := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/artifacts/"+second.ID+"/versions/1", nil, "alice"); served.Code != http.StatusOK || !bytes.Equal(served.Body.Bytes(), content) {
			t.Fatalf("the live file's version answers %d with %d bytes after the pass, want its bytes", served.Code, served.Body.Len())
		}

		rig.remove(t, second)
		pass.Pass(ctx)
		if _, held := storedObject(t, rig.store, sha); held {
			t.Fatal("the pass left the object once the last version holding its hash was deleted")
		}
		if state := removalOf(t, rig.database, sha); !state.stands || !state.removed {
			t.Fatalf("after the delete of the last version and a pass the removal is %+v, want it removed", state)
		}
	})

	t.Run("the pass runs after a delete's commit, and 5 minutes on with no wake", func(t *testing.T) {
		woken, refused := []byte("Bytes a delete's commit removes.\n"), []byte("Bytes only the timer removes.\n")
		wokenSHA, refusedSHA := files.SHA256(woken), files.SHA256(refused)
		wokenFile := uploadVersions(t, rig.handler, rig.owner, "woken.txt", "text/plain", woken)
		refusedFile := uploadVersions(t, rig.handler, rig.owner, "timed.txt", "text/plain", refused)

		// The process's shared listener, as cmd/dispatch runs it, with the pass's channel on it.
		hub := &pglisten.Hub{Owner: "file removals test", Dial: rig.database.Pool.Listener}
		wake := hub.Wake(files.RemovalsOwedChannel)
		hubCtx, stopHub := context.WithCancel(ctx)
		hubStopped := make(chan struct{})
		go func() {
			defer close(hubStopped)
			hub.Run(hubCtx)
		}()
		testcleanup.Add(t, func() {
			stopHub()
			testwait.Receive(t, "the listener hub to stop", hubStopped)
		})
		// The hub signals every wake once its LISTEN stands. Taken here, so the loop starts with
		// no wake waiting, and each pass after its first is one a notification or its own timer
		// earned.
		testwait.Receive(t, "the hub's signal after its LISTEN", wake)

		// The loop cmd/dispatch runs (fileRemovalLoop): unleased, woken on the hub's wake, its
		// pass the removal pass's, here on a clock the test moves.
		start := time.Date(2026, time.December, 2, 12, 0, 0, 0, time.UTC)
		fake := clocktest.New(start)
		var logs logtest.Buffer
		pass := rig.pass()
		pass.Clock, pass.Logger = fake, slog.New(slog.NewTextHandler(&logs, nil))
		loopCtx, stopLoop := context.WithCancel(ctx)
		loopStopped := make(chan struct{})
		go func() {
			defer close(loopStopped)
			duty.RunWoken(loopCtx, duty.WokenLoop{Wake: wake, Clock: fake, Pass: pass.Pass})
		}()
		testcleanup.Add(t, func() {
			stopLoop()
			testwait.Receive(t, "the removal loop to stop", loopStopped)
		})
		due := start.Add(files.RemovalPeriod)
		fake.AwaitArmedAt(t, "the loop's one timer, 5 minutes on from its first pass", due)

		// A delete's commit: the owed row's notification wakes the loop. The clock has not moved,
		// so only the wake can have run the pass that removes the object.
		rig.remove(t, wokenFile)
		testwait.Until(t, "the pass that the delete's commit woke to remove the object (whether the store holds it)", func() (bool, bool) {
			_, held := storedObject(t, rig.store, wokenSHA)
			return held, !held
		})
		testwait.Until(t, "that pass to mark the removal (the removal it last read)", func() (removalState, bool) {
			state := removalOf(t, rig.database, wokenSHA)
			return state, state.removed
		})
		fake.AwaitArmedAt(t, "the loop's one timer once the woken pass ran", due)

		// A removal no wake announces: the store refuses the delete the next commit wakes, and a
		// failed try notifies nothing. Once the store answers again the object waits for the
		// loop's timer alone.
		rig.store.SetFailure(errors.New("the bucket refused the delete"))
		rig.remove(t, refusedFile)
		testwait.Until(t, "the woken pass to try the delete the store refuses (the removal it last read)", func() (removalState, bool) {
			state := removalOf(t, rig.database, refusedSHA)
			return state, state.triedAt != nil
		})
		rig.store.SetFailure(nil)
		fake.AwaitArmedAt(t, "the loop's one timer once the refused pass ran", due)
		fake.Advance(files.RemovalPeriod - time.Second)
		if _, held := storedObject(t, rig.store, refusedSHA); !held {
			t.Fatalf("the object left the store a second before the loop's timer, with no wake since the refused try")
		}
		if state := removalOf(t, rig.database, refusedSHA); !state.stands || state.removed {
			t.Fatalf("a second before the loop's timer the removal is %+v, want it owed", state)
		}
		fake.Advance(time.Second)
		testwait.Until(t, "the pass 5 minutes on, which no wake ran, to remove the object (whether the store holds it)", func() (bool, bool) {
			_, held := storedObject(t, rig.store, refusedSHA)
			return held, !held
		})
		testwait.Until(t, "that pass to mark the removal (the removal it last read)", func() (removalState, bool) {
			state := removalOf(t, rig.database, refusedSHA)
			return state, state.removed
		})
		fake.AwaitArmedAt(t, "the loop's one timer, 5 minutes on again", due.Add(files.RemovalPeriod))
		if lines := logs.Lines("level=ERROR"); strings.Count(lines, "\n") != 1 || !strings.Contains(lines, "sha256="+refusedSHA) {
			t.Errorf("the loop's passes logged the error lines %q, want the one refused delete's", lines)
		}
	})

	t.Run("a removed row older than 24 hours", func(t *testing.T) {
		old, recent := files.SHA256([]byte("An object removed 25 hours ago.\n")), files.SHA256([]byte("An object removed 23 hours ago.\n"))
		seedExec(t, rig.database, "two removed rows, one older than 24 hours", `
			insert into artifact_object_removals (sha256, owed_at, removed_at)
			values ($1, now() - interval '26 hours', now() - interval '25 hours'),
			       ($2, now() - interval '24 hours', now() - interval '23 hours')
		`, old, recent)
		rig.pass().Pass(ctx)
		if state := removalOf(t, rig.database, old); state.stands {
			t.Errorf("the row removed 25 hours ago is %+v after a pass, want it gone", state)
		}
		if state := removalOf(t, rig.database, recent); !state.stands || !state.removed {
			t.Errorf("the row removed 23 hours ago is %+v after a pass, want it kept, removed", state)
		}
	})

	t.Run("a pass with no store", func(t *testing.T) {
		content := []byte("Bytes a process with no store never touches.\n")
		_, sha := rig.owes(t, "storeless.txt", content)
		rig.store.forget(sha)
		pass := rig.pass()
		pass.Store = nil
		var refused any
		func() {
			defer func() { refused = recover() }()
			pass.Pass(ctx)
		}()
		if refused == nil {
			t.Fatal("a pass with no store ran, want it to refuse: a process with no store runs none")
		}
		if state := removalOf(t, rig.database, sha); !state.stands || state.removed || state.triedAt != nil {
			t.Fatalf("after the pass with no store the removal is %+v, want it owed and never tried", state)
		}
		if _, held := storedObject(t, rig.store, sha); !held {
			t.Fatal("the store holds no object of the hash after a pass that had no store")
		}
		// A process with the store removes it.
		rig.pass().Pass(ctx)
		if _, held := storedObject(t, rig.store, sha); held {
			t.Fatal("a pass with the store left the object the storeless pass could not remove")
		}
	})
}

// TestFileDeleteBackfill: backfill-files' three passes beside a delete, each driven with the hook
// between its read of a row and its write (files.PassOptions). A restore that read a version's
// object before the version's file was deleted writes no bytes into the deleted row and counts no
// failure. A verify that listed a version whose file is deleted, and whose object a pass removed,
// before it reads the object reads the row again and counts no failure. And a backfill whose Put
// of a row's bytes comes after the row's file was deleted, and after a pass removed the object,
// clears nothing, counts no failure and leaves the hash owed, so the next pass removes the object
// the Put wrote. The server has no file store, so an upload's bytes stay in its row, as on a
// deployment before its backfill; the bucket is the one the passes are given.
func TestFileDeleteBackfill(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "BKFL", "Files a backfill meets a delete on", "The spec.\n").Key
	owner := "/api/v1/issues/" + issue
	bucket := newRemovalStore()
	// The rig's delete and removal pass, on this server, which has no file store, and the bucket
	// the passes are given.
	rig := &removalRig{handler: handler, database: database, store: bucket, issue: issue, owner: owner}
	// versionID is the id of the one version of file, which the passes name a row by.
	versionID := func(t *testing.T, file model.Artifact) string {
		t.Helper()
		var id string
		if err := database.Pool.QueryRow(ctx, `select id::text from artifact_versions where artifact_id = $1`, file.ID).Scan(&id); err != nil {
			t.Fatalf("read the version of %s: %v", file.Name, err)
		}
		return id
	}
	// moved uploads content as name and moves its bytes out of its row into the bucket, as a
	// backfill that met no delete does.
	moved := func(t *testing.T, name string, content []byte) model.Artifact {
		t.Helper()
		file := uploadVersions(t, handler, owner, name, "text/plain", content)
		var out strings.Builder
		report, err := files.BackfillRows(ctx, database.Pool, bucket, &out, files.PassOptions{})
		if err != nil || report.Done != 1 || len(report.Failed) != 0 {
			t.Fatalf("move %s into the bucket: %+v, %v:\n%s", name, report, err, out.String())
		}
		if rows := fileVersionRows(t, database, file.ID); len(rows) != 1 || rows[0].Bytes {
			t.Fatalf("after the backfill the versions of %s are %+v, want its one row cleared of its bytes", name, rows)
		}
		return file
	}
	// requireTaken fails unless rows is file's one version made a tombstone that holds no bytes.
	requireTaken := func(t *testing.T, file model.Artifact) {
		t.Helper()
		if rows := fileVersionRows(t, database, file.ID); len(rows) != 1 || rows[0].DeletedAt == nil || rows[0].Bytes || rows[0].SHA256 != nil {
			t.Fatalf("the versions of %s are %+v, want its one version deleted, with no bytes and no hash", file.Name, rows)
		}
	}

	t.Run("a restore that read the object before the delete", func(t *testing.T) {
		content := []byte("Bytes a restore read before their file was deleted.\n")
		file := moved(t, "restored.txt", content)
		id := versionID(t, file)
		var between []string
		var out strings.Builder
		report, err := files.RestoreRows(ctx, database.Pool, bucket, &out, files.PassOptions{
			BetweenReadAndWrite: func(_ context.Context, version string) {
				between = append(between, version)
				rig.remove(t, file)
			},
		})
		if err != nil || report.Done != 0 || len(report.Failed) != 0 {
			t.Fatalf("the restore beside the delete: %+v, %v, want nothing restored and no failure:\n%s", report, err, out.String())
		}
		if !slices.Equal(between, []string{id}) {
			t.Fatalf("the restore read the objects of %q before its writes, want the deleted file's version %s alone", between, id)
		}
		requireTaken(t, file)
	})

	t.Run("a verify that picked a row deleted since", func(t *testing.T) {
		content := []byte("Bytes a verify listed before their file was deleted.\n")
		sha := files.SHA256(content)
		file := moved(t, "verified.txt", content)
		id := versionID(t, file)
		var between []string
		var out strings.Builder
		report, err := files.VerifyRows(ctx, database.Pool, bucket, &out, files.PassOptions{
			BetweenReadAndWrite: func(_ context.Context, version string) {
				between = append(between, version)
				rig.remove(t, file)
				rig.pass().Pass(ctx)
			},
		})
		if err != nil || report.Done != 0 || len(report.Failed) != 0 {
			t.Fatalf("the verify beside the delete: %+v, %v, want nothing verified and no failure:\n%s", report, err, out.String())
		}
		if !slices.Equal(between, []string{id}) {
			t.Fatalf("the verify listed %q, want the deleted file's version %s alone", between, id)
		}
		if _, held := storedObject(t, bucket, sha); held {
			t.Fatal("the bucket holds the object the pass removed before the verify read it, so the verify read no missing object")
		}
		requireTaken(t, file)
	})

	t.Run("a backfill whose Put comes after a pass deleted the object", func(t *testing.T) {
		content := []byte("Bytes a backfill read before their file was deleted.\n")
		sha := files.SHA256(content)
		file := uploadVersions(t, handler, owner, "moved.txt", "text/plain", content)
		id := versionID(t, file)
		var between []string
		var out strings.Builder
		report, err := files.BackfillRows(ctx, database.Pool, bucket, &out, files.PassOptions{
			BetweenReadAndWrite: func(_ context.Context, version string) {
				between = append(between, version)
				rig.remove(t, file)
				rig.pass().Pass(ctx)
				if state := removalOf(t, database, sha); !state.stands || !state.removed {
					t.Fatalf("after the delete and a pass, before the backfill's Put, the removal is %+v, want it removed", state)
				}
			},
		})
		if err != nil || report.Done != 0 || len(report.Failed) != 0 {
			t.Fatalf("the backfill beside the delete: %+v, %v, want nothing moved and no failure:\n%s", report, err, out.String())
		}
		if !slices.Equal(between, []string{id}) {
			t.Fatalf("the backfill read %q before its Puts, want the deleted file's version %s alone", between, id)
		}
		requireTaken(t, file)
		if object, held := storedObject(t, bucket, sha); !held || !bytes.Equal(object, content) {
			t.Fatal("the bucket holds no object of the hash after the backfill's Put, so the next pass has nothing to remove")
		}
		if state := removalOf(t, database, sha); !state.stands || state.removed {
			t.Fatalf("after the backfill's Put the removal is %+v, want the hash owed again", state)
		}

		rig.pass().Pass(ctx)
		if _, held := storedObject(t, bucket, sha); held {
			t.Fatal("the next pass left the object the backfill's Put wrote, which no version holds")
		}
		if state := removalOf(t, database, sha); !state.stands || !state.removed {
			t.Fatalf("after the next pass the removal is %+v, want it removed", state)
		}
		if taken, want := bucket.taken(sha), []string{objectDeleted, putWrote, objectDeleted}; !slices.Equal(taken, want) {
			t.Errorf("the bucket took %q of the hash, want %q", taken, want)
		}
	})
}

// TestFileDeleteUploadTheStoreRefuses: an upload of bytes whose removal a delete owes puts them
// again inside its transaction, and a store that refuses that second Put refuses the upload as
// one that refuses the first Put does, 502 FILE_STORE_UNAVAILABLE in the same words, so no
// committed row names an object the store may lack. The store starts to refuse between the
// upload's two Puts, at the server's seam (server.afterUploadPut). The refused upload writes
// nothing: the file keeps its one deleted version, the removal stays owed, and the owner's lock
// is free, since the same upload sent again once the store answers is taken and takes the removal
// back.
func TestFileDeleteUploadTheStoreRefuses(t *testing.T) {
	t.Parallel()
	rig := newRemovalRig(t, "UPRF")
	const name = "refused-again.txt"
	content := []byte("Bytes the store refuses the second time.\n")
	file, sha := rig.owes(t, name, content)
	before := fileVersionRows(t, rig.database, file.ID)
	refusal := errors.New("the bucket refused the write")
	upload := func() *httptest.ResponseRecorder {
		t.Helper()
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, rig.newUpload(t, name, content))
		return response
	}
	requireRefused := func(what string, response *httptest.ResponseRecorder) {
		t.Helper()
		if response.Code != http.StatusBadGateway || refusalCode(response.Body.Bytes()) != apicode.FileStoreUnavailable.V1Name() {
			t.Fatalf("%s: the upload answered %d %s, want 502 %s", what, response.Code, response.Body.String(), apicode.FileStoreUnavailable.V1Name())
		}
		if rows := fileVersionRows(t, rig.database, file.ID); !equalVersionRows(rows, before) {
			t.Fatalf("%s: the refused upload changed the file's versions: %+v, want %+v", what, rows, before)
		}
		if state := removalOf(t, rig.database, sha); !state.stands || state.removed {
			t.Fatalf("%s: after the refused upload the removal of the hash is %+v, want it still owed", what, state)
		}
	}

	// The first Put refused: the answer the second's refusal must match.
	rig.store.SetFailure(refusal)
	first := upload()
	rig.store.SetFailure(nil)
	requireRefused("the store refusing the first Put", first)

	// The second Put refused: the first found the object standing, and the store refuses from
	// then on.
	rig.store.forget(sha)
	rig.served.afterUploadPut = func(_ context.Context, put string) {
		if put == sha {
			rig.store.SetFailure(refusal)
		}
	}
	second := upload()
	rig.served.afterUploadPut = nil
	rig.store.SetFailure(nil)
	requireRefused("the store refusing the second Put", second)
	if second.Body.String() != first.Body.String() {
		t.Fatalf("the upload whose second Put the store refused answered %s, want the answer of one whose first Put it refused: %s",
			second.Body.String(), first.Body.String())
	}
	if taken, want := rig.store.taken(sha), []string{putHeld}; !slices.Equal(taken, want) {
		t.Fatalf("the store took %q of the hash, want %q: the first Put alone", taken, want)
	}

	// The same upload once the store answers: it is taken, and takes the removal back.
	rig.requireStored(t, "the upload sent again once the store answers", upload(), content, 2)
	if state := removalOf(t, rig.database, sha); state.stands {
		t.Fatalf("after the upload the store took, the removal of the hash is %+v, want none", state)
	}
}

// TestFileDeleteUploadMakesItLive: an upload under a deleted file's name, of an issue's file and
// of a project's, is the file's next version and makes the file live. A deleted version holds no
// hash, so the deleted file's newest version has no token: an upload that names the token either
// deleted version had is refused 409 PRECONDITION_FAILED, as an upload naming a token where the
// artifact has none is (uploadNoTokenRefusal), before its object is written, and one that names
// none is taken. The file then reads live and is listed, its own row never marked; its deleted
// versions answer 410 with the version's mark, and its new version serves its bytes and carries a
// token the next upload names. An upload of the very bytes a deleted version held is taken too,
// and takes back the removal the delete owed of their hash.
func TestFileDeleteUploadMakesItLive(t *testing.T) {
	t.Parallel()
	memory := filestest.NewMemory()
	handler, database, _ := newTestServer(t, testServerOptions{files: memory})
	const project = "UPLV"
	issue := createInteractionIssue(t, handler, project, "Uploads under a deleted file's name", "The spec.\n").Key
	for _, row := range []struct{ what, owner, name string }{
		{"an issue's file", "/api/v1/issues/" + issue, "notes.txt"},
		{"a project's file", "/api/v1/projects/" + project, "handbook.txt"},
	} {
		t.Run(row.what, func(t *testing.T) {
			first, second, third := []byte(row.what+": the first version.\n"), []byte(row.what+": the second version.\n"), []byte(row.what+": the third version.\n")
			file := uploadVersions(t, handler, row.owner, row.name, "text/plain", first, second)
			read := "/api/v1/artifacts/" + file.ID
			requireDeleteAnswered(t, "delete "+row.what, dispatchRequest(t, handler, http.MethodDelete, read, nil, "alice"))
			deleted := fileVersionRows(t, database, file.ID)
			if len(deleted) != 2 || deleted[0].DeletedAt == nil || deleted[1].DeletedAt == nil {
				t.Fatalf("after the delete the versions are %+v, want both deleted", deleted)
			}
			requireFileDeletedAnswer(t, "GET "+read+" of the deleted file", dispatchRequest(t, handler, http.MethodGet, read, nil, "alice"),
				row.name, *deleted[1].DeletedAt, 0)

			upload := func(content []byte, token string) *httptest.ResponseRecorder {
				t.Helper()
				fields := map[string]string{"name": row.name}
				if token != "" {
					fields["precondition"] = encodeUploadBase(t, map[string]string{"document": token})
				}
				return multipartRequest(t, handler, row.owner+"/artifacts", fields, row.name, "text/plain", content, "alice")
			}

			// The token either deleted version had names nothing now.
			objects := memory.Len()
			for index, content := range [][]byte{first, second} {
				refused := upload(third, fileVersionTokenOf(content))
				if refused.Code != http.StatusConflict || refusalCode(refused.Body.Bytes()) != "PRECONDITION_FAILED" ||
					!strings.Contains(refused.Body.String(), "has no token for an upload to name: send it again naming no token") {
					t.Fatalf("an upload naming the token deleted version %d had = %d %s, want 409 PRECONDITION_FAILED asking for the upload again naming no token",
						index+1, refused.Code, refused.Body.String())
				}
			}
			if rows := fileVersionRows(t, database, file.ID); !equalVersionRows(rows, deleted) {
				t.Fatalf("the refused uploads changed the versions: %+v, want %+v", rows, deleted)
			}
			if memory.Len() != objects {
				t.Fatalf("the store holds %d objects after the refused uploads, want the %d it held: a refused upload writes no object", memory.Len(), objects)
			}

			// An upload naming none is the file's next version, and the file is live.
			taken := upload(third, "")
			if taken.Code != http.StatusCreated {
				t.Fatalf("an upload naming no token under the deleted file's name = %d %s, want 201", taken.Code, taken.Body.String())
			}
			made := decodeBody[uploadedArtifact](t, taken)
			if made.Artifact.ID != file.ID || made.Version.Number != 3 || made.Version.Token == nil || *made.Version.Token != fileVersionTokenOf(third) ||
				made.Artifact.DeletedAt != nil {
				t.Fatalf("the upload answered artifact %s (deleted_at %v) version %+v, want version 3 of %s, live, carrying the token of its bytes",
					made.Artifact.ID, made.Artifact.DeletedAt, made.Version, file.ID)
			}
			live := dispatchRequest(t, handler, http.MethodGet, read, nil, "alice")
			if live.Code != http.StatusOK {
				t.Fatalf("GET %s after the upload = %d %s, want the file live", read, live.Code, live.Body.String())
			}
			artifact := decodeBody[model.Artifact](t, live)
			if artifact.DeletedAt != nil || artifact.DeletedBy != nil || len(artifact.Versions) != 3 {
				t.Fatalf("the file reads deleted_at %v and %d versions after the upload, want it live with its three versions", artifact.DeletedAt, len(artifact.Versions))
			}
			for index, version := range artifact.Versions {
				gone := index < 2
				if (version.DeletedAt != nil) != gone || (version.Token == nil) != gone || (version.SHA256 == nil) != gone {
					t.Errorf("version %d reads %+v after the upload, want it deleted with no hash and no token: %t", version.Number, version, gone)
				}
			}
			if _, listed := listedIDs(t, handler, row.owner+"/artifacts", "")[file.ID]; !listed {
				t.Errorf("GET %s/artifacts leaves out the file an upload made live", row.owner)
			}
			if at, by := deletedMark(t, database, file.ID); at != nil || by != nil {
				t.Errorf("the file's own row is marked at %v by %+v, want no mark on it before or after the upload", at, by)
			}

			// Its deleted versions stay deleted, and its new one serves its bytes.
			for number := 1; number <= 2; number++ {
				target := fmt.Sprintf("%s/versions/%d", read, number)
				requireFileDeletedAnswer(t, "GET "+target+" of the file made live", dispatchRequest(t, handler, http.MethodGet, target, nil, "alice"),
					row.name, *deleted[number-1].DeletedAt, number)
			}
			if served := dispatchRequest(t, handler, http.MethodGet, read+"/versions/3", nil, "alice"); served.Code != http.StatusOK || !bytes.Equal(served.Body.Bytes(), third) {
				t.Fatalf("GET %s/versions/3 = %d with %d bytes, want the upload's bytes", read, served.Code, served.Body.Len())
			}

			// The bytes of deleted version 2 again, naming the token of the version that stands:
			// the delete owed the removal of their hash, and the upload takes it back.
			owed := files.SHA256(second)
			if state := removalOf(t, database, owed); !state.stands || state.removed {
				t.Fatalf("before the upload of deleted version 2's bytes the removal of their hash is %+v, want it owed", state)
			}
			again := upload(second, fileVersionTokenOf(third))
			if again.Code != http.StatusCreated || decodeBody[uploadedArtifact](t, again).Version.Number != 4 {
				t.Fatalf("an upload of deleted version 2's bytes naming the standing token = %d %s, want 201 and version 4", again.Code, again.Body.String())
			}
			if state := removalOf(t, database, owed); state.stands {
				t.Errorf("after the upload of deleted version 2's bytes the removal of their hash is %+v, want none", state)
			}
			if object, held := storedObject(t, memory, owed); !held || !bytes.Equal(object, second) {
				t.Errorf("the store holds no object of the bytes version 4 names")
			}
			if state := removalOf(t, database, files.SHA256(first)); !state.stands || state.removed {
				t.Errorf("the removal of deleted version 1's hash is %+v, want it still owed: no upload names its bytes", state)
			}
		})
	}
}

// TestFileDeleteAtACut: a file's mark at a cut is its present one, its newest version's as that
// version stands now, whichever versions the cut holds, and a version's mark is its own as it
// stands now. So a deleted file and a deleted version read deleted at every cut, the cuts before
// the delete among them, since their bytes are gone, and a file live now reads live at every cut.
// An issue's file and a project's are read, by a person and by an agent's token, through every
// route of the walk of deletedFileAnswers that answers as_of, at four cuts: between the upload of
// each file's version 1 and that of its version 2, before three deletes, after them, and after an
// upload. The three deletes are a version's, a whole file's, and a whole file's that an upload then
// makes live. Each route is held to its class as TestFileDeleteRoutes holds it at the present,
// against a file nothing deleted, read at the newest version the cut holds of it. The file deleted
// whole reads 410 at every cut. The file whose version 1 alone is deleted reads live and is listed
// at every cut, the cut between its two versions included, where the deleted version 1 is the only
// version the cut holds, and its version 1 answers 410 at every cut. The file made live again
// reads live and is listed at every cut, the cuts before its upload included, where its newest
// version at the cut is one the delete took, and each version the delete took answers 410 at every
// cut; the version the upload made is served at the cut after it. The lists that answer as_of
// leave out a file that reads deleted at the cut and hold each that reads live.
func TestFileDeleteAtACut(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	const project = "FCUT"
	issue := createInteractionIssue(t, handler, project, "Files read at a cut", "The spec.\n").Key
	f := &fileDeleteFixture{handler: handler, database: database, project: project, issue: issue}

	// The routes of the walk, and the lists of files, that answer as_of: /api/v1's alone, since
	// /api/v2 declares no such key.
	answers := map[string]bool{}
	for _, route := range servedAt(apiV1, (&server{}).routes()) {
		answers[route.Method+" "+route.Pattern] = rowAnswersAsOf(route)
	}
	var routes, lists []string
	for _, route := range fileWalkOrder() {
		if answers[route] {
			routes = append(routes, route)
		}
	}
	for _, route := range slices.Sorted(maps.Keys(fileDeleteLists)) {
		if answers[route] {
			lists = append(lists, route)
		}
	}
	if len(routes) == 0 || len(lists) == 0 {
		t.Fatalf("%d routes of the walk and %d lists of files answer as_of, so the cuts read nothing", len(routes), len(lists))
	}

	// cutSubject is the four files of one owner: one nothing deletes, one whose version 1 is
	// deleted, one deleted whole, and one deleted whole that an upload makes live again, with
	// the mark each delete left.
	type cutSubject struct {
		what, owner                 string
		issueOwned                  bool
		kept, partly, whole, again  model.Artifact
		versionAt, wholeAt, againAt time.Time
	}
	// upload uploads version number of the file name to owner, as alice, and answers the file.
	upload := func(owner, name string, number int) model.Artifact {
		t.Helper()
		response := multipartRequest(t, handler, owner+"/artifacts", map[string]string{"name": name},
			name, "text/plain", fmt.Appendf(nil, "Version %d of %s\n", number, name), "alice")
		uploaded := decodeBody[uploadedArtifact](t, response)
		if response.Code != http.StatusCreated || uploaded.Version.Number != number {
			t.Fatalf("upload %s to %s: status=%d body=%s, want 201 and version %d", name, owner, response.Code, response.Body.String(), number)
		}
		return uploaded.Artifact
	}
	var subjects []*cutSubject
	for _, owner := range []struct {
		what, path, prefix string
		issueOwned         bool
	}{
		{"an issue's file", "/api/v1/issues/" + issue, "issue", true},
		{"a project's file", "/api/v1/projects/" + project, "project", false},
	} {
		subjects = append(subjects, &cutSubject{
			what: owner.what, owner: owner.path, issueOwned: owner.issueOwned,
			kept: upload(owner.path, owner.prefix+"-kept.txt", 1), partly: upload(owner.path, owner.prefix+"-partly.txt", 1),
			whole: upload(owner.path, owner.prefix+"-whole.txt", 1), again: upload(owner.path, owner.prefix+"-again.txt", 1),
		})
	}
	// cut is a cut every write made so far is at or before, and every write made after it returns
	// is after.
	cut := func() asof.Cut {
		t.Helper()
		settleServed(t, served)
		at := databaseCut(t, database)
		awaitDatabasePast(t, database, at.Time())
		return at
	}

	between := cut()
	for _, subject := range subjects {
		for _, file := range []model.Artifact{subject.kept, subject.partly, subject.whole, subject.again} {
			upload(subject.owner, file.Name, 2)
		}
	}
	before := cut()
	for _, subject := range subjects {
		requireDeleteAnswered(t, "delete version 1 of "+subject.partly.Name,
			dispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+subject.partly.ID+"/versions/1", nil, "alice"))
		for _, file := range []model.Artifact{subject.whole, subject.again} {
			requireDeleteAnswered(t, "delete "+file.Name, dispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+file.ID, nil, "alice"))
		}
		partly, whole, again := fileVersionRows(t, database, subject.partly.ID), fileVersionRows(t, database, subject.whole.ID), fileVersionRows(t, database, subject.again.ID)
		if len(partly) != 2 || partly[0].DeletedAt == nil || partly[1].DeletedAt != nil || len(whole) != 2 || whole[1].DeletedAt == nil ||
			len(again) != 2 || again[1].DeletedAt == nil {
			t.Fatalf("after the deletes of %s the versions are %+v, %+v and %+v, want version 1 of the first deleted and both of the others", subject.what, partly, whole, again)
		}
		subject.versionAt, subject.wholeAt, subject.againAt = *partly[0].DeletedAt, *whole[1].DeletedAt, *again[1].DeletedAt
	}
	deleted := cut()
	for _, subject := range subjects {
		upload(subject.owner, subject.again.Name, 3)
	}
	live := cut()

	successes := map[string]int{}
	for _, step := range []struct {
		name string
		at   asof.Cut
		// newest is the newest version the cut holds of the files nothing makes live again, and
		// againNewest that of the file an upload makes live again.
		newest, againNewest int
	}{
		{"between the first and the second versions", between, 1, 1}, {"before the deletes", before, 2, 2},
		{"after the deletes", deleted, 2, 2}, {"after the upload", live, 2, 3},
	} {
		for _, subject := range subjects {
			for _, caller := range fileCallers {
				for _, route := range routes {
					class := deletedFileAnswers[route]
					versioned := strings.Contains(route, "{number}")
					read := func(artifact model.Artifact, number int) *httptest.ResponseRecorder {
						method, _, _ := strings.Cut(route, " ")
						return caller.send(t, handler, method, withAsOf(t, f.target(route, artifact, number), step.at), fileRouteBodies[route])
					}
					what := fmt.Sprintf("%s at a cut %s, for %s as %s:", route, step.name, subject.what, caller.name)
					twin := read(subject.kept, step.newest)
					if answeredWithSuccess(twin) {
						successes[route]++
					}
					// requireDeleted holds got, the read of a deleted file (version 0) or of a
					// deleted version, to the route's class beside the twin's answer.
					requireDeleted := func(what string, got *httptest.ResponseRecorder, name string, at time.Time, version int) {
						t.Helper()
						switch {
						case class == fileAnswer410 && answeredWithSuccess(twin):
							requireFileDeletedAnswer(t, what, got, name, at, version)
						case class == fileAnswerLive:
							if got.Code != twin.Code {
								t.Errorf("%s status=%d body=%s, want %d as the file nothing deleted", what, got.Code, got.Body.String(), twin.Code)
							}
						default:
							requireSameRefusal(t, what, twin, got)
						}
					}
					// requireLive holds got, the read of a live file's live version, to the
					// twin's answer: its status, and its code where the route refuses both.
					requireLive := func(what string, got *httptest.ResponseRecorder) {
						t.Helper()
						if got.Code != twin.Code || (!answeredWithSuccess(twin) && refusalCode(got.Body.Bytes()) != refusalCode(twin.Body.Bytes())) {
							t.Errorf("%s status=%d body=%s, want %d as the file nothing deleted: %s", what, got.Code, got.Body.String(), twin.Code, twin.Body.String())
						}
					}

					requireDeleted(what+" the file deleted whole", read(subject.whole, step.newest), subject.whole.Name, subject.wholeAt, 0)
					if !versioned {
						requireLive(what+" the file an upload made live", read(subject.again, step.againNewest))
						requireLive(what+" the file whose version 1 alone is deleted", read(subject.partly, step.newest))
						continue
					}
					// Of the file an upload made live: the newest version the cut holds of those
					// the delete took, and the version the upload made, which the cut after it
					// alone holds.
					requireDeleted(fmt.Sprintf("%s deleted version %d of the file an upload made live", what, step.newest),
						read(subject.again, step.newest), subject.again.Name, subject.againAt, step.newest)
					if step.againNewest > step.newest {
						requireLive(what+" the version the upload made of the file it made live", read(subject.again, step.againNewest))
					}
					// Version 1 of the file whose version 1 alone is deleted, the only version the
					// cut between its two versions holds, and its live version 2 at every later cut.
					requireDeleted(what+" deleted version 1 of a live file", read(subject.partly, 1), subject.partly.Name, subject.versionAt, 1)
					if step.newest > 1 {
						requireLive(what+" the live version of the file whose version 1 alone is deleted", read(subject.partly, step.newest))
					}
				}
			}
			for _, route := range lists {
				list := fileDeleteLists[route]
				if list.issueOnly && !subject.issueOwned {
					continue
				}
				_, pattern, _ := strings.Cut(route, " ")
				key := issue
				if strings.HasPrefix(pattern, "/api/v1/projects/") {
					key = project
				}
				target := withAsOf(t, strings.ReplaceAll(pattern, "{key}", key), step.at)
				listed := listedIDs(t, handler, target, list.member)
				for _, file := range []struct {
					artifact model.Artifact
					live     bool
				}{
					{subject.kept, true}, {subject.partly, true}, {subject.whole, false}, {subject.again, true},
				} {
					if _, held := listed[file.artifact.ID]; held != file.live {
						t.Errorf("GET %s, at a cut %s, lists %s %t, want %t", target, step.name, file.artifact.Name, held, file.live)
					}
				}
			}
		}
	}
	for _, route := range routes {
		if deletedFileAnswers[route] == fileAnswer410 && successes[route] == 0 {
			t.Errorf("%s answers a deleted file 410, and at no cut did it answer the file nothing deleted with success, so its rows held nothing", route)
		}
	}
}

// gettingStore is the file store of TestFileDeleteVersionReadRacingTheDelete: a filestest.Memory
// whose Get first runs beforeGet, where the test sets one, with the hash it opens, so a test
// commits a delete and its removal pass between the read of a version's bytes and the store's open
// of its object.
type gettingStore struct {
	*filestest.Memory
	beforeGet func(ctx context.Context, sha string)
}

// Get runs beforeGet, then opens the object as the memory store does.
func (s *gettingStore) Get(ctx context.Context, sha string) (*files.Object, error) {
	if s.beforeGet != nil {
		s.beforeGet(ctx, sha)
	}
	return s.Memory.Get(ctx, sha)
}

// TestFileDeleteVersionReadRacingTheDelete: a read of a file version's bytes that a delete takes
// while the read runs answers 410 ARTIFACT_DELETED at /api/v1 and /api/v2 - in the version's words
// with its number where the delete took that version alone, and in the file's words with no
// version where the delete took the whole file - and never 500 FILE_MISSING, the answer of bytes
// the store lost, whose branch alone writes the error line that sends an operator to the bucket's
// versioning (serveFileVersion). Both deletes race each seam: between the read of the file's
// versions and the read of its bytes (server.betweenVersionReads), and after the bytes read and
// before the store opens the object (the store's own Get, after the removal pass removes its
// object); and, with no race, a version of a file at a role's slug that the file's delete took and
// that a Markdown upload then made that role's document, an artifact of kind doc now whose version
// stores no Markdown.
func TestFileDeleteVersionReadRacingTheDelete(t *testing.T) {
	t.Parallel()
	store := &gettingStore{Memory: filestest.NewMemory()}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{files: store})
	issue := createInteractionIssue(t, handler, "RACE", "Reads a delete races", "The spec.\n").Key
	owner := "/api/v1/issues/" + issue
	pass := &files.RemovalPass{DB: database.Pool, Store: store, EarlierBuild: earlierFileRemoval}
	// deleteFirst deletes version 1 of file as alice; deleteWhole deletes the whole file.
	deleteFirst := func(t *testing.T, file model.Artifact) {
		t.Helper()
		requireDeleteAnswered(t, "delete version 1 of "+file.Name,
			dispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+file.ID+"/versions/1", nil, "alice"))
	}
	deleteWhole := func(t *testing.T, file model.Artifact) {
		t.Helper()
		requireDeleteAnswered(t, "delete whole file "+file.Name,
			dispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+file.ID, nil, "alice"))
	}
	// requireFirstDeleted fails t unless got, a read of version 1 of the file id named name, is
	// that version refused in its own words with the mark its row holds now.
	requireFirstDeleted := func(t *testing.T, what string, got *httptest.ResponseRecorder, id, name string) {
		t.Helper()
		rows := fileVersionRows(t, database, id)
		if len(rows) == 0 || rows[0].DeletedAt == nil {
			t.Fatalf("%s: the versions of %s are %+v, want version 1 deleted", what, name, rows)
		}
		requireFileDeletedAnswer(t, what, got, name, *rows[0].DeletedAt, 1)
	}
	// requireWholeDeleted fails t unless got is the whole file refused in its own words, with no
	// version, carrying the mark its newest version holds now.
	requireWholeDeleted := func(t *testing.T, what string, got *httptest.ResponseRecorder, id, name string) {
		t.Helper()
		requireFileDeletedAnswer(t, what, got, name, newestMark(t, database, id), 0)
	}

	races := []struct {
		name    string
		slug    string
		remove  func(t *testing.T, file model.Artifact)
		require func(t *testing.T, what string, got *httptest.ResponseRecorder, id, name string)
	}{
		{"version delete", "ver", deleteFirst, requireFirstDeleted},
		{"whole-file delete", "whole", deleteWhole, requireWholeDeleted},
	}
	for _, api := range []string{"v1", "v2"} {
		for _, race := range races {
			t.Run("a "+race.name+" between the read of the versions and the read of the bytes, at /api/"+api, func(t *testing.T) {
				file := uploadVersions(t, handler, owner, "listed-"+race.slug+"-"+api+".txt", "text/plain",
					[]byte("Listed live ("+race.slug+") at /api/"+api+".\n"), []byte("The version after it ("+race.slug+").\n"))
				served.betweenVersionReads = func(_ context.Context, artifactID string, number int) {
					if artifactID == file.ID && number == 1 {
						race.remove(t, file)
					}
				}
				testcleanup.Add(t, func() { served.betweenVersionReads = nil })
				target := "/api/" + api + "/artifacts/" + file.ID + "/versions/1"
				race.require(t, "GET "+target, dispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), file.ID, file.Name)
			})
			t.Run("a "+race.name+" and its removal pass between the read of the bytes and the store's open, at /api/"+api, func(t *testing.T) {
				first := []byte("Opened gone (" + race.slug + ") at /api/" + api + ".\n")
				file := uploadVersions(t, handler, owner, "opened-"+race.slug+"-"+api+".txt", "text/plain", first, []byte("The version after it ("+race.slug+").\n"))
				sha := files.SHA256(first)
				store.beforeGet = func(ctx context.Context, opened string) {
					if opened != sha {
						return
					}
					race.remove(t, file)
					pass.Pass(ctx)
					if _, held := storedObject(t, store.Memory, sha); held {
						t.Fatalf("the removal pass after the %s of %s left its object", race.name, file.Name)
					}
				}
				testcleanup.Add(t, func() { store.beforeGet = nil })
				target := "/api/" + api + "/artifacts/" + file.ID + "/versions/1"
				race.require(t, "GET "+target, dispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), file.ID, file.Name)
			})
		}
	}

	t.Run("a version the delete took of a file a Markdown upload made a role's document", func(t *testing.T) {
		id := apitest.SeedRoleDocumentAsFile(t, database.Pool, issue, "verification.md", "file", "text/plain", []byte("A Verification document stored as a file.\n"))
		requireDeleteAnswered(t, "delete the file at verification-md", dispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+id, nil, "alice"))
		converted := dispatchRequest(t, handler, http.MethodPost, owner+"/artifacts", map[string]string{"name": "verification.md", "content": twoChecks}, "alice")
		if uploaded := decodeBody[uploadedArtifact](t, converted); converted.Code != http.StatusCreated || uploaded.Artifact.ID != id ||
			uploaded.Artifact.Kind != "doc" || uploaded.Version.Number != 2 {
			t.Fatalf("a Markdown upload under verification.md onto the deleted file: status=%d body=%s, want 201 and version 2 of %s, a document",
				converted.Code, converted.Body.String(), id)
		}
		for _, target := range []string{
			"/api/v1/artifacts/" + id + "/versions/1", "/api/v2/artifacts/" + id + "/versions/1", owner + "/artifacts/verification-md/versions/1",
		} {
			requireFirstDeleted(t, "GET "+target, dispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), id, "verification.md")
		}
	})
}
