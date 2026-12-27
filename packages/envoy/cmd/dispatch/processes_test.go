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
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func multiprocessNATS(t *testing.T) (*testnats.Server, string) {
	t.Helper()
	server, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	_, js := streamCheckBus(t, url)
	if err := bustest.ProvisionPrivateProjects(js, 1); err != nil {
		t.Fatalf("provision private-projects bucket: %v", err)
	}
	if err := bustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatalf("provision CI evidence streams: %v", err)
	}
	return server, url
}

const multiprocessSigningKey = "multiprocess-signing-key"

const fleetBuildC1 = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"

func stampedDispatchFixture(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildStamped(t, "envoy-dispatch-c1", fleetBuildC1, serverTag)
}

type dispatchPair struct {
	a, b       *dispatchProcess
	database   *store.Store
	natsServer *testnats.Server
	nats       string
	binary     string
	proxies    map[*dispatchProcess]*testnats.Proxy
}

func newPair(t *testing.T) *dispatchPair {
	t.Helper()
	return newPairOn(t, storetest.Open(t))
}

func newRollingPair(t *testing.T, binary string) *dispatchPair {
	t.Helper()
	pair := newPair(t)
	pair.binary = binary
	_, js := streamCheckBus(t, pair.nats)
	durable := bus.ClickHouseDurableConfig()
	if _, err := js.AddConsumer(bus.Stream, &durable); err != nil {
		t.Fatalf("provision the GitHub rate reader's durable: %v", err)
	}
	return pair
}

func newPairOn(t *testing.T, database *store.Store) *dispatchPair {
	t.Helper()
	server, url := multiprocessNATS(t)
	return &dispatchPair{database: database, natsServer: server, nats: url, proxies: map[*dispatchProcess]*testnats.Proxy{}}
}

func (p *dispatchPair) databaseURL(t *testing.T) string {
	t.Helper()
	return databaseURLOf(t, p.database)
}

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

func (p *dispatchPair) other(one *dispatchProcess) *dispatchProcess {
	if one == p.a {
		return p.b
	}
	return p.a
}

func (p *dispatchPair) name(one *dispatchProcess) string {
	if one == p.a {
		return "A"
	}
	return "B"
}

func stop(t *testing.T, processes ...*dispatchProcess) {
	t.Helper()
	for _, p := range processes {
		p.Terminate(t)
	}
	for _, p := range processes {
		p.WaitExit(t, "SIGTERM")
	}
}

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

func tryRegisterOtherBuild(ctx context.Context, databaseURL, commit, beside string) (stop func() error, err error) {
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("connect to register a process of the build %s: %w", commit, err)
	}
	instance := uuid.NewString()
	remove := func() error {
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

const earlierBuildStamp = "1149114911491149114911491149114911491149"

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

func (p *dispatchProcess) createProject(t *testing.T, key, name string) {
	t.Helper()
	if err := p.tryCreateProject(key, name); err != nil {
		t.Fatal(err)
	}
}

func (p *dispatchProcess) tryCreateProject(key, name string) error {
	_, err := p.tryCall(http.MethodPost, "/api/v1/projects",
		fmt.Sprintf(`{"key":%q,"name":%q}`, key, name), http.StatusCreated)
	return err
}

func (p *dispatchProcess) createIssueIn(t *testing.T, project, title, spec string) (key, artifactID string) {
	t.Helper()
	key, artifactID, err := p.tryCreateIssueIn(project, title, spec)
	if err != nil {
		t.Fatal(err)
	}
	return key, artifactID
}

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

func asReaderOfAsks(login string) http.Header {
	header := asUser(login)
	header.Set(contracts.DispatchAsksHeader, "1")
	return header
}

const (
	outboxLogPrefix = "dispatch outbox: "
	tookHold        = "took the publisher hold"
	releasedHold    = "released the publisher hold"
	lostHold        = "lost the publisher hold"
)

type healthReport struct {
	NATS            *bool     `json:"nats"`
	MissingStreams  *[]string `json:"missing_streams"`
	OutboxPublisher *bool     `json:"outbox_publisher"`
}

func (r healthReport) publishing() bool { return r.OutboxPublisher != nil && *r.OutboxPublisher }

func (r healthReport) String() string {
	if r.OutboxPublisher == nil {
		return "no outbox_publisher field"
	}
	return fmt.Sprintf("outbox_publisher %v", *r.OutboxPublisher)
}

var healthClient = &http.Client{Transport: dispatchTestClient.Transport, Timeout: 2 * time.Second}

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

func (p *dispatchProcess) outboxLines(t *testing.T) []outboxLine {
	t.Helper()
	var lines []outboxLine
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
		line.started = moment("started", line.message == tookHold)
		line.stopped = moment("stopped", ends)
		line.stoppedBy = moment("stopped_by", ends)
		lines = append(lines, line)
	}
	return lines
}

type publishingPeriod struct {
	instance                    string
	from, to                    time.Time
	started, stopped, stoppedBy time.Time
	open                        bool
}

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

const unpublishedEventPredicate = `published_at is null and (payload ->> 'pending') is distinct from 'true'`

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

func waitForDurableDrained(t *testing.T, buffers func() string, js natsgo.JetStreamContext, durable, when string) {
	t.Helper()
	began := time.Now()
	giveUp := testwait.Context(t)
	var info *natsgo.ConsumerInfo
	drained := func() bool {
		read, err := js.ConsumerInfo(bus.Stream, durable, natsgo.Context(giveUp))
		if err != nil {
			if giveUp.Err() != nil {
				return false
			}
			t.Fatalf("read %s: %v", durable, err)
		}
		info = read
		return info.NumPending == 0 && info.NumAckPending == 0 &&
			info.AckFloor.Consumer == info.Delivered.Consumer && info.AckFloor.Stream == info.Delivered.Stream
	}
	if testwait.Holds(testwait.UntilGiveUp(t), 100*time.Millisecond, drained) {
		return
	}
	testwait.NoteGaveUp(t)
	if info == nil {
		t.Fatalf("no reading of %s came back %s before the test's give-up, %v on.\n%s",
			durable, when, time.Since(began).Round(time.Millisecond), buffers())
	}
	t.Fatalf("%s still has %d pending and %d awaiting acknowledgement %s, at the test's give-up %v on, its ack floor at consumer %d of stream %d against %d of %d delivered.\n%s",
		durable, info.NumPending, info.NumAckPending, when, time.Since(began).Round(time.Millisecond),
		info.AckFloor.Consumer, info.AckFloor.Stream, info.Delivered.Consumer, info.Delivered.Stream, buffers())
}
