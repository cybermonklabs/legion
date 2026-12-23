//go:build twobuild

package main

import (
	"context"
	"encoding/json"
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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func settingsPollsAfter(p *dispatchProcess, cursor int, durable string) int {
	polls := 0
	for line := range strings.Lines(p.Output.String()[cursor:]) {
		line = strings.TrimRight(line, "\n")
		message, _ := horizontest.Field(line, "msg")
		lease, _ := horizontest.Field(line, "lease")
		if message == "dispatch duty: leased pass ran" && lease == "delivery-consumer-"+durable {
			polls++
		}
	}
	return polls
}

func previousBuildPollsSettings(t *testing.T, builds *twoBuilds) bool {
	t.Helper()
	ctx := testwait.Context(t)
	type registry struct{ processes, beforeHolds int }
	return testwait.Until(t, "both builds' processes registered in server_processes", func() (registry, bool) {
		var read registry
		if err := builds.database.Pool.QueryRow(ctx, `
			select count(*), count(*) filter (where schema_version = 0) from server_processes
		`).Scan(&read.processes, &read.beforeHolds); err != nil {
			t.Fatalf("read the registered server processes: %v", err)
		}
		return read, read.processes >= 2
	}).beforeHolds > 0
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
		info, err := js.ConsumerInfo(bus.Stream, durable)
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
	info, err := js.StreamInfo(bus.Stream)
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
	delay time.Duration

	mu        sync.Mutex
	done      map[int][]handling
	abandoned map[int]int
}

type handling struct {
	build string
	at    time.Time
}

func (h handling) String() string { return h.build + " at " + h.at.Format("15:04:05.000") }

func startPullRequestFake(delay time.Duration) *pullRequestFake {
	return &pullRequestFake{delay: delay, done: map[int][]handling{}, abandoned: map[int]int{}}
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
		_, _ = fmt.Fprintf(w, `{"number":%d,"title":"A pull request","user":{"login":"octocat"},"labels":[],"merged_at":"2026-10-27T00:00:00Z","additions":1,"deletions":1}`, number)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}/commits", func(w http.ResponseWriter, r *http.Request) {
		number, err := strconv.Atoi(r.PathValue("number"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("per_page") == "1" {
			f.mu.Lock()
			f.done[number] = append(f.done[number], handling{build: build, at: time.Now()})
			f.mu.Unlock()
		}
		select {
		case <-time.After(f.delay):
		case <-r.Context().Done():
			f.mu.Lock()
			f.abandoned[number]++
			f.mu.Unlock()
			return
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
	partials, err := delivery.ListPartialPullRequests(testwait.Context(t), pool)
	if err != nil {
		t.Fatalf("%s, read eligible partial pull requests: %v", when, err)
	}
	if len(partials) > 0 {
		t.Fatalf("%s, %d eligible partial pull requests leave the reconcile's counted handling producer active, so no handling snapshot can be taken", when, len(partials))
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

func seedPullRequestSettings(t *testing.T, builds *twoBuilds) {
	t.Helper()
	if _, err := delivery.PutSettings(context.Background(), builds.database.Pool, delivery.DeliverySettings{
		DeployRepo:           "acme/deploy",
		DeployWorkflowPath:   ".github/workflows/deploy.yaml",
		PRChecksWorkflowPath: ".github/workflows/pr.yaml",
		ProductionJobNames:   []string{"production"},
		PopulationAuthors:    []string{"octocat"},
	}, model.Actor{Kind: "user", ID: dispatchTestLogin}); err != nil {
		t.Fatalf("seed the delivery settings: %v", err)
	}
}

func publishMergedPullRequest(t *testing.T, js natsgo.JetStreamContext, number int, delivery string) uint64 {
	t.Helper()
	payload, err := json.Marshal(map[string]string{
		"kind": "pr", "action": "closed", "merged": "true",
		"repo": "acme/deploy", "number": strconv.Itoa(number), "author": "octocat",
		"head_repo": "acme/deploy", "head_ref": "a-branch", "head_sha": fmt.Sprintf("%040d", number),
	})
	if err != nil {
		t.Fatalf("encode the payload: %v", err)
	}
	envelope := contracts.Envelope{
		EventID:       delivery,
		Source:        "github",
		SourceEventID: delivery,
		Topic:         contracts.GithubResourceSubject("acme", "deploy", "pr", strconv.Itoa(number)),
		DedupeKey:     delivery,
		IssuedAt:      time.Now().Unix(),
		Payload:       string(payload),
		TraceID:       delivery,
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
	return len(p.logLines(`msg="dispatch delivery: NATS consumer bound"`, "name="+durable))
}

func waitForBound(t *testing.T, p *dispatchProcess, name, durable string, before int, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for boundLines(p, durable) <= before {
		if time.Now().After(deadline) {
			t.Fatalf("the %s did not bind %s within %v:\n%s", name, durable, within, p.Output.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

const intakeHoldTTL = 15 * time.Second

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
		line := output[start : *cursor-1]
		if name, _ := horizontest.Field(line, "name"); name != bus.DispatchDeliveryDurable {
			continue
		}
		switch message, _ := horizontest.Field(line, "msg"); message {
		case "dispatch delivery: NATS consumer held by another process; standing by",
			"dispatch delivery: NATS consumer bound to a process that holds no hold; standing by until it lets go",
			"dispatch delivery: NATS consumer bound":
			return true
		}
	}
	return false
}

func waitForIntakeDecision(t *testing.T, p *dispatchProcess, cursor int, when string, bindingChanged func() bool) {
	t.Helper()
	var lastBindingCheck time.Time
	testwait.Until(t, fmt.Sprintf("a terminal %s intake decision %s", bus.DispatchDeliveryDurable, when), func() (*cmdtest.LockedBuffer, bool) {
		if readIntakeDecision(p, &cursor) {
			return nil, true
		}
		if bindingChanged != nil && time.Since(lastBindingCheck) >= bindingCheckEvery {
			lastBindingCheck = time.Now()
			if bindingChanged() {
				return nil, true
			}
		}
		return p.Output, false
	})
}

func waitForIntakeHoldRenewal(t *testing.T, pool *store.Pool, bindingChanged func() bool) error {
	t.Helper()
	ctx := testwait.Context(t)
	read := func() (holder, token string, expiresAt time.Time, err error) {
		err = pool.QueryRow(ctx, `
			select holder::text, token, expires_at from duty_holds where name = $1
		`, "delivery-intake-"+bus.DispatchDeliveryDurable).Scan(&holder, &token, &expiresAt)
		return
	}
	holder, token, expiry, err := read()
	if err != nil {
		return fmt.Errorf("read the events intake's hold before its renewal: %w", err)
	}
	var observationErr error
	var lastBindingCheck time.Time
	previousExpiry := expiry
	renewedPast := expiry.Add(intakeHoldTTL)
	testwait.Until(t, "the same events intake hold renewed beyond its first expiry plus its TTL", func() (time.Time, bool) {
		nowHolder, nowToken, expiresAt, err := read()
		now := time.Now()
		if lastBindingCheck.IsZero() || !expiresAt.Equal(previousExpiry) || now.Sub(lastBindingCheck) >= bindingCheckEvery {
			lastBindingCheck = now
			if bindingChanged() {
				return time.Time{}, true
			}
		}
		previousExpiry = expiresAt
		if err != nil {
			observationErr = fmt.Errorf("read the events intake's hold during its renewal: %w", err)
			return time.Time{}, true
		}
		if nowHolder != holder || nowToken != token {
			observationErr = fmt.Errorf("the events intake's hold changed from holder %s token %q to holder %s token %q before its renewal", holder, token, nowHolder, nowToken)
			return time.Time{}, true
		}
		return expiresAt, !expiresAt.Before(renewedPast)
	})
	return observationErr
}

func twoBuildsBuffers(builds *twoBuilds) func() string {
	return func() string {
		return fmt.Sprintf("the %s:\n%s\nthe %s:\n%s",
			builds.previousName(), builds.previous().Output.String(), builds.currentName(), builds.current().Output.String())
	}
}

func consumerBinding(t *testing.T, js natsgo.JetStreamContext, durable string) string {
	t.Helper()
	info, err := js.ConsumerInfo(bus.Stream, durable)
	if err != nil {
		t.Fatalf("read the durable %s: %v", durable, err)
	}
	return fmt.Sprintf("delivering to %s (bound %t)", info.Config.DeliverSubject, info.PushBound)
}

const pullRequestMessages = 50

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
	info, err := r.js.ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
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
		waitForBound(t, p, name, durable, before[durable], 60*time.Second)
		if durable == bus.DispatchDeliveryDurable {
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
			bus.DispatchDeliveryDurable, strings.Join(r.durableReads, "\n"))
		for _, started := range r.processes {
			t.Logf("the `dispatch delivery:` lines of %s:\n%s", started.name,
				strings.Join(started.process.logLines("dispatch delivery:"), "\n"))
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
	handledOf := func() int {
		done, _ := r.fake.handled()
		count := 0
		for _, number := range numbers {
			if len(done[number]) > 0 {
				count++
			}
		}
		return count
	}
	for _, number := range numbers {
		r.sequences[number] = publishMergedPullRequest(t, r.js, number, fmt.Sprintf("twobuild-delivery-%d-%s", number, strings.ToLower(uniqueProjectKey(t, ""))))
	}
	deadline := time.Now().Add(60 * time.Second)
	for handledOf() < 10 {
		if time.Now().After(deadline) {
			t.Fatalf("the %s handled %d of %d pull requests within 60s:\n%s", r.builds.buildName(holder), handledOf(), len(numbers), holder.Output.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	standbyBound := make(map[string]int, len(deliveryDurables))
	for _, durable := range deliveryDurables {
		standbyBound[durable] = boundLines(standby, durable)
	}
	over := handOver{
		stopping: r.builds.buildName(holder), taking: r.builds.buildName(standby),
		window: readBusSettings(t, r.js).Consumers[bus.DispatchDeliveryDurable].MaxAckPending,
	}
	info, err := r.readEventsDurable("just before the " + over.stopping + "'s stop")
	if err != nil {
		t.Errorf("the read of the %s durable just before the %s's stop failed, so the hand-over from the %s to the %s has no ack floor to check its repeats against: %v",
			bus.DispatchDeliveryDurable, over.stopping, over.stopping, over.taking, err)
	} else {
		over.floor, over.floorRead = info.AckFloor.Stream, true
	}
	over.stopBegan = time.Now()
	stop(t, holder)
	over.exited = time.Now()
	t.Logf("stopped the %s with %d of %d pull requests handled", over.stopping, handledOf(), len(numbers))
	r.waitForBinds(t, standby, over.taking, standbyBound)
	over.handedBack = handedBackNumbers(holder)
	t.Logf("the %s took the durables over; the %s had logged handing back %v",
		over.taking, over.stopping, slices.Sorted(maps.Keys(over.handedBack)))
	deadline = time.Now().Add(120 * time.Second)
	for handledOf() < len(numbers) {
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d pull requests were handled within 120s of the %s's stop:\n%s",
				handledOf(), len(numbers), over.stopping, standby.Output.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
	return over
}

const acknowledgeCall = "acknowledge message"

var handBackMessages = []string{
	"dispatch delivery: the intake stopped before the event's handling finished; handing it back",
	"dispatch delivery: a pull request's head row was not stored; handing the envelope back",
	"dispatch delivery: " + acknowledgeCall,
	"dispatch delivery: " + acknowledgeCall + ": the connection had closed",
	"dispatch delivery: " + acknowledgeCall + ": the connection is reconnecting, so the message is left with the durable for its ack wait",
}

func handedBackNumbers(p *dispatchProcess) map[int]bool {
	numbers := map[int]bool{}
	for _, message := range handBackMessages {
		for _, line := range p.logLines(`msg="` + message + `"`) {
			_, after, found := strings.Cut(line, "subject=notifications.github.acme.deploy.pr.")
			if !found {
				continue
			}
			digits := after
			if end := strings.IndexAny(digits, " \t\""); end >= 0 {
				digits = digits[:end]
			}
			if number, err := strconv.Atoi(digits); err == nil {
				numbers[number] = true
			}
		}
	}
	return numbers
}

func pullRequestNumbers(first, count int) []int {
	numbers := make([]int, count)
	for index := range numbers {
		numbers[index] = first + index
	}
	return numbers
}

// Messages and subscription settings pass between the two builds with none skipped, and no
// message handled twice but where at-least-once delivery makes it so. Issues created on either
// build produce outbox events whose ids are exactly the ids the stream holds, the events the
// database held once both builds of the row had started left out: the lane's earlier builds wrote
// some, the earlier one's seeded rows among them, and published them on a NATS server of their own
// (laneDatabase), and the row's builds wrote others as they started, such as the delivery-rank
// cutover's project.updated. GitHub-shaped messages are each handled, the set of their delivery ids
// the set handled, across a graceful stop of the build that holds the intake: this tree first,
// then the previous build.
//
// Four handlers run at once (the durable's MaxAckPending), each finishing in its own time, so when
// a holder's process exits it may not have had every message it was delivered acknowledged, and a
// take-over delivers some of them again (takeOverStart's doc states how many a take-over of this
// tree's does). Each message delivered again may be handled a second time, by the build that took
// the durable over, even before the stopping process has exited (deliveredAgainBy).
//
// So a repeat is allowed only where the row can show it came from a hand-over: its first handling
// is the stopping build's before that process exited, its second the taking build's after that
// stop began (deliveredAgainBy), whichever half published the message, its stream sequence is
// above the ack floor the durable had just before that stop (handOver.floor), and there are no
// more of them at one hand-over than the durable's in-flight window. Every other repeat fails the
// row -- a message handled twice by one build, a third handling, two handlings no hand-over
// accounts for, and above all a repeat of a message at or below that floor, which was
// acknowledged before the stop began. A failed read of the durable before a stop fails the row as
// well, and leaves that hand-over no floor to check its repeats against, while every other check
// of the row still runs. A message no build handled fails the row too. A failure of the row also
// logs the events durable's consumer info as read at each bind of it and just before each stop of
// its holder, and the `dispatch delivery:` lines of every process the row started
// (messagesRow.logOnFailure).
//
// The delivery durables' filter, ack wait, ack bound and generation, and the stream's age,
// duplicate window, subjects and replicas, stay as they are with both builds running, and across a
// restart of each build in turn. A previous build before holds, such as the first-rollout build,
// polls the durables' settings while it stands by, and the settings are read after two of its
// polls of each durable; a build that holds the hold polls nothing, so there is nothing to wait for.
// While a process of the previous build delivers from the durable, a restarted process of this
// tree stands by rather than take the durable from it. From legion-envoy-v30.21.0 on, the previous
// build holds the durable's hold, and the restarted process stands by because takeHold refuses a
// live hold. A build before holds delivers under no hold, and the restarted process stands by
// because it finds the durable bound to a subject no hold recorded (boundElsewhere).
//
// Reconcile stays enabled, with no eligible partial rows after both builds boot or after either
// hand-over drains. The final handling snapshot follows the drained durable and the restarted
// previous process's terminal events-intake decision.
//
// The restarted current process must stand by on its first terminal decision and on a fresh one
// after the same holder/token's expiry advances by a full 15-second hold TTL. These checks cover
// the observed attempts and published work, not every future poll of a running process.
func TestTwoBuildsPassMessagesBothWays(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	seedPullRequestSettings(t, builds)
	fake := startPullRequestFake(300 * time.Millisecond)
	app := githubAppEnv(t, "")
	previousEnv, currentEnv := maps.Clone(app), maps.Clone(app)
	previousEnv["DISPATCH_GITHUB_API_BASE"] = fake.serve(t, builds.previousName())
	currentEnv["DISPATCH_GITHUB_API_BASE"] = fake.serve(t, builds.currentName())
	js, err := testnats.Connect(t, builds.nats).JetStream()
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
			if item.Source == "dispatch" && !lane[item.SourceEventID] {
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

	if boundLines(builds.previous(), bus.DispatchDeliveryDurable) != 0 {
		t.Fatalf("the %s bound %s while the %s held it:\n%s", builds.previousName(), bus.DispatchDeliveryDurable,
			builds.currentName(), builds.previous().Output.String())
	}
	half := pullRequestMessages / 2
	currentHandOver := row.publishAcrossStop(t, pullRequestNumbers(1001, half), builds.current(), builds.previous())
	waitForDurableDrained(t, twoBuildsBuffers(builds), js, bus.DispatchDeliveryDurable, "after the first hand-over", 60*time.Second)
	requireNoEligiblePartialPullRequests(t, builds.database.Pool, "after the first hand-over")

	binding := consumerBinding(t, js, bus.DispatchDeliveryDurable)
	row.started(builds.currentName(), builds.startCurrent(t, currentEnv))
	waitForIntakeDecision(t, builds.current(), 0, "after the current build restarted", nil)
	bindingChanged := func() bool {
		return boundLines(builds.current(), bus.DispatchDeliveryDurable) > 0 || consumerBinding(t, js, bus.DispatchDeliveryDurable) != binding
	}
	requireStandby := func() {
		t.Helper()
		if bindingChanged() {
			bound, now := boundLines(builds.current(), bus.DispatchDeliveryDurable), consumerBinding(t, js, bus.DispatchDeliveryDurable)
			t.Fatalf("the restarted %s took %s from the %s, which delivers from it under no hold: the durable was %s and is %s, and the restarted build logged %d binds:\n%s",
				builds.currentName(), bus.DispatchDeliveryDurable, builds.previousName(), binding, now, bound, builds.current().Output.String())
		}
	}
	requireStandby()
	renewalErr := waitForIntakeHoldRenewal(t, builds.database.Pool, bindingChanged)
	requireStandby()
	if renewalErr != nil {
		t.Fatal(renewalErr)
	}
	cursor := builds.current().Output.Len()
	waitForIntakeDecision(t, builds.current(), cursor, "after the events intake's hold renewed past its original expiry", bindingChanged)
	requireStandby()
	requireBusSettings(t, js, baseline, "after the current build restarted")

	previousHandOver := row.publishAcrossStop(t, pullRequestNumbers(1001+half, pullRequestMessages-half), builds.previous(), builds.current())
	row.started(builds.previousName(), builds.startPrevious(t, previousEnv))
	requireBusSettings(t, js, baseline, "after the previous build restarted")

	waitForIntakeDecision(t, builds.previous(), 0, "after the previous build restarted", nil)
	waitForDurableDrained(t, twoBuildsBuffers(builds), js, bus.DispatchDeliveryDurable, "after the second hand-over", 60*time.Second)
	requireNoEligiblePartialPullRequests(t, builds.database.Pool, "before the handling snapshot")
	done, abandoned := fake.handled()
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
	for _, number := range pullRequestNumbers(1001, pullRequestMessages) {
		if len(done[number]) == 0 {
			unhandled = append(unhandled, "#"+strconv.Itoa(number))
		}
	}
	if len(done) != pullRequestMessages || len(twice) > 0 || len(unhandled) > 0 {
		slices.Sort(twice)
		t.Errorf("the %d GitHub messages were handled as %d distinct pull requests; handled more than once other than once by a hand-over's stopping build before its process exited and once by its taking build after its stop began, or delivered again by a hand-over at or below the ack floor the durable had just before its stop: %v; never handled: %v",
			pullRequestMessages, len(done), twice, unhandled)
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
	rows, err := builds.database.Pool.Query(context.Background(), `select id::text from events where published_at is not null`)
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
