//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/oplimit"
	"github.com/sjawhar/envoy/testnatsstream"
)

func settingsPollsAfter(p *dispatchProcess, cursor int, durable string) int {
	return len(slices.DeleteFunc(p.linesOf(p.Output.String()[cursor:]), func(line dispatchlog.Line) bool {
		return !logLine("dispatch duty: leased pass ran", "lease", "delivery-consumer-"+durable).holds(line)
	}))
}

func previousBuildPollsSettings(t *testing.T, builds *twoBuilds) bool {
	t.Helper()
	reading := testwait.ReadingContext(t)
	type registry struct{ processes, beforeHolds int }
	var read registry
	testwait.Until(t, "both builds' processes registered in server_processes", func() (string, bool) {
		if err := builds.database.Pool.QueryRow(reading, `
			select count(*), count(*) filter (where schema_version = 0) from server_processes
		`).Scan(&read.processes, &read.beforeHolds); err != nil {
			return fmt.Sprintf("read the registered server processes: %v", err), false
		}
		return fmt.Sprintf("%+v", read), read.processes >= 2
	})
	return read.beforeHolds > 0
}

const consumerGenerationKey = "dispatch.consumer-generation"

type consumerSettings struct {
	FilterSubject string
	AckWait       time.Duration
	MaxAckPending int
	Generation    string
}

type streamSettings struct {
	MaxAge     time.Duration
	Duplicates time.Duration
	Subjects   []string
	Replicas   int
}

type busSettings struct {
	Consumers map[string]consumerSettings
	Stream    streamSettings
}

func readBusSettings(t *testing.T, js natsgo.JetStreamContext) busSettings {
	t.Helper()
	settings := busSettings{Consumers: map[string]consumerSettings{}}
	for _, durable := range deliveryDurables {
		info, err := js.ConsumerInfo(testnatsstream.NotificationsStream, durable)
		if err != nil {
			t.Fatalf("read the durable %s: %v", durable, err)
		}
		settings.Consumers[durable] = consumerSettings{
			FilterSubject: info.Config.FilterSubject,
			AckWait:       info.Config.AckWait,
			MaxAckPending: info.Config.MaxAckPending,
			Generation:    info.Config.Metadata[consumerGenerationKey],
		}
	}
	info, err := js.StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	settings.Stream = streamSettings{
		MaxAge:     info.Config.MaxAge,
		Duplicates: info.Config.Duplicates,
		Subjects:   slices.Clone(info.Config.Subjects),
		Replicas:   info.Config.Replicas,
	}
	return settings
}

func requireBusSettings(t *testing.T, js natsgo.JetStreamContext, want busSettings, when string) {
	t.Helper()
	if got := readBusSettings(t, js); fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
		t.Errorf("%s, the bus settings are\n%+v\nwant them unchanged from\n%+v", when, got, want)
	}
}

type pullRequestFake struct {
	mu        sync.Mutex
	done      map[int][]handling
	abandoned map[int]int
	gate      *pullRequestGate
	changed   chan struct{}
}

type pullRequestGate struct {
	build       string
	first, last int
	seen        int
	ready       chan struct{}
	released    chan struct{}
}

const pullsBeforeStop = 10

func (f *pullRequestFake) holdCommits(t *testing.T, build string, numbers []int) (<-chan struct{}, func()) {
	t.Helper()
	if len(numbers) <= pullsBeforeStop {
		t.Fatalf("the holder stops at request %d, but the fixture contains only %d requests", pullsBeforeStop, len(numbers))
	}
	gate := &pullRequestGate{
		build: build, first: numbers[0], last: numbers[len(numbers)-1],
		ready: make(chan struct{}), released: make(chan struct{}),
	}
	f.mu.Lock()
	f.gate = gate
	f.mu.Unlock()
	release := sync.OnceFunc(func() { close(gate.released) })
	t.Cleanup(release)
	return gate.ready, release
}

func (f *pullRequestFake) handledCount(numbers []int) (int, <-chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.changed == nil {
		f.changed = make(chan struct{})
	}
	count := 0
	for _, number := range numbers {
		if len(f.done[number]) != 0 {
			count++
		}
	}
	return count, f.changed
}

type handling struct {
	build string
	at    time.Time
}

func (h handling) String() string { return h.build + " at " + h.at.Format("15:04:05.000") }

func startPullRequestFake() *pullRequestFake {
	return &pullRequestFake{done: map[int][]handling{}, abandoned: map[int]int{}}
}

func (f *pullRequestFake) serve(t *testing.T, build string) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"id":1,"app_slug":"twobuild","permissions":{"contents":"read","actions":"read","pull_requests":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"ghs_twobuild","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		number, err := strconv.Atoi(r.PathValue("number"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprintf(w, `{"number":%d,"title":"A pull request","user":{"login":"octocat"},"labels":[{"name":"non-task"}],"merged_at":"2026-10-27T00:00:00Z","additions":1,"deletions":1}`, number)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}/commits", func(w http.ResponseWriter, r *http.Request) {
		number, err := strconv.Atoi(r.PathValue("number"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		f.mu.Lock()
		gate := f.gate
		held := gate != nil && gate.build == build && number >= gate.first && number <= gate.last
		if r.URL.Query().Get("per_page") == "100" {
			if held && gate.seen < pullsBeforeStop && len(f.done[number]) == 0 {
				gate.seen++
				if gate.seen == pullsBeforeStop {
					close(gate.ready)
				}
			}
			f.done[number] = append(f.done[number], handling{build: build, at: time.Now()})
			if f.changed != nil {
				close(f.changed)
				f.changed = nil
			}
		}
		held = held && gate.seen >= pullsBeforeStop
		f.mu.Unlock()
		if held {
			select {
			case <-gate.released:
			case <-r.Context().Done():
				f.mu.Lock()
				f.abandoned[number]++
				f.mu.Unlock()
				return
			}
		}
		_, _ = io.WriteString(w, `[{"sha":"0000000000000000000000000000000000000001","commit":{"message":"A change.","author":{"date":"2026-10-26T00:00:00Z"},"committer":{"date":"2026-10-26T00:00:00Z"}}}]`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "[]")
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server.URL
}

func requireNoEligiblePartialPullRequests(t *testing.T, pool *store.Pool, when string) {
	t.Helper()
	var partials int
	if err := pool.QueryRow(testwait.Context(t), `select count(*) from delivery_pull_requests where partial and unfetchable_at is null`).Scan(&partials); err != nil {
		t.Fatalf("%s, read eligible partial pull requests: %v", when, err)
	}
	if partials > 0 {
		t.Fatalf("%s, %d eligible partial pull requests leave the reconcile's counted handling producer active, so no handling snapshot can be taken", when, partials)
	}
}

func (f *pullRequestFake) handled() (done map[int][]handling, abandoned map[int]int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	done = make(map[int][]handling, len(f.done))
	for number, handlings := range f.done {
		done[number] = slices.Clone(handlings)
	}
	return done, maps.Clone(f.abandoned)
}

func seedPullRequestDeliveries(t *testing.T, builds *twoBuilds) {
	t.Helper()
	migrateSQL(t, builds.database, `
		insert into delivery_settings (deploy_repo, deploy_workflow_path, pr_checks_workflow_path, production_job_names, population_authors, updated_by)
		values ('acme/deploy', '.github/workflows/deploy.yaml', '.github/workflows/pr.yaml', '{production}', '{octocat}', '{"kind":"user","id":"alice"}');
		insert into projects (key, name, default_assignee) values ('DEPLOY', 'DEPLOY', 'alice');
		insert into project_repository_ids (project, repo, repository_id) values ('DEPLOY', 'acme/deploy', 4242)`)
}

func requireRecordOfThePreviousBuildAlone(t *testing.T, builds *twoBuilds, done map[int][]handling) {
	t.Helper()
	recorded := queryRows(t, builds, "read the pull requests of the previous release's delivery record", `select number::text from delivery_pull_requests order by number`)
	t.Logf("the previous release's delivery record holds %d pull requests", len(recorded))
	for _, row := range recorded {
		number, err := strconv.Atoi(row)
		if err != nil {
			t.Fatalf("read the number of a recorded pull request: %v", err)
		}
		if !slices.ContainsFunc(done[number], func(h handling) bool { return h.build == builds.previousName() }) {
			t.Errorf("the delivery record holds pull request #%d, handled %v: the %s alone writes that record", number, done[number], builds.previousName())
		}
	}
}

func publishMergedPullRequest(t *testing.T, js natsgo.JetStreamContext, number int, delivery string) uint64 {
	t.Helper()
	payload, err := json.Marshal(map[string]string{
		"kind": "pr", "action": "closed", "merged": "true",
		"repo": "acme/deploy", "number": strconv.Itoa(number), "author": "octocat",
		"pull_repository_id": "4242", "pull_request_id": strconv.Itoa(number),
		"head_repo": "acme/deploy", "head_ref": "a-branch", "head_sha": fmt.Sprintf("%040d", number),
	})
	if err != nil {
		t.Fatalf("encode the payload: %v", err)
	}
	envelope := contracts.Envelope{
		EventID:   delivery,
		Source:    "github",
		Topic:     contracts.GithubResourceSubject("acme", "deploy", "pr", strconv.Itoa(number)),
		DedupeKey: delivery,
		IssuedAt:  time.Now().UnixMilli(),
		Payload:   string(payload),
		TraceID:   delivery,
	}
	data, err := json.Marshal(envelope)
	if err != nil {
		t.Fatalf("encode the envelope: %v", err)
	}
	ack, err := js.Publish(envelope.Topic, data, natsgo.MsgId(delivery), natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("publish %s: %v", envelope.Topic, err)
	}
	return ack.Sequence
}

func boundLines(p *dispatchProcess, durable string) int {
	return len(p.linesMatching(logLine("dispatch delivery: NATS consumer bound", "name", durable)))
}

func waitForBound(t *testing.T, p *dispatchProcess, name, durable string, before int) {
	t.Helper()
	bound := testwait.UntilChanged(t, fmt.Sprintf("the %s to bind %s", name, durable), func() (withOutput[int], bool, <-chan struct{}) {
		_, changed := p.Output.Snapshot()
		count := boundLines(p, durable)
		select {
		case <-p.Exited:
			return readWith(count, p.Output), true, nil
		default:
			return readWith(count, p.Output), count > before, changed
		}
	})
	if bound.read <= before {
		t.Fatalf("the %s exited before binding %s:\n%s", name, durable, p.Output)
	}
}

func intakeHoldTTL(t *testing.T) time.Duration {
	t.Helper()
	for _, row := range oplimit.All() {
		if row.Package == "internal/dispatch/delivery" && row.Name == "intakeHoldTTL" {
			ttl, err := time.ParseDuration(row.Value)
			if err != nil {
				t.Fatalf("read delivery's intakeHoldTTL %q: %v", row.Value, err)
			}
			return ttl
		}
	}
	t.Fatal("delivery declares no intakeHoldTTL among its operating limits")
	return 0
}

const bindingCheckEvery = 200 * time.Millisecond

func readIntakeDecision(p *dispatchProcess, cursor *int) bool {
	output := p.Output.String()
	for *cursor < len(output) {
		end := strings.IndexByte(output[*cursor:], '\n')
		if end < 0 {
			break
		}
		start := *cursor
		*cursor += end + 1
		if start > 0 && output[start-1] != '\n' {
			continue
		}
		for _, logged := range p.linesOf(output[start:*cursor]) {
			if name, _ := logged.Field("name"); name != consumernames.DispatchDeliveryDurable {
				continue
			}
			switch logged.Message {
			case "dispatch delivery: NATS consumer held by another process; standing by",
				"dispatch delivery: NATS consumer bound to a process that holds no hold; standing by until it lets go",
				"dispatch delivery: NATS consumer bound":
				return true
			}
		}
	}
	return false
}

func waitForIntakeDecision(t *testing.T, p *dispatchProcess, cursor int, when string, bindingChanged func(context.Context) (bool, error)) {
	t.Helper()
	reading := testwait.ReadingContext(t)
	var lastBindingCheck time.Time
	var bindingRead string
	testwait.Until(t, fmt.Sprintf("a terminal %s intake decision %s", consumernames.DispatchDeliveryDurable, when), func() (withOutput[string], bool) {
		if readIntakeDecision(p, &cursor) {
			return withOutput[string]{}, true
		}
		if bindingChanged != nil && time.Since(lastBindingCheck) >= bindingCheckEvery {
			lastBindingCheck = time.Now()
			changed, err := bindingChanged(reading)
			if changed {
				return withOutput[string]{}, true
			}
			failOnAnswer(t, err)
			bindingRead = failedBindingCheck(err)
		}
		return readWith("no terminal decision yet"+bindingRead, p.Output), false
	})
}

func failedBindingCheck(err error) string {
	if err == nil {
		return ""
	}
	return "; the last check of the durable's binding failed: " + err.Error()
}

func waitForIntakeHoldRenewal(t *testing.T, pool *store.Pool, ttl time.Duration, bindingChanged func(context.Context) (bool, error)) error {
	t.Helper()
	read := func(ctx context.Context) (holder, token string, expiresAt time.Time, err error) {
		err = pool.QueryRow(ctx, `
			select holder::text, token, expires_at from duty_holds where name = $1
		`, "delivery-intake-"+consumernames.DispatchDeliveryDurable).Scan(&holder, &token, &expiresAt)
		return
	}
	holder, token, expiry, err := read(testwait.Context(t))
	if err != nil {
		return fmt.Errorf("read the events intake's hold before its renewal: %w", err)
	}
	subject, _, err := parseIntakeHoldToken(token)
	if err != nil {
		return err
	}
	reading := testwait.ReadingContext(t)
	var observationErr error
	var lastBindingCheck time.Time
	var bindingRead string
	previousExpiry := expiry
	renewedPast := expiry.Add(ttl)
	testwait.Until(t, "the same events intake hold renewed beyond its first expiry plus its TTL", func() (string, bool) {
		nowHolder, nowToken, expiresAt, err := read(reading)
		now := time.Now()
		if lastBindingCheck.IsZero() || !expiresAt.Equal(previousExpiry) || now.Sub(lastBindingCheck) >= bindingCheckEvery {
			lastBindingCheck = now
			changed, checkErr := bindingChanged(reading)
			if changed {
				return "", true
			}
			failOnAnswer(t, checkErr)
			bindingRead = failedBindingCheck(checkErr)
		}
		previousExpiry = expiresAt
		if errors.Is(err, pgx.ErrNoRows) {
			observationErr = fmt.Errorf("the events intake's hold of holder %s token %q vanished before its renewal: %w", holder, token, err)
			return "", true
		}
		if err != nil {
			return fmt.Sprintf("read the events intake's hold during its renewal: %v%s", err, bindingRead), false
		}
		nowSubject, _, err := parseIntakeHoldToken(nowToken)
		if err != nil {
			observationErr = err
			return "", true
		}
		if nowHolder != holder || nowSubject != subject {
			observationErr = fmt.Errorf("the events intake's hold changed from holder %s token %q to holder %s token %q before its renewal", holder, token, nowHolder, nowToken)
			return "", true
		}
		return fmt.Sprintf("the hold expires at %s%s", expiresAt.Format(time.RFC3339Nano), bindingRead), !expiresAt.Before(renewedPast)
	})
	return observationErr
}

func TestIntakeHoldRenewalAllowsPositionChangesButRejectsANewHolderOrSubject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		token         string
		changeHolder  bool
		wantRejection bool
	}{
		{name: "the same subject with an advanced position", token: "_INBOX.held start=20"},
		{name: "another subject", token: "_INBOX.other start=20", wantRejection: true},
		{name: "a saved start that is no number", token: "_INBOX.held start=2x", wantRejection: true},
		{name: "another holder", token: "_INBOX.held start=20", changeHolder: true, wantRejection: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			const holdName = "delivery-intake-" + consumernames.DispatchDeliveryDurable
			var expiry time.Time
			if err := database.Pool.QueryRow(testwait.Context(t), `
				insert into duty_holds (name, holder, token, expires_at)
				values ($1, gen_random_uuid(), '_INBOX.held start=10', now() + interval '1 second')
				returning expires_at`, holdName).Scan(&expiry); err != nil {
				t.Fatalf("seed the intake hold: %v", err)
			}
			var once sync.Once
			observe := func(ctx context.Context) (bool, error) {
				once.Do(func() {
					if _, err := database.Pool.Exec(ctx, `
						update duty_holds set token = $2,
							holder = case when $3 then gen_random_uuid() else holder end,
							expires_at = $4 where name = $1`,
						holdName, row.token, row.changeHolder, expiry.Add(2*time.Second)); err != nil {
						t.Fatalf("renew the observed intake hold: %v", err)
					}
				})
				return false, nil
			}
			err := waitForIntakeHoldRenewal(t, database.Pool, time.Second, observe)
			if (err != nil) != row.wantRejection {
				t.Fatalf("the renewal observer answered %v, want rejection %t", err, row.wantRejection)
			}
		})
	}
}

func twoBuildsBuffers(builds *twoBuilds) func() string {
	return func() string {
		return fmt.Sprintf("the %s:\n%s\nthe %s:\n%s",
			builds.previousName(), builds.previous().Output.String(), builds.currentName(), builds.current().Output.String())
	}
}

func consumerBinding(ctx context.Context, js natsgo.JetStreamContext, durable string) (string, error) {
	info, err := js.ConsumerInfo(testnatsstream.NotificationsStream, durable, natsgo.Context(ctx))
	if err != nil {
		return "", fmt.Errorf("read the durable %s: %w", durable, err)
	}
	return fmt.Sprintf("delivering to %s (bound %t)", info.Config.DeliverSubject, info.PushBound), nil
}

type messagesRow struct {
	builds    *twoBuilds
	js        natsgo.JetStreamContext
	fake      *pullRequestFake
	sequences map[int]uint64

	durableReads []string
	processes    []startedProcess
}

type startedProcess struct {
	name    string
	process *dispatchProcess
}

func (r *messagesRow) started(build string, p *dispatchProcess) *dispatchProcess {
	r.processes = append(r.processes, startedProcess{
		name:    fmt.Sprintf("process %d the row started, of the %s", len(r.processes)+1, build),
		process: p,
	})
	return p
}

func (r *messagesRow) readEventsDurable(when string) (*natsgo.ConsumerInfo, error) {
	read := when + " (" + time.Now().Format("15:04:05.000") + "): "
	info, err := r.js.ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
	if err != nil {
		r.durableReads = append(r.durableReads, read+"the read failed: "+err.Error())
		return nil, err
	}
	encoded, err := json.Marshal(info)
	if err != nil {
		r.durableReads = append(r.durableReads, read+"the encoding failed: "+err.Error())
		return info, nil
	}
	r.durableReads = append(r.durableReads, read+string(encoded))
	return info, nil
}

func (r *messagesRow) waitForBinds(t *testing.T, p *dispatchProcess, name string, before map[string]int) {
	t.Helper()
	for _, durable := range deliveryDurables {
		waitForBound(t, p, name, durable, before[durable])
		if durable == consumernames.DispatchDeliveryDurable {
			r.readEventsDurable("once the " + name + " bound it")
		}
	}
}

func (r *messagesRow) logOnFailure(t *testing.T) {
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		t.Logf("the %s durable's consumer info, as read at each bind of it and just before each stop of its holder:\n%s",
			consumernames.DispatchDeliveryDurable, strings.Join(r.durableReads, "\n"))
		for _, started := range r.processes {
			t.Logf("the `dispatch delivery:` lines of %s:\n%s", started.name,
				rawLines(started.process.linesMatching(logLineStarting("dispatch delivery:"))))
		}
	})
}

type handOver struct {
	stopping, taking  string
	stopBegan, exited time.Time
	floor             uint64
	floorRead         bool
	start             uint64
	handedBack        map[int]bool
	window            int
}

func (h handOver) floorText() string {
	if !h.floorRead {
		return "no ack floor, since its read just before the stop failed, which fails the row, so no repeat was checked against one"
	}
	return "ack floor " + strconv.FormatUint(h.floor, 10)
}

func (h handOver) delivered() string {
	if h.start == math.MaxUint64 {
		return "none of the row's messages"
	}
	return "from sequence " + strconv.FormatUint(h.start, 10)
}

func deliveredFrom(over handOver, done map[int][]handling, sequences map[int]uint64) uint64 {
	start := uint64(math.MaxUint64)
	for number, handlings := range done {
		for _, handled := range handlings {
			if handled.build == over.taking && handled.at.After(over.stopBegan) {
				start = min(start, sequences[number])
			}
		}
	}
	return start
}

func deliveredAgainBy(overs []handOver, handlings []handling) (int, bool) {
	if len(handlings) != 2 {
		return 0, false
	}
	first, second := handlings[0], handlings[1]
	for index, over := range overs {
		if first.build == over.stopping && first.at.Before(over.exited) &&
			second.build == over.taking && second.at.After(over.stopBegan) {
			return index, true
		}
	}
	return 0, false
}

func (r *messagesRow) publishAcrossStop(t *testing.T, numbers []int, holder, standby *dispatchProcess) handOver {
	t.Helper()
	ready, release := r.fake.holdCommits(t, r.builds.buildName(holder), numbers)
	for _, number := range numbers {
		r.sequences[number] = publishMergedPullRequest(t, r.js, number, fmt.Sprintf("twobuild-delivery-%d-%s", number, strings.ToLower(uniqueProjectKey(t, ""))))
	}
	testwait.UntilChanged(t, "the holder to reach its blocked pull request", func() (withOutput[int], bool, <-chan struct{}) {
		count, _ := r.fake.handledCount(numbers)
		select {
		case <-ready:
			return readWith(count, holder.Output), true, nil
		default:
			return readWith(count, holder.Output), false, ready
		}
	})
	standbyBound := make(map[string]int, len(deliveryDurables))
	for _, durable := range deliveryDurables {
		standbyBound[durable] = boundLines(standby, durable)
	}
	over := handOver{
		stopping: r.builds.buildName(holder), taking: r.builds.buildName(standby),
		window: readBusSettings(t, r.js).Consumers[consumernames.DispatchDeliveryDurable].MaxAckPending,
	}
	info, err := r.readEventsDurable("just before the " + over.stopping + "'s stop")
	if err != nil {
		t.Errorf("the read of the %s durable just before the %s's stop failed, so the hand-over from the %s to the %s has no ack floor to check its repeats against: %v",
			consumernames.DispatchDeliveryDurable, over.stopping, over.stopping, over.taking, err)
	} else {
		over.floor, over.floorRead = info.AckFloor.Stream, true
	}
	over.stopBegan = holder.Terminate(t)
	holder.awaitLoggedLine(t, logLine("dispatch: shutting down"))
	release()
	holder.WaitExit(t, "SIGTERM")
	over.exited = time.Now()
	handled, _ := r.fake.handledCount(numbers)
	t.Logf("stopped the %s with %d of %d pull requests handled", over.stopping, handled, len(numbers))
	r.waitForBinds(t, standby, over.taking, standbyBound)
	handedBack, err := handedBackNumbers(holder.serverLines())
	if err != nil {
		t.Fatalf("the %s's hand-back lines: %v", over.stopping, err)
	}
	over.handedBack = handedBack
	t.Logf("the %s took the durables over; the %s had logged handing back %v",
		over.taking, over.stopping, slices.Sorted(maps.Keys(over.handedBack)))
	testwait.UntilChanged(t, "each published pull request to be handled after the hand-over", func() (withOutput[int], bool, <-chan struct{}) {
		count, changed := r.fake.handledCount(numbers)
		return readWith(count, standby.Output), count == len(numbers), changed
	})
	return over
}

func pullRequestNumbers(first, count int) []int {
	numbers := make([]int, count)
	for index := range numbers {
		numbers[index] = first + index
	}
	return numbers
}

func TestTwoBuildsPassMessagesBothWays(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	seedPullRequestDeliveries(t, builds)
	fake := startPullRequestFake()
	app := githubAppEnv(t, "")
	previousEnv, currentEnv := maps.Clone(app), maps.Clone(app)
	previousEnv["DISPATCH_GITHUB_API_BASE"] = fake.serve(t, builds.previousName())
	currentEnv["DISPATCH_GITHUB_API_BASE"] = fake.serve(t, builds.currentName())
	currentEnv["DISPATCH_TEST_DELIVERY_STANDBY_REPORTS"] = "1"
	holdTTL := intakeHoldTTL(t)
	_, currentCommit := twoBuildCurrentSource(t)
	if builds.build.commit == currentCommit {
		currentEnv["DISPATCH_TEST_DELIVERY_SHORT_HOLDS"] = "1"
		previousEnv["DISPATCH_TEST_DELIVERY_SHORT_HOLDS"] = "1"
		holdTTL /= 2
	}
	js, err := testnats.Connect(t, builds.nats).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream context: %v", err)
	}
	row := &messagesRow{builds: builds, js: js, fake: fake, sequences: map[int]uint64{}}
	row.logOnFailure(t)

	row.started(builds.currentName(), builds.startCurrent(t, currentEnv))
	row.waitForBinds(t, builds.current(), builds.currentName(), nil)
	row.started(builds.previousName(), builds.startPrevious(t, previousEnv))

	head := streamHead(t, js)
	lane := map[string]bool{}
	for _, id := range queryRows(t, builds, "read the events the database holds before the row writes any", `select id::text from events`) {
		lane[id] = true
	}
	settingsCursor := builds.previous().Output.Len()
	baseline := readBusSettings(t, js)
	requireNoEligiblePartialPullRequests(t, builds.database.Pool, "before publishing")
	t.Logf("bus settings with both builds running: %+v", baseline)

	t.Run("outbox events", func(t *testing.T) {
		project := uniqueProjectKey(t, "OBX")
		builds.current().createProject(t, project, "Two builds")
		for _, writer := range []*dispatchProcess{builds.previous(), builds.current(), builds.previous(), builds.current()} {
			key, _ := createDocument(t, writer, project, "Created on the "+builds.buildName(writer), "spec")
			writer.call(t, http.MethodPost, "/api/v1/issues/"+key+"/comments", `{"body":"A comment."}`, http.StatusCreated)
		}
		waitForEveryEventPublished(t, builds.database)
		events := publishedEventIDs(t, builds)
		maps.DeleteFunc(events, func(id string, _ bool) bool { return lane[id] })
		streamed := map[string]bool{}
		for _, item := range readStreamFrom(t, js, head) {
			if item.Source == "dispatch" && !strings.HasPrefix(item.Topic, contracts.GithubRateTopicPrefix) && !lane[item.SourceEventID] {
				streamed[item.SourceEventID] = true
			}
		}
		if got, want := slices.Sorted(maps.Keys(streamed)), slices.Sorted(maps.Keys(events)); !slices.Equal(got, want) {
			t.Errorf("the stream holds the events\n%v\nwant exactly the events both builds wrote\n%v", got, want)
		}
	})

	if previousBuildPollsSettings(t, builds) {
		for _, durable := range deliveryDurables {
			testwait.Until(t, fmt.Sprintf("two settings polls of %s by the %s", durable, builds.previousName()), func() (int, bool) {
				polls := settingsPollsAfter(builds.previous(), settingsCursor, durable)
				return polls, polls >= 2
			})
		}
		requireBusSettings(t, js, baseline, "after two settings polls of each durable by the previous build")
	} else {
		t.Logf("the %s holds the intake's hold, so its standby polls no durable's settings", builds.previousName())
	}

	builds.previous().awaitLinesQueuedSoFar(t)
	if boundLines(builds.previous(), consumernames.DispatchDeliveryDurable) != 0 {
		t.Fatalf("the %s bound %s while the %s held it:\n%s", builds.previousName(), consumernames.DispatchDeliveryDurable,
			builds.currentName(), builds.previous().Output.String())
	}
	window := baseline.Consumers[consumernames.DispatchDeliveryDurable].MaxAckPending
	if window <= 0 {
		t.Fatalf("the delivery durable's in-flight window is %d, want a positive capacity", window)
	}
	half := max(2*window+1, pullsBeforeStop+window+1)
	total := 2 * half
	currentHandOver := row.publishAcrossStop(t, pullRequestNumbers(1001, half), builds.current(), builds.previous())
	waitForDurableDrained(t, twoBuildsBuffers(builds), js, consumernames.DispatchDeliveryDurable, "after the first hand-over")
	requireNoEligiblePartialPullRequests(t, builds.database.Pool, "after the first hand-over")

	binding, err := consumerBinding(testnats.Context(t), js, consumernames.DispatchDeliveryDurable)
	if err != nil {
		t.Fatal(err)
	}
	row.started(builds.currentName(), builds.startCurrent(t, currentEnv))
	waitForIntakeDecision(t, builds.current(), 0, "after the current build restarted", nil)
	bindingChanged := func(ctx context.Context) (bool, error) {
		if boundLines(builds.current(), consumernames.DispatchDeliveryDurable) > 0 {
			return true, nil
		}
		now, err := consumerBinding(ctx, js, consumernames.DispatchDeliveryDurable)
		return err == nil && now != binding, err
	}
	requireStandby := func() {
		t.Helper()
		bound := boundLines(builds.current(), consumernames.DispatchDeliveryDurable)
		now, err := consumerBinding(testnats.Context(t), js, consumernames.DispatchDeliveryDurable)
		if err != nil {
			t.Fatal(err)
		}
		if bound > 0 || now != binding {
			t.Fatalf("the restarted %s took %s from the %s, which delivers from it under no hold: the durable was %s and is %s, and the restarted build logged %d binds:\n%s",
				builds.currentName(), consumernames.DispatchDeliveryDurable, builds.previousName(), binding, now, bound, builds.current().Output.String())
		}
	}
	requireStandby()
	renewalErr := waitForIntakeHoldRenewal(t, builds.database.Pool, holdTTL, bindingChanged)
	requireStandby()
	if renewalErr != nil {
		t.Fatal(renewalErr)
	}
	builds.current().awaitLinesQueuedSoFar(t)
	cursor := builds.current().Output.Len()
	waitForIntakeDecision(t, builds.current(), cursor, "after the events intake's hold renewed past its original expiry", bindingChanged)
	requireStandby()
	requireBusSettings(t, js, baseline, "after the current build restarted")

	previousHandOver := row.publishAcrossStop(t, pullRequestNumbers(1001+half, half), builds.previous(), builds.current())
	row.started(builds.previousName(), builds.startPrevious(t, previousEnv))
	requireBusSettings(t, js, baseline, "after the previous build restarted")

	waitForIntakeDecision(t, builds.previous(), 0, "after the previous build restarted", nil)
	waitForDurableDrained(t, twoBuildsBuffers(builds), js, consumernames.DispatchDeliveryDurable, "after the second hand-over")
	requireNoEligiblePartialPullRequests(t, builds.database.Pool, "before the handling snapshot")
	done, abandoned := fake.handled()
	requireRecordOfThePreviousBuildAlone(t, builds, done)
	handOvers := []handOver{currentHandOver, previousHandOver}
	for index := range handOvers {
		handOvers[index].start = deliveredFrom(handOvers[index], done, row.sequences)
	}
	var twice, unhandled []string
	again := make([][]string, len(handOvers))
	for number, handlings := range done {
		if len(handlings) == 1 {
			continue
		}
		described := fmt.Sprintf("#%d seq %d %d time(s) %v", number, row.sequences[number], len(handlings), handlings)
		index, found := deliveredAgainBy(handOvers, handlings)
		switch {
		case !found:
			twice = append(twice, described)
		case handOvers[index].floorRead && row.sequences[number] <= handOvers[index].floor:
			over := handOvers[index]
			twice = append(twice, fmt.Sprintf("%s, at or below the ack floor %d the durable had just before the %s's stop, delivered again by the hand-over to the %s",
				described, over.floor, over.stopping, over.taking))
		default:
			again[index] = append(again[index], described)
		}
	}
	for _, number := range pullRequestNumbers(1001, total) {
		if len(done[number]) == 0 {
			unhandled = append(unhandled, "#"+strconv.Itoa(number))
		}
	}
	if len(done) != total || len(twice) > 0 || len(unhandled) > 0 {
		slices.Sort(twice)
		t.Errorf("the %d GitHub messages were handled as %d distinct pull requests; handled more than once other than once by a hand-over's stopping build before its process exited and once by its taking build after its stop began, or delivered again by a hand-over at or below the ack floor the durable had just before its stop: %v; never handled: %v",
			total, len(done), twice, unhandled)
	}
	for index, over := range handOvers {
		slices.Sort(again[index])
		t.Logf("the hand-over from the %s to the %s, its stop begun at %s and the %s's process exited at %s: the durable had %s just before the stop; handled %s by the %s after the stop began; the %s logged handing back %v; handled again by the %s, against an in-flight window of %d: %v",
			over.stopping, over.taking, over.stopBegan.Format("15:04:05.000"), over.stopping, over.exited.Format("15:04:05.000"), over.floorText(), over.delivered(), over.taking,
			over.stopping, slices.Sorted(maps.Keys(over.handedBack)), over.taking, over.window, again[index])
		if len(again[index]) > over.window {
			t.Errorf("the hand-over from the %s had %d message(s) handled again, more than the durable's in-flight window of %d: the take-over delivered again more than the stopping process can have had unacknowledged (handled %s by the %s after it)",
				over.stopping, len(again[index]), over.window, over.delivered(), over.taking)
		}
	}
	if len(abandoned) > 0 {
		t.Logf("handlings a stopping process abandoned unfinished, each handled again after: %v", abandoned)
	}
}

func publishedEventIDs(t *testing.T, builds *twoBuilds) map[string]bool {
	t.Helper()
	rows, err := builds.database.Pool.Query(context.Background(), `select id::text from event_delivery where published_at is not null`)
	if err != nil {
		t.Fatalf("read the published events: %v", err)
	}
	defer rows.Close()
	published, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the published events: %v", err)
	}
	ids := make(map[string]bool, len(published))
	for _, id := range published {
		ids[id] = true
	}
	return ids
}
