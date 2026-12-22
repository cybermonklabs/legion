package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/contractshape"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/githubrateevents"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// rfc3339UTC is the one form a github_rate time takes: RFC 3339 in UTC
// with Z, as encoding/json writes a time.Time after .UTC().
var rfc3339UTC = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,9})?Z$`)

// githubRateHub is a NATS server holding the notification stream with every subject this build's
// stream carries (bus.StreamCarriedSubjects), at one replica and a small byte limit, with
// duplicates its duplicate window where it is positive and an hour otherwise, and ClickHouse's
// durable of this build (bus.ClickHouseDurableConfig), whose reading of the github_rate lane each
// pass waits for, with Dispatch's publisher connected to it.
func githubRateHub(t *testing.T, duplicates time.Duration) (*bus.Client, natsgo.JetStreamContext) {
	t.Helper()
	_, url := testnats.Start(t)
	return githubRateHubAt(t, url, duplicates)
}

// githubRateHubAt is githubRateHub on the NATS server at url.
func githubRateHubAt(t *testing.T, url string, duplicates time.Duration) (*bus.Client, natsgo.JetStreamContext) {
	t.Helper()
	client, err := bus.Connect([]string{url})
	if err != nil {
		t.Fatalf("connect Dispatch's publisher: %v", err)
	}
	t.Cleanup(client.Close)
	config := natsgo.StreamConfig{Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Duplicates: cmp.Or(duplicates, time.Hour),
		Replicas: 1, MaxBytes: 64 << 20}
	if _, err := client.JS().AddStream(&config); err != nil {
		t.Fatalf("make %s: %v", bus.Stream, err)
	}
	durable := bus.ClickHouseDurableConfig()
	if _, err := client.JS().AddConsumer(bus.Stream, &durable); err != nil {
		t.Fatalf("declare ClickHouse's durable: %v", err)
	}
	return client, client.JS()
}

// storedGitHubRate is one github_rate message the notification stream holds, with its envelope
// and payload decoded, its payload also as its raw top-level fields, and its bytes as stored.
type storedGitHubRate struct {
	msg      *natsgo.RawStreamMsg
	raw      []byte
	envelope contracts.Envelope
	fields   map[string]json.RawMessage
	payload  githubrateevents.Payload
}

// storedGitHubRates is every github_rate message the notification stream holds, in stream order:
// each under contracts.GithubRateTopicPrefix, the stream's other messages (a Dispatch server's own
// events) left out.
func storedGitHubRates(t *testing.T, js natsgo.JetStreamContext) []storedGitHubRate {
	t.Helper()
	info, err := js.StreamInfo(bus.Stream, testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	var stored []storedGitHubRate
	for seq := info.State.FirstSeq; info.State.Msgs > 0 && seq <= info.State.LastSeq; seq++ {
		msg, err := js.GetMsg(bus.Stream, seq, testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("read message %d of %s: %v", seq, bus.Stream, err)
		}
		if !strings.HasPrefix(msg.Subject, contracts.GithubRateTopicPrefix) {
			continue
		}
		item := storedGitHubRate{msg: msg, raw: msg.Data}
		if err := json.Unmarshal(msg.Data, &item.envelope); err != nil {
			t.Fatalf("message %d is no envelope: %v", seq, err)
		}
		if err := json.Unmarshal([]byte(item.envelope.Payload), &item.fields); err != nil {
			t.Fatalf("message %d's payload is no JSON object: %v", seq, err)
		}
		if err := json.Unmarshal([]byte(item.envelope.Payload), &item.payload); err != nil {
			t.Fatalf("message %d's payload is no github_rate message: %v", seq, err)
		}
		stored = append(stored, item)
	}
	return stored
}

// githubRateTimes is every time field of a github_rate message, by name, as it was written.
func githubRateTimes(t *testing.T, item storedGitHubRate) map[string]string {
	t.Helper()
	times := map[string]string{}
	var raw struct {
		ProcessStartedAt string `json:"process_started_at"`
		ReadAt           string `json:"read_at"`
		Windows          []struct {
			Reset string `json:"reset"`
		} `json:"windows"`
		Holds []struct {
			StartedAt string `json:"started_at"`
			Until     string `json:"until"`
		} `json:"holds_set"`
	}
	if err := json.Unmarshal([]byte(item.envelope.Payload), &raw); err != nil {
		t.Fatal(err)
	}
	times["process_started_at"], times["read_at"] = raw.ProcessStartedAt, raw.ReadAt
	var previous *string
	if err := json.Unmarshal(item.fields["previous_read_at"], &previous); err == nil && previous != nil {
		times["previous_read_at"] = *previous
	}
	for i, window := range raw.Windows {
		times[fmt.Sprintf("windows[%d].reset", i)] = window.Reset
	}
	for i, hold := range raw.Holds {
		times[fmt.Sprintf("holds_set[%d].started_at", i)] = hold.StartedAt
		times[fmt.Sprintf("holds_set[%d].until", i)] = hold.Until
	}
	return times
}

// countedGitHub answers every call with core or graphql rate headers of one window: used 3766 of
// 15000, resetting at reset.
func countedGitHub(t *testing.T, reset time.Time) string {
	t.Helper()
	return githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		resource := githubrate.Core
		if strings.Contains(r.URL.Path, "graphql") {
			resource = githubrate.GraphQL
		}
		w.Header().Set("X-RateLimit-Resource", resource)
		w.Header().Set("X-RateLimit-Used", "3766")
		w.Header().Set("X-RateLimit-Limit", "15000")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		_, _ = io.WriteString(w, `{}`)
	}}).URL
}

// callAs sends one GET path to github with token as caller, through counter's transport, as each
// Dispatch client sends its calls.
func callAs(t *testing.T, counter *githubrate.Counter, github, path, token, caller string) {
	t.Helper()
	callIn(t, githubrate.WithCaller(t.Context(), caller), counter, github, path, token)
}

// callIn is callAs under ctx, which names the caller and, for a call the App's JWT signs, the App
// (githubrate.WithApp).
func callIn(t *testing.T, ctx context.Context, counter *githubrate.Counter, github, path, token string) {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, github+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := (&http.Client{Transport: counter.Transport("", nil)}).Do(request)
	if err != nil {
		t.Fatalf("call %s: %v", path, err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
}

// Dispatch publishes one github_rate message a minute for each scope of its set, quiet minutes
// included: over 10 minutes with calls in minutes 1 to 3
// alone, two installations, the App and the none scope each get 10 messages, seq 1 to 10; each
// minute's message counts the calls since the scope's last message and no earlier one, a call the
// App's JWT signed in the App's message, a call with a token no installation registered in the
// none message, and a call Dispatch refused under a hold of its own before sending it under status
// class refused; minutes 4 to 10 carry zero counts and every caller kind. Summed over the
// messages, each scope's calls GitHub was sent equal the calls the counter told its recorder of,
// which feeds envoy_dispatch_github_requests_total (no call here is a 304, which only the messages
// count, as they alone count a refused call). Each message's encodings are the only forms the
// store accepts: every time RFC 3339 in UTC with Z although the process's zone and its clock's are
// not UTC, previous_read_at null on seq 1 and the previous read_at after, leaving written false,
// the envelope's source the payload's program, and dedupe_key and Nats-Msg-Id its
// source_event_id. An installation the next list leaves out gets one last message with leaving
// true, then none. A message carrying a window, calls and a hold has the shape of the lane's
// example.
func TestAMessageEveryMinutePerScopeAlsoWhenQuiet(t *testing.T) {
	// Not parallel: it sets time.Local, which every test of the package reads.
	local := time.Local
	time.Local = time.FixedZone("x", -8*3600)
	t.Cleanup(func() { time.Local = local })
	client, js := githubRateHub(t, 0)
	start := time.Date(2026, 12, 19, 3, 40, 30, 0, time.UTC)
	reset := start.Add(50 * time.Minute)
	github := countedGitHub(t, reset)
	// The clock reads in the process's zone, as clock.Real() does, so a time written without .UTC()
	// ends -08:00.
	fake := clocktest.New(start.In(time.Local))
	counter := githubrate.NewCounterWithClock(fake.Now)
	counter.SetAccumulator(githubrate.NewAccumulator(dispatchGitHubCallers...), false)
	var recordedMu sync.Mutex
	recorded := map[string]int{}
	counter.SetRecorder(func(call githubrate.Call) {
		recordedMu.Lock()
		defer recordedMu.Unlock()
		recorded[call.Installation]++
	})
	counter.Register("ghs_acme", "101")
	counter.Register("ghs_octo", "202")
	scopes := newGitHubRateScopes(4242)
	scopes.listed([]githubapp.Installation{{ID: 202, AppID: 4242, AccountLogin: "octo-org"}, {ID: 101, AppID: 4242, AccountLogin: "acme"},
		{ID: 303, AppID: 4242, AccountLogin: "gone", SuspendedAt: start}}, 4242)
	publications := newGitHubRatePublications(metrics.New())
	identity := githubrateevents.Identity{Program: githubrateevents.ProgramDispatch, Deployment: "dispatch-60a4923",
		Process: "dispatch-60a4923-7d9f8c6b5-x2x9q/1", StartedAt: start.Add(-time.Hour).In(time.Local)}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go githubRatePass(busGitHubRate(client), busGitHubRateReady(client), counter, scopes, identity, publications, fake, nil, slog.New(slog.DiscardHandler)).Run(ctx)

	tick := func(minute int, want int) {
		t.Helper()
		at := start.Truncate(time.Minute).Add(time.Duration(minute) * time.Minute)
		fake.AwaitArmedAt(t, fmt.Sprintf("the pass's wait for minute %d", minute), at)
		fake.Set(at.In(time.Local))
		testwait.Until(t, fmt.Sprintf("%d messages after minute %d", want, minute), func() (int, bool) {
			info, err := js.StreamInfo(bus.Stream)
			if err != nil {
				return 0, false
			}
			return int(info.State.Msgs), int(info.State.Msgs) == want
		})
	}
	for minute := 1; minute <= 10; minute++ {
		if minute <= 3 {
			for range minute {
				callAs(t, counter, github, "/repos/acme/widgets/actions/runs", "ghs_acme", "ci_reconcile")
			}
			callAs(t, counter, github, "/graphql", "ghs_octo", "merge_window")
		}
		if minute == 1 {
			callIn(t, githubrate.WithApp(githubrate.WithCaller(t.Context(), string(githubreads.WebhookRedelivery)), "4242"),
				counter, github, "/app/hook/deliveries", "an-app-jwt")
			callAs(t, counter, github, "/user", "a-persons-token", api.GitHubCaller)
			counter.Refused(githubrate.WithCaller(t.Context(), "ci_reconcile"), "Bearer ghs_acme", githubrate.Core)
		}
		if minute == 2 {
			counter.Accumulator().AddHold("101", githubrate.Hold{
				HoldID: githubrate.HoldID("installation:101", fake.Now()), ScopeKind: githubrate.ScopeInstallation, ScopeID: "101",
				Stops: githubrate.StopsAll, StartedAt: fake.Now().In(time.Local), Until: fake.Now().Add(5 * time.Minute).In(time.Local),
				Cause: githubrate.CauseSecondaryLimit, Detail: "You have exceeded a secondary rate limit; Retry-After 300",
			})
		}
		tick(minute, 4*minute)
	}

	stored := storedGitHubRates(t, js)
	byScope := map[string][]storedGitHubRate{}
	for _, item := range stored {
		key := string(item.payload.ScopeKind) + "/" + item.payload.ScopeID
		byScope[key] = append(byScope[key], item)
	}
	wantScopes := []string{"app/4242", "installation/101", "installation/202", "none/dispatch"}
	if got := slices.Sorted(maps.Keys(byScope)); !slices.Equal(got, wantScopes) {
		t.Fatalf("messages of scopes %v, want %v", got, wantScopes)
	}
	var golden *storedGitHubRate
	// summed is each scope's calls over its messages, under the key the counter counts them by.
	summed := map[string]int{}
	counterKey := map[string]string{"app/4242": githubrate.AppKey("4242"), "installation/101": "101", "installation/202": "202", "none/dispatch": githubrate.None}
	for _, key := range wantScopes {
		messages := byScope[key]
		if len(messages) != 10 {
			t.Fatalf("%s has %d messages, want 10", key, len(messages))
		}
		for i, item := range messages {
			seq := int64(i + 1)
			readAt := start.Truncate(time.Minute).Add(time.Duration(i+1) * time.Minute)
			if item.payload.Seq != seq || !item.payload.ReadAt.Equal(readAt) {
				t.Errorf("%s message %d: seq %d read at %v, want seq %d at %v", key, i, item.payload.Seq, item.payload.ReadAt, seq, readAt)
			}
			if _, present := item.fields["leaving"]; !present || item.payload.Leaving {
				t.Errorf("%s seq %d: leaving %s, want false written", key, seq, item.fields["leaving"])
			}
			previous, present := item.fields["previous_read_at"]
			switch {
			case !present:
				t.Errorf("%s seq %d holds no previous_read_at", key, seq)
			case seq == 1 && string(previous) != "null":
				t.Errorf("%s seq 1: previous_read_at %s, want null", key, previous)
			case seq > 1 && (item.payload.PreviousReadAt == nil || !item.payload.PreviousReadAt.Equal(readAt.Add(-time.Minute))):
				t.Errorf("%s seq %d: previous_read_at %s, want the minute before", key, seq, previous)
			}
			for field, value := range githubRateTimes(t, item) {
				parsed, err := time.Parse(time.RFC3339Nano, value)
				encoded, _ := json.Marshal(parsed.UTC())
				if !rfc3339UTC.MatchString(value) || err != nil || `"`+value+`"` != string(encoded) {
					t.Errorf("%s seq %d: %s is %q, want RFC 3339 in UTC as encoding/json writes it (%s)", key, seq, field, value, encoded)
				}
			}
			for _, hold := range item.payload.HoldsSet {
				if !hold.Until.After(hold.StartedAt) {
					t.Errorf("%s seq %d: hold %s ends at %v, not after its start %v", key, seq, hold.HoldID, hold.Until, hold.StartedAt)
				}
			}
			if item.envelope.Source != item.payload.Program || item.envelope.Source != "dispatch" {
				t.Errorf("%s seq %d: source %q, program %q, want both dispatch", key, seq, item.envelope.Source, item.payload.Program)
			}
			wantID := githubrateevents.MessageID(identity, githubrateevents.Scope{Kind: item.payload.ScopeKind, ID: item.payload.ScopeID}, seq)
			if item.envelope.SourceEventID != wantID || item.envelope.DedupeKey != wantID || item.msg.Header.Get(natsgo.MsgIdHdr) != wantID {
				t.Errorf("%s seq %d: source_event_id %q, dedupe_key %q, Nats-Msg-Id %q, want each %q", key, seq,
					item.envelope.SourceEventID, item.envelope.DedupeKey, item.msg.Header.Get(natsgo.MsgIdHdr), wantID)
			}
			if err := item.envelope.Validate(); err != nil {
				t.Errorf("%s seq %d: the envelope does not validate: %v", key, seq, err)
			}
			listed := map[string]bool{}
			calls := map[string]int{}
			for _, caller := range item.payload.Callers {
				listed[caller.Caller] = true
				for _, call := range caller.Calls {
					calls[caller.Caller+"/"+call.Resource+"/"+call.StatusClass] += call.Count
				}
			}
			for _, caller := range dispatchGitHubCallers {
				if !listed[caller] {
					t.Errorf("%s seq %d lists no caller %s", key, seq, caller)
				}
			}
			want := map[string]int{}
			switch {
			case key == "installation/101" && seq <= 3:
				want["ci_reconcile/core/2xx"] = int(seq)
				if seq == 1 {
					want["ci_reconcile/core/refused"] = 1
				}
			case key == "installation/202" && seq <= 3:
				want["merge_window/graphql/2xx"] = 1
			case key == "app/4242" && seq == 1:
				want["webhook_redelivery/core/2xx"] = 1
			case key == "none/dispatch" && seq == 1:
				want["api/core/2xx"] = 1
			}
			if fmt.Sprint(calls) != fmt.Sprint(want) {
				t.Errorf("%s seq %d counts %v, want %v: the calls since the scope's last message alone", key, seq, calls, want)
			}
			for row, count := range calls {
				if !strings.HasSuffix(row, "/"+githubrate.StatusRefused) {
					summed[counterKey[key]] += count
				}
			}
			if key == "installation/101" && seq == 2 {
				golden = &messages[i]
			}
		}
	}
	recordedMu.Lock()
	if fmt.Sprint(summed) != fmt.Sprint(recorded) {
		t.Errorf("summed over the messages, the calls of each scope are %v; the counter told its recorder of %v", summed, recorded)
	}
	recordedMu.Unlock()
	if golden == nil || len(golden.payload.HoldsSet) != 1 || len(golden.payload.Windows) == 0 {
		t.Fatalf("installation 101's second message carries no hold or no window: %+v", golden)
	}
	contractshape.Check(t, contracts.GithubRateKind, golden.raw, []byte(golden.envelope.Payload))

	scopes.listed([]githubapp.Installation{{ID: 101, AppID: 4242, AccountLogin: "acme"}}, 4242)
	tick(11, 44)
	tick(12, 47)
	var leaving []storedGitHubRate
	for _, item := range storedGitHubRates(t, js)[40:] {
		if item.payload.ScopeID == "202" {
			leaving = append(leaving, item)
		}
	}
	if len(leaving) != 1 || !leaving[0].payload.Leaving || leaving[0].payload.Seq != 11 {
		t.Fatalf("installation 202 after it left the list: %d messages, want one, seq 11, leaving true: %+v", len(leaving), leaving)
	}
}

// Each github_rate message Dispatch publishes counts on
// envoy_dispatch_github_rate_publications_total by its result: stored for each message the stream
// took, duplicate for one it already held, and failed for one no stream took.
func TestGithubRatePublicationsAreCountedApart(t *testing.T) {
	t.Parallel()
	client, _ := githubRateHub(t, 0)
	registry := metrics.New()
	publications := newGitHubRatePublications(registry)
	counter := githubrate.NewCounter()
	counter.SetAccumulator(githubrate.NewAccumulator(dispatchGitHubCallers...), false)
	identity := githubrateevents.Identity{Program: githubrateevents.ProgramDispatch, Deployment: "dispatch", Process: "dispatch-0/1", StartedAt: time.Now()}
	pass := githubRatePass(busGitHubRate(client), busGitHubRateReady(client), counter, newGitHubRateScopes(4242), identity, publications,
		clocktest.New(time.Now()), nil, slog.New(slog.DiscardHandler))
	pass.Once(t.Context(), time.Now())
	envelope, err := githubrateevents.Envelope(identity, githubrateevents.AppScope(4242), 1, time.Now(), nil, false, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	publish := githubRatePublish(busGitHubRate(client), publications)
	if err := publish(t.Context(), envelope); err != nil {
		t.Fatalf("publish the App's first message again: %v", err)
	}
	// No stream captures a subject outside the notification stream's, so no stream takes this copy.
	envelope.Topic = "notifications.elsewhere._." + contracts.GithubRateKind
	if err := publish(t.Context(), envelope); err == nil {
		t.Fatalf("a publish on %s, which no stream captures, answered no error", envelope.Topic)
	}
	text := string(registry.Text(githubRatePublicationsMetric))
	for _, want := range []string{
		`envoy_dispatch_github_rate_publications_total{result="stored"} 2`,
		`envoy_dispatch_github_rate_publications_total{result="duplicate"} 1`,
		`envoy_dispatch_github_rate_publications_total{result="failed"} 1`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the series lack %s:\n%s", want, text)
		}
	}
}

// Dispatch's pass waits for ClickHouse's durable: without its lane filter it publishes nothing,
// then publishes both the buffered and the current message for each scope, in sequence.
func TestDispatchPublishesOnceClickHousesDurableReadsTheLane(t *testing.T) {
	t.Parallel()
	client, js := githubRateHub(t, 0)
	durable := bus.ClickHouseDurableConfig()
	full := durable.FilterSubjects
	durable.FilterSubjects = slices.DeleteFunc(slices.Clone(full), func(filter string) bool {
		return filter == contracts.GithubRateTopicPrefix+">"
	})
	if _, err := js.UpdateConsumer(bus.Stream, &durable); err != nil {
		t.Fatalf("take the lane's filter off ClickHouse's durable: %v", err)
	}
	counter := githubrate.NewCounter()
	counter.SetAccumulator(githubrate.NewAccumulator(dispatchGitHubCallers...), false)
	identity := githubrateevents.Identity{Program: githubrateevents.ProgramDispatch, Deployment: "dispatch", Process: "dispatch-0/1", StartedAt: time.Now()}
	pass := githubRatePass(busGitHubRate(client), busGitHubRateReady(client), counter, newGitHubRateScopes(4242), identity, newGitHubRatePublications(metrics.New()),
		clocktest.New(time.Now()), nil, slog.New(slog.DiscardHandler))
	pass.Once(t.Context(), time.Now())
	if held := storedGitHubRates(t, js); len(held) != 0 {
		t.Fatalf("a pass published %d message(s) while ClickHouse's durable did not read the lane, want none", len(held))
	}
	durable.FilterSubjects = full
	if _, err := js.UpdateConsumer(bus.Stream, &durable); err != nil {
		t.Fatalf("give ClickHouse's durable this build's filters: %v", err)
	}
	pass.Once(t.Context(), time.Now().Add(time.Minute))
	held := storedGitHubRates(t, js)
	if len(held) != 4 {
		t.Fatalf("got %d messages after the durable began reading, want two each for the App and none", len(held))
	}
	seen := map[string][]int64{}
	for _, item := range held {
		key := string(item.payload.ScopeKind) + "/" + item.payload.ScopeID
		seen[key] = append(seen[key], item.payload.Seq)
	}
	for _, key := range []string{"app/4242", "none/dispatch"} {
		if !slices.Equal(seen[key], []int64{1, 2}) {
			t.Errorf("%s has seqs %v, want the buffered first minute then the current minute", key, seen[key])
		}
	}
}

// An installation a client of the process registers a token of, which no list names (the
// merge-group cancel App's), is in Dispatch's set from the counter's word of it
// (githubrate.Counter.OnInstallation) for githubRateSeenWindow after its last token, then leaves;
// an installation a list names is in the set once, whether or not a client has also met it; one
// told with no account is not taken.
func TestAnInstallationAClientMeetsIsInTheSetForAWeek(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 22, 0, 0, 0, time.UTC)
	scopes := newGitHubRateScopes(4242, 5341240)
	scopes.now = func() time.Time { return now }
	scopes.listed([]githubapp.Installation{{ID: 101, AppID: 4242, AccountLogin: "acme"}}, 4242)
	counter := githubrate.NewCounter()
	counter.OnInstallation(scopes.see)
	counter.SeeInstallation("5341240", "177587268", "cybermonklabs")
	counter.SeeInstallation("4242", "101", "acme")
	counter.SeeInstallation("5341240", "999", "")
	want := []githubrateevents.Scope{
		githubrateevents.InstallationScope(4242, 101, "acme"),
		githubrateevents.InstallationScope(5341240, 177587268, "cybermonklabs"),
		githubrateevents.AppScope(4242), githubrateevents.AppScope(5341240),
		githubrateevents.NoneScope(githubrateevents.ProgramDispatch),
	}
	if got := scopes.scopes(); !slices.Equal(got, want) {
		t.Fatalf("the set is\n%+v\nwant\n%+v", got, want)
	}
	now = now.Add(githubRateSeenWindow - time.Minute)
	if got := scopes.scopes(); !slices.Contains(got, want[1]) {
		t.Fatalf("the cancel App's installation left the set before %s without a token: %+v", githubRateSeenWindow, got)
	}
	now = now.Add(2 * time.Minute)
	if got := scopes.scopes(); slices.Contains(got, want[1]) {
		t.Fatalf("the cancel App's installation is still in the set %s after its last token: %+v", githubRateSeenWindow, got)
	}
}

// A cancel client's real token mint adds its installation to the set, and its real read is
// published in that installation's message. A counter that does not tell the set about the mint
// cannot produce the message.
func TestCancelClientCallIsPublishedForItsInstallation(t *testing.T) {
	t.Parallel()
	_, pem := githubtest.Key(t)
	fake := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/web/installation":
			_, _ = io.WriteString(w, `{"id":88,"permissions":{"actions":"write","contents":"read","metadata":"read"}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations/88":
			_, _ = io.WriteString(w, `{"id":88,"permissions":{"actions":"write","contents":"read","metadata":"read"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/88/access_tokens":
			var request struct {
				Permissions map[string]string `json:"permissions"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode mint: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			request.Permissions["metadata"] = "read"
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs_cancel", "expires_at": time.Now().Add(time.Hour),
				"permissions": request.Permissions, "repository_selection": "selected",
				"repositories": []map[string]any{{"id": 11, "full_name": "acme/web"}}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/web/actions/runs/5":
			_, _ = io.WriteString(w, `{"id":5,"status":"queued"}`)
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	counter := githubrate.NewCounter()
	counter.SetAccumulator(githubrate.NewAccumulator("merge_group_cancel"), false)
	scopes := newGitHubRateScopes(42, 4242)
	counter.OnInstallation(scopes.see)
	cancel, err := githubapp.NewCancelClient(&auth.AppConfig{ID: 4242, ClientID: "Iv1.cancel", PEM: pem}, fake.URL, githubapp.WithRateCounter(counter))
	if err != nil {
		t.Fatal(err)
	}
	ctx := githubrate.WithCaller(t.Context(), "merge_group_cancel")
	if _, _, _, err := cancel.Read(ctx, "acme", "web", "/repos/acme/web/actions/runs/5", ""); err != nil {
		t.Fatalf("cancel client's read: %v", err)
	}
	var messages []listenerwire.Envelope
	now := time.Now()
	pass := githubrateevents.NewPass(githubrateevents.Config{
		Identity: githubrateevents.Identity{Program: githubrateevents.ProgramDispatch, Deployment: "dispatch", Process: "dispatch-0/1", StartedAt: now},
		Counter:  counter, Accumulator: counter.Accumulator(), Scopes: scopes.scopes,
		Publish: func(_ context.Context, item listenerwire.Envelope) error {
			messages = append(messages, item)
			return nil
		},
		Log: slog.New(slog.DiscardHandler),
	})
	pass.Once(ctx, now)
	for _, item := range messages {
		var payload githubrateevents.Payload
		if err := json.Unmarshal([]byte(item.Payload), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.ScopeKind != githubrate.ScopeInstallation || payload.ScopeID != "88" {
			continue
		}
		if item.Topic != "notifications.envoy.github_rate.acme._" || payload.Account != "acme" ||
			payload.AppID == nil || *payload.AppID != 4242 {
			t.Fatalf("cancel installation message has wrong subject or scope: %s %+v", item.Topic, payload)
		}
		for _, caller := range payload.Callers {
			if caller.Caller == "merge_group_cancel" && len(caller.Calls) > 0 {
				return
			}
		}
		t.Fatalf("cancel installation message does not count the read: %+v", payload.Callers)
	}
	t.Fatalf("no installation 88 message in %+v", messages)
}

// A github_rate message published twice is one row by its message id: a retry that builds the same
// scope's same seq again, later, carries the same
// id and a fresh event id, so within the stream's duplicate window the stream keeps one copy, and
// past it, where the stream keeps a second copy, both copies carry the one id the store keys a row
// by. Each half runs on a stream of its own, so neither depends on how fast the box runs.
func TestADuplicatedMessageStoresOneRowByMessageID(t *testing.T) {
	t.Parallel()
	identity := githubrateevents.Identity{Program: githubrateevents.ProgramDispatch, Deployment: "dispatch", Process: "dispatch-0/1", StartedAt: time.Now()}
	scope := githubrateevents.InstallationScope(4242, 101, "acme")
	built := func(at time.Time) contracts.Envelope {
		envelope, err := githubrateevents.Envelope(identity, scope, 7, at, nil, false, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return envelope
	}
	first := time.Now()
	retried := []contracts.Envelope{built(first), built(first.Add(time.Minute))}
	if retried[0].EventID == retried[1].EventID || retried[0].SourceEventID != retried[1].SourceEventID {
		t.Fatalf("the retry's event id %q and id %q, the first's %q and %q; want a fresh event id under the same id",
			retried[1].EventID, retried[1].SourceEventID, retried[0].EventID, retried[0].SourceEventID)
	}

	within, withinJS := githubRateHub(t, 10*time.Minute)
	for _, envelope := range retried {
		if err := githubRatePublish(busGitHubRate(within), newGitHubRatePublications(metrics.New()))(t.Context(), envelope); err != nil {
			t.Fatalf("publish: %v", err)
		}
	}
	if stored := storedGitHubRates(t, withinJS); len(stored) != 1 {
		t.Fatalf("within the duplicate window the stream holds %d copies, want 1", len(stored))
	}

	window := time.Second
	past, pastJS := githubRateHub(t, window)
	publish := githubRatePublish(busGitHubRate(past), newGitHubRatePublications(metrics.New()))
	if err := publish(t.Context(), retried[0]); err != nil {
		t.Fatalf("publish: %v", err)
	}
	testwait.Span(t, window+500*time.Millisecond, "the stream's duplicate window ends on the NATS server's clock, which no state of this test reaches: the second publish must come after it")
	if err := publish(t.Context(), built(first.Add(3*time.Minute))); err != nil {
		t.Fatalf("publish past the window: %v", err)
	}
	stored := storedGitHubRates(t, pastJS)
	ids := map[string]bool{}
	for _, item := range stored {
		ids[item.envelope.SourceEventID] = true
	}
	if len(stored) != 2 || len(ids) != 1 {
		t.Fatalf("past the window the stream holds %d copies under %d ids, want 2 copies under 1", len(stored), len(ids))
	}
}
