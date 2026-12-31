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
	"syscall"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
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
	provisionNATS(t, url)
	return server, url
}

func provisionNATS(t *testing.T, url string) {
	t.Helper()
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	_, js := streamCheckBus(t, url)
	if err := envoybustest.ProvisionPrivateProjects(js, 1); err != nil {
		t.Fatalf("provision private-projects bucket: %v", err)
	}
	if err := envoybustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatalf("provision CI evidence streams: %v", err)
	}
	durable := envoybustest.ClickHouseDurableConfig()
	if _, err := js.AddConsumer(testnatsstream.NotificationsStream, &durable); err != nil {
		t.Fatalf("provision the GitHub rate reader's durable: %v", err)
	}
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
	return pair
}

func newPairOn(t *testing.T, database *store.Store) *dispatchPair {
	t.Helper()
	server, url := multiprocessNATS(t)
	return pairOver(database, server, url)
}

func pairOver(database *store.Store, server *testnats.Server, url string) *dispatchPair {
	return &dispatchPair{database: database, natsServer: server, nats: url, proxies: map[*dispatchProcess]*testnats.Proxy{}}
}

func (p *dispatchPair) startProcess(t *testing.T, env map[string]string) *dispatchProcess {
	t.Helper()
	return p.startProcessSettling(t, env, 0)
}

func (p *dispatchPair) startProcessSettling(t *testing.T, env map[string]string, settle time.Duration) *dispatchProcess {
	t.Helper()
	proxy := testnats.StartProxy(t, p.nats)
	process := startDispatchProcessWith(t, p.databaseURL(t),
		dispatchOptions{NATSURL: proxy.URL(), SkipProvision: true, SigningKey: multiprocessSigningKey, Env: env, SettleDelay: settle, Binary: p.binary})
	p.proxies[process] = proxy
	return process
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
	dsn := testdb.WithConnectDeadline(t, fmt.Sprintf("postgres://%s@%s:%d/%s?sslmode=disable",
		credential, config.Host, config.Port, config.Database))
	if path := config.RuntimeParams["search_path"]; path != "" {
		dsn += "&search_path=" + url.QueryEscape(path)
	}
	return dsn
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
	signalled := make([]time.Time, len(processes))
	for i, p := range processes {
		signalled[i] = p.Terminate(t)
	}
	for i, p := range processes {
		p.awaitStop(t, signalled[i])
	}
}

func (p *dispatchProcess) awaitStop(t *testing.T, signalled time.Time) {
	t.Helper()
	exited := false
	defer func() {
		if !exited {
			p.logWhereItStands(t, signalled)
		}
	}()
	p.WaitExit(t, "SIGTERM")
	exited = true
}

func (p *dispatchProcess) logWhereItStands(t *testing.T, signalled time.Time) {
	t.Helper()
	waited := time.Since(signalled)
	quitErr := p.Cmd.Process.Signal(syscall.SIGQUIT)
	end := "still running"
	if _, ended := testwait.Within(p.Exited, testwait.CleanupShare()); ended {
		end = p.Cmd.ProcessState.String()
	}
	t.Logf("pid %d got SIGTERM at %s and had not exited after %s; SIGQUIT, sent for its goroutines (error %v), left it: %s; its whole output:\n%s",
		p.Cmd.Process.Pid, signalled.UTC().Format(time.RFC3339Nano), waited, quitErr, end, p.Output)
}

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
	text, err := p.tryDocumentText(p.requestContext(), artifactID)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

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
	OutboxInbox     *string   `json:"outbox_inbox"`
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

func (p *dispatchProcess) readHealthReport(ctx context.Context) (healthReport, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url("/healthz"), nil)
	if err != nil {
		return healthReport{}, err
	}
	response, err := dispatchTestClient.Do(request)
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
	for _, logged := range p.linesMatching(logLineStarting(outboxLogPrefix)) {
		line := outboxLine{
			at: lineTime(t, logged), message: strings.TrimPrefix(logged.Message, outboxLogPrefix), text: logged.Raw,
		}
		line.instance, _ = logged.Field("instance")
		line.reason, _ = logged.Field("reason")
		moment := func(key string, required bool) time.Time {
			value, ok := logged.Field(key)
			if !ok {
				if required {
					t.Fatalf("the line %q carries no %s, so the publishing period it bounds cannot be read", logged.Raw, key)
				}
				return time.Time{}
			}
			at, err := time.Parse(time.RFC3339Nano, value)
			if err != nil {
				t.Fatalf("read the %s of the line %q: %v", key, logged.Raw, err)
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

func streamHead(t *testing.T, js natsgo.JetStreamContext) uint64 {
	t.Helper()
	info, err := js.StreamInfo(testnatsstream.NotificationsStream)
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
	reading := testwait.ReadingContext(t)
	testwait.Until(t, fmt.Sprintf("%s to have nothing pending and nothing awaiting acknowledgement %s", durable, when), func() (withOutput[string], bool) {
		info, err := js.ConsumerInfo(testnatsstream.NotificationsStream, durable, natsgo.Context(reading))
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
