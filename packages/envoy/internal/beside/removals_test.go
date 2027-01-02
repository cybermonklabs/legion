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
	mu     sync.Mutex
	steps  []string
	open   []map[string]any
	status int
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

func (d *unsubscribeRequests) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	own := "/api/v2/agents/" + hubSession + "/unsubscribe-requests"
	d.mu.Lock()
	defer d.mu.Unlock()
	event, report := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, own+"/"), "/report")
	switch {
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
	server := listenerservertest.Start(t)
	p := &pod{hub: startHub(t), server: server, listener: front(t, server, d.watch), dispatch: httptest.NewServer(d)}
	t.Cleanup(p.dispatch.Close)
	p.wire = testnats.StartProxy(t, server.NATSURL())
	p.socket, p.state, p.agentSocket = p.listen(), t.TempDir(), testtmp.Socket(t, "agent")
	raw, err := json.Marshal(state)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(Settings{StateDir: p.state}.askedFile(), raw, 0o600))
	p.startProgram(t)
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
	require.Equal(t, "subscribe "+team+" "+pullTopic+" "+checksTopic, firstWith(steps, "subscribe "), "%q", steps)
	require.Empty(t, firstWith(steps, "unsubscribe "), "%q", steps)
	own, _ := p.saved(t)
	require.Equal(t, []string{team, checksTopic}, own.Topics)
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
