package api

import (
	"context"
	"encoding/json"
	"errors"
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
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
		cores, limit, usd := 0.5, 4.0, 804.28
		readings = append(readings, podview.Reading{
			SessionID: session.ID, Pod: session.Pod, State: podview.StateRunning,
			CPUCores: &cores, CPULimitCores: &limit, MeasuredAt: at,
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
		answer := decodeBody[page[agentPodRow]](t, response)
		if len(answer.Items) != 1 {
			t.Fatalf("GET %s/agents/pods: items = %+v, want only the session with a binding", prefix, answer.Items)
		}
		row := answer.Items[0]
		if row.SessionID != "pod" || row.Pod != "example-pod-a" || row.State != "running" || *row.CPUCores != 0.5 ||
			*row.CPULimitCores != 4 || *row.SpendUSD != 804.28 || row.MemoryBytes != nil ||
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
					`insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys)
					values ($1, $2, true, array[$2::text])`, visible, sightSeen)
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

func TestAgentReadsKeepUnplacedIdentityIndependentOfPodLabels(t *testing.T) {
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
		seedExec(t, f.rig.database, "record the second session's sole person",
			`insert into agent_sessions (id, person) values ($1, $2)`, byStoredOwner, sightControl)
	})
	check := func(t *testing.T, controlWant []string) {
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
				}{
					{sightControl, controlWant},
					{sightOutsider, []string{byOwnerLabel, byStoredOwner}},
					{foreignOwner, []string{byOwnerLabel, byStoredOwner}},
					{sightRestricted, nil},
				} {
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
	t.Run("full members", func(t *testing.T) {
		check(t, []string{byOwnerLabel, byStoredOwner})
	})
	seedMember(t, f.rig.database, f.rig.deps, sightControl, "restricted", sightHidden)
	t.Run("limited sole person of an incomplete history", func(t *testing.T) {
		check(t, nil)
	})
	storetest.CompleteSessionHistory(t, f.rig.database)
	t.Run("limited sole person", func(t *testing.T) {
		check(t, []string{byStoredOwner})
	})
}

func TestAgentPodsRefusesWithoutLeakingTheUpstreamBody(t *testing.T) {
	t.Parallel()
	const marker = "UPSTREAM_PRIVATE_POD_MARKER"
	upstream := agentPodTestServer(t, `{"status":"error","error":"`+marker+`"}`)
	reader := podview.New(t.Context(), podview.Config{
		Project: "example-project", Locations: []podview.Location{{Cluster: "example-cluster", Namespace: "example-sessions"}},
		MonitoringAPI: upstream.URL,
	}, upstream.Client(), time.Now, nil)
	handler := podsHandler(t, podsListener(t), reader)
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		response := dispatchRequest(t, handler, http.MethodGet, prefix+"/agents/pods?id=pod", nil, "alice")
		code, text := refusalOf(t, response)
		if response.Code != http.StatusServiceUnavailable || code != apicode.PodViewUnavailable.Name() {
			t.Fatalf("%s: got %d %s, want 503 POD_VIEW_UNAVAILABLE", prefix, response.Code, code)
		}
		if strings.Contains(text, marker) {
			t.Errorf("%s: upstream marker reached the refusal: %q", prefix, text)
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
				`insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys)
				values ($1, $2, true, array[$2::text])`, session, sightSeen)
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

type podMetricsRuleControl struct {
	PodReader
	t       *testing.T
	metrics *podview.Reader
	denied  bool
}

func (r *podMetricsRuleControl) Read(ctx context.Context, sessions []podview.Session) ([]podview.Reading, error) {
	if r.denied {
		ctx = store.WithOwnerRules(expectRuleRefusal(r.t, ctx, store.OwnerReadsPodMetrics), "GET /pods without its owner declaration", nil)
	}
	return r.metrics.Read(ctx, sessions)
}

func TestAgentPodsReadsServerMetricsOnlyForVisibleSessions(t *testing.T) {
	const visible = "session-of-SEEN-metrics"
	listener := agentPodTestServer(t, `[{"session_id":"`+visible+`"},{"session_id":"`+sightHiddenSession+`"}]`)
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{envoyURL: listener.URL}), func(f *sightFixture) {
		seedExec(t, f.rig.database, "place the visible metric session",
			`insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys)
				values ($1, 'SEEN', true, '{SEEN}')`, visible)
	})
	bindings := agentPodTestReader(t, []map[string]string{
		agentPodBinding(visible, "example-visible-pod", "outsider"),
		agentPodBinding(sightHiddenSession, "example-hidden-pod", "control"),
	}, nil)
	var hiddenSeries atomic.Int32
	monitor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if strings.Contains(r.PostForm.Get("query"), "example-hidden-pod") {
			hiddenSeries.Add(1)
		}
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
	}))
	testcleanup.Add(t, monitor.Close)
	seedExec(t, f.rig.database, "store visible and hidden metric figures", `
		insert into podview_metric_cache (metric, session_id, asked_at, source, read_at, spend_usd)
		values ('spend', $1, now() - interval '1 day', 'example-project.spend.why', now(), 804.28),
			('spend', $2, now() - interval '1 day', 'example-project.spend.why', now(), 9000)`, visible, sightHiddenSession)
	seedExec(t, f.rig.database, "hold metric refreshes",
		`update podview_metric_refreshes set attempted_at = now(), held_until = now() + interval '1 hour'`)
	reader := &podMetricsRuleControl{PodReader: bindings, t: t}
	f.rig.served.deps.PodView = reader
	read := func(prefix, login, query string) []agentPodRow {
		t.Helper()
		response := dispatchRequest(t, f.rig.handler, http.MethodGet, prefix+"/agents/pods"+query, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("pods as %s = %d %s", login, response.Code, response.Body.String())
		}
		return decodeBody[page[agentPodRow]](t, response).Items
	}
	demand := func(session string) bool {
		t.Helper()
		var fresh bool
		if err := f.rig.database.Pool.QueryRow(t.Context(),
			`select asked_at > now() - interval '1 minute' from podview_metric_cache where session_id = $1`, session).Scan(&fresh); err != nil {
			t.Fatal(err)
		}
		return fresh
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		t.Run(prefix, func(t *testing.T) {
			reader.metrics = podview.New(t.Context(), podview.Config{
				Project: "example-project", Locations: []podview.Location{{Cluster: "example-cluster", Namespace: "example-sessions"}},
				MonitoringAPI: monitor.URL, SpendTable: "example-project.spend.why",
			}, monitor.Client(), time.Now, f.rig.served.deps.Store.Pool)
			seedExec(t, f.rig.database, "age demand", `update podview_metric_cache set asked_at = now() - interval '1 day'`)
			reader.denied = true
			rows := read(prefix, sightOutsider, "?id="+visible)
			if len(rows) != 1 || rows[0].SpendUSD != nil || rows[0].SpendReadAt != nil || demand(visible) {
				t.Fatalf("undeclared owner operation = %+v, want missing figures and no demand", rows)
			}
			reader.denied = false
			rows = read(prefix, sightOutsider, "?id="+visible+"&id="+sightHiddenSession)
			if len(rows) != 1 || rows[0].SessionID != visible || rows[0].SpendUSD == nil ||
				*rows[0].SpendUSD != 804.28 || rows[0].SpendReadAt == nil || !demand(visible) {
				t.Fatalf("visible metrics = %+v, want saved figures and demand", rows)
			}
			if demand(sightHiddenSession) || hiddenSeries.Load() != 0 {
				t.Fatal("hidden session was read or recorded as demand")
			}
			if rows := read(prefix, sightOutsider, "?id=missing-session"); len(rows) != 0 {
				t.Fatalf("missing session returned %+v", rows)
			}
			rows = read(prefix, sightControl, "?id="+sightHiddenSession)
			if len(rows) != 1 || rows[0].SpendUSD == nil || *rows[0].SpendUSD != 9000 ||
				!demand(sightHiddenSession) || hiddenSeries.Load() == 0 {
				t.Fatalf("authorized hidden-session control = %+v, want its figures, series read and demand", rows)
			}
			hiddenSeries.Store(0)
		})
	}
}
