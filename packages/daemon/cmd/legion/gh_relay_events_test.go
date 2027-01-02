package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topicmatch"

	"github.com/sjawhar/legion/daemon/internal/execfile"
)

type ghRelayEventScript struct {
	Fail       bool                   `json:"fail,omitempty"`
	Unfiltered bool                   `json:"unfiltered,omitempty"`
	Events     []ghRelayScriptedEvent `json:"events"`
	Log        string                 `json:"log"`
}

type ghRelayScriptedEvent struct {
	After   time.Duration     `json:"after"`
	EventID string            `json:"event_id"`
	Topic   string            `json:"topic"`
	Payload map[string]string `json:"payload"`
}

type ghRelayEventWaitCall struct {
	Subject string        `json:"subject"`
	Since   time.Time     `json:"since"`
	Rest    time.Duration `json:"rest"`
	Until   time.Time     `json:"until"`
	Fields  []string      `json:"fields"`
}

func ghRelayEventPasses(payload map[string]string, fields []string) bool {
	if len(fields)%2 != 0 {
		return false
	}
	for i := 0; i < len(fields); i += 2 {
		name, text, ok := strings.Cut(fields[i+1], "=")
		value, present := payload[name]
		switch {
		case !ok || !present:
			return false
		case fields[i] == "--match" && value != text, fields[i] == "--contains" && !strings.Contains(value, text):
			return false
		case fields[i] != "--match" && fields[i] != "--contains":
			return false
		}
	}
	return true
}

func ghRelayScriptedEvents(path string) func(context.Context, string, time.Time, time.Duration, []string) (listenerwire.Envelope, bool, error) {
	return func(ctx context.Context, subject string, since time.Time, rest time.Duration, fields []string) (listenerwire.Envelope, bool, error) {
		var script ghRelayEventScript
		data, err := os.ReadFile(path)
		if err == nil {
			err = json.Unmarshal(data, &script)
		}
		if err != nil {
			return listenerwire.Envelope{}, false, fmt.Errorf("%s the event script: %w", ghRelayHarnessError, err)
		}
		until := ghKeyedNow().Add(rest)
		call, err := json.Marshal(ghRelayEventWaitCall{Subject: subject, Since: since, Rest: rest, Until: until, Fields: fields})
		if err != nil {
			return listenerwire.Envelope{}, false, err
		}
		log, err := os.OpenFile(script.Log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return listenerwire.Envelope{}, false, fmt.Errorf("%s the wait log: %w", ghRelayHarnessError, err)
		}
		_, err = log.Write(append(call, '\n'))
		if closeErr := log.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return listenerwire.Envelope{}, false, fmt.Errorf("%s the wait log: %w", ghRelayHarnessError, err)
		}
		if script.Fail {
			return listenerwire.Envelope{}, false, fmt.Errorf("exit status 2: unknown command \"events\" for \"legion\"")
		}
		sent := until.Add(-ghKeyedLag)
		for _, event := range script.Events {
			at := sent.Add(event.After)
			if !topicmatch.Match(subject, event.Topic) || at.Before(since) || at.After(until) || !script.Unfiltered && !ghRelayEventPasses(event.Payload, fields) {
				continue
			}
			if wait := at.Sub(ghKeyedNow()); wait > 0 {
				if err := ghKeyedSleep(ctx, wait); err != nil {
					return listenerwire.Envelope{}, false, err
				}
			}
			payload, err := json.Marshal(event.Payload)
			if err != nil {
				return listenerwire.Envelope{}, false, err
			}
			return listenerwire.Envelope{EventID: event.EventID, Source: "github", Topic: event.Topic, IssuedAt: at.UnixMilli(), Payload: string(payload)}, true, nil
		}
		if wait := until.Sub(ghKeyedNow()); wait > 0 {
			if err := ghKeyedSleep(ctx, wait); err != nil {
				return listenerwire.Envelope{}, false, err
			}
		}
		return listenerwire.Envelope{}, false, nil
	}
}

func ghRelayStepped(t *testing.T, env map[string]string, script ghRelayEventScript) (now func() time.Time, waits func() []ghRelayEventWaitCall) {
	t.Helper()
	dir := t.TempDir()
	clock, path := filepath.Join(dir, "clock"), filepath.Join(dir, "events.json")
	script.Log = filepath.Join(dir, "waits.jsonl")
	data, err := json.Marshal(script)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	env[testSteppedClockEnv], env[testSteppedClockFileEnv], env[testGhEventsEnv] = "1", clock, path
	now = func() time.Time {
		data, err := os.ReadFile(clock)
		if err == nil {
			var at time.Time
			if at, err = time.Parse(time.RFC3339Nano, string(data)); err == nil {
				return at
			}
		}
		t.Errorf("%s the fake GitHub could not read the re-run's clock, so its answers by time are UNKNOWN: %v", ghRelayHarnessError, err)
		return time.Time{}
	}
	waits = func() []ghRelayEventWaitCall {
		data, err := os.ReadFile(script.Log)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		var calls []ghRelayEventWaitCall
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			var call ghRelayEventWaitCall
			if err := json.Unmarshal([]byte(line), &call); err != nil {
				t.Fatalf("a line of the wait log %q: %v", line, err)
			}
			calls = append(calls, call)
		}
		return calls
	}
	return now, waits
}

type ghRelayLookCount struct {
	reads, posts           int
	total, charged, cached int
}

func ghRelayLookCounts(t *testing.T, run ghShimRun, reads, posts []ghRelayCapturedRequest) ghRelayLookCount {
	t.Helper()
	count := ghRelayLookCount{reads: len(reads), posts: len(posts)}
	final := false
	for _, line := range run.lines(t) {
		final = final || line["final"] == true
		for name, into := range map[string]*int{"rest": &count.total, "graphql": &count.total, "other_hosts": &count.total, "charged": &count.charged, "revalidated": &count.cached} {
			*into += max(0, number(line, name))
		}
	}
	if !final {
		t.Fatalf("the run wrote no final legion_gh_calls line, so its requests are UNKNOWN: %s", run.log.String())
	}
	return count
}

func ghRelayNoMoreThanMain(t *testing.T, name string, head, base ghRelayLookCount) {
	t.Helper()
	t.Logf("%s: head reads %d, writes %d, requests %d, charged %d, 304s %d; main reads %d, writes %d, requests %d, charged %d, 304s %d",
		name, head.reads, head.posts, head.total, head.charged, head.cached, base.reads, base.posts, base.total, base.charged, base.cached)
	if head.total == 0 || base.total == 0 {
		t.Fatalf("a run counted no request on its legion_gh_calls lines, so the comparison is UNKNOWN")
	}
	if head.total > base.total || head.charged > base.charged || head.cached > base.cached {
		t.Fatalf("head sent %d requests, %d charged and %d answered 304; main sent %d, %d and %d: head may send no more than main",
			head.total, head.charged, head.cached, base.total, base.charged, base.cached)
	}
}

func ghRelayExpectedFloor(attempt ghKeyedAttempt) time.Time {
	first := attempt.First
	if first.IsZero() {
		first = attempt.Sent
	}
	return first.Add(-time.Minute)
}

const ghRelayEventComments = "/repos/acme/widgets/issues/7/comments"

const ghRelayEventCommentTopic = "notifications.github.acme.widgets.issue.7.comment"

const ghRelayMarkerStart = "<!-- legion-key:"

type ghRelayCommentLook struct {
	count  ghRelayLookCount
	code   int
	stdout string
	stderr string
	waits  []ghRelayEventWaitCall
	sent   ghKeyedAttempt
	marked string
	readAt []time.Duration
}

type ghRelayCommentState struct {
	events     func(marked string) []ghRelayScriptedEvent
	visible    time.Duration
	gone       time.Duration
	fails      int
	fail       bool
	realWait   bool
	unfiltered bool
	age        time.Duration
}

const ghRelayNever = time.Duration(-1)

func ghRelayCommentAfterALostAnswer(t *testing.T, events bool, state ghRelayCommentState) ghRelayCommentLook {
	t.Helper()
	env, proxy := ghRelayRig(t)
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayEventComments, Body: `{"body":"Review done."}`})
	proxy.relayReplies("api.github.com", "POST", ghRelayEventComments, ghRelayReply{Close: true}, ghRelayReply{Status: 201, Body: `{"id":43}`})
	args := []string{"api", "--method", "POST", ghRelayEventComments[1:], "-f", "body=Review done."}
	if run := ghRelayRun(t, env, args...); run.code == 0 {
		t.Fatalf("the post whose answer was lost exited 0: stdout %q", run.stdout)
	}
	sent := ghRelayPosts(proxy.relayTake(), "POST", ghRelayEventComments)
	if len(sent) != 1 {
		t.Fatalf("the first run posted %d times, want once", len(sent))
	}
	var first struct {
		Body string `json:"body"`
	}
	if err := json.Unmarshal([]byte(sent[0].body), &first); err != nil || !strings.Contains(first.Body, ghRelayMarkerStart) {
		t.Fatalf("the post's body %q carries no key marker: %v", sent[0].body, err)
	}
	if state.age > 0 {
		ghRelayAgeJournal(t, env, state.age)
	}
	attempt := ghRelayJournalAttempt(t, env)
	script := ghRelayEventScript{Fail: state.fail, Unfiltered: state.unfiltered}
	if state.events != nil {
		script.Events = state.events(first.Body)
	}
	now, waits := ghRelayStepped(t, env, script)
	if state.realWait {
		delete(env, testGhEventsEnv)
	}
	var reads atomic.Int32
	var mu sync.Mutex
	var readAt []time.Duration
	proxy.relayReplies("api.github.com", "GET", ghRelayEventComments+"?*", ghRelayReply{Timed: func() ghRelayReply {
		at := now()
		mu.Lock()
		readAt = append(readAt, at.Sub(attempt.Sent).Round(time.Second))
		mu.Unlock()
		if !at.Before(attempt.Sent.Add(ghKeyedSettle)) && int(reads.Add(1)) <= state.fails {
			return ghRelayReply{Status: 502, Body: `{"message":"Server Error"}`}
		}
		if state.visible == ghRelayNever || at.Before(attempt.Sent.Add(state.visible)) || state.gone > 0 && !at.Before(attempt.Sent.Add(state.gone)) {
			return ghRelayReply{Status: 200, Body: `[]`}
		}
		return ghRelayReply{Status: 200, Body: fmt.Sprintf(`[{"id":42,"body":%q,"created_at":%q}]`, first.Body, attempt.Sent.Add(state.visible).UTC().Format(time.RFC3339))}
	}})
	if events {
		env[ghKeyedEventsVar] = "1"
	}
	rerun := ghRelayRun(t, env, args...)
	seen := proxy.relayTake()
	mu.Lock()
	defer mu.Unlock()
	return ghRelayCommentLook{
		count: ghRelayLookCounts(t, rerun, ghRelayPosts(seen, "GET", ghRelayEventComments), ghRelayPosts(seen, "POST", ghRelayEventComments)),
		code:  rerun.code, stdout: rerun.stdout, stderr: rerun.stderr, waits: waits(), sent: attempt, marked: first.Body, readAt: slices.Clone(readAt),
	}
}

func ghRelayCommentEvent(after time.Duration, id, body string) []ghRelayScriptedEvent {
	return []ghRelayScriptedEvent{{After: after, EventID: id, Topic: ghRelayEventCommentTopic,
		Payload: map[string]string{"kind": "comment", "action": "created", "repo": "acme/widgets", "number": "7", "body": body}}}
}

func TestAnInterruptedCommentWaitsForItsEventAndReadsGitHubNoMoreThanMain(t *testing.T) {
	t.Parallel()
	carrying := func(after time.Duration) func(string) []ghRelayScriptedEvent {
		return func(marked string) []ghRelayScriptedEvent { return ghRelayCommentEvent(after, "carrying", marked) }
	}
	unrelated := func(string) []ghRelayScriptedEvent {
		return ghRelayCommentEvent(30*time.Second, "unrelated", "Another comment on the issue.")
	}
	for _, tc := range []struct {
		name       string
		state      ghRelayCommentState
		head, main ghRelayLookCount
		found      bool
		waits      int
	}{
		{name: "an event at 3 s", state: ghRelayCommentState{events: carrying(3 * time.Second), visible: 3 * time.Second},
			head: ghRelayLookCount{reads: 1}, main: ghRelayLookCount{reads: 1}, found: true, waits: 1},
		{name: "an event at 170 s", state: ghRelayCommentState{events: carrying(170 * time.Second), visible: 170 * time.Second},
			head: ghRelayLookCount{reads: 1}, main: ghRelayLookCount{reads: 32}, found: true, waits: 1},
		{name: "an event at 3 s, with GitHub's list 20 s behind", state: ghRelayCommentState{events: carrying(3 * time.Second), visible: 20 * time.Second},
			head: ghRelayLookCount{reads: 2}, main: ghRelayLookCount{reads: 2}, found: true, waits: 1},
		{name: "an unrelated event", state: ghRelayCommentState{visible: ghRelayNever, events: unrelated},
			head: ghRelayLookCount{reads: 1, posts: 1}, main: ghRelayLookCount{reads: 34, posts: 1}, waits: 1},
		{name: "an unrelated event the wait does not filter", state: ghRelayCommentState{visible: ghRelayNever, events: unrelated, unfiltered: true},
			head: ghRelayLookCount{reads: 1, posts: 1}, main: ghRelayLookCount{reads: 34, posts: 1}, waits: 1},
		{name: "an event after the deadline", state: ghRelayCommentState{events: carrying(185 * time.Second), visible: 185 * time.Second},
			head: ghRelayLookCount{reads: 1, posts: 1}, main: ghRelayLookCount{reads: 34, posts: 1}, waits: 1},
		{name: "no event", state: ghRelayCommentState{visible: ghRelayNever},
			head: ghRelayLookCount{reads: 1, posts: 1}, main: ghRelayLookCount{reads: 34, posts: 1}, waits: 1},
		{name: "no event, and the first two reads fail", state: ghRelayCommentState{visible: 3 * time.Second, fails: 2},
			head: ghRelayLookCount{reads: 3}, main: ghRelayLookCount{reads: 3}, found: true, waits: 1},
		{name: "a re-run 150 s after the send, with every read failing", state: ghRelayCommentState{visible: ghRelayNever, fails: 1000, age: 150 * time.Second},
			head: ghRelayLookCount{reads: 7, posts: 1}, main: ghRelayLookCount{reads: 7, posts: 1}, waits: 1},
		{name: "a re-run 185 s after the send, with every read failing", state: ghRelayCommentState{visible: ghRelayNever, fails: 1000, age: 185 * time.Second},
			head: ghRelayLookCount{reads: 1, posts: 1}, main: ghRelayLookCount{reads: 1, posts: 1}},
		{name: "a wait that fails, with the comment made", state: ghRelayCommentState{fail: true, visible: 3 * time.Second},
			head: ghRelayLookCount{reads: 1}, main: ghRelayLookCount{reads: 1}, found: true, waits: 1},
		{name: "a wait that fails, with no comment made", state: ghRelayCommentState{fail: true, visible: ghRelayNever},
			head: ghRelayLookCount{reads: 34, posts: 1}, main: ghRelayLookCount{reads: 34, posts: 1}, waits: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			head, base := ghRelayCommentAfterALostAnswer(t, true, tc.state), ghRelayCommentAfterALostAnswer(t, false, tc.state)
			ghRelayNoMoreThanMain(t, tc.name, head.count, base.count)
			if head.count.reads != tc.head.reads || head.count.posts != tc.head.posts || base.count.reads != tc.main.reads || base.count.posts != tc.main.posts {
				t.Fatalf("head read %d times and posted %d times, main read %d times and posted %d times; want %d and %d, and %d and %d",
					head.count.reads, head.count.posts, base.count.reads, base.count.posts, tc.head.reads, tc.head.posts, tc.main.reads, tc.main.posts)
			}
			want := `"id":43`
			if tc.found {
				want = `"id":42`
			}
			for side, look := range map[string]ghRelayCommentLook{"head": head, "main": base} {
				if look.code != 0 || !strings.Contains(look.stdout, want) {
					t.Fatalf("%s's re-run = exit %d, stdout %q, stderr %q; want exit 0 and %s", side, look.code, look.stdout, look.stderr, want)
				}
			}
			if len(base.waits) != 0 || len(head.waits) != tc.waits {
				t.Fatalf("head waited for events %d times and main %d times, want %d and none: main's relay reads GitHub alone", len(head.waits), len(base.waits), tc.waits)
			}
			if tc.waits > 0 {
				first := head.waits[0]
				fields := []string{"--match", "kind=comment", "--match", "action=created", "--contains", "body=" + head.marked[strings.Index(head.marked, ghRelayMarkerStart):]}
				if first.Subject != "notifications.github.acme.widgets.*.7.comment" || !slices.Equal(first.Fields, fields) ||
					!first.Since.Equal(ghRelayExpectedFloor(head.sent)) || first.Rest <= 0 || !first.Until.Equal(head.sent.Sent.Add(3*time.Minute)) {
					t.Fatalf("head's first wait = %+v, want the issue's comment subject and fields %q from a minute before the attempt's first send (%s) until 3 minutes after its send",
						first, fields, ghRelayExpectedFloor(head.sent))
				}
			}
			if tc.state.fail != strings.Contains(head.stderr, "could not wait for GitHub's event") {
				t.Fatalf("head's stderr = %q, want the failed wait reported only where the wait failed", head.stderr)
			}
		})
	}
}

func TestAKeyedCommentWhoseEventWaitCannotRunReadsAsMainAndIsNeverPostedTwice(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		state  ghRelayCommentState
		readAt []time.Duration
		report string
	}{
		// The relay runs this legion's own events wait. With no ENVOY_URL the command exits 1 after it has taken
		// the relay's arguments, so a change to the flags it takes shows here as a usage error instead.
		{name: "this legion's events wait with no Envoy named, with the comment listed from 20 s",
			state: ghRelayCommentState{realWait: true, visible: 20 * time.Second}, readAt: []time.Duration{15 * time.Second, 20 * time.Second}, report: ghRelayNoEnvoyReport},
		{name: "this legion's events wait with no Envoy named, with the comment listed from 20 s to 100 s",
			state: ghRelayCommentState{realWait: true, visible: 20 * time.Second, gone: 100 * time.Second}, readAt: []time.Duration{15 * time.Second, 20 * time.Second}, report: ghRelayNoEnvoyReport},
		{name: "a wait that fails, with the comment listed from 20 s",
			state: ghRelayCommentState{fail: true, visible: 20 * time.Second}, readAt: []time.Duration{15 * time.Second, 20 * time.Second}, report: "unknown command"},
		{name: "a wait that fails, with the comment listed from 20 s to 100 s",
			state: ghRelayCommentState{fail: true, visible: 20 * time.Second, gone: 100 * time.Second}, readAt: []time.Duration{15 * time.Second, 20 * time.Second}, report: "unknown command"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			head, base := ghRelayCommentAfterALostAnswer(t, true, tc.state), ghRelayCommentAfterALostAnswer(t, false, tc.state)
			t.Logf("%s: head read at %v and posted %d times; main read at %v and posted %d times", tc.name, head.readAt, head.count.posts, base.readAt, base.count.posts)
			ghRelayNoMoreThanMain(t, tc.name, head.count, base.count)
			for side, look := range map[string]ghRelayCommentLook{"head": head, "main": base} {
				if look.count.posts != 0 || look.code != 0 || !strings.Contains(look.stdout, `"id":42`) {
					t.Fatalf("%s posted %d times and its re-run = exit %d, stdout %q, stderr %q; want no post and the comment GitHub took, #42", side, look.count.posts, look.code, look.stdout, look.stderr)
				}
			}
			if !slices.Equal(head.readAt, tc.readAt) || !slices.Equal(base.readAt, tc.readAt) {
				t.Fatalf("head read at %v and main at %v, want both at %v: without an event the relay reads as the flag-off relay does", head.readAt, base.readAt, tc.readAt)
			}
			if !strings.Contains(head.stderr, "could not wait for GitHub's event") || !strings.Contains(head.stderr, tc.report) {
				t.Fatalf("head's stderr = %q, want the failed wait reported with %q", head.stderr, tc.report)
			}
			if tc.state.realWait && len(head.waits) != 0 {
				t.Fatalf("head's scripted waits = %+v, want none: this case runs the relay's own wait", head.waits)
			}
		})
	}
}

const ghRelayNoEnvoyReport = "legion events wait: exit status 1: legion events wait: ENVOY_URL must name the Envoy listener"

func TestAnInterruptedCommentWhoseReadsFailSlowlyReadsGitHubNoMoreThanMain(t *testing.T) {
	t.Parallel()
	const took = 10 * time.Second
	look := func(t *testing.T, events bool) ghRelayLookCount {
		env, proxy := ghRelayRig(t)
		ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayEventComments, Body: `{"body":"Review done."}`})
		proxy.relayReplies("api.github.com", "POST", ghRelayEventComments, ghRelayReply{Close: true}, ghRelayReply{Status: 201, Body: `{"id":43}`})
		args := []string{"api", "--method", "POST", ghRelayEventComments[1:], "-f", "body=Review done."}
		if run := ghRelayRun(t, env, args...); run.code == 0 {
			t.Fatalf("the post whose answer was lost exited 0: stdout %q", run.stdout)
		}
		if sent := ghRelayPosts(proxy.relayTake(), "POST", ghRelayEventComments); len(sent) != 1 {
			t.Fatalf("the first run posted %d times, want once", len(sent))
		}
		ghRelayStepped(t, env, ghRelayEventScript{})
		cost := env[testSteppedClockFileEnv] + ".cost"
		var reads atomic.Int32
		proxy.relayReplies("api.github.com", "GET", ghRelayEventComments+"?*", ghRelayReply{Timed: func() ghRelayReply {
			spent := time.Duration(reads.Add(1)) * took
			if err := os.WriteFile(cost+".next", []byte(spent.String()), 0o600); err != nil {
				t.Errorf("write the read's cost: %v", err)
			}
			if err := os.Rename(cost+".next", cost); err != nil {
				t.Errorf("write the read's cost: %v", err)
			}
			return ghRelayReply{Status: 502, Body: `{"message":"Server Error"}`}
		}})
		if events {
			env[ghKeyedEventsVar] = "1"
		}
		rerun := ghRelayRun(t, env, args...)
		seen := proxy.relayTake()
		return ghRelayLookCounts(t, rerun, ghRelayPosts(seen, "GET", ghRelayEventComments), ghRelayPosts(seen, "POST", ghRelayEventComments))
	}
	head, base := look(t, true), look(t, false)
	if base.reads < 2 || base.reads >= 34 {
		t.Fatalf("main read %d times with every read answered 502 after %s; want fewer than the 34 reads of a look with instant answers, so the reads took time", base.reads, took)
	}
	ghRelayNoMoreThanMain(t, "no event, every read answered 502 after 10 s", head, base)
	if head.reads > base.reads {
		t.Fatalf("head read %d times, main %d: head may read no more than main", head.reads, base.reads)
	}
}

func TestAnInterruptedDispatchListsItsRunsOnceAfterItsEventOrTheBound(t *testing.T) {
	t.Parallel()
	const runs = "/repos/acme/widgets/actions/workflows/4242/runs"
	type dispatchLook struct {
		count   ghRelayLookCount
		run     ghShimRun
		waits   []ghRelayEventWaitCall
		id      string
		attempt ghKeyedAttempt
	}
	type dispatchCase struct {
		name       string
		titled     bool
		listed     time.Duration
		head, main int
	}
	look := func(t *testing.T, events bool, tc dispatchCase) dispatchLook {
		env, proxy := ghRelayRig(t)
		ghRelayWorkflowAt(proxy, true)
		ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayDispatchPath, Body: `{"ref":"main","inputs":{"script":"child-adoption"},"return_run_details":true}`})
		proxy.relayReplies("api.github.com", "POST", ghRelayDispatchPath, ghRelayReply{Close: true}, ghRelayReply{Status: 200, Body: `{"workflow_run_id":908}`})
		args := []string{"api", "--method", "POST", ghRelayDispatchPath[1:]}
		if run := ghRelayRun(t, env, args...); run.code == 0 {
			t.Fatal("the dispatch whose answer was lost exited 0")
		}
		sent := ghRelayPosts(proxy.relayTake(), "POST", ghRelayDispatchPath)
		if len(sent) != 1 {
			t.Fatalf("the first run dispatched %d times, want once", len(sent))
		}
		id := ghRelayDispatchInputs(t, sent[0])["request_id"]
		attempt := ghRelayJournalAttempt(t, env)
		payload := map[string]string{"kind": "workflow", "action": "requested", "event": "workflow_dispatch", "head_branch": "main", "run_id": "901", "path": ".github/workflows/e2e.yaml"}
		const topic = "notifications.github.acme.widgets.workflow.e2e_yaml.requested"
		script := ghRelayEventScript{Events: []ghRelayScriptedEvent{
			{After: 2 * time.Second, EventID: "unrelated", Topic: topic, Payload: ghRelayMerged(payload, map[string]string{"display_title": "E2E proofs · 0123456789abcdef", "run_id": "900"})},
		}}
		switch {
		case tc.titled:
			script.Events = append(script.Events, ghRelayScriptedEvent{After: tc.listed, EventID: "carrying", Topic: topic, Payload: ghRelayMerged(payload, map[string]string{"display_title": "E2E proofs · " + id})})
		case tc.listed != ghRelayNever:
			script.Events = append(script.Events, ghRelayScriptedEvent{After: tc.listed, EventID: "untitled", Topic: topic, Payload: payload})
		}
		now, waits := ghRelayStepped(t, env, script)
		named := fmt.Sprintf(`{"total_count":1,"workflow_runs":[{"id":901,"display_title":"E2E proofs · %s",`+
			`"url":"https://api.github.com/repos/acme/widgets/actions/runs/901","html_url":"https://github.com/acme/widgets/actions/runs/901"}]}`, id)
		proxy.relayReplies("api.github.com", "GET", runs+"?*", ghRelayReply{Timed: func() ghRelayReply {
			if tc.listed == ghRelayNever || now().Before(attempt.Sent.Add(tc.listed)) {
				return ghRelayReply{Status: 200, Body: `{"total_count":0,"workflow_runs":[]}`}
			}
			return ghRelayReply{Status: 200, Body: named}
		}})
		if events {
			env[ghKeyedEventsVar] = "1"
		}
		rerun := ghRelayRun(t, env, args...)
		seen := proxy.relayTake()
		return dispatchLook{ghRelayLookCounts(t, rerun, ghRelayPosts(seen, "GET", runs), ghRelayPosts(seen, "POST", ghRelayDispatchPath)), rerun, waits(), id, attempt}
	}

	for _, tc := range []dispatchCase{
		{name: "an event at 170 s", titled: true, listed: 170 * time.Second, head: 1, main: 32},
		{name: "an event with no run title, with the run listed at 20 s", listed: 20 * time.Second, head: 1, main: 2},
		{name: "no run", listed: ghRelayNever, head: 1, main: 34},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			head, base := look(t, true, tc), look(t, false, tc)
			ghRelayNoMoreThanMain(t, "dispatch, "+tc.name, head.count, base.count)
			if head.count.reads != tc.head || base.count.reads != tc.main || head.count.posts != 0 || base.count.posts != 0 {
				t.Fatalf("head listed %d times and dispatched %d times, main listed %d times and dispatched %d times; want %d and 0, and %d and 0",
					head.count.reads, head.count.posts, base.count.reads, base.count.posts, tc.head, tc.main)
			}
			for side, got := range map[string]dispatchLook{"head": head, "main": base} {
				switch said := got.run.stdout + got.run.stderr; {
				case tc.listed != ghRelayNever && (got.run.code != 0 || !strings.Contains(got.run.stdout, `"workflow_run_id":901`)):
					t.Fatalf("%s's re-run = exit %d, stdout %q, stderr %q; want run 901", side, got.run.code, got.run.stdout, got.run.stderr)
				case tc.listed == ghRelayNever && (got.run.code == 0 || got.id == "" || !strings.Contains(said, got.id)):
					t.Fatalf("%s's re-run = exit %d, stdout %q, stderr %q; want a failure that names the key %q", side, got.run.code, got.run.stdout, got.run.stderr, got.id)
				}
			}
			fields := []string{"--match", "kind=workflow", "--match", "event=workflow_dispatch", "--match", "head_branch=main", "--contains", "display_title=" + head.id}
			if len(base.waits) != 0 || len(head.waits) != 1 || head.waits[0].Subject != "notifications.github.acme.widgets.workflow.e2e_yaml.requested" ||
				!slices.Equal(head.waits[0].Fields, fields) || !head.waits[0].Since.Equal(ghRelayExpectedFloor(head.attempt)) || !head.waits[0].Until.Equal(head.attempt.Sent.Add(3*time.Minute)) {
				t.Fatalf("head's waits = %+v, main's %+v; want one on the workflow's requested subject with fields %q, and none for main", head.waits, base.waits, fields)
			}
		})
	}
}

func ghRelayMerged(base, over map[string]string) map[string]string {
	merged := make(map[string]string, len(base)+len(over))
	for key, value := range base {
		merged[key] = value
	}
	for key, value := range over {
		merged[key] = value
	}
	return merged
}

func TestAnInterruptedCommentCreateWaitsOnItsOwnersCommentsAndReadsOnce(t *testing.T) {
	t.Parallel()
	const mutation = `mutation CommentCreate($input:AddCommentInput!){addComment(input: $input){commentEdge{node{url}}}}`
	type createLook struct {
		count ghRelayLookCount
		run   ghShimRun
		waits []ghRelayEventWaitCall
	}
	look := func(t *testing.T, events, refused bool) createLook {
		env, proxy := ghRelayRig(t)
		request, err := json.Marshal(map[string]any{"query": mutation, "variables": map[string]any{"input": map[string]any{"body": "Review done.", "subjectId": "PR_kwDOfixture7"}}})
		if err != nil {
			t.Fatal(err)
		}
		ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: "/graphql", Body: string(request)})
		proxy.relayReplies("api.github.com", "POST", "/graphql#CommentCreate", ghRelayReply{Close: true},
			ghRelayReply{Body: `{"data":{"addComment":{"commentEdge":{"node":{"url":"https://github.com/acme/widgets/pull/7#issuecomment-43"}}}}}`})
		args := []string{"api", "graphql", "-f", "query=" + mutation}
		if run := ghRelayRun(t, env, args...); run.code == 0 {
			t.Fatalf("the mutation whose answer was lost exited 0: stdout %q", run.stdout)
		}
		var sent struct {
			Variables struct {
				Input struct {
					Body string `json:"body"`
				} `json:"input"`
			} `json:"variables"`
		}
		for _, posted := range ghRelayPosts(proxy.relayTake(), "POST", "/graphql") {
			if strings.Contains(posted.body, "CommentCreate") {
				if err := json.Unmarshal([]byte(posted.body), &sent); err != nil {
					t.Fatal(err)
				}
			}
		}
		if !strings.Contains(sent.Variables.Input.Body, ghRelayMarkerStart) {
			t.Fatalf("the first run's CommentCreate carried %q, want the key marker", sent.Variables.Input.Body)
		}
		now, waits := ghRelayStepped(t, env, ghRelayEventScript{Fail: refused, Events: []ghRelayScriptedEvent{{After: 170 * time.Second, EventID: "carrying",
			Topic:   "notifications.github.acme.widgets.pr.7.comment",
			Payload: map[string]string{"kind": "comment", "action": "created", "body": sent.Variables.Input.Body}}}})
		attempt := ghRelayJournalAttempt(t, env)
		comments := fmt.Sprintf(`{"data":{"node":{"comments":{"pageInfo":{"hasPreviousPage":false,"startCursor":"Y3Vyc29yOjE="},"nodes":[`+
			`{"url":"https://github.com/acme/widgets/pull/7#issuecomment-42","body":%q,"createdAt":%q}]}}}}`,
			sent.Variables.Input.Body, attempt.Sent.UTC().Format(time.RFC3339))
		proxy.relayReplies("api.github.com", "POST", "/graphql#LegionKeyedComments", ghRelayReply{Timed: func() ghRelayReply {
			if now().Before(attempt.Sent.Add(170 * time.Second)) {
				return ghRelayReply{Body: `{"data":{"node":{"comments":{"pageInfo":{"hasPreviousPage":false,"startCursor":""},"nodes":[]}}}}`}
			}
			return ghRelayReply{Body: comments}
		}})
		if events {
			env[ghKeyedEventsVar] = "1"
		}
		rerun := ghRelayRun(t, env, args...)
		var creates, reads []ghRelayCapturedRequest
		for _, posted := range ghRelayPosts(proxy.relayTake(), "POST", "/graphql") {
			switch {
			case strings.Contains(posted.body, "CommentCreate"):
				creates = append(creates, posted)
			case strings.Contains(posted.body, "LegionKeyedComments"):
				reads = append(reads, posted)
			}
		}
		return createLook{ghRelayLookCounts(t, rerun, reads, creates), rerun, waits()}
	}

	for _, tc := range []struct {
		name        string
		refused     bool
		head, reads int
	}{
		{name: "an event at 170 s", head: 1, reads: 32},
		{name: "a wait the listener refuses, with the comment listed at 170 s", refused: true, head: 32, reads: 32},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			head, base := look(t, true, tc.refused), look(t, false, tc.refused)
			ghRelayNoMoreThanMain(t, "GraphQL addComment, "+tc.name, head.count, base.count)
			if head.count.reads != tc.head || base.count.reads != tc.reads || head.count.posts != 0 || base.count.posts != 0 {
				t.Fatalf("head read the comments %d times and sent CommentCreate %d times, main %d and %d; want %d and 0, and %d and 0",
					head.count.reads, head.count.posts, base.count.reads, base.count.posts, tc.head, tc.reads)
			}
			for side, got := range map[string]createLook{"head": head, "main": base} {
				if got.run.code != 0 || !strings.Contains(got.run.stdout, "issuecomment-42") {
					t.Fatalf("%s's re-run = exit %d, stdout %q, stderr %q; want the comment GitHub took, #42", side, got.run.code, got.run.stdout, got.run.stderr)
				}
			}
			if len(base.waits) != 0 || len(head.waits) != 1 || head.waits[0].Subject != "notifications.github.acme.*.*.*.comment" {
				t.Fatalf("head's waits = %+v, main's %+v; want one, on the comments of the call's owner, and none for main", head.waits, base.waits)
			}
			if tc.refused != strings.Contains(head.run.stderr, "could not wait for GitHub's event") {
				t.Fatalf("head's stderr = %q, want the failed wait reported only where the wait failed", head.run.stderr)
			}
		})
	}
}

func TestTheEventWaitRunsLegionEventsWaitAndReadsItsAnswer(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	args := filepath.Join(dir, "args")
	envelope := `{"event_id":"e1","source":"github","source_event_id":"d1","topic":"notifications.github.acme.widgets.issue.7.comment","dedupe_key":"github.d1","issued_at":1767225600000,"payload_summary":"","payload":"{\"kind\":\"comment\"}","trace_id":""}`
	for _, tc := range []struct {
		name, script string
		found        bool
		err          string
	}{
		{name: "an envelope", script: "printf '%s\\n' '" + envelope + "'", found: true},
		{name: "the deadline", script: "echo deadline; echo 'deadline passed' >&2; exit 3"},
		{name: "a failure", script: "echo 'unknown command \"events\"' >&2; exit 2", err: `unknown command "events"`},
		{name: "an answer that is no envelope", script: "echo deadline", err: "printed no envelope"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			legion := filepath.Join(t.TempDir(), "legion")
			if err := execfile.Write(legion, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" >"+shellWord(args+"-"+tc.name)+"\n"+tc.script+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			since := time.Date(2027, 1, 1, 0, 0, 0, 500, time.UTC)
			fields := []string{"--match", "kind=comment", "--contains", "body=<!-- legion-key: 0123456789abcdef -->"}
			got, found, err := ghEventsWait(context.Background(), legion, "notifications.github.acme.widgets.*.7.comment", since, 90*time.Second+time.Microsecond, fields)
			if found != tc.found || (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) {
				t.Fatalf("the wait = found %t, %v; want found %t and an error holding %q", found, err, tc.found, tc.err)
			}
			if tc.found && (got.EventID != "e1" || got.IssuedAt != 1767225600000 || got.Payload != `{"kind":"comment"}`) {
				t.Fatalf("the wait's envelope = %+v, want the one the command printed", got)
			}
			data, err := os.ReadFile(args + "-" + tc.name)
			if err != nil {
				t.Fatal(err)
			}
			want := "events\nwait\n--subject\nnotifications.github.acme.widgets.*.7.comment\n--since\n2027-01-01T00:00:00.0000005Z\n" +
				"--match\nkind=comment\n--contains\nbody=<!-- legion-key: 0123456789abcdef -->\n--deadline\n1m30.001s\n"
			if string(data) != want {
				t.Fatalf("the command ran with %q, want %q", data, want)
			}
		})
	}
}

func TestAKeyedCommentWaitsOnTheRepositoryItsCallNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path, repository, owner, want string
	}{
		{name: "a REST post", path: "/repos/acme/widgets/issues/7/comments", owner: "acme", want: "notifications.github.acme.widgets.*.7.comment"},
		{name: "an addComment whose call names a repository", repository: "acme/widgets", owner: "acme", want: "notifications.github.acme.widgets.*.*.comment"},
		{name: "an addComment whose call names an owner alone", owner: "acme", want: "notifications.github.acme.*.*.*.comment"},
		{name: "an addComment whose call names neither"},
		{name: "a REST post on another path", path: "/repos/acme/widgets/pulls/7/comments", owner: "acme"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			write := &ghKeyedWrite{attempt: ghKeyedAttempt{ID: "0123456789abcdef"}, path: tc.path}
			subject, fields := write.eventFilter(&ghCallRecord{repository: tc.repository, owner: tc.owner})
			if subject != tc.want || (subject == "") != (fields == nil) {
				t.Fatalf("the wait's subject = %q with fields %q, want %q, with fields only beside a subject", subject, fields, tc.want)
			}
		})
	}
}
