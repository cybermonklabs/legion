//go:build catchupload

package loadrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsversion"
)

type FollowersRead struct {
	Topic             string `json:"topic"`
	Started, Answered time.Time
	Pages             int                                    `json:"pages"`
	Followers         []listenerwire.CatchupDispatchFollower `json:"followers"`
	Error             string                                 `json:"error,omitempty"`
}

type FollowersWindow struct {
	Contexts                                     int             `json:"contexts"`
	RunSeconds                                   int             `json:"run_seconds"`
	EndpointServer                               string          `json:"endpoint_server"`
	Reads                                        []FollowersRead `json:"reads"`
	Measure                                      Measure         `json:"measure"`
	Over500ms                                    int             `json:"over_500ms"`
	CPUStart, CPUEnd, BaselineStart, BaselineEnd Edge
	LeaderCPUSeconds                             float64  `json:"leader_cpu_seconds"`
	BaselineCPUSeconds                           float64  `json:"baseline_cpu_seconds"`
	NetCPUSeconds                                float64  `json:"net_cpu_seconds"`
	Windows                                      []Second `json:"windows"`
}

func TestCatchupLoadFollows(t *testing.T) {
	contexts := 10000
	if explicitlySet("catchupload.contexts") {
		contexts = *contextsFlag
	}
	if contexts < 711 {
		t.Fatal("the followers fixture needs at least 711 contexts")
	}
	seconds := *secondsFlag
	if seconds < 1 {
		t.Fatal("followers measured seconds must be positive")
	}
	var windows []FollowersWindow
	for _, scale := range []int{1, 10} {
		t.Run(fmt.Sprintf("contexts-%d", contexts*scale), func(t *testing.T) {
			windows = append(windows, runFollowers(t, contexts*scale, seconds))
		})
	}
	if len(windows) != 2 {
		t.Fatal("both followers scales did not finish")
	}
	if !explicitlySet("catchupload.contexts") {
		for _, window := range windows {
			if window.Over500ms > 2 {
				t.Errorf("%d contexts: %d of %d followers reads exceed 500ms, want at most 2", window.Contexts, window.Over500ms, len(window.Reads))
			}
			if window.Measure.P95Seconds > .2 {
				t.Errorf("%d contexts followers p95 %.6fs exceeds 200ms", window.Contexts, window.Measure.P95Seconds)
			}
		}
		if windows[1].Measure.P99Seconds > windows[0].Measure.P99Seconds*1.5 {
			t.Errorf("followers p99 grows from %.6fs to %.6fs, above 1.5x", windows[0].Measure.P99Seconds, windows[1].Measure.P99Seconds)
		}
		if windows[1].NetCPUSeconds > windows[0].NetCPUSeconds*1.5 {
			t.Errorf("followers leader CPU above baseline grows from %.6fs to %.6fs, above 1.5x", windows[0].NetCPUSeconds, windows[1].NetCPUSeconds)
		}
	}
	dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	file := must(os.Create(filepath.Join(dir, artifactName(t.Name()))))
	encodeErr := json.NewEncoder(file).Encode(windows)
	closeErr := file.Close()
	if encodeErr != nil || closeErr != nil {
		t.Fatalf("write followers artifact: %v; %v", encodeErr, closeErr)
	}
}

func TestFollowersSetupSurvivesExpiredEndpoint(t *testing.T) {
	sessions := []string{"ses_follows_before_expiry", "ses_follows_after_expiry"}
	sessions[0] += strings.Repeat("x", native.NativeSessionIDMaxBytes-len(sessions[0]))
	callout := &testnats.CatchupCallout{AnswerLife: 15 * time.Second}
	callout.SetSendingLife(contracts.CatchupSendingLife)
	callout.SetSendingMode(testnats.AnswerCapped)
	endpoint := &followersEndpoint{}
	l := newLoad(t, Run{Name: t.Name(), Replicas: 1, Duration: time.Second}, options{
		holdCollection: true, sessionIDs: sessions, callout: callout, configureReplica: endpoint.capture,
	})
	topic := "notifications.team.follows_expiry.>"
	before := registerFollowersBatch(t, l, endpoint, sessions[:1], []string{topic}, 5*time.Second)
	initial := endpoint.prepare(t, l, 5*time.Second)
	endpoint.reconnect(t, l)
	first := endpoint.prepare(t, l, 5*time.Second)
	if first.number <= initial.number {
		t.Fatal("setup did not renew the endpoint admission before expiry")
	}
	connection := endpoint.client.Load().Connection()
	member := slices.Index(l.cluster.URLs(), connection.ConnectedUrl())
	if member < 0 {
		t.Fatal("the endpoint connection is not on a fixture member")
	}
	authority := native.NewContextAuthority("person", false, []string{"INFRA"}, "", 0)
	cid := must(native.ContextID(sessions[1], authority))
	probe := &client{sid: sessions[1], cid: cid, authority: authority, conn: l.cluster.Connect(t, member, l.cluster.Session(t, sessions[1], cid))}
	defer probe.conn.Close()
	callout.SetAnswerMode(testnats.AnswerRefused)
	testwait.Until(t, "the admitted endpoint user to expire and disconnect", func() (bool, bool) {
		expired := !time.Now().Before(first.expires) && connection.IsReconnecting()
		return expired, expired
	})
	registration := followersRegistration{request: listenerwire.CatchupRegisterRequest{
		RequestID: randomID(), Change: randomID(), Topics: []string{topic},
	}}
	if err := registration.request.SetAuthority(probe.authority); err != nil {
		t.Fatal(err)
	}
	original := string(must(listenerwire.EncodeCatchup(registration.request)))
	ctx, cancel := context.WithTimeout(testnats.Context(t), 2*time.Second)
	err := registerFollower(ctx, probe, &registration, endpoint.requestTime)
	cancel()
	if !errors.Is(err, natsgo.ErrNoResponders) {
		t.Fatalf("expired endpoint registration = %v, want no responders", err)
	}
	if string(must(listenerwire.EncodeCatchup(registration.request))) != original {
		t.Fatal("a no-responders registration changed its logical request")
	}
	callout.SetAnswerMode(testnats.AnswerCapped)
	fresh := endpoint.prepare(t, l, 5*time.Second)
	if fresh.number <= first.number || !fresh.expires.After(first.expires) {
		t.Fatal("setup did not obtain a new capped endpoint admission after expiry")
	}
	if err := registerFollower(testnats.Context(t), probe, &registration, endpoint.requestTime); err != nil {
		t.Fatalf("register the same context after endpoint expiry: %v", err)
	}
	after := []followersRegistration{registration}
	for i, registration := range append(before, after...) {
		if registration.challenges != 1 || registration.result.Commit.Change != registration.request.Change {
			t.Fatalf("registration %d did not commit its acknowledged challenge", i)
		}
		sid := sessions[i]
		cid := must(native.ContextID(sid, registration.request.Authority()))
		head := l.writer.Head(sid, cid)
		if head.Value == nil || head.Value.Status != listenerwire.CatchupStatusRegistered || head.Value.Registration.ID != registration.request.Change {
			t.Fatalf("registration %d has no matching registered head", i)
		}
		readKey := func(key string) []byte {
			message := must((&bus.Client{Conn: l.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, "$KV."+native.ContextRecordsBucket+"."+key))
			return message.Data
		}
		slot := must(listenerwire.DecodeCatchup[listenerwire.CatchupSlotRecord](readKey(must(native.ContextSlotKey(sid)))))
		if !slices.Equal(slot.Slots, []listenerwire.CatchupSlot{{Context: cid, Change: registration.request.Change}}) {
			t.Fatalf("registration %d has no matching session slot", i)
		}
		digest := must(native.TopicDigest(topic))
		index := must(listenerwire.CatchupFollowerIndexKey(digest, must(native.ContextCkey(sid, cid))))
		indexSID, indexCID, err := listenerwire.DecodeCatchupFollowerIndex(index, readKey(index))
		if err != nil || indexSID != sid || indexCID != cid {
			t.Fatalf("registration %d follower index does not name its real context: %v", i, err)
		}
		parts := make([][]byte, head.Value.Parts)
		for part := range head.Value.Parts {
			parts[part] = readKey(must(native.ContextAuthorityKey(sid, cid, part)))
		}
		authority, err := listenerwire.DecodeCatchupAuthorityParts(sid, cid, parts)
		if err != nil || authority.Scope() != "person" || authority.ReadOnly() || !slices.Equal(authority.Projects(), []string{"INFRA"}) || authority.Owner() != "" || authority.BindingGeneration() != 0 {
			t.Fatalf("registration %d authority = %#v, %v", i, authority, err)
		}
	}
	dispatch := l.cluster.Connect(t, 0, l.cluster.Dispatch(t, "load"))
	defer dispatch.Close()
	answer := readFollowers(testnats.Context(t), dispatch, strings.TrimSuffix(topic, ".>"))
	want := slices.Clone(sessions)
	slices.Sort(want)
	var got []string
	for _, follower := range answer.Followers {
		got = append(got, follower.SessionID)
		if !follower.Removable || follower.More != 0 || !slices.Equal(follower.Topics, []string{topic}) {
			t.Fatalf("followers after endpoint expiry have incorrect metadata")
		}
	}
	if answer.Error != "" || answer.Pages != 1 || !slices.Equal(got, want) {
		t.Fatalf("followers after endpoint expiry = %d sessions, %d pages, %q", len(got), answer.Pages, answer.Error)
	}
}

type followersEndpoint struct {
	client         atomic.Pointer[bus.Client]
	requestTime    time.Duration
	readyAdmission int
}

type followersAdmission struct {
	expires time.Time
	number  int
}

func (e *followersEndpoint) capture(config *catchup.Config) {
	e.requestTime = config.Settings.RequestTime
	makeGate := config.HubGate
	config.HubGate = func(service natsversion.Service, clients ...*bus.Client) *bus.HubGate {
		for _, client := range clients {
			if connection := client.Connection(); connection != nil && strings.HasPrefix(connection.Opts.Name, catchup.ServiceName+"-answer") {
				e.client.Store(client)
			}
		}
		return makeGate(service, clients...)
	}
}

func (e *followersEndpoint) admission(l *Load) followersAdmission {
	var admission followersAdmission
	for _, request := range l.cluster.Callout().Requests() {
		if request.Admitted && strings.HasPrefix(request.Name, catchup.ServiceName+"-answer") {
			admission.number++
			admission.expires = time.Unix(request.Expires.Unix(), 0)
		}
	}
	return admission
}

func (e *followersEndpoint) prepare(t *testing.T, l *Load, need time.Duration) followersAdmission {
	t.Helper()
	admission := e.admission(l)
	client := e.client.Load()
	if client == nil || admission.number == 0 {
		t.Fatal("the followers fixture has no admitted endpoint connection")
	}
	if !client.Connected() || time.Until(admission.expires) <= need {
		e.reconnect(t, l)
		admission = e.admission(l)
	}
	if e.readyAdmission != admission.number {
		l.awaitReady(t, l.replicas[0])
		for _, subject := range catchuptest.EndpointSubjects() {
			l.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, strings.ReplaceAll(subject, "*", "interest"))
		}
		e.readyAdmission = admission.number
	}
	admission = e.admission(l)
	if time.Until(admission.expires) <= need {
		t.Fatalf("followers endpoint admission expires at %s, before the required %s fixture window", admission.expires, need)
	}
	return admission
}

func (e *followersEndpoint) reconnect(t *testing.T, l *Load) {
	t.Helper()
	connection := e.client.Load().Connection()
	reconnects := connection.Stats().Reconnects
	if err := connection.ForceReconnect(); err != nil {
		t.Fatalf("renew the followers endpoint admission: %v", err)
	}
	testwait.Until(t, "the followers endpoint to reconnect with a capped admission", func() (bool, bool) {
		ready := connection.IsConnected() && connection.Stats().Reconnects > reconnects && time.Now().Before(e.admission(l).expires)
		return ready, ready
	})
	if err := connection.Flush(); err != nil {
		t.Fatalf("flush the renewed followers endpoint subscriptions: %v", err)
	}
	e.readyAdmission = 0
}

type followersRegistration struct {
	request    listenerwire.CatchupRegisterRequest
	result     listenerwire.CatchupRegisterResult
	challenges int
}

func registerFollower(ctx context.Context, c *client, registration *followersRegistration, requestTime time.Duration) error {
	for {
		body, err := listenerwire.EncodeCatchup(registration.request)
		if err != nil {
			return err
		}
		attempt, cancel := context.WithTimeout(ctx, requestTime+natsgo.DefaultTimeout)
		answer, err := c.send(attempt, "register", body)
		cancel()
		if err != nil {
			return err
		}
		if challenge, err := native.DecodeContextChallenge(answer); err == nil {
			registration.challenges++
			registration.request.Acknowledges = &challenge.Challenge
			registration.request.Change, registration.request.RequestID = randomID(), randomID()
			continue
		}
		registration.result, err = listenerwire.DecodeCatchup[listenerwire.CatchupRegisterResult](answer)
		if err != nil {
			return fmt.Errorf("registration answered %s: %w", answer, err)
		}
		return nil
	}
}

func registerFollowersBatch(t *testing.T, l *Load, endpoint *followersEndpoint, sessions, topics []string, need time.Duration) []followersRegistration {
	t.Helper()
	admission := endpoint.prepare(t, l, need)
	ctx, cancel := context.WithDeadline(testnats.Context(t), admission.expires.Add(-time.Second))
	defer cancel()
	registrations := make([]followersRegistration, len(sessions))
	authority := native.NewContextAuthority("person", false, []string{"INFRA"}, "", 0)
	for i, topic := range topics {
		registrations[i].request = listenerwire.CatchupRegisterRequest{
			RequestID: randomID(), Change: randomID(), Topics: []string{topic},
		}
		if err := registrations[i].request.SetAuthority(authority); err != nil {
			t.Fatal(err)
		}
	}
	pending := make([]int, len(sessions))
	for i := range pending {
		pending[i] = i
	}
	for len(pending) > 0 {
		if err := ctx.Err(); err != nil {
			t.Fatalf("register followers batch: %v", err)
		}
		failures := make([]error, len(sessions))
		var workers sync.WaitGroup
		for _, i := range pending {
			sid := sessions[i]
			authority := registrations[i].request.Authority()
			cid := must(native.ContextID(sid, authority))
			options := l.cluster.Session(t, sid, cid).Options(t)
			workers.Go(func() {
				connection, err := natsgo.Connect(l.cluster.URLs()[0], append(options, natsgo.NoReconnect(), natsgo.Timeout(natsgo.DefaultTimeout), natsgo.Name(t.Name()+"-registration"))...)
				if err != nil {
					failures[i] = err
					cancel()
					return
				}
				defer connection.Close()
				failures[i] = registerFollower(ctx, &client{sid: sid, cid: cid, authority: authority, conn: connection}, &registrations[i], endpoint.requestTime)
				if failures[i] != nil && !errors.Is(failures[i], natsgo.ErrNoResponders) {
					cancel()
				}
			})
		}
		workers.Wait()
		pending = pending[:0]
		var failed error
		for i, err := range failures {
			if errors.Is(err, natsgo.ErrNoResponders) {
				pending = append(pending, i)
			} else if err != nil {
				failed = errors.Join(failed, fmt.Errorf("session %.24s: %w", sessions[i], err))
			}
		}
		if failed != nil {
			t.Fatalf("register followers batch: %v", failed)
		}
		if len(pending) > 0 {
			if err := ctx.Err(); err != nil {
				t.Fatalf("wait for the followers registration endpoint: %v", err)
			}
			l.awaitReady(t, l.replicas[0])
			for _, i := range pending {
				cid := must(native.ContextID(sessions[i], registrations[i].request.Authority()))
				subject := must(native.SessionServiceSubject("register", sessions[i], cid))
				l.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, subject)
			}
		}
	}
	return registrations
}

func readFollowers(ctx context.Context, dispatch *natsgo.Conn, topic string) FollowersRead {
	requestSubject := must(listenerwire.CatchupDispatchFollowsSubject("load"))
	result := FollowersRead{Topic: topic, Started: time.Now()}
	cursor := ""
	for {
		request := listenerwire.CatchupDispatchFollowsRequest{RequestID: randomID(), Forms: contracts.TopicForms(topic), Cursor: cursor}
		body, err := listenerwire.EncodeCatchup(request)
		if err != nil {
			result.Error = err.Error()
			break
		}
		message, err := dispatch.RequestWithContext(ctx, requestSubject, body)
		if err != nil {
			result.Error = err.Error()
			break
		}
		answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupDispatchFollowsAnswer](message.Data)
		if err != nil || answer.Refusal != nil || answer.Result == nil {
			result.Error = fmt.Sprintf("followers answer %s: %v", message.Data, err)
			break
		}
		result.Pages++
		result.Followers = append(result.Followers, answer.Result.Followers...)
		if answer.Result.Cursor == "" {
			break
		}
		if answer.Result.Cursor <= cursor {
			result.Error = "followers cursor did not advance"
			break
		}
		cursor = answer.Result.Cursor
	}
	result.Answered = time.Now()
	return result
}

func runFollowers(t *testing.T, contexts, seconds int) FollowersWindow {
	t.Helper()
	sessions := make([]string, contexts)
	for i := range contexts {
		sessions[i] = fmt.Sprintf("ses_follows_%06d", i)
		if i >= 111 && i < 711 {
			sessions[i] += strings.Repeat("x", native.NativeSessionIDMaxBytes-len(sessions[i]))
		}
	}
	endpoint := &followersEndpoint{}
	l := newLoad(t, Run{Name: t.Name(), Replicas: 1, Duration: time.Duration(seconds) * time.Second}, options{
		holdCollection: true, sessionIDs: sessions, configureReplica: func(config *catchup.Config) {
			config.Settings.NATSURLs = config.Settings.NATSURLs[:1]
			endpoint.capture(config)
		},
	})
	dispatch := l.cluster.Connect(t, 0, l.cluster.Dispatch(t, "load"), natsgo.Name(t.Name()+"-dispatch"))
	expected := make(map[string][]string)
	topics := make([]string, 38)
	for i := range topics {
		topics[i] = fmt.Sprintf("notifications.team.follows%02d", i)
	}
	followed := make([]string, contexts)
	for i := range contexts {
		sid := sessions[i]
		topic := fmt.Sprintf("notifications.team.other%06d.>", i)
		if i < 111 {
			topic = topics[i/3] + ".>"
			expected[topics[i/3]] = append(expected[topics[i/3]], sid)
		} else if i < 711 {
			topic = topics[37] + ".>"
			expected[topics[37]] = append(expected[topics[37]], sid)
		}
		followed[i] = topic
	}
	const registrationsInFlight = 16
	batchTime := 2*(endpoint.requestTime+natsgo.DefaultTimeout) + 2*natsgo.DefaultTimeout + time.Second
	for first := 0; first < contexts; first += registrationsInFlight {
		end := min(first+registrationsInFlight, contexts)
		registerFollowersBatch(t, l, endpoint, sessions[first:end], followed[first:end], batchTime)
	}
	for topic := range expected {
		slices.Sort(expected[topic])
	}
	leaders := map[string]string{catchuptest.ContextRecordsStream: l.cluster.Name(1), bus.Stream: l.cluster.Name(2)}
	js := must(l.operator.JetStream())
	for _, stream := range []string{catchuptest.ContextRecordsStream, bus.Stream} {
		want := leaders[stream]
		request := must(json.Marshal(map[string]any{"placement": map[string]string{"preferred": want}}))
		testwait.Until(t, stream+" to be led by "+want+" with every copy current", func() (string, bool) {
			leader := testnats.AwaitSettledStream(t, js, stream).Cluster.Leader
			if leader == want {
				return leader, true
			}
			answer, err := l.operator.Request("$JS.API.STREAM.LEADER.STEPDOWN."+stream, request, natsgo.DefaultTimeout)
			if err != nil {
				return fmt.Sprintf("led by %s, step-down request: %v", leader, err), false
			}
			return fmt.Sprintf("led by %s, step-down answer: %s", leader, answer.Data), false
		})
	}
	l.awaitSlots(t)
	read := func(ctx context.Context, topic string) FollowersRead {
		return readFollowers(ctx, dispatch, topic)
	}
	ctx := testnats.Context(t)
	remaining := time.Duration(seconds)*time.Second + time.Minute + endpoint.requestTime + time.Second
	endpoint.reconnect(t, l)
	admission := endpoint.prepare(t, l, remaining+5*time.Second)
	server := endpoint.client.Load().Connection().ConnectedServerName()
	if server != l.cluster.Name(0) {
		t.Fatalf("the followers endpoint is on server %q, want %q", server, l.cluster.Name(0))
	}
	warmup, cancelWarmup := context.WithDeadline(ctx, admission.expires.Add(-remaining))
	defer cancelWarmup()
	for range 5 {
		start := time.Now()
		for i, topic := range topics {
			read(warmup, topic)
			if !waitUntil(warmup, start.Add(time.Duration(i+1)*time.Second/38)) {
				t.Fatal("followers warm-up exhausted the endpoint admission reserved for measurement")
			}
		}
	}
	window := FollowersWindow{Contexts: contexts, RunSeconds: seconds, EndpointServer: server}
	window.CPUStart = must(l.sample(ctx))
	if endpoint.admission(l) != admission || time.Until(admission.expires) <= remaining {
		t.Fatal("followers endpoint admission cannot cover measurement, outstanding replies, and the baseline")
	}
	start := time.Now()
	l.mu.Lock()
	l.Report.Started = start
	l.recording = true
	l.mu.Unlock()
	var mu sync.Mutex
	var readers sync.WaitGroup
	previous := window.CPUStart
	for second := range seconds {
		for i, topic := range topics {
			waitUntil(ctx, start.Add(time.Duration(second)*time.Second+time.Duration(i)*time.Second/38))
			readers.Add(1)
			go func() {
				defer readers.Done()
				answer := read(ctx, topic)
				mu.Lock()
				window.Reads = append(window.Reads, answer)
				mu.Unlock()
			}()
		}
		waitUntil(ctx, start.Add(time.Duration(second+1)*time.Second))
		edge := must(l.sample(ctx))
		window.Windows = append(window.Windows, Second{Index: second, Start: previous, End: edge})
		previous = edge
	}
	readers.Wait()
	if endpoint.admission(l) != admission || !time.Now().Before(admission.expires) {
		t.Error("the followers endpoint reconnected or expired during measurement")
	}
	window.CPUEnd = must(l.sample(ctx))
	window.LeaderCPUSeconds = leaderCPU(t, leaders, window.Windows)
	window.BaselineStart = must(l.sample(ctx))
	baselineStart := time.Now()
	previous = window.BaselineStart
	var baseline []Second
	for second := range 60 {
		waitUntil(ctx, baselineStart.Add(time.Duration(second+1)*time.Second))
		edge := must(l.sample(ctx))
		baseline = append(baseline, Second{Index: second, Start: previous, End: edge})
		previous = edge
	}
	window.BaselineEnd = previous
	if endpoint.admission(l) != admission || !time.Now().Before(admission.expires) {
		t.Error("the followers endpoint reconnected or expired before the baseline finished")
	}
	window.BaselineCPUSeconds = leaderCPU(t, leaders, baseline)
	window.NetCPUSeconds = window.LeaderCPUSeconds - window.BaselineCPUSeconds*float64(seconds)/60
	var observations []Request
	for _, answer := range window.Reads {
		if answer.Error != "" {
			t.Error(answer.Error)
		}
		got := make([]string, len(answer.Followers))
		for i, follower := range answer.Followers {
			got[i] = follower.SessionID
			if !follower.Removable || follower.More != 0 || !slices.Equal(follower.Topics, []string{answer.Topic + ".>"}) {
				t.Errorf("topic %s follower metadata %+v", answer.Topic, follower)
			}
		}
		if !slices.Equal(got, expected[answer.Topic]) {
			t.Errorf("topic %s returned %d followers, want %d in exact sid order", answer.Topic, len(got), len(expected[answer.Topic]))
		}
		wantPages := 1
		if answer.Topic == topics[37] {
			wantPages = 3
		}
		if answer.Pages != wantPages {
			t.Errorf("topic %s answered in %d pages, want %d", answer.Topic, answer.Pages, wantPages)
		}
		latency := answer.Answered.Sub(answer.Started).Seconds()
		if latency > .5 {
			window.Over500ms++
		}
		observations = append(observations, Request{LatencySeconds: latency})
	}
	if len(window.Reads) != seconds*38 {
		t.Errorf("followers reads = %d, want %d", len(window.Reads), seconds*38)
	}
	window.Measure = measure(observations, nil)
	return window
}

func leaderCPU(t *testing.T, leaders map[string]string, windows []Second) float64 {
	t.Helper()
	leader := leaders[catchuptest.ContextRecordsStream]
	total := 0.0
	for _, window := range windows {
		for stream, want := range leaders {
			if window.Start.Leaders[stream] != want || window.End.Leaders[stream] != want {
				t.Fatalf("followers window %d: %s is led by %q then %q, want %q at both edges", window.Index, stream, window.Start.Leaders[stream], window.End.Leaders[stream], want)
			}
		}
		delta := window.End.CPU[leader] - window.Start.CPU[leader]
		if delta < 0 || math.IsNaN(delta) {
			t.Fatalf("leader %s CPU moved backwards or is not a number", leader)
		}
		total += delta
	}
	return total
}
