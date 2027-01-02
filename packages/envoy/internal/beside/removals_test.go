package beside

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerservertest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/stretchr/testify/require"
)

const (
	removedIssueBase = "notifications.dispatch.issue.INFRA-1"
	removedIssue     = removedIssueBase + ".>"
	keptIssueBase    = "notifications.dispatch.issue.INFRA-2"
	keptIssue        = keptIssueBase + ".>"
)

type unsubscribeRequests struct {
	mu          sync.Mutex
	steps       []string
	open        []map[string]any
	status      int
	listRefused int
}

func (d *unsubscribeRequests) ask(id string, at time.Time, topics ...string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.open = append(d.open, map[string]any{"event_id": id, "topics": topics, "requested_at": at.UTC().Format(time.RFC3339Nano)})
}

func (d *unsubscribeRequests) step(line string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.steps = append(d.steps, line)
}

func (d *unsubscribeRequests) answer(status int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.status, d.steps = status, nil
}

func (d *unsubscribeRequests) answerLists() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.listRefused = 0
}

func (d *unsubscribeRequests) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	own := "/api/v2/agents/" + hubSession + "/unsubscribe-requests"
	d.mu.Lock()
	defer d.mu.Unlock()
	event, report := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, own+"/"), "/report")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == own && d.listRefused != 0:
		d.steps = append(d.steps, "list refused")
		http.Error(w, http.StatusText(d.listRefused), d.listRefused)
	case r.Method == http.MethodGet && r.URL.Path == own:
		d.steps = append(d.steps, "list")
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		items := []map[string]any{}
		if offset < len(d.open) {
			items = d.open[offset:]
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
	case r.Method == http.MethodPut && report && strings.HasPrefix(r.URL.Path, own+"/"):
		var body struct {
			Actor struct{ Kind, ID string } `json:"actor"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || body.Actor.Kind != "session" || body.Actor.ID != hubSession {
			d.steps = append(d.steps, "a report without the session")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		d.steps = append(d.steps, "report "+event)
		status := cmp.Or(d.status, http.StatusNoContent)
		if status == http.StatusNoContent {
			d.open = slices.DeleteFunc(d.open, func(one map[string]any) bool { return one["event_id"] == event })
		}
		w.WriteHeader(status)
	default:
		http.NotFound(w, r)
	}
}

func (d *unsubscribeRequests) watch(r *http.Request, body []byte) bool {
	if call, ok := strings.CutPrefix(r.URL.Path, "/v1/interests/"); ok {
		var sent struct {
			Topics []string `json:"topics"`
		}
		_ = json.Unmarshal(body, &sent)
		d.step(strings.Join(append([]string{call}, sent.Topics...), " "))
	}
	return false
}

func (d *unsubscribeRequests) await(t *testing.T, step string) []string {
	t.Helper()
	var steps []string
	testwait.Eventually(t, step, func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		steps = slices.Clone(d.steps)
		return slices.Contains(steps, step)
	})
	return steps
}

func startRemovalsPod(t *testing.T, d *unsubscribeRequests, state map[string]any) *pod {
	t.Helper()
	p := newRemovalsPod(t, d, d.watch, state)
	p.startProgram(t)
	return p
}

func newRemovalsPod(t *testing.T, dispatch http.Handler, watch func(*http.Request, []byte) bool, state map[string]any) *pod {
	t.Helper()
	server := listenerservertest.Start(t)
	p := &pod{hub: startHub(t), server: server, listener: front(t, server, watch), dispatch: httptest.NewServer(dispatch)}
	t.Cleanup(p.dispatch.Close)
	p.wire = testnats.StartProxy(t, server.NATSURL())
	p.socket, p.state, p.agentSocket = p.listen(), t.TempDir(), testtmp.Socket(t, "agent")
	raw, err := json.Marshal(state)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(Settings{StateDir: p.state}.askedFile(), raw, 0o600))
	return p
}

func (p *pod) saved(t *testing.T) (asked, string) {
	t.Helper()
	file := Settings{StateDir: p.state}.askedFile()
	own, err := readAsked(file)
	require.NoError(t, err)
	raw, err := os.ReadFile(file)
	require.NoError(t, err)
	return own, string(raw)
}

func firstWith(steps []string, prefix string) string {
	for _, step := range steps {
		if strings.HasPrefix(step, prefix) {
			return step
		}
	}
	return ""
}

func TestOpenUnsubscribeRequestsAreCarriedOutBeforeTheProgramRegisters(t *testing.T) {
	t.Parallel()
	d := &unsubscribeRequests{}
	d.ask("dispatch-7", time.Now(), removedIssueBase, removedIssue)
	startRemovalsPod(t, d, map[string]any{"topics": []string{team, removedIssue}})
	steps := d.await(t, "report dispatch-7")
	require.Equal(t, "list", steps[0], "%q", steps)
	require.Equal(t, "subscribe "+team, firstWith(steps, "subscribe "), "%q", steps)
	left := slices.Index(steps, "unsubscribe "+removedIssueBase+" "+removedIssue)
	require.NotEqual(t, -1, left, "%q", steps)
	require.Less(t, left, slices.Index(steps, "report dispatch-7"), "the report comes after the listener left the topics: %q", steps)
}

func TestAReportThatDispatchDoesNotTakeIsSentAgainAfterARestart(t *testing.T) {
	t.Parallel()
	d := &unsubscribeRequests{status: http.StatusServiceUnavailable}
	d.ask("dispatch-7", time.Now(), removedIssue)
	p := startRemovalsPod(t, d, map[string]any{"topics": []string{team, removedIssue}})
	d.await(t, "report dispatch-7")
	p.killProgram(t)
	_, raw := p.saved(t)
	require.Contains(t, raw, "dispatch-7", "the report is kept for the next start")

	d.answer(http.StatusNoContent)
	p.startProgram(t)
	d.await(t, "report dispatch-7")
	testwait.Eventually(t, "the report to be done", func() bool {
		_, raw := p.saved(t)
		return !strings.Contains(raw, "dispatch-7")
	})
	d.mu.Lock()
	defer d.mu.Unlock()
	require.Empty(t, d.open)
	require.Equal(t, 1, strings.Count(strings.Join(d.steps, "\n"), "report dispatch-7"), "%q", d.steps)
}

func TestAnUnsubscribeRequestLeavesTopicsThatAreNeitherDispatchsNorAPullRequests(t *testing.T) {
	t.Parallel()
	d := &unsubscribeRequests{}
	d.ask("dispatch-7", time.Now(), team, removedIssue)
	p := startRemovalsPod(t, d, map[string]any{"topics": []string{team, removedIssue}})
	steps := d.await(t, "report dispatch-7")
	for _, step := range steps {
		require.False(t, strings.HasPrefix(step, "unsubscribe ") && strings.Contains(step, team), "%q", steps)
	}
	own, _ := p.saved(t)
	require.Equal(t, []string{team}, own.Topics)
	testwait.Eventually(t, "the log to name the topic that stays", func() bool {
		for line := range strings.SplitSeq(p.program.Output.String(), "\n") {
			if strings.Contains(line, "neither Dispatch's nor a pull request's") && strings.Contains(line, team) && strings.Contains(line, "dispatch-7") {
				return true
			}
		}
		return false
	})
}

func TestAnUnsubscribeRequestOfAPullRequestKeepsAPartThatTheSessionFollows(t *testing.T) {
	t.Parallel()
	d := &unsubscribeRequests{}
	d.ask("dispatch-7", time.Now(), pullTopic)
	p := startRemovalsPod(t, d, map[string]any{"topics": []string{team, pullTopic, checksTopic}})
	steps := d.await(t, "report dispatch-7")
	require.Equal(t, "subscribe "+team+" "+checksTopic, firstWith(steps, "subscribe "), "%q", steps)
	require.Equal(t, "unsubscribe "+pullTopic, firstWith(steps, "unsubscribe "), "%q", steps)
	own, _ := p.saved(t)
	require.Equal(t, []string{team, checksTopic}, own.Topics)
}

func TestAnUnsubscribeRequestOfAPullRequestKeepsItsWideFollow(t *testing.T) {
	t.Parallel()
	d := &unsubscribeRequests{}
	d.ask("dispatch-7", time.Now(), pullTopic)
	p := startRemovalsPod(t, d, map[string]any{"topics": []string{team, pullTopic, pullTopic + ".>"}})
	steps := d.await(t, "report dispatch-7")
	require.Equal(t, "subscribe "+team+" "+pullTopic+".>", firstWith(steps, "subscribe "), "%q", steps)
	require.Equal(t, "unsubscribe "+pullTopic, firstWith(steps, "unsubscribe "), "%q", steps)
	own, _ := p.saved(t)
	require.Equal(t, []string{team, pullTopic + ".>"}, own.Topics)
}

func TestAStartReadThatDispatchDoesNotAnswerIsAskedAgainAndCarriedOut(t *testing.T) {
	t.Parallel()
	for _, refused := range []int{http.StatusServiceUnavailable, http.StatusNotFound} {
		t.Run(strconv.Itoa(refused), func(t *testing.T) {
			t.Parallel()
			d := &unsubscribeRequests{listRefused: refused}
			d.ask("dispatch-7", time.Now(), removedIssueBase, removedIssue)
			p := startRemovalsPod(t, d, map[string]any{"topics": []string{team, removedIssue}})
			d.await(t, "subscribe "+team+" "+removedIssueBase+" "+removedIssue)
			d.answerLists()
			steps := d.await(t, "report dispatch-7")
			require.Contains(t, steps, "unsubscribe "+removedIssueBase+" "+removedIssue, "%q", steps)
			registered := p.registered(t).Topics
			require.Contains(t, registered, team)
			require.NotContains(t, registered, removedIssueBase)
			require.NotContains(t, registered, removedIssue)
			own, _ := p.saved(t)
			require.Equal(t, []string{team}, own.Topics)
		})
	}
}

func TestASlowStartReadLetsRegistrationProceedAndRetriesTheRemoval(t *testing.T) {
	t.Parallel()
	d := &unsubscribeRequests{}
	d.ask("dispatch-7", time.Now(), removedIssueBase, removedIssue)
	started := make(chan struct{})
	retry := make(chan struct{})
	var firstList sync.Once
	dispatch := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			first := false
			firstList.Do(func() { first = true })
			if first {
				close(started)
				<-r.Context().Done()
				return
			}
			select {
			case <-retry:
			case <-r.Context().Done():
				return
			}
		}
		d.ServeHTTP(w, r)
	})
	p := newRemovalsPod(t, dispatch, d.watch, map[string]any{
		"topics": []string{team, removedIssue},
		"since":  map[string]int64{removedIssue: time.Now().Add(-time.Minute).UnixMilli()},
	})
	p.startProgram(t)
	testwait.Receive(t, "the first Dispatch list request", started)
	firstRegistration := "subscribe " + team + " " + removedIssueBase + " " + removedIssue
	require.Eventually(t, func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return slices.Contains(d.steps, firstRegistration)
	}, 6*time.Second, 10*time.Millisecond, "the first registration should proceed while Dispatch is slow")
	close(retry)
	steps := d.await(t, "report dispatch-7")
	require.Equal(t, firstRegistration, firstWith(steps, "subscribe "))
	require.Contains(t, steps, "unsubscribe "+removedIssueBase+" "+removedIssue)
	own, _ := p.saved(t)
	require.Equal(t, []string{team}, own.Topics)
}

func TestAnOldUnsubscribeRequestKeepsALegacyRefollow(t *testing.T) {
	t.Parallel()
	modified := time.Now().Add(-time.Minute).Truncate(time.Second)
	requested := modified.Add(-5 * time.Second)
	for _, name := range []string{"missing since", "partial since"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := &unsubscribeRequests{}
			d.ask("dispatch-7", requested, keptIssue)
			d.ask("dispatch-8", modified.Add(5*time.Second), removedIssue)
			state := map[string]any{"topics": []string{team, keptIssue, removedIssue}}
			since := modified.UnixMilli()
			if name == "partial since" {
				since = modified.Add(-time.Hour).UnixMilli()
				state["since"] = map[string]int64{team: since}
			}
			p := newRemovalsPod(t, d, d.watch, state)
			file := Settings{StateDir: p.state}.askedFile()
			require.NoError(t, os.Chtimes(file, modified, modified))
			p.startProgram(t)
			d.await(t, "report dispatch-7")
			d.await(t, "report dispatch-8")
			require.ElementsMatch(t, []string{"notifications.agent." + hubSession, team, keptIssueBase, keptIssue}, p.registered(t).Topics)
			raw, err := os.ReadFile(file)
			require.NoError(t, err)
			var own asked
			require.NoError(t, json.Unmarshal(raw, &own))
			require.Equal(t, map[string]int64{team: since, keptIssue: modified.UnixMilli()}, own.Since)
		})
	}
}

func TestAnUnsubscribeRequestInTheMailStaysOpenUntilItIsSaved(t *testing.T) {
	t.Parallel()
	l, _ := startLink(t, t.TempDir(), func(string, map[string]any) (int, any) { return http.StatusOK, registeredAnswer() })
	require.NoError(t, l.change(func(a *asked) { a.Topics = []string{team, removedIssue} }))
	blocked := l.askedFile() + ".new"
	require.NoError(t, os.Mkdir(blocked, 0o700))
	i := startMail(t)
	i.cfg.RemovalAsked = l.removalAsked
	payload, err := json.Marshal(map[string]any{
		"id": 9, "type": "subscription.remove_requested", "issue_key": "INFRA-1", "actor": map[string]any{"kind": "user", "id": "ana@example.com"},
		"payload": map[string]any{"session_id": ownSession, "topics": []string{removedIssue}},
	})
	require.NoError(t, err)
	i.Receive(frame(t, 1, listenerwire.Envelope{EventID: "dispatch-9", Source: "dispatch", Topic: "notifications.agent." + ownSession, Payload: string(payload)}))
	i.waitPut("dispatch-9")
	i.isSaved("dispatch-9")
	i.holding()
	i.read(func() {
		require.NotContains(t, i.replies, "reply-1 done", "the frame is confirmed before the request is on the disk")
	})
	require.Equal(t, []string{team, removedIssue}, l.wants().Topics)

	require.NoError(t, os.Remove(blocked))
	i.holding()
	i.done(1)
	require.Equal(t, []string{team}, l.wants().Topics)
	require.Equal(t, []string{removedIssue}, l.wants().Leaving)
}

func TestAQueuedUnsubscribeRequestRetriesItsWriteBeforeTheCardIsSaved(t *testing.T) {
	t.Parallel()
	l, _ := startLink(t, t.TempDir(), func(string, map[string]any) (int, any) { return http.StatusOK, registeredAnswer() })
	require.NoError(t, l.change(func(a *asked) { a.Topics = []string{team, removedIssue} }))
	blocked := l.askedFile() + ".new"
	require.NoError(t, os.Mkdir(blocked, 0o700))
	i := startMail(t)
	i.cfg.RemovalAsked = l.removalAsked
	payload := fmt.Sprintf(`{"type":"subscription.remove_requested","issue_key":"INFRA-1","payload":{"session_id":%q,"topics":[%q]}}`, ownSession, removedIssue)
	i.Receive(frame(t, 1, listenerwire.Envelope{EventID: "queued-request", Source: "dispatch", Topic: "notifications.agent." + ownSession, Payload: payload}))
	i.waitPut("queued-request")
	require.Equal(t, []string{team, removedIssue}, l.wants().Topics)

	require.NoError(t, os.Remove(blocked))
	i.holding()
	require.Equal(t, []string{team}, l.wants().Topics)
	i.read(func() { require.NotContains(t, i.replies, "reply-1 done") })
	i.isSaved("queued-request")
	i.done(1)
}

func TestDispatchCanRemoveABaseDerivedFromAPartFollow(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var sent []string
	answer := func(path string, body map[string]any) (int, any) {
		if path == "/v1/interests/subscribe" {
			sent = nil
			for _, topic := range body["topics"].([]any) {
				sent = append(sent, topic.(string))
			}
		}
		return http.StatusOK, registeredAnswer(sent...)
	}
	l, _ := startLink(t, dir, answer)
	require.NoError(t, l.change(func(a *asked) { a.Topics = []string{checksTopic} }))
	require.NoError(t, l.register(t.Context()))
	require.ElementsMatch(t, []string{pullTopic, checksTopic}, sent)

	require.NoError(t, l.removalAsked(removalRequest{Topics: []string{pullTopic}}))
	restarted, _ := startLink(t, dir, answer)
	require.NoError(t, restarted.register(t.Context()))
	require.Equal(t, []string{checksTopic}, sent)
	_, err := restarted.subscribe(t.Context(), []string{pullTopic})
	require.NoError(t, err)
	require.ElementsMatch(t, []string{pullTopic, checksTopic}, sent)
}

func TestARefollowOfChecksClearsABaseOptOut(t *testing.T) {
	t.Parallel()
	l, _ := startLink(t, t.TempDir(), func(path string, body map[string]any) (int, any) {
		if path == "/v1/interests/subscribe" {
			var topics []string
			for _, topic := range body["topics"].([]any) {
				topics = append(topics, topic.(string))
			}
			return http.StatusOK, registeredAnswer(topics...)
		}
		return http.StatusOK, listenerwire.UnsubscribeResponse{}
	})
	require.NoError(t, l.change(func(a *asked) { a.Topics = []string{checksTopic} }))
	require.NoError(t, l.removalAsked(removalRequest{Topics: []string{pullTopic, checksTopic}}))
	require.NotContains(t, l.wants().topicForms(), pullTopic)
	_, err := l.subscribe(t.Context(), []string{checksTopic})
	require.NoError(t, err)
	require.ElementsMatch(t, []string{pullTopic, checksTopic}, l.wants().topicForms())
}

func TestOnlyDispatchsCodeForAnUnknownRequestEndsAReport(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	coded, reports := false, 0
	l, _ := startLink(t, t.TempDir(), func(path string, _ map[string]any) (int, any) {
		mu.Lock()
		defer mu.Unlock()
		if !strings.HasSuffix(path, "/dispatch-9/report") {
			return http.StatusOK, registeredAnswer()
		}
		reports++
		if coded {
			return http.StatusNotFound, map[string]string{"code": "UNSUBSCRIBE_REQUEST_NOT_FOUND", "error": "m"}
		}
		return http.StatusNotFound, nil
	})
	l.DispatchURL = l.ListenerURL
	left := []removal{{EventID: "dispatch-9", Left: true}}
	require.NoError(t, l.change(func(a *asked) { a.Removals = left }))
	require.Error(t, l.report(t.Context()), "a 404 that names no code of Dispatch is no answer of Dispatch")
	require.Equal(t, left, l.wants().Removals)

	mu.Lock()
	coded = true
	mu.Unlock()
	require.NoError(t, l.report(t.Context()))
	require.Empty(t, l.wants().Removals)
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, 2, reports)
}

func TestAnUnsubscribeRequestKeepsAFollowMadeAfterIt(t *testing.T) {
	t.Parallel()
	now := time.Now()
	d := &unsubscribeRequests{}
	d.ask("dispatch-7", now.Add(-time.Hour), removedIssue, keptIssue)
	p := startRemovalsPod(t, d, map[string]any{
		"topics": []string{team, removedIssue, keptIssue},
		"since":  map[string]int64{removedIssue: now.Add(-2 * time.Hour).UnixMilli(), keptIssue: now.UnixMilli()},
	})
	steps := d.await(t, "report dispatch-7")
	require.Equal(t, "subscribe "+team+" "+keptIssueBase+" "+keptIssue, firstWith(steps, "subscribe "), "%q", steps)
	require.Equal(t, "unsubscribe "+removedIssueBase+" "+removedIssue, firstWith(steps, "unsubscribe "), "%q", steps)
	own, _ := p.saved(t)
	require.Equal(t, []string{team, keptIssue}, own.Topics)
}

func TestAnUnsubscribeRequestInTheMailIsReportedOnceTheListenerLeftItsTopics(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var steps []string
	leaves := false
	l, _ := startLink(t, t.TempDir(), func(path string, body map[string]any) (int, any) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case path == "/v1/interests/unsubscribe" && !leaves:
			steps = append(steps, "unsubscribe refused")
			return http.StatusServiceUnavailable, listenerwire.APIError{Error: "away"}
		case path == "/v1/interests/unsubscribe":
			steps = append(steps, fmt.Sprint("unsubscribe ", body["topics"]))
			return http.StatusOK, listenerwire.UnsubscribeResponse{}
		case strings.HasSuffix(path, "/report"):
			steps = append(steps, "report "+path)
			return http.StatusNoContent, nil
		}
		return http.StatusOK, registeredAnswer()
	})
	l.DispatchURL = l.ListenerURL
	requested := time.Now()
	require.NoError(t, l.change(func(a *asked) {
		a.Topics = []string{team, removedIssue, keptIssue}
		a.Since = map[string]int64{removedIssue: requested.Add(-time.Hour).UnixMilli(), keptIssue: requested.Add(time.Hour).UnixMilli()}
	}))
	i := startMail(t)
	i.cfg.RemovalAsked = l.removalAsked
	payload, err := json.Marshal(map[string]any{
		"id": 9, "type": "subscription.remove_requested", "issue_key": "INFRA-1", "created_at": requested.UTC().Format(time.RFC3339Nano),
		"actor":   map[string]any{"kind": "user", "id": "ana@example.com"},
		"payload": map[string]any{"session_id": ownSession, "topics": []string{removedIssue, keptIssue, team}},
	})
	require.NoError(t, err)
	i.Receive(frame(t, 1, listenerwire.Envelope{EventID: "dispatch-9", Source: "dispatch", Topic: "notifications.agent." + ownSession, Payload: string(payload)}))
	require.Equal(t, []string{team, keptIssue}, l.wants().Topics)
	require.Error(t, l.register(t.Context()))
	require.NoError(t, l.report(t.Context()))
	mu.Lock()
	require.Equal(t, []string{"unsubscribe refused"}, steps, "nothing is reported before the listener leaves the topics")
	steps, leaves = nil, true
	mu.Unlock()

	require.NoError(t, l.register(t.Context()))
	require.NoError(t, l.report(t.Context()))
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, []string{
		"unsubscribe [" + removedIssueBase + " " + removedIssue + "]",
		"report /api/v2/agents/" + ownSession + "/unsubscribe-requests/dispatch-9/report",
	}, steps)
	require.Empty(t, l.wants().Removals)
	require.Empty(t, l.wants().Leaving)
}

func TestOnlyTheTopicsOfDispatchAndOfPullRequestsCanBeRemoved(t *testing.T) {
	t.Parallel()
	for topic, want := range map[string]bool{
		removedIssue:             true,
		removedIssueBase:         true,
		"dispatch.issue.INFRA-1": true,
		"notifications.dispatch.document.INFRA.notes": true,
		"notifications.dispatch.project.INFRA":        true,
		pullTopic:                                     true,
		checksTopic:                                   true,
		"github.o.r.pr_workflow.5.ci_yaml.completed":  true,
		"notifications.github.o.r.stream.5.>":         true,
		team:                                          false,
		"notifications.dispatch.issue.*":              false,
		"notifications.dispatch.issue.>":              false,
		"notifications.dispatch.record.INFRA-1":       false,
		"notifications.github.o.r.>":                  false,
		"notifications.github.*.r.pr.5":               false,
		"notifications.github.o.r.issue.5":            false,
		"notifications.agent." + ownSession:           false,
		"":                                            false,
	} {
		require.Equal(t, want, removable(topic), topic)
	}
}

func TestDispatchBaseOptOutMatchesTheExactTopic(t *testing.T) {
	t.Parallel()
	wildcard := pullTopic + ".>"
	for _, removed := range []string{pullTopic, wildcard} {
		t.Run(removed, func(t *testing.T) {
			dir := t.TempDir()
			answer := func(string, map[string]any) (int, any) { return http.StatusOK, registeredAnswer() }
			l, _ := startLink(t, dir, answer)
			require.NoError(t, l.change(func(a *asked) { a.Topics = []string{wildcard, checksTopic} }))
			require.NoError(t, l.removalAsked(removalRequest{Topics: []string{removed}}))
			restarted, _ := startLink(t, dir, answer)
			asked := restarted.wants()
			require.Equal(t, removed == pullTopic, asked.baseOptedOut(pullTopic))
			require.False(t, asked.baseOptedOut(wildcard))
			require.Contains(t, asked.topicForms(), checksTopic)
			if removed == pullTopic {
				require.Contains(t, asked.topicForms(), wildcard)
			} else {
				require.Contains(t, asked.topicForms(), pullTopic)
			}
		})
	}
}
