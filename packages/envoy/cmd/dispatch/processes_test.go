// What the two suites that start more than one envoy-dispatch process on one Postgres and one NATS
// share: the pair and its database, the API calls a row makes, a process's /healthz report and the
// periods its outbox's log shows it holding the publisher hold, and the notification stream's head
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
	"strings"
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
	_, js := streamCheckBus(t, url)
	if err := bustest.ProvisionPrivateProjects(js, 1); err != nil {
		t.Fatalf("provision private-projects bucket: %v", err)
	}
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
	// listing rather than a client's view; nil for a pair started without one.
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
// beside, so it is admitted beside this tree's processes; and with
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
	remove, err := tryRegisterOtherBuild(ctx, databaseURL, commit, beside)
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
// test on error. The caller owns the returned stop function.
func tryRegisterOtherBuild(ctx context.Context, databaseURL, commit, beside string) (stop func() error, err error) {
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("connect to register a process of the build %s: %w", commit, err)
	}
	instance := uuid.NewString()
	remove := func() error {
		// The test's request context may already be cancelled when its cleanup runs.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		defer conn.Close(cleanup)
		if _, err := conn.Exec(cleanup, `delete from server_processes where instance = $1::uuid`, instance); err != nil {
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
	var protocol int
	if err := conn.QueryRow(ctx, `select owner_lock_protocol from server_processes where instance = $1::uuid`, instance).Scan(&protocol); err != nil {
		return nil, fmt.Errorf("read the owner lock protocol of the process of the build %s: %w", commit, err)
	}
	if protocol != store.OwnerLockProtocol {
		return nil, fmt.Errorf("the process of the build %s registers owner_lock_protocol %d; want %d", commit, protocol, store.OwnerLockProtocol)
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
// (asReaderOfAsks): the document as this process renders it now.
func (p *dispatchProcess) documentText(t *testing.T, artifactID string) string {
	t.Helper()
	path := "/api/v1/artifacts/" + artifactID + "/text"
	answer := p.send(t, http.MethodGet, path, "", asReaderOfAsks(dispatchTestLogin))
	if answer.status != http.StatusOK {
		t.Fatalf("GET %s: status %d, want %d: %s", path, answer.status, http.StatusOK, answer.body)
	}
	var document struct {
		Markdown string `json:"markdown"`
	}
	if err := json.Unmarshal(answer.body, &document); err != nil {
		t.Fatalf("decode the document's text: %v: %s", err, answer.body)
	}
	return document.Markdown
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

// ───── a process's health and its publisher hold ────────────────────────────

const (
	// outboxLogPrefix starts every message the outbox logs; the messages below follow it, each line
	// carrying the process's instance.
	outboxLogPrefix = "dispatch outbox: "
	tookHold        = "took the publisher hold"
	releasedHold    = "released the publisher hold"
	lostHold        = "lost the publisher hold"
)

// healthReport is what a process's /healthz says of NATS, stream presence and the outbox.
// OutboxPublisher is nil when the body has no such field.
type healthReport struct {
	NATS            *bool     `json:"nats"`
	MissingStreams  *[]string `json:"missing_streams"`
	OutboxPublisher *bool     `json:"outbox_publisher"`
}

// publishing reports whether the report says the process publishes the outbox.
func (r healthReport) publishing() bool { return r.OutboxPublisher != nil && *r.OutboxPublisher }

func (r healthReport) String() string {
	if r.OutboxPublisher == nil {
		return "no outbox_publisher field"
	}
	return fmt.Sprintf("outbox_publisher %v", *r.OutboxPublisher)
}

// healthClient is the client /healthz is read with: a process that does not answer within its
// timeout is a failed read, not a stuck row. It sends on dispatchTestClient's transport, which no
// other test server's Close reaches.
var healthClient = &http.Client{Transport: dispatchTestClient.Transport, Timeout: 2 * time.Second}

// readHealthReport reads the process's /healthz, whose body a 503 carries too.
func (p *dispatchProcess) readHealthReport() (healthReport, error) {
	response, err := healthClient.Get(p.url("/healthz"))
	if err != nil {
		return healthReport{}, err
	}
	defer response.Body.Close()
	var report healthReport
	if err := json.NewDecoder(response.Body).Decode(&report); err != nil {
		return healthReport{}, fmt.Errorf("decode /healthz (status %d): %w", response.StatusCode, err)
	}
	return report, nil
}

// outboxLine is one line a process's outbox logged about its publisher hold or a batch: when, its
// message after outboxLogPrefix, its instance, a release's reason, and the three moments the
// hold's own lines carry - started, which is a batch's first send on a sent batch line and the
// moment the process began publishing on a took line, and stopped and stoppedBy, the two bounds
// on the moment it stopped publishing, on the line that ends a turn as holder. stopped is at or
// before that moment and stoppedBy at or after it, and on every path that ends at the hold's
// deadline the two are the same value and the stop is named exactly.
type outboxLine struct {
	at        time.Time
	message   string
	instance  string
	reason    string
	started   time.Time
	stopped   time.Time
	stoppedBy time.Time
	text      string
}

// outboxLines is every line the process's outbox has logged, in order.
func (p *dispatchProcess) outboxLines(t *testing.T) []outboxLine {
	t.Helper()
	var lines []outboxLine
	// The processes are still running while this reads their output, so its last line can have
	// been written only in part. strings.Lines yields that part as a line of its own, and it is
	// the one line it yields without a trailing newline, so whole and partial are told apart
	// where the output is already split: a whole line is followed by its newline, while the
	// partial one is followed by whatever the process writes next. One read of the output
	// answers both questions, which is what this does rather than search a second copy for each
	// matched line: waitForOutboxLine calls this every 50 ms while it waits, on the kind of
	// runner whose stalls the publisher rows are about.
	//
	// Leaving a partial line out rather than parsing it is what those rows want: a took, released
	// or lost line caught halfway carries no started, stopped or stopped_by yet, and the three
	// requirements below would fail the row on a line the binary wrote correctly. Nothing is
	// lost by it, since any later read of the output sees the line whole, and startOutboxPair
	// prints both processes' whole output when the row fails.
	for raw := range strings.Lines(p.Output.String()) {
		text, whole := strings.CutSuffix(raw, "\n")
		if !whole || !strings.Contains(text, `msg="`+outboxLogPrefix) {
			continue
		}
		attributes := logAttributes(text)
		at, err := time.Parse(time.RFC3339Nano, attributes["time"])
		if err != nil {
			t.Fatalf("read the time of the line %q: %v", text, err)
		}
		line := outboxLine{
			at: at, message: strings.TrimPrefix(attributes["msg"], outboxLogPrefix),
			instance: attributes["instance"], reason: attributes["reason"], text: text,
		}
		// moment reads one of the RFC3339Nano moments the hold's own lines carry, and fails the
		// row when a line that must carry it does not.
		moment := func(key string, required bool) time.Time {
			value, ok := attributes[key]
			if !ok {
				if required {
					t.Fatalf("the line %q carries no %s, so the publishing period it bounds cannot be read", text, key)
				}
				return time.Time{}
			}
			at, err := time.Parse(time.RFC3339Nano, value)
			if err != nil {
				t.Fatalf("read the %s of the line %q: %v", key, text, err)
			}
			return at
		}
		ends := line.message == releasedHold || line.message == lostHold
		// A took line must date the start of the period and a released or lost line must bracket
		// its end from both sides, because publishingAt reads those three and nothing else to
		// decide a /healthz sample against the log - its doc comment says in full why the lines'
		// own times will not do, the stop having been seen 1.09 s before the line that reports it
		// (dispatch://INFRA-1568, job 42346322118). A binary that stops writing one of them is a
		// regression, and it is caught here rather than left to turn into a /healthz
		// disagreement whose reader has to work out where it came from.
		line.started = moment("started", line.message == tookHold)
		line.stopped = moment("stopped", ends)
		line.stoppedBy = moment("stopped_by", ends)
		lines = append(lines, line)
	}
	return lines
}

// publishingPeriod is one span over which a process held the publisher hold: from its took line to
// the released or lost line after it, or still open.
//
// It carries two starts and three ends, because the two questions asked of it are different.
// `from` is when the took line was written and `to` when the line that ended the period was, and
// those are the ends every assertion about batches and overlaps uses: a batch in flight when the
// loss deadline passes is fenced at its record, after the sends that succeeded are counted, so
// its sent batch line is written after the process stopped publishing and before the line that
// says so. `started` is the moment the process began publishing and `stopped` and `stoppedBy`
// bracket the moment it stopped, at or before and at or after it, which those two lines carry;
// only the agreement of /healthz with the log reads the three, and it needs both ends of the
// bracket for the same reason it needs both ends of the start: a read that falls inside one of
// them is a read the process could honestly have answered either way (publishingAt).
type publishingPeriod struct {
	instance                    string
	from, to                    time.Time
	started, stopped, stoppedBy time.Time
	open                        bool
}

// publishingPeriods is every period the lines, one process's, show it holding the publisher hold.
// All three moments it reads are required of the lines by outboxLines, so none is defaulted here.
func publishingPeriods(lines []outboxLine) []publishingPeriod {
	var periods []publishingPeriod
	for _, line := range lines {
		switch line.message {
		case tookHold:
			periods = append(periods, publishingPeriod{
				instance: line.instance, from: line.at, started: line.started, open: true,
			})
		case releasedHold, lostHold:
			if last := len(periods) - 1; last >= 0 && periods[last].open {
				periods[last].to, periods[last].open = line.at, false
				periods[last].stopped, periods[last].stoppedBy = line.stopped, line.stoppedBy
			}
		}
	}
	return periods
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
	testwait.Until(t, "every event the outbox publishes to carry published_at (the unpublished events last counted)", func() (int, bool) {
		var unpublished int
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*) from events
			where `+unpublishedEventPredicate+`
		`).Scan(&unpublished); err != nil {
			t.Fatalf("count unpublished events: %v", err)
		}
		return unpublished, unpublished == 0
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
// when names the moment for a failure.
func waitForDurableDrained(t *testing.T, buffers func() string, js natsgo.JetStreamContext, durable, when string, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		info, err := js.ConsumerInfo(bus.Stream, durable)
		if err != nil {
			t.Fatalf("read %s: %v", durable, err)
		}
		if info.NumPending == 0 && info.NumAckPending == 0 &&
			info.AckFloor.Consumer == info.Delivered.Consumer && info.AckFloor.Stream == info.Delivered.Stream {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s still has %d pending and %d awaiting acknowledgement %s, %v on, its ack floor at consumer %d of stream %d against %d of %d delivered.\n%s",
				durable, info.NumPending, info.NumAckPending, when, within,
				info.AckFloor.Consumer, info.AckFloor.Stream, info.Delivered.Consumer, info.Delivered.Stream, buffers())
		}
		time.Sleep(100 * time.Millisecond)
	}
}
