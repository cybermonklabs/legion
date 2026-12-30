package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type fakePodReader struct {
	mu         sync.Mutex
	asked      [][]podview.Session
	bindings   map[string]podview.Binding
	bindingErr error
	err        error
}

func (f *fakePodReader) Bindings(context.Context) (map[string]podview.Binding, error) {
	return f.bindings, f.bindingErr
}

func (f *fakePodReader) Read(_ context.Context, sessions []podview.Session) ([]podview.Reading, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, slices.Clone(sessions))
	if f.err != nil {
		return nil, f.err
	}
	readings := make([]podview.Reading, 0, len(sessions))
	at := time.Date(2026, 12, 22, 17, 0, 0, 0, time.UTC)
	for _, session := range sessions {
		cores, limit, usd, disk := 0.5, 4.0, 804.28, 53687091200.0
		readings = append(readings, podview.Reading{
			SessionID: session.ID, Pod: session.Pod, State: podview.StateRunning,
			CPUCores: &cores, CPULimitCores: &limit, DiskLimit: &disk, MeasuredAt: at,
			LastTurnAt: &at, TurnsReadAt: at, SpendUSD: &usd, SpendReadAt: at,
			LogsURL: "https://console.cloud.google.com/logs/query;query=" + session.Pod,
		})
	}
	return readings, nil
}

// podsListener lists a session in a pod, one in the same pod's name with no label, and one on a box.
func podsListener(t *testing.T) string {
	t.Helper()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[` +
			`{"session_id":"pod","title":"planner","machine_id":"example-listener","host":"example-pod-a","machine_label":"example-devpods","last_seen":200},` +
			`{"session_id":"unlabelled","title":"other","machine_id":"example-listener","host":"example-pod-b","last_seen":150},` +
			`{"session_id":"box","title":"reviewer","machine_id":"example-hub","host":"example-box","last_seen":100}]`))
	}))
	testcleanup.Add(t, listener.Close)
	return listener.URL
}

func podsHandler(t *testing.T, envoyURL string, reader PodReader) http.Handler {
	t.Helper()
	database := storetest.Open(t)
	deps := Deps{
		Store:       database,
		Identity:    headerIdentity(database),
		AgentTokens: sharedAgentTokens(t, "agent-token"),
		Envoy:       envoy.New(envoyURL),
		PodView:     reader,
	}
	mux := http.NewServeMux()
	served := register(mux, t.Context(), deps)
	testcleanup.Add(t, func() { waitBackgroundOf(t, served) })
	return mux
}

func TestAgentPodsAnswersEachNamedSessionWithABinding(t *testing.T) {
	t.Parallel()
	binding := podview.Binding{Pod: "example-pod-a"}
	reader := &fakePodReader{bindings: map[string]podview.Binding{"pod": binding}}
	handler := podsHandler(t, podsListener(t), reader)
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		response := dispatchRequest(t, handler, http.MethodGet, prefix+"/agents/pods?id=pod&id=unlabelled&id=box&id=gone", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s/agents/pods: status %d: %s", prefix, response.Code, response.Body.String())
		}
		if !strings.Contains(response.Body.String(), `"disk_bytes":null`) {
			t.Errorf("GET %s/agents/pods: body = %s, want disk_bytes null where the reader measured no use", prefix, response.Body.String())
		}
		answer := decodeBody[page[agentPodRow]](t, response)
		if len(answer.Items) != 1 {
			t.Fatalf("GET %s/agents/pods: items = %+v, want only the session with a binding", prefix, answer.Items)
		}
		row := answer.Items[0]
		if row.SessionID != "pod" || row.Pod != "example-pod-a" || row.State != "running" || *row.CPUCores != 0.5 ||
			*row.CPULimitCores != 4 || *row.SpendUSD != 804.28 || row.MemoryBytes != nil ||
			row.DiskBytes != nil || row.DiskLimitBytes == nil || *row.DiskLimitBytes != 53687091200 ||
			*row.LastTurnAt != "2026-12-22T17:00:00Z" || *row.LogsURL != "https://console.cloud.google.com/logs/query;query=example-pod-a" {
			t.Fatalf("GET %s/agents/pods: row = %+v", prefix, row)
		}
	}
	reader.mu.Lock()
	defer reader.mu.Unlock()
	for _, asked := range reader.asked {
		if !slices.Equal(asked, []podview.Session{{ID: "pod", Binding: binding}}) {
			t.Fatalf("the reader was asked for %+v, want only the session with a binding", asked)
		}
	}
}

func TestAgentPodsAnswersEmptyWhenTelemetryIsNotConfigured(t *testing.T) {
	t.Parallel()
	handler := podsHandler(t, podsListener(t), nil)
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		response := dispatchRequest(t, handler, http.MethodGet, prefix+"/agents/pods?id=pod", nil, "alice")
		if response.Code != http.StatusOK {
			t.Errorf("GET %s/agents/pods: status %d, want 200 with no pod rows: %s",
				prefix, response.Code, response.Body.String())
			continue
		}
		if items := decodeBody[page[agentPodRow]](t, response).Items; len(items) != 0 {
			t.Errorf("GET %s/agents/pods: items = %+v, want none", prefix, items)
		}
	}
}

func TestAgentPodsRefusesWithoutLocationsOrSeries(t *testing.T) {
	t.Parallel()
	listener := podsListener(t)
	for _, row := range []struct {
		name   string
		reader PodReader
		says   string
	}{
		{"no locations", &fakePodReader{bindingErr: podview.ErrNoLocations}, "DISPATCH_POD_VIEW_LOCATIONS names no cluster/namespace pair"},
		{"series unread", &fakePodReader{
			bindings: map[string]podview.Binding{"pod": {Pod: "example-pod-a"}},
			err:      errors.New("query the pods' series: 403 Forbidden"),
		}, "the pods' series could not be read from Cloud Monitoring"},
	} {
		handler := podsHandler(t, listener, row.reader)
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			response := dispatchRequest(t, handler, http.MethodGet, prefix+"/agents/pods?id=pod", nil, "alice")
			if code, text := refusalOf(t, response); response.Code != http.StatusServiceUnavailable ||
				code != apicode.PodViewUnavailable.Name() || !strings.Contains(text, row.says) {
				t.Errorf("%s: GET %s/agents/pods answered %d %s %q, want 503 POD_VIEW_UNAVAILABLE saying %q",
					row.name, prefix, response.Code, code, text, row.says)
			}
		}
	}
}

// The read names at least one session, as the states read does.
func TestAgentPodsRefusesAQueryNamingNoSession(t *testing.T) {
	t.Parallel()
	handler := podsHandler(t, podsListener(t), &fakePodReader{})
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/agents/pods", nil, "alice")
	if code, _ := refusalOf(t, response); response.Code != http.StatusBadRequest || code != apicode.InvalidQuery.Name() {
		t.Fatalf("GET /api/v2/agents/pods with no id answered %d %s, want 400 INVALID_QUERY", response.Code, code)
	}
}

func TestAgentPodsIgnoresUntrustedRosterHosts(t *testing.T) {
	t.Parallel()
	const visible = "session-of-SEEN-0001"
	const ownPod = "example-pod-seen"
	const hiddenPod = "example-pod-hidden"
	for _, fixture := range []struct {
		name, want string
		bindings   []map[string]string
	}{
		{"hidden session left roster", "", []map[string]string{agentPodBinding(sightHiddenSession, hiddenPod, "control")}},
		{"visible session has its own binding", ownPod, []map[string]string{
			agentPodBinding(sightHiddenSession, hiddenPod, "control"), agentPodBinding(visible, ownPod, "outsider"),
		}},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			listener := agentPodTestServer(t, `[{"session_id":"`+visible+`","host":"`+hiddenPod+`","machine_label":"control-devpods"}]`)
			reader := agentPodTestReader(t, fixture.bindings, nil)
			f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{envoyURL: listener.URL, podView: reader}), func(f *sightFixture) {
				seedExec(t, f.rig.database, "place the visible session in SEEN",
					`insert into session_projects (session_id, project_key) values ($1, $2)`, visible, sightSeen)
			})
			for _, prefix := range []string{"/api/v1", "/api/v2"} {
				response := dispatchRequest(t, f.rig.handler, http.MethodGet, prefix+"/agents/pods?id="+visible, nil, sightOutsider)
				if response.Code != http.StatusOK {
					t.Fatalf("%s: status %d: %s", prefix, response.Code, response.Body.String())
				}
				var pods []string
				for _, row := range decodeBody[page[agentPodRow]](t, response).Items {
					pods = append(pods, row.Pod)
				}
				var want []string
				if fixture.want != "" {
					want = []string{fixture.want}
				}
				if !slices.Equal(pods, want) {
					t.Errorf("%s: returned pods %q, want %q", prefix, pods, want)
				}
			}
		})
	}
}

func TestAgentReadsShowFreshUnprojectedPodSessionsToTheirOwner(t *testing.T) {
	t.Parallel()
	const (
		byOwnerLabel  = "fresh-pod-session"
		foreignOwner  = "control@other.example"
		byStoredOwner = "stored-pod-session"
	)
	listener := agentPodTestServer(t, `[
		{"session_id":"fresh-pod-session","host":"wrong-pod","machine_label":"control-devpods"},
		{"session_id":"stored-pod-session","host":"wrong-pod","machine_label":"control-devpods"}
	]`)
	reader := agentPodTestReader(t, []map[string]string{
		agentPodBinding(byOwnerLabel, "fresh-pod", "control"),
		agentPodBinding(byStoredOwner, "stored-pod", "outsider"),
	}, nil)
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{envoyURL: listener.URL, podView: reader}), func(f *sightFixture) {
		seedMember(t, f.rig.database, f.rig.deps, foreignOwner, "full", "")
		seedExec(t, f.rig.database, "record the second session's owner",
			`insert into session_owners (session_id, login) values ($1, $2)`, byStoredOwner, sightControl)
	})
	check := func(t *testing.T) {
		t.Helper()
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			for _, route := range []string{"/agents", "/agents/states", "/agents/pods"} {
				target := prefix + route
				if route != "/agents" {
					target += "?id=" + byOwnerLabel + "&id=" + byStoredOwner
				}
				for _, viewer := range []struct {
					login string
					want  []string
				}{{sightControl, []string{byOwnerLabel, byStoredOwner}}, {sightOutsider, nil}, {foreignOwner, nil}} {
					response := dispatchRequest(t, f.rig.handler, http.MethodGet, target, nil, viewer.login)
					if response.Code != http.StatusOK {
						t.Fatalf("GET %s as %s: %d %s", target, viewer.login, response.Code, response.Body.String())
					}
					var items []struct {
						SessionID string `json:"session_id"`
					}
					if prefix == "/api/v1" && route == "/agents" {
						if err := json.Unmarshal(response.Body.Bytes(), &items); err != nil {
							t.Fatal(err)
						}
					} else {
						items = decodeBody[page[struct {
							SessionID string `json:"session_id"`
						}]](t, response).Items
					}
					var got []string
					for _, item := range items {
						got = append(got, item.SessionID)
					}
					slices.Sort(got)
					if !slices.Equal(got, viewer.want) {
						t.Errorf("GET %s as %s: sessions %q, want %q", target, viewer.login, got, viewer.want)
					}
				}
			}
		}
	}
	t.Run("backfill complete", check)
	seedExec(t, f.rig.database, "remove the session-project backfill marker", `delete from session_projects_filled`)
	t.Run("backfill unfinished", check)
}

func TestAgentPodsRefusesWithoutLeakingTheUpstreamBody(t *testing.T) {
	t.Parallel()
	canary := plantedCanary()
	upstream := agentPodTestServer(t, `{"status":"error","error":"`+canary+`"}`)
	reader := podview.New(t.Context(), podview.Config{
		Project: "example-project", Locations: []podview.Location{{Cluster: "example-cluster", Namespace: "example-sessions"}},
		MonitoringAPI: upstream.URL,
	}, upstream.Client(), time.Now, nil)
	if _, err := reader.Bindings(t.Context()); err == nil || !strings.Contains(err.Error(), canary) {
		t.Fatal("the binding reader's error does not carry the canary")
	}
	logs := new(logtest.Recorder)
	handler, _, _ := newTestServer(t, testServerOptions{
		envoyURL: podsListener(t), podView: reader, logger: slog.New(logs),
	})
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		before := len(logs.Records())
		path := prefix + "/agents/pods"
		response := dispatchRequest(t, handler, http.MethodGet, path+"?id=pod", nil, "alice")
		code, text := refusalOf(t, response)
		if response.Code != http.StatusServiceUnavailable || code != apicode.PodViewUnavailable.Name() {
			t.Fatalf("%s: got %d %s, want 503 POD_VIEW_UNAVAILABLE", prefix, response.Code, code)
		}
		if text != podSeriesUnavailable || strings.Contains(response.Body.String(), canary) {
			t.Errorf("%s: refusal = %s, want the fixed pod-series message without the canary", prefix, response.Body)
		}
		records := logs.Records()[before:]
		bindingWarnings := 0
		for _, record := range records {
			if record.Message != "dispatch: cannot read the recorded pod bindings" {
				continue
			}
			bindingWarnings++
			fields := refusalRecordFields(record)
			_, code := fields["code"]
			_, status := fields["status"]
			if code || status || fields["operation"] != "GET "+path || fields["error_types"] == "" || fields["site"] == "" {
				t.Errorf("binding warning = %v, want only operation and safe cause fields", fields)
			}
		}
		if bindingWarnings != 1 {
			t.Errorf("binding warnings = %d, want one", bindingWarnings)
		}
		requireOwnConversionLog(t, records, canary, "dispatch: cannot read the pod bindings for the pods' series",
			apicode.PodViewUnavailable.Name(), http.StatusServiceUnavailable, "GET "+path)
	}
}

func TestAgentsBindingFailureLogsNoRefusal(t *testing.T) {
	t.Parallel()
	canary := plantedCanary()
	upstream := agentPodTestServer(t, `{"status":"error","error":"`+canary+`"}`)
	reader := podview.New(t.Context(), podview.Config{
		Project: "example-project", Locations: []podview.Location{{Cluster: "example-cluster", Namespace: "example-sessions"}},
		MonitoringAPI: upstream.URL,
	}, upstream.Client(), time.Now, nil)
	if _, err := reader.Bindings(t.Context()); err == nil || !strings.Contains(err.Error(), canary) {
		t.Fatal("the binding reader's error does not carry the canary")
	}
	logs := new(logtest.Recorder)
	listener := agentPodTestServer(t, `[{"session_id":"fresh-pod-session","host":"fresh-pod","machine_label":"control-devpods"}]`)
	fixture := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{
		envoyURL: listener.URL, podView: reader, logger: slog.New(logs),
	}), nil)
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		path := prefix + "/agents"
		before := len(logs.Records())
		response := dispatchRequest(t, fixture.rig.handler, http.MethodGet, path, nil, sightControl)
		if response.Code != http.StatusOK || strings.Contains(response.Body.String(), canary) {
			t.Fatalf("GET %s = %d %s, want 200", path, response.Code, response.Body)
		}
		var sessions []struct {
			SessionID string `json:"session_id"`
		}
		if prefix == "/api/v1" {
			if err := json.Unmarshal(response.Body.Bytes(), &sessions); err != nil {
				t.Fatal(err)
			}
		} else {
			sessions = decodeBody[page[struct {
				SessionID string `json:"session_id"`
			}]](t, response).Items
		}
		if len(sessions) != 0 {
			t.Errorf("GET %s = %s, want no owned session without its binding", path, response.Body)
		}
		bindingWarnings := 0
		for _, record := range logs.Records()[before:] {
			fields := refusalRecordFields(record)
			if strings.Contains(record.Message+fmt.Sprint(fields), canary) {
				t.Errorf("GET %s logged the binding reader's canary: %v", path, fields)
			}
			if fields["code"] == "POD_VIEW_UNAVAILABLE" {
				t.Errorf("GET %s logged a refusal it did not answer: %v", path, fields)
			}
			if record.Message == "dispatch: request" {
				continue
			}
			if _, named := fields["status"]; named {
				t.Errorf("GET %s logged a status beside its access line: %q %v", path, record.Message, fields)
			}
			if record.Message != "dispatch: cannot read the recorded pod bindings" {
				continue
			}
			bindingWarnings++
			if fields["operation"] != "GET "+path || fields["error_types"] == "" || fields["site"] == "" {
				t.Errorf("binding warning = %v, want the operation and safe cause fields", fields)
			}
		}
		if bindingWarnings != 1 {
			t.Errorf("GET %s logged %d binding warnings, want one", path, bindingWarnings)
		}
	}
}

func TestAgentPodsRefusesWithoutLeakingTheLaterSeriesBody(t *testing.T) {
	t.Parallel()
	const marker = "UPSTREAM_PRIVATE_SERIES_MARKER"
	listener := podsListener(t)
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			var seriesAsked atomic.Bool
			reader := agentPodTestReader(t, []map[string]string{agentPodBinding("pod", "example-pod-a", "alice")},
				func(w http.ResponseWriter, _ *http.Request) {
					seriesAsked.Store(true)
					http.Error(w, marker, http.StatusForbidden)
				})
			handler := podsHandler(t, listener, reader)
			response := dispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/agents/pods?id=pod", nil, "alice")
			if !seriesAsked.Load() {
				t.Fatal("the request did not reach the pod-series query after reading its binding")
			}
			code, text := refusalOf(t, response)
			if response.Code != http.StatusServiceUnavailable || code != apicode.PodViewUnavailable.Name() {
				t.Fatalf("got %d %s, want 503 POD_VIEW_UNAVAILABLE", response.Code, code)
			}
			if strings.Contains(response.Body.String(), marker) ||
				!strings.Contains(text, "the pods' series could not be read from Cloud Monitoring") {
				t.Errorf("got %q, want the public pod-series refusal without the upstream marker", text)
			}
		})
	}
}

func agentPodBinding(id, pod, owner string) map[string]string {
	return map[string]string{
		"job": "pod-owner-metrics", "namespace": "pod-owner-metrics", "project_id": "example-project",
		"cluster": "example-cluster", "exported_namespace": "example-sessions", "pod": pod,
		"recorded_omp_session": id, "label_owner": owner,
	}
}

func agentPodTestServer(t *testing.T, body string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	testcleanup.Add(t, server.Close)
	return server
}

func agentPodTestReader(t *testing.T, bindings []map[string]string, series http.HandlerFunc) *podview.Reader {
	t.Helper()
	now := time.Now()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		items := []map[string]any{}
		query := r.PostForm.Get("query")
		switch {
		case strings.Contains(query, "kube_customresource_sandbox_info"):
			items = append(items, map[string]any{
				"metric": map[string]string{"project_id": "example-project", "cluster": "example-cluster", "namespace": "pod-owner-metrics", "job": "pod-owner-metrics", "podview_exporter_health": "1"},
				"value":  []any{now.Unix(), "1"},
			})
			for _, binding := range bindings {
				items = append(items, map[string]any{"metric": binding, "value": []any{now.Unix(), "1"}})
			}
		case strings.Contains(query, "kube_pod_labels"):
			for _, binding := range bindings {
				labels := map[string]string{
					"job": binding["job"], "namespace": binding["namespace"], "project_id": binding["project_id"],
					"cluster": binding["cluster"], "exported_namespace": binding["exported_namespace"], "pod": binding["pod"],
					"label_agent_session_owner": binding["label_owner"],
				}
				items = append(items, map[string]any{"metric": labels, "value": []any{now.Unix(), "1"}})
			}
		default:
			if series != nil {
				series(w, r)
				return
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "success", "data": map[string]any{"resultType": "vector", "result": items},
		})
	}))
	testcleanup.Add(t, server.Close)
	return podview.New(t.Context(), podview.Config{
		Project: "example-project", Locations: []podview.Location{{Cluster: "example-cluster", Namespace: "example-sessions"}},
		MonitoringAPI: server.URL, PersonDomain: "example.com",
	}, server.Client(), func() time.Time { return now }, nil)
}

// An owner label cannot override the project's restrictions on any of the three surfaces.
func TestAgentReadsHoldAPrivateProjectsSessionToItsViewers(t *testing.T) {
	t.Parallel()
	const (
		seenSession     = "session-of-SEEN-0001"
		impostorSession = "session-of-SEEN-0002"
		hiddenPod       = "example-pod-hidden"
	)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[` +
			`{"session_id":"` + sightHiddenSession + `","title":"hidden","machine_id":"example-listener","host":"` + hiddenPod + `","machine_label":"example-devpods","last_seen":300},` +
			`{"session_id":"` + seenSession + `","title":"seen","machine_id":"example-listener","host":"example-pod-seen","machine_label":"example-devpods","last_seen":200},` +
			`{"session_id":"` + impostorSession + `","title":"impostor","machine_id":"example-listener","host":"` + hiddenPod + `","machine_label":"example-devpods","last_seen":100}]`))
	}))
	testcleanup.Add(t, listener.Close)
	reader := &fakePodReader{bindings: map[string]podview.Binding{
		sightHiddenSession: {Pod: hiddenPod, Owner: sightOutsider},
		seenSession:        {Pod: "example-pod-seen"},
	}}
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{envoyURL: listener.URL, podView: reader}), func(f *sightFixture) {
		for _, session := range []string{seenSession, impostorSession} {
			seedExec(t, f.rig.database, "place "+session+" in SEEN",
				`insert into session_projects (session_id, project_key) values ($1, $2)`, session, sightSeen)
		}
	})
	query := "?id=" + sightHiddenSession + "&id=" + seenSession + "&id=" + impostorSession
	answered := func(t *testing.T, path, login string) []string {
		t.Helper()
		target := path
		if !strings.HasSuffix(path, "/agents") {
			target += query
		}
		response := dispatchRequest(t, f.rig.handler, http.MethodGet, target, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: %d %s", path, login, response.Code, response.Body.String())
		}
		// The v1 full list is an array; every other read here is a page.
		var items []map[string]any
		if err := json.Unmarshal(response.Body.Bytes(), &items); err != nil {
			items = decodeBody[page[map[string]any]](t, response).Items
		}
		var ids []string
		for _, item := range items {
			ids = append(ids, item["session_id"].(string))
		}
		return ids
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		for _, row := range []struct {
			path, login string
			want        []string
		}{
			// The full list, which a client from before the states route reads instead.
			{prefix + "/agents", sightOutsider, []string{seenSession, impostorSession}},
			{prefix + "/agents", sightControl, []string{sightHiddenSession, seenSession, impostorSession}},
			{prefix + "/agents/states", sightOutsider, []string{seenSession, impostorSession}},
			{prefix + "/agents/states", sightControl, []string{sightHiddenSession, seenSession, impostorSession}},
			{prefix + "/agents/pods", sightOutsider, []string{seenSession}},
			{prefix + "/agents/pods", sightControl, []string{sightHiddenSession, seenSession}},
		} {
			got := answered(t, row.path, row.login)
			slices.Sort(got)
			want := slices.Sorted(slices.Values(row.want))
			if !slices.Equal(got, want) {
				t.Errorf("GET %s as %s answered sessions %v, want %v", row.path, row.login, got, want)
			}
		}
	}
	seedExec(t, f.rig.database, "remove the session-project backfill marker", `delete from session_projects_filled`)
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		for _, route := range []string{"/agents", "/agents/states", "/agents/pods"} {
			for _, login := range []string{sightOutsider, sightControl} {
				if got := answered(t, prefix+route, login); len(got) != 0 {
					t.Errorf("GET %s%s as %s without the backfill marker: sessions %v, want none",
						prefix, route, login, got)
				}
			}
		}
	}
	reader.bindingErr = errors.New("Monitoring failed")
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		hidden := dispatchRequest(t, f.rig.handler, http.MethodGet, prefix+"/agents/pods?id="+sightHiddenSession, nil, sightOutsider)
		gone := dispatchRequest(t, f.rig.handler, http.MethodGet, prefix+"/agents/pods?id=not-in-roster", nil, sightOutsider)
		if hidden.Code != http.StatusOK || hidden.Body.String() != gone.Body.String() || hidden.Code != gone.Code {
			t.Errorf("%s: binding failure distinguished the hidden session (%d %s) from the absent one (%d %s)",
				prefix, hidden.Code, hidden.Body, gone.Code, gone.Body)
		}
	}
	// Monitoring is asked for HIDDEN's pod only beside HIDDEN's own session: never for the
	// outsider, who reads only SEEN's own pod.
	reader.mu.Lock()
	defer reader.mu.Unlock()
	for _, asked := range reader.asked {
		if slices.ContainsFunc(asked, func(session podview.Session) bool { return session.Pod == hiddenPod }) &&
			!slices.ContainsFunc(asked, func(session podview.Session) bool { return session.ID == sightHiddenSession }) {
			t.Errorf("the reader was asked for HIDDEN's pod without HIDDEN's session: %+v", asked)
		}
	}
}

func TestAgentPodsRejectsReadOnlyBeforeRecordingDemand(t *testing.T) {
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		t.Run(prefix, func(t *testing.T) {
			world := newDriveRig(t)
			world.rig.served.deps.PodView = agentPodDemandReader(t, world)
			target := prefix + "/agents/pods?id=" + driveSession
			reader := world.brokerSend("a read-only token", world.readOnly)
			writer := world.brokerSend("a writing token", world.writer)
			demand := func() int {
				t.Helper()
				var count int
				if err := world.raw.Pool.QueryRow(t.Context(), `select count(*) from podview_metric_cache where session_id = $1`, driveSession).Scan(&count); err != nil {
					t.Fatal(err)
				}
				return count
			}
			refused := world.rig.serve(reader.request(t, target))
			if code, _ := refusalOf(t, refused); refused.Code != http.StatusForbidden || code != apicode.ReadOnlyToken.Name() {
				t.Errorf("read-only GET answered %d %s; want READ_ONLY_TOKEN", refused.Code, refused.Body.String())
			}
			if got := demand(); got != 0 {
				t.Errorf("read-only GET wrote %d demand records", got)
			}
			authorized := world.rig.serve(writer.request(t, target))
			if authorized.Code != http.StatusOK || demand() != 1 {
				t.Errorf("authorized GET = %d %s; want one demand record", authorized.Code, authorized.Body.String())
			}
		})
	}
}

func agentPodDemandReader(t *testing.T, world *driveWorld) *podview.Reader {
	t.Helper()
	monitor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		items := []map[string]any{}
		if strings.Contains(r.PostForm.Get("query"), "kube_customresource_sandbox_info") {
			items = append(items,
				map[string]any{"metric": map[string]string{"project_id": "example-project", "cluster": "example-cluster", "namespace": "pod-owner-metrics", "job": "pod-owner-metrics", "podview_exporter_health": "1"}, "value": []any{time.Now().Unix(), "1"}},
				map[string]any{"metric": agentPodBinding(driveSession, "example-pod", "reader"), "value": []any{time.Now().Unix(), "1"}},
			)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": "vector", "result": items}})
	}))
	testcleanup.Add(t, monitor.Close)
	return podview.New(t.Context(), podview.Config{
		Project: "example-project", Locations: []podview.Location{{Cluster: "example-cluster", Namespace: "example-sessions"}},
		MonitoringAPI: monitor.URL, BigQueryAPI: monitor.URL, SpendTable: "example-project.spend.why",
	}, monitor.Client(), time.Now, world.rig.database.Pool)
}
