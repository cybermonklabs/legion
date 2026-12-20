// What the two suites that start more than one envoy-dispatch process on one Postgres and one NATS
// share: the pair and its database, the API calls a row makes, and the notification stream's head
// and its full publication. The multiprocess suite (multiprocess_test.go) starts two processes of
// this tree; the two-build suite (twobuild_test.go) starts one of this tree and one of an earlier
// build. The processes' own logs, the stream read by sequence, the delivery durables and settings,
// and the GitHub App a process boots with are in nats_unreachable_test.go, which every build of the
// tests compiles. A row that needs only the registry to list a second build beside this tree's
// processes - the multiprocess, memory and basebuild suites' - registers one here
// (registerOtherBuild).
//
// This file carries no build constraint, so every build of the tests compiles it too. It holds no
// test, only what the tagged suites call: a constraint naming two tags (`multiprocess ||
// twobuild`) is a shape the tagged-tests wrapper's tag filter (TaggedFilter in
// tools/bazelci/cmd/tagged-tests) refuses, since it reads only a bare tag, and each suite's file keeps its own
// bare tag.

package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// ───── the pair ─────────────────────────────────────────────────────────────

// multiprocessNATS is the NATS server a pair's processes share: one of this test's own, with
// JetStream for Dispatch's outbox stream, running in this test process and ending with the test.
// The server itself, and not only its URL, because a row reads what it has bound from the
// server's own listings (/connz, dispatchPair.natsServer).
func multiprocessNATS(t *testing.T) (*testnats.Server, string) {
	t.Helper()
	server, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	return server, url
}

// multiprocessSigningKey is the one DISPATCH_SIGNING_KEY every process of a pair carries: a
// session cookie minted by one process is presented to the other on the next request, and a
// process whose key set a live peer does not share refuses to start (processes.Register).
const multiprocessSigningKey = "multiprocess-signing-key"

// dispatchPair is two envoy-dispatch processes on one database and one NATS server, each reaching
// NATS through a proxy of its own (proxies), so a row can cut one process off NATS alone.
type dispatchPair struct {
	a, b     *dispatchProcess
	database *store.Store
	// natsServer is the server nats names, for a row that reads the server's own connection
	// listing rather than a client's view; nil for a pair started without one (startHookPair).
	natsServer *testnats.Server
	nats       string
	proxies    map[*dispatchProcess]*testnats.Proxy
}

// newPair opens the database and takes the NATS server the pair will share, and starts nothing:
// a row that must seed durable state the processes read at boot (the delivery settings their
// intakes' settings cache reads before the intakes bind) or hold a lock their first pass will wait
// on does that between this and start.
func newPair(t *testing.T) *dispatchPair {
	t.Helper()
	return newPairOn(t, storetest.Open(t))
}

// newPairOn is newPair on database, which the caller made: the two-build suite's, which its builds
// migrated in production's order (laneDatabase).
func newPairOn(t *testing.T, database *store.Store) *dispatchPair {
	t.Helper()
	server, url := multiprocessNATS(t)
	return &dispatchPair{database: database, natsServer: server, nats: url, proxies: map[*dispatchProcess]*testnats.Proxy{}}
}

// databaseURL is the connection string a process is started with: the database storetest cloned
// for this test (databaseURLOf).
func (p *dispatchPair) databaseURL(t *testing.T) string {
	t.Helper()
	return databaseURLOf(t, p.database)
}

// databaseURLOf is the connection string of database as its pool's configuration names it. The
// credential is written through url.UserPassword when the pool carries a password, since CI's
// Postgres takes one (DISPATCH_TEST_DATABASE_URL) where a trust-authenticated development server
// does not, and a URL built without it is refused with SQLSTATE 28P01 before the process can serve
// anything. The child connects within the bound the test's own fixture gives its connects
// (testdb.WithConnectDeadline: the binary's deadline), so a connect a loaded machine answers late
// slows the child rather than failing it at pgx's two minutes.
func databaseURLOf(t *testing.T, database *store.Store) string {
	t.Helper()
	config := database.Pool.Config().ConnConfig
	credential := url.User(config.User).String()
	if config.Password != "" {
		credential = url.UserPassword(config.User, config.Password).String()
	}
	return testdb.WithConnectDeadline(t, fmt.Sprintf("postgres://%s@%s:%d/%s?sslmode=disable",
		credential, config.Host, config.Port, config.Database))
}

// other is the process of the pair that is not one.
func (p *dispatchPair) other(one *dispatchProcess) *dispatchProcess {
	if one == p.a {
		return p.b
	}
	return p.a
}

// name is what a failure calls a process of the pair.
func (p *dispatchPair) name(one *dispatchProcess) string {
	if one == p.a {
		return "A"
	}
	return "B"
}

// stop stops each of processes as a deploy stops one, SIGTERM and its graceful shutdown, and
// waits for each to exit. It signals every one before it waits for the first, so their shutdowns
// run at once.
func stop(t *testing.T, processes ...*dispatchProcess) {
	t.Helper()
	for _, p := range processes {
		p.Terminate(t)
	}
	for _, p := range processes {
		p.WaitExit(t, "SIGTERM")
	}
}

// ───── a process of another build ───────────────────────────────────────────

// otherBuild keeps a row of the registry live for a process of the build commit, as a process of
// that build serving beside this tree's registers one (processes.Register): with the key set,
// dashboard build, embedder, file store and owner lock protocol of the newest process of the build
// beside, so it is admitted beside this tree's processes and leaves the owner lock out of its
// legacy mode, as the base release, which registers store.OwnerLockProtocol too, does; and with
// the schema numbers of the last release that reads an ask's answer from its markdown
// (pmdoctest.MarkdownAnswersSchemaVersion, pmdoctest.MarkdownAnswersSchemaCreatable), as a
// process of it registers them. So this tree's fleet guard (docs' anotherBuildServes) reads two
// builds: the roll window, in which
// this tree keeps the server-owned attributes of each ask block in step with its asks row for the
// earlier build's pages (docs' rollWindowAskAttributes). A page that
// presents no schema_creatable, as a test's editor does (documentURL), stays writable beside it:
// its creatable is 1, at most the row's version. beside is the commit this tree's processes
// register: headBuildStamp for the basebuild suite's stamped head, "" for a build that runs
// unstamped (main.buildCommit), as cmdtest.Build's and the memory harness's do; a process of it
// must be live when this is called. The row heartbeats every two seconds until stop removes it,
// which leaves the fleet one build again.
type otherBuild struct {
	stop func()
}

func registerOtherBuild(t *testing.T, ctx context.Context, databaseURL, commit, beside string) otherBuild {
	t.Helper()
	// Made before the cleanup below is registered, so its own cleanup, the cancel, runs after it.
	removal := testwait.ReadingContext(t)
	remove, err := tryRegisterOtherBuild(ctx, removal, databaseURL, commit, beside)
	if err != nil {
		t.Fatal(err)
	}
	stop := func() {
		if err := remove(); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(stop)
	return otherBuild{stop: stop}
}

// tryRegisterOtherBuild lets a window worker register beside its ready server without ending the
// test on error. The caller owns the returned stop function. Its delete of the row and the close
// of the connection run under removal, which ends past the shared give-up (the end of
// testwait.ReadingContext), since a cleanup that runs after the give-up calls it.
func tryRegisterOtherBuild(ctx, removal context.Context, databaseURL, commit, beside string) (stop func() error, err error) {
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("connect to register a process of the build %s: %w", commit, err)
	}
	instance := uuid.NewString()
	remove := func() error {
		defer conn.Close(removal)
		if _, err := conn.Exec(removal, `delete from server_processes where instance = $1::uuid`, instance); err != nil {
			return fmt.Errorf("remove the process of the build %s: %w", commit, err)
		}
		return nil
	}
	defer func() {
		if err != nil {
			_ = remove()
		}
	}()
	tag, err := conn.Exec(ctx, `
		insert into server_processes (instance, commit, dashboard_build, signing_keys, started_at, heartbeat_at,
			schema_version, schema_creatable, embedder_identity, file_store, owner_lock_protocol)
		select $1::uuid, $2, dashboard_build, signing_keys, now(), now(), $4, $5, embedder_identity, file_store, owner_lock_protocol
		from server_processes where commit = $3 order by heartbeat_at desc limit 1
	`, instance, commit, beside, pmdoctest.MarkdownAnswersSchemaVersion, pmdoctest.MarkdownAnswersSchemaCreatable)
	if err != nil || tag.RowsAffected() != 1 {
		return nil, fmt.Errorf("register a process of the build %s beside the build %q: %v (%d rows)", commit, beside, err, tag.RowsAffected())
	}
	// The row carries the owner lock protocol of the build beside, as a process of the base
	// release registers the same one (processes.Register, store.OwnerLockProtocol): a row at the
	// column's default, 0, would fire owner_lock_legacy_registration and hold every owner lock of
	// the database in the legacy mode for store.OwnerLockMarkWindow, past stop, which no roll
	// beside the base release takes.
	var protocol int
	var marked, legacy bool
	if err := conn.QueryRow(ctx, `
		select (select owner_lock_protocol from server_processes where instance = $1::uuid),
			exists (select from owner_lock_legacy_mark),
			public.owner_lock_fleet($2, $3)`,
		instance, store.OwnerLockLegacyWindow.Seconds(), store.OwnerLockMarkWindow.Seconds(),
	).Scan(&protocol, &marked, &legacy); err != nil {
		return nil, fmt.Errorf("read the owner lock protocol of the process of the build %s and the owner lock's fleet: %w", commit, err)
	}
	if protocol != store.OwnerLockProtocol || marked || legacy {
		return nil, fmt.Errorf("the process of the build %s registers owner_lock_protocol %d, an earlier build's mark stamped %v, an earlier build in the owner lock's fleet %v; want %d, no mark and no earlier build",
			commit, protocol, marked, legacy, store.OwnerLockProtocol)
	}
	done := make(chan struct{})
	var wait sync.WaitGroup
	wait.Add(1)
	heartbeatContext := context.WithoutCancel(ctx)
	go func() {
		defer wait.Done()
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				_, _ = conn.Exec(heartbeatContext, `update server_processes set heartbeat_at = now() where instance = $1::uuid`, instance)
			}
		}
	}()
	var once sync.Once
	return func() (err error) {
		once.Do(func() {
			close(done)
			wait.Wait()
			err = remove()
		})
		return err
	}, nil
}

// earlierBuildStamp is the commit a row registerOtherBuild keeps names in a suite that starts no
// process of an earlier build: one no build of this tree is stamped with, as headBuildStamp is the
// basebuild suite's head's.
const earlierBuildStamp = "1149114911491149114911491149114911491149"

// ───── the API a row drives ─────────────────────────────────────────────────

// uniqueProjectKey is prefix with six random characters after it, within the project key's own
// grammar (contracts.ProjectKeyPattern). Every topic a row publishes on carries its project key,
// and it has to be this run's alone: a NATS server the harness keeps running outlives the run,
// and the notification stream recognises a repeat by its dedupe key and topic for
// DeliveryDuplicateWindow, three days. A fresh database always numbers its events from one, so a
// second run against a fixed project key would publish the very dedupe keys the stream still
// holds, have every JetStream publish suppressed as a duplicate, and read back nothing.
func uniqueProjectKey(t *testing.T, prefix string) string {
	t.Helper()
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		t.Fatalf("pick a project key: %v", err)
	}
	for i, b := range suffix {
		suffix[i] = alphabet[int(b)%len(alphabet)]
	}
	return prefix + string(suffix)
}

// createProject creates the project key, which the rows that make issues need first.
func (p *dispatchProcess) createProject(t *testing.T, key, name string) {
	t.Helper()
	if err := p.tryCreateProject(key, name); err != nil {
		t.Fatal(err)
	}
}

// tryCreateProject is createProject for a goroutine other than the test's: it answers the failure
// as its error and never fails the test.
func (p *dispatchProcess) tryCreateProject(key, name string) error {
	_, err := p.tryCall(http.MethodPost, "/api/v1/projects",
		fmt.Sprintf(`{"key":%q,"name":%q}`, key, name), http.StatusCreated)
	return err
}

// createIssueIn creates an issue in project with title and spec, and returns its key and its spec
// document's id.
//
// It forces the create past the near-copy gate. These cases want several issues of one project
// holding the same spec, which is what the gate refuses (dispatch://INFRA-1160/spec#b-r2), and
// what they are about is the document rooms rather than the filing: a filer who means a near copy
// passes force in the same way.
func (p *dispatchProcess) createIssueIn(t *testing.T, project, title, spec string) (key, artifactID string) {
	t.Helper()
	key, artifactID, err := p.tryCreateIssueIn(project, title, spec)
	if err != nil {
		t.Fatal(err)
	}
	return key, artifactID
}

// tryCreateIssueIn is createIssueIn for a goroutine other than the test's: it forces the create
// past the near-copy gate in the same way, answers the failure as its error, and never fails the
// test.
func (p *dispatchProcess) tryCreateIssueIn(project, title, spec string) (key, artifactID string, err error) {
	body := fmt.Sprintf(`{"project":%q,"title":%q,"spec":%q,"force":true}`, project, title, spec)
	created, err := p.tryCall(http.MethodPost, "/api/v1/issues", body, http.StatusCreated)
	if err != nil {
		return "", "", err
	}
	var issue struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	if err := json.Unmarshal(created, &issue); err != nil || issue.Key == "" {
		return "", "", fmt.Errorf("create issue: %v: %s", err, created)
	}
	return issue.Key, issue.PrimaryArtifactID, nil
}

// documentText is the markdown GET /api/v1/artifacts/{id}/text answers a reader of this build
// (asReaderOfAsks): the document as this process renders it now. A read that fails fails the test.
func (p *dispatchProcess) documentText(t *testing.T, artifactID string) string {
	t.Helper()
	text, err := p.tryDocumentText(context.Background(), artifactID)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// tryDocumentText is documentText under ctx, answering a transport error as its error, and a
// status other than 200 or an answer it cannot decode as an answerError: a wait's reading passes
// the wait's reading context (testwait.ReadingContext), fails on an answer (failOnAnswer) and
// returns a failed read into the reading.
func (p *dispatchProcess) tryDocumentText(ctx context.Context, artifactID string) (string, error) {
	path := "/api/v1/artifacts/" + artifactID + "/text"
	answer, err := p.trySendWithin(ctx, http.MethodGet, path, "", asReaderOfAsks(dispatchTestLogin))
	if err != nil {
		return "", fmt.Errorf("GET %s: %w", path, err)
	}
	if answer.status != http.StatusOK {
		return "", answerError{fmt.Errorf("GET %s: status %d, want %d: %s", path, answer.status, http.StatusOK, answer.body)}
	}
	var document struct {
		Markdown string `json:"markdown"`
	}
	if err := json.Unmarshal(answer.body, &document); err != nil {
		return "", answerError{fmt.Errorf("decode the document's text: %w: %s", err, answer.body)}
	}
	return document.Markdown, nil
}

// asReaderOfAsks is login's header for a read of a text route as every reader of this build that
// reads the asks member sends it: `Dispatch-Asks: 1` (contracts.DispatchAsksHeader), which is
// served markdown with none of an ask block's server-owned attributes. A request without it is
// served the form kept for one release for the readers of the release before.
func asReaderOfAsks(login string) http.Header {
	header := asUser(login)
	header.Set(contracts.DispatchAsksHeader, "1")
	return header
}

// ───── the notification stream ──────────────────────────────────────────────

// The outbox never publishes a subscription command whose payload says pending.
const unpublishedEventPredicate = `published_at is null and (payload ->> 'pending') is distinct from 'true'`

// waitForEveryEventPublished waits for every event row the outbox publishes to carry published_at.
// A row whose payload says `pending` is a subscription command the outbox never publishes, so it
// is not waited for; the predicate is spelled as the outbox's own (outbox.readBatchSQL). The wait
// has no bound of its own, and one whose events stay unpublished fails by name, with the count it
// last read, where every shared wait gives up (testwait.Until).
func waitForEveryEventPublished(t *testing.T, database *store.Store) {
	t.Helper()
	reading := testwait.ReadingContext(t)
	testwait.Until(t, "every event the outbox publishes to carry published_at (the unpublished events last counted)", func() (string, bool) {
		var unpublished int
		if err := database.Pool.QueryRow(reading, `
			select count(*) from events
			where `+unpublishedEventPredicate+`
		`).Scan(&unpublished); err != nil {
			return fmt.Sprintf("count unpublished events: %v", err), false
		}
		return fmt.Sprint(unpublished), unpublished == 0
	})
}

// streamHead is the last sequence the notification stream holds when a row begins, read before
// that row publishes anything: readStreamFrom reads past it, so nothing already on the stream is
// counted as the row's. A row starts a NATS server of its own, whose stream begins empty, so the
// head it reads is zero; reading it is what keeps that an assumption the row does not make.
func streamHead(t *testing.T, js natsgo.JetStreamContext) uint64 {
	t.Helper()
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		if errors.Is(err, natsgo.ErrStreamNotFound) {
			return 0
		}
		t.Fatalf("read the notification stream: %v", err)
	}
	return info.State.LastSeq
}

// waitForDurableDrained waits for the durable to have nothing left to deliver and nothing
// unacknowledged: no pending message, none awaiting an acknowledgement, and its acknowledgement
// floor at what it has delivered, by consumer sequence and by stream sequence. Every message
// published by then has been handled and acknowledged once, and the take-over left none behind.
// when names the moment for a failure, which prints the consumer info last read, or what kept it
// from being read, and buffers. NATS's answer that the durable or its stream is not there fails
// the test at once (failOnAnswer).
func waitForDurableDrained(t *testing.T, buffers func() string, js natsgo.JetStreamContext, durable, when string) {
	t.Helper()
	reading := testwait.ReadingContext(t)
	testwait.Until(t, fmt.Sprintf("%s to have nothing pending and nothing awaiting acknowledgement %s", durable, when), func() (withOutput[string], bool) {
		info, err := js.ConsumerInfo(bus.Stream, durable, natsgo.Context(reading))
		if err != nil {
			err = fmt.Errorf("read %s: %w", durable, err)
			failOnAnswer(t, err)
			return readWith(err.Error(), lazyText(buffers)), false
		}
		return readWith(fmt.Sprintf("%d pending and %d awaiting acknowledgement, its ack floor at consumer %d of stream %d against %d of %d delivered",
				info.NumPending, info.NumAckPending, info.AckFloor.Consumer, info.AckFloor.Stream, info.Delivered.Consumer, info.Delivered.Stream),
				lazyText(buffers)),
			info.NumPending == 0 && info.NumAckPending == 0 &&
				info.AckFloor.Consumer == info.Delivered.Consumer && info.AckFloor.Stream == info.Delivered.Stream
	})
}
