package daemon

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/legion"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	stateReadTestID    = "cce0b6dd-3fc0-465c-bb12-b45202b94b8e"
	stateReadTestPath  = "/api/v2/projects/ACME/legion/state-reads/" + stateReadTestID
	checkInTestPath    = "/api/v2/projects/ACME/legion/check-in"
	checkInFencePath   = "/api/v2/projects/ACME/legion/fence"
	checkInTestStateID = "885615d7-0863-4a93-8be4-648dfe513039"
	checkInTestWait    = 3 * time.Second
)

func stateReadTestClient(server *httptest.Server) *dispatch.HTTPClient {
	return dispatch.New(server.URL, api.DaemonAPIVersion(), dispatch.BearerTransport("test-token", server.Client().Transport))
}

func stateReadTestReporter(server *httptest.Server) dispatchCheckIn {
	return dispatchCheckIn{
		client: stateReadTestClient(server), project: "ACME", log: quietLogger(),
		metadata: func(context.Context) (legion.CheckIn, error) {
			return legion.CheckIn{Build: "v1.2.3", PodUID: "pod", StateContract: 17, StateID: checkInTestStateID, StateRun: "state-run", StateSeq: 41}, nil
		},
		capture: func(context.Context) (api.State, error) {
			return api.State{
				Daemon:              api.DaemonInfo{Project: "ACME", StateSeq: new(int64(42)), StateID: checkInTestStateID, StateRun: "state-run"},
				PendingStatusWrites: []api.PendingStatusWrite{{Issue: "ACME-1"}},
			}, nil
		},
	}
}

func receiveStateReadTest[T any](t *testing.T, what string, ch <-chan T) T {
	t.Helper()
	return testwait.ReceiveWithin(t, checkInTestWait, what, "the local check-in loop ticks every 25 ms", ch)
}

func startStateReadTestLoop(t *testing.T, reporter dispatchCheckIn) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		reporter.run(ctx, 25*time.Millisecond)
	}()
	stop := func() {
		cancel()
		receiveStateReadTest(t, "the check-in loop and upload to stop", done)
	}
	t.Cleanup(stop)
	return stop
}

func TestDispatchStateReadRefusalPrecedesCapture(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		body string
		code int
	}{
		{"stale epoch", `{"code":"STALE_EPOCH","error":"another leader raised the fence"}`, http.StatusConflict},
		{"invalid request ID", `{"requestId":"../other","uploadBy":"2099-01-01T00:00:00Z"}`, http.StatusOK},
		{"missing deadline", `{"requestId":"` + stateReadTestID + `"}`, http.StatusOK},
		{"none", "", http.StatusNoContent},
	} {
		t.Run(row.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPut || r.URL.Path != checkInTestPath {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				w.WriteHeader(row.code)
				if row.body != "" {
					_, _ = io.WriteString(w, row.body)
				}
			}))
			t.Cleanup(server.Close)
			reporter := stateReadTestReporter(server)
			grant, _, err := reporter.checkIn(t.Context())
			require.Nil(t, grant)
			if row.code == http.StatusNoContent {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
	reporter := dispatchCheckIn{capture: func(context.Context) (api.State, error) {
		t.Error("captured after the upload deadline")
		return api.State{}, nil
	}}
	read := dispatchStateReadUpload{requestID: stateReadTestID, uploadBy: time.Now().Add(-time.Second)}
	require.Error(t, reporter.upload(t.Context(), read))
}

func TestDispatchStateReadNegotiatesNumericFence(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, fenceBody, sentEpoch string
		fenceCode, checkInCode     int
	}{
		{"zero", `{"project":"ACME","epoch":0}`, "", http.StatusOK, http.StatusNoContent},
		{"held", `{"project":"ACME","epoch":17}`, "ACME/17", http.StatusOK, http.StatusNoContent},
		{"newer", `{"project":"ACME","epoch":18}`, "ACME/17", http.StatusOK, http.StatusConflict},
		{"old fence route", `{"code":"NO_ROUTE","error":"no route for GET"}`, "", http.StatusNotFound, http.StatusNoContent},
		{"unavailable", `{"code":"UNAVAILABLE"}`, "", http.StatusServiceUnavailable, 0},
		{"project missing", `{"code":"PROJECT_NOT_FOUND"}`, "", http.StatusNotFound, 0},
		{"invalid epoch", `{"project":"ACME","epoch":"0"}`, "", http.StatusOK, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			var writes atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET " + checkInFencePath:
					w.WriteHeader(row.fenceCode)
					_, _ = io.WriteString(w, row.fenceBody)
				case "PUT " + checkInTestPath:
					writes.Add(1)
					if got := r.Header.Get("Legion-Epoch"); got != row.sentEpoch {
						t.Errorf("check-in epoch = %q, want %q", got, row.sentEpoch)
					}
					if row.checkInCode == 0 {
						t.Error("a failed fence lookup permitted a check-in")
						w.WriteHeader(http.StatusNoContent)
						return
					}
					w.WriteHeader(row.checkInCode)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)
			reporter := stateReadTestReporter(server)
			reporter.epoch = 17
			grant, _, err := reporter.checkIn(t.Context())
			require.Nil(t, grant)
			if row.checkInCode == 0 {
				require.Zero(t, writes.Load())
				require.Error(t, err)
				return
			}
			require.EqualValues(t, 1, writes.Load())
			if row.checkInCode == http.StatusNoContent {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestDispatchStateReadRetriesOldReplicaAndUploadsObservedState(t *testing.T) {
	t.Parallel()
	var checkIns, uploads atomic.Int32
	bodies := make(chan []byte, 2)
	uploadBy := time.Now().Add(10 * time.Second).UTC()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			t.Error("state-read request lacked the bearer")
		}
		if r.Method == http.MethodGet && r.URL.Path == checkInFencePath {
			_, _ = io.WriteString(w, `{"project":"ACME","epoch":17}`)
			return
		}
		if r.Header.Get("Legion-Epoch") != "ACME/17" {
			t.Errorf("state-read write received held epoch %q, want ACME/17", r.Header.Get("Legion-Epoch"))
		}
		if r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("state-read %s received content type %q", r.URL.Path, r.Header.Get("Content-Type"))
		}
		switch r.Method + " " + r.URL.Path {
		case "PUT " + checkInTestPath:
			switch checkIns.Add(1) {
			case 1:
				http.Error(w, `{"code":"NO_ROUTE","error":"no route for PUT"}`, http.StatusNotFound)
			case 2:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"requestId": stateReadTestID, "uploadBy": uploadBy, "uploadUrl": "https://elsewhere.invalid/upload",
				})
			default:
				w.WriteHeader(http.StatusNoContent)
			}
		case "PUT " + stateReadTestPath:
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			attempt := uploads.Add(1)
			select {
			case bodies <- body:
			default:
				t.Error("duplicate upload")
			}
			if attempt == 1 {
				http.Error(w, `{"code":"NO_ROUTE","error":"no route for PUT"}`, http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	reporter := stateReadTestReporter(server)
	reporter.epoch = 17
	capture := reporter.capture
	reporter.capture = func(ctx context.Context) (api.State, error) {
		if checkIns.Load() < 2 {
			return api.State{}, fmt.Errorf("captured before a successful check-in grant")
		}
		if deadline, ok := ctx.Deadline(); !ok || !deadline.Equal(uploadBy) {
			return api.State{}, fmt.Errorf("capture deadline %v, want %v", deadline, uploadBy)
		}
		return capture(ctx)
	}
	startStateReadTestLoop(t, reporter)
	first := receiveStateReadTest(t, "the old replica to receive the upload", bodies)
	second := receiveStateReadTest(t, "the current replica to receive the retried upload", bodies)
	require.EqualValues(t, 2, uploads.Load())
	require.Equal(t, first, second)
	var body map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(second, &body))
	require.NotContains(t, body, "pendingStatusWrites")
	require.JSONEq(t, `{}`, string(body["issues"]))
	var info api.DaemonInfo
	require.NoError(t, json.Unmarshal(body["daemon"], &info))
	require.Equal(t, "ACME", info.Project)
	require.Equal(t, checkInTestStateID, info.StateID)
	require.Equal(t, "state-run", info.StateRun)
	require.NotNil(t, info.StateSeq)
	require.EqualValues(t, 42, *info.StateSeq)
}

func TestDispatchStateReadKeepsCheckingInDuringUpload(t *testing.T) {
	t.Parallel()
	checkIns := make(chan int64, 16)
	uploadStarted, uploadCanceled := make(chan struct{}), make(chan struct{})
	cleanupUpload := make(chan struct{})
	var sent, readCalls, uploads atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "PUT " + checkInTestPath:
			var meta legion.CheckIn
			if err := json.NewDecoder(r.Body).Decode(&meta); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			select {
			case checkIns <- meta.StateSeq:
			default:
			}
			switch sent.Add(1) {
			case 1:
				_ = json.NewEncoder(w).Encode(legion.StateReadGrant{RequestID: stateReadTestID, UploadBy: time.Now().Add(10 * time.Second)})
			case 2:
				select {
				case <-uploadStarted:
				case <-r.Context().Done():
					return
				}
				_ = json.NewEncoder(w).Encode(legion.StateReadGrant{RequestID: stateReadTestID, UploadBy: time.Now().Add(10 * time.Second)})
			default:
				w.WriteHeader(http.StatusNoContent)
			}
		case "PUT " + stateReadTestPath:
			if uploads.Add(1) != 1 {
				t.Error("a duplicate grant started another upload")
				w.WriteHeader(http.StatusConflict)
				return
			}
			_, _ = io.Copy(io.Discard, r.Body)
			close(uploadStarted)
			select {
			case <-r.Context().Done():
				close(uploadCanceled)
			case <-cleanupUpload:
			}
		default:
			t.Errorf("unexpected request while an upload is active: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(cleanupUpload) })
	reporter := stateReadTestReporter(server)
	metadata, capture := reporter.metadata, reporter.capture
	var sequence atomic.Int64
	sequence.Store(41)
	reporter.metadata = func(ctx context.Context) (legion.CheckIn, error) {
		meta, err := metadata(ctx)
		meta.StateSeq = sequence.Load()
		return meta, err
	}
	reporter.capture = func(ctx context.Context) (api.State, error) {
		readCalls.Add(1)
		return capture(ctx)
	}
	stop := startStateReadTestLoop(t, reporter)
	receiveStateReadTest(t, "the first upload to start", uploadStarted)
	require.EqualValues(t, 41, receiveStateReadTest(t, "the initial check-in", checkIns))
	sequence.Store(43)
	for range 3 {
		testwait.WithinPolling(t, checkInTestWait, testwait.Poll, "another check-in reporting the current sequence while the upload is held", func() bool {
			select {
			case seq := <-checkIns:
				return seq == 43
			default:
				return false
			}
		})
	}
	require.EqualValues(t, 1, readCalls.Load())
	require.EqualValues(t, 1, uploads.Load())
	select {
	case <-uploadCanceled:
		t.Fatal("a duplicate grant canceled the active upload")
	default:
	}
	stop()
	receiveStateReadTest(t, "cancellation to reach the held upload", uploadCanceled)
}

func TestDispatchStateReadSupersedesActiveCapture(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"coalesces", "expires while queued", "keeps local transfer cap"} {
		t.Run(scenario, func(t *testing.T) {
			const middleID = "6dd9790a-13ec-49bb-92d4-8cace26ed176"
			const latestID = "59f09be7-4164-4b4d-a699-db11a53f32fe"
			const uploadPrefix = "/api/v2/projects/ACME/legion/state-reads/"
			type response struct {
				grant legion.StateReadGrant
				sent  chan int32
			}
			grants := make(chan response, 1)
			uploads := make(chan string, 4)
			var checkIns atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPut && r.URL.Path == checkInTestPath:
					number := checkIns.Add(1)
					select {
					case next := <-grants:
						if err := json.NewEncoder(w).Encode(next.grant); err != nil {
							t.Error(err)
						}
						next.sent <- number
					default:
						w.WriteHeader(http.StatusNoContent)
					}
				case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, uploadPrefix):
					if _, err := io.Copy(io.Discard, r.Body); err != nil {
						t.Error(err)
					}
					select {
					case uploads <- strings.TrimPrefix(r.URL.Path, uploadPrefix):
					default:
						t.Error("unexpected additional upload")
					}
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)
			sendGrant := func(id string, deadline time.Time) {
				t.Helper()
				sent := make(chan int32, 1)
				grants <- response{grant: legion.StateReadGrant{RequestID: id, UploadBy: deadline}, sent: sent}
				number := receiveStateReadTest(t, "the grant's check-in response", sent)
				testwait.WithinPolling(t, checkInTestWait, testwait.Poll, "another check-in after the grant response", func() bool {
					return checkIns.Load() > number
				})
			}

			reporter := stateReadTestReporter(server)
			capture := reporter.capture
			started := make(chan context.Context, 1)
			canceled, release := make(chan struct{}), make(chan struct{})
			deadlines := make(chan time.Time, 4)
			var captures, active atomic.Int32
			reporter.capture = func(ctx context.Context) (api.State, error) {
				if active.Add(1) != 1 {
					t.Error("two state read captures active together")
				}
				defer active.Add(-1)
				if captures.Add(1) == 1 {
					started <- ctx
					<-ctx.Done()
					close(canceled)
					select {
					case <-release:
					case <-t.Context().Done():
					}
				} else {
					deadline, _ := ctx.Deadline()
					select {
					case deadlines <- deadline:
					default:
						t.Error("unexpected additional capture")
					}
				}
				return capture(ctx)
			}
			stop := startStateReadTestLoop(t, reporter)
			originalDeadline := time.Now().Add(30 * time.Second)
			sendGrant(stateReadTestID, originalDeadline)
			obsolete := receiveStateReadTest(t, "the obsolete capture to start", started)
			sendGrant(middleID, time.Now().Add(-time.Second))
			require.NoError(t, obsolete.Err(), "an already expired grant canceled the active capture")
			sendGrant(middleID, originalDeadline)
			receiveStateReadTest(t, "the distinct valid grant to cancel the obsolete capture", canceled)

			sentAt := time.Now()
			latestDeadline := sentAt.Add(10 * time.Second)
			switch scenario {
			case "expires while queued":
				latestDeadline = sentAt.Add(time.Second)
			case "keeps local transfer cap":
				latestDeadline = sentAt.Add(2 * time.Minute)
			}
			sendGrant(latestID, latestDeadline)
			sendGrant(stateReadTestID, originalDeadline)
			sendGrant(middleID, originalDeadline)
			sendGrant(latestID, latestDeadline.Add(time.Minute))
			receivedBy := time.Now()
			require.EqualValues(t, 1, captures.Load(), "replacement capture began before cancellation finished")
			if scenario == "expires while queued" {
				require.True(t, receivedBy.Before(latestDeadline), "replacement must still be valid when queued")
				testwait.WithinPolling(t, checkInTestWait, testwait.Poll, "the queued grant's deadline to pass", func() bool {
					return !time.Now().Before(latestDeadline)
				})
				close(release)
				checkInsAtRelease := checkIns.Load()
				testwait.WithinPolling(t, checkInTestWait, testwait.Poll, "check-ins after the expired grant was released", func() bool {
					return checkIns.Load() >= checkInsAtRelease+3
				})
				stop()
				require.EqualValues(t, 1, captures.Load(), "an expired replacement started a capture")
				require.Empty(t, uploads)
				return
			}
			close(release)
			deadline := receiveStateReadTest(t, "the replacement capture's deadline", deadlines)
			if scenario == "keeps local transfer cap" {
				require.False(t, deadline.Before(sentAt.Add(time.Minute)), "capture deadline %s shortens the local cap", deadline)
				require.False(t, deadline.After(receivedBy.Add(time.Minute)), "capture deadline %s extends the local cap", deadline)
			} else {
				require.True(t, deadline.Equal(latestDeadline), "capture deadline = %s, want %s", deadline, latestDeadline)
			}
			require.Equal(t, latestID, receiveStateReadTest(t, "the replacement HTTPS upload", uploads))
			stop()
			require.EqualValues(t, 2, captures.Load())
			require.Empty(t, uploads)
		})
	}
}

func TestDispatchStateReadKeepsOriginalDeadlineWhenOldReplicaRefusesUpload(t *testing.T) {
	t.Parallel()
	var uploads atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != stateReadTestPath {
			t.Errorf("unexpected upload attempt %s %s", r.Method, r.URL.Path)
		}
		uploads.Add(1)
		http.Error(w, `{"code":"NO_ROUTE","error":"no route for PUT"}`, http.StatusNotFound)
	}))
	t.Cleanup(server.Close)
	deadline := time.Now().Add(time.Second)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	reporter := stateReadTestReporter(server)
	read := dispatchStateReadUpload{requestID: stateReadTestID, uploadBy: deadline}
	require.ErrorIs(t, reporter.upload(ctx, read), context.DeadlineExceeded)
	require.GreaterOrEqual(t, uploads.Load(), int32(2))
	require.WithinDuration(t, deadline, time.Now(), time.Second)
}

func TestDispatchCheckInPodUIDFromKubernetesIdentity(t *testing.T) {
	t.Parallel()
	const uid = "c405004d-985b-4a94-98d7-5a48c72768a3"
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"system:serviceaccount:fixture:daemon","kubernetes.io":{"pod":{"uid":"` + uid + `"}}}`))
	tokenFile := writeSecret(t, "projected-token", "eyJhbGciOiJSUzI1NiJ9."+payload+".c2ln")
	env := []string{cipherclient.IdentityVar + "=" + cipherclient.IdentityKubernetes, cipherclient.MachineTokenFileVar + "=" + tokenFile}
	require.Empty(t, dispatchCheckInPodUID(t.Context(), nil))
	require.Equal(t, uid, dispatchCheckInPodUID(t.Context(), env))
	require.Equal(t, "from-downward-api", dispatchCheckInPodUID(t.Context(), append(env, "POD_UID=from-downward-api")))
}

func TestDaemonDispatchCheckInAtBoot(t *testing.T) {
	// Not parallel: the daemon's broker transport uses http.DefaultTransport.
	var workflowCalls, wrongOrigin atomic.Int32
	const build = "v0.0.0-check-in-fixture"
	const podUID = "c405004d-985b-4a94-98d7-5a48c72768a3"
	_, natsURL := testnats.StartInProcess(t)
	testnats.CreateStream(t, workflowJetStream(t, natsURL), jetstream.StreamConfig{
		Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"},
	})
	cfg := workflowConfigOn(t, natsURL, func(t *testing.T, project string) string {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/check-in"), strings.Contains(r.URL.Path, "/state-reads/"):
				wrongOrigin.Add(1)
				http.NotFound(w, r)
			case servedBootCall(t, w, r, project):
			case r.Method == http.MethodGet && r.URL.Path == "/api/v2/issues":
				workflowCalls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(dispatchtest.Page(r.URL.Query(), []any{}))
			default:
				t.Errorf("unexpected workflow request %s %s", r.Method, r.URL.Path)
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(server.Close)
		return server.URL
	})
	listener := httptest.NewServer(newNoticeListener())
	t.Cleanup(listener.Close)
	cfg.EnvoyURL = listener.URL
	type checkIn struct {
		Build, PodUID, StateID, StateRun string
		StateContract                    int
		StateSeq                         int64
	}
	checkIns := make(chan checkIn, 1)
	reply := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		grant, minted := sharedScratchBroker().presented(r)
		if r.TLS == nil || !minted || grant.Session != dispatch.DaemonSession(cfg.Project) ||
			grant.Scope != "legion-status" || !slices.Equal(grant.Projects, []string{cfg.Project}) ||
			grant.Thumbprint != proofThumbprint(r.Header.Get("DPoP")) {
			t.Errorf("%s %s lacked the daemon's project-scoped broker proof over HTTPS", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/projects/" + cfg.Project + "/legion/fence":
			_ = json.NewEncoder(w).Encode(map[string]any{"project": cfg.Project, "epoch": 0})
		case "PUT /api/v2/projects/" + cfg.Project + "/legion/check-in":
			if epoch := r.Header.Get("Legion-Epoch"); epoch != "" {
				t.Errorf("unfenced check-in sent epoch %q", epoch)
			}
			var observed checkIn
			if err := json.NewDecoder(r.Body).Decode(&observed); err != nil {
				t.Errorf("decode check-in: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			select {
			case checkIns <- observed:
			default:
				t.Error("duplicate boot check-in")
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected check-in origin request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(reply.Close)
	previous := http.DefaultTransport
	http.DefaultTransport = reply.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = previous })
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.release = build
	o.environ = tmuxBootEnviron(cfg.StateDir, "LEGION_DISPATCH_STATE_READ_ORIGIN="+reply.URL+"/", "POD_UID="+podUID)
	startDaemon(t, cfg, o)
	select {
	case observed := <-checkIns:
		require.Equal(t, build, observed.Build)
		require.Equal(t, podUID, observed.PodUID)
		require.Equal(t, api.DaemonAPIVersion(), observed.StateContract)
		require.NotEmpty(t, observed.StateID)
		require.NotEmpty(t, observed.StateRun)
		require.Positive(t, observed.StateSeq)
	case <-time.After(3 * time.Second):
		t.Fatal("the daemon sent no authenticated check-in at boot")
	}
	require.Positive(t, workflowCalls.Load(), "the HTTP workflow server must receive an issue listing")
	require.Zero(t, wrongOrigin.Load())
}

func TestDaemonDispatchStateReadRejectsInvalidOrigin(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		"http://example.test", "https://", "https://:443", "https://example.test/elsewhere",
		"https://example.test/%2f", "https://example.test//", "https://example.test?query=1",
		"https://example.test?", "https://example.test#fragment", "https://example.test#",
		"https://alice:fixture-password@example.test",
	} {
		t.Run(raw, func(t *testing.T) {
			o := overrides{environ: []string{"LEGION_DISPATCH_STATE_READ_ORIGIN=" + raw}}
			err := run(t.Context(), config.Config{DispatchURL: "http://example.test"}, quietLogger(), o)
			require.ErrorContains(t, err, "LEGION_DISPATCH_STATE_READ_ORIGIN")
			require.NotContains(t, err.Error(), "fixture-password")
		})
	}
}
