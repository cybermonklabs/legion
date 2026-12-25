package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/app/legiontest"
	legionclaim "github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const pauseOperatorToken = "operator-bearer-for-pause-tests"

type pauseCommandClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *pauseCommandClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *pauseCommandClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

type pauseState struct {
	store *store.Store
	now   func() time.Time
}

func (s pauseState) State(ctx context.Context, tx pgx.Tx) (api.State, []supervise.Claim, error) {
	state := api.State{
		Daemon:    api.DaemonInfo{Project: "LEGION", SchemaVersion: 1, Boots: 1},
		Admission: api.Admission{Cap: 2, Active: []string{}, Waiting: []string{}},
	}
	var err error
	if state.Paused, state.LastPause, err = api.PauseStateTx(ctx, tx, "LEGION", s.now()); err != nil {
		return api.State{}, nil, err
	}
	claims, err := testpg.ClaimSnapshotTx(ctx, s.store, tx, "legion")
	return state, claims, err
}

func (s pauseState) Record(ctx context.Context, tx pgx.Tx, _ string, _ *runtime.CallerPod) (api.State, []supervise.Claim, error) {
	return s.State(ctx, tx)
}

func (pauseState) ObservedState(context.Context, pgx.Tx) (api.State, []supervise.Claim, error) {
	return api.State{}, nil, nil
}

func (s pauseState) Claim(ctx context.Context, tx pgx.Tx, token legionclaim.Token) (supervise.Claim, bool, error) {
	return s.store.ClaimOfProjectTx(ctx, tx, "legion", token)
}

type pauseCommandDaemon struct {
	t         *testing.T
	store     *store.Store
	svc       *pause.Service
	clock     *pauseCommandClock
	port      int
	tokenFile string
}

func newPauseCommandDaemon(t *testing.T) *pauseCommandDaemon {
	t.Helper()
	st := testpg.CloneStore(t, "legion_cmd_pause")
	clock := &pauseCommandClock{at: time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc, err := pause.New(pause.Options{Store: st, Records: record.NewStore(), Project: "LEGION", Log: quiet, Now: clock.now})
	if err != nil {
		t.Fatalf("build the pause service: %v", err)
	}
	server := httptest.NewServer(api.NewServer("127.0.0.1", 0, api.Options{
		State: pauseState{store: st, now: clock.now}, StateTransactions: st.Pool(),
		Project: "legion", DispatchProject: "LEGION", OperatorToken: pauseOperatorToken, Pause: svc, Log: quiet,
		ProjectRelease: storeRelease{store: st, now: clock.now},
	}).Handler)
	t.Cleanup(server.Close)
	return &pauseCommandDaemon{t: t, store: st, svc: svc, clock: clock, port: server.Listener.Addr().(*net.TCPAddr).Port,
		tokenFile: writeFile(t, "operator-token", pauseOperatorToken+"\n")}
}

func (d *pauseCommandDaemon) legion(args ...string) (int, string, string) {
	d.t.Helper()
	var out, errb bytes.Buffer
	code := run(context.Background(), append(append([]string{"legion"}, args...), "--port", strconv.Itoa(d.port)), &out, &errb)
	for name, stream := range map[string]string{"stdout": out.String(), "stderr": errb.String()} {
		if strings.Contains(stream, pauseOperatorToken) {
			d.t.Fatalf("legion %v printed the operator token on %s: %q", args, name, stream)
		}
	}
	return code, out.String(), errb.String()
}

func (d *pauseCommandDaemon) succeed(args ...string) string {
	d.t.Helper()
	code, out, errb := d.legion(args...)
	if code != 0 || errb != "" {
		d.t.Fatalf("legion %v = %d, stderr %q; want 0 and no stderr", args, code, errb)
	}
	return out
}

func (d *pauseCommandDaemon) pauses() int {
	d.t.Helper()
	var n int
	if err := d.store.Pool().QueryRow(context.Background(), `select count(*) from project_pauses`).Scan(&n); err != nil {
		d.t.Fatalf("count the pauses: %v", err)
	}
	return n
}

type storeRelease struct {
	store *store.Store
	now   func() time.Time
}

func (r storeRelease) Start(ctx context.Context, bound time.Duration, _ bool) (api.ProjectReleaseResponse, bool, error) {
	release, _, err := r.store.StartProjectRelease(ctx, "LEGION", r.now, bound)
	if err != nil {
		return api.ProjectReleaseResponse{}, false, err
	}
	if err := r.store.FinishProjectRelease(ctx, release.ID, []byte(`{"sandboxes":[],"claims":[]}`), r.now()); err != nil {
		return api.ProjectReleaseResponse{}, false, err
	}
	view, _, err := r.Read(ctx)
	return view, true, err
}

func (r storeRelease) Read(ctx context.Context) (api.ProjectReleaseResponse, bool, error) {
	release, found, err := r.store.ReadProjectRelease(ctx, "legion")
	if err != nil || !found {
		return api.ProjectReleaseResponse{}, found, err
	}
	view, err := api.ProjectReleaseResponseOf(release)
	return view, true, err
}

func stateLines(out, prefix string) []string {
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, prefix) {
			lines = append(lines, line)
		}
	}
	return lines
}

//nolint:paralleltest // legiontest.LegionState changes the process environment.
func TestPauseCommands(t *testing.T) {
	t.Run("pause, state, resume, state", func(t *testing.T) {
		d := newPauseCommandDaemon(t)
		if _, err := d.store.PutClaim(context.Background(), supervise.Claim{Token: "legion-legion-legion-208-implementer",
			Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: legionclaim.RoleImplementer, Generation: 1,
			State: supervise.StateIdle}); err != nil {
			t.Fatalf("seed the implementer's claim: %v", err)
		}
		reach := []string{"--operator-token-file", d.tokenFile}
		const reason = "the model provider is refusing every turn"

		if code, _, errb := d.legion(append([]string{"project", "pause"}, reach...)...); code != 2 || !strings.Contains(errb, "--reason is required") {
			t.Fatalf("legion project pause with no --reason = %d, stderr %q; want 2 naming --reason", code, errb)
		}
		if code, _, errb := d.legion(append([]string{"project", "pause", "--reason", "  "}, reach...)...); code != 1 || !strings.Contains(errb, "400") || !strings.Contains(errb, "needs a reason") {
			t.Fatalf("legion project pause with a blank reason = %d, stderr %q; want 1 and the daemon's 400", code, errb)
		}
		wrong := writeFile(t, "wrong-token", "not-the-operator\n")
		if code, _, errb := d.legion("project", "pause", "--reason", reason, "--operator-token-file", wrong); code != 1 || !strings.Contains(errb, "403") {
			t.Fatalf("legion project pause with a wrong token = %d, stderr %q; want 1 and 403", code, errb)
		}
		if n := d.pauses(); n != 0 {
			t.Fatalf("the refused pauses left %d pauses, want none", n)
		}

		paused := d.succeed(append([]string{"project", "pause", "--reason", reason}, reach...)...)
		open, found, err := d.svc.OpenPause(context.Background())
		if err != nil || !found {
			t.Fatalf("the store holds no open pause after legion project pause: %v", err)
		}
		if open.By.Kind != store.PauseByOperator || open.By.Session != "" || open.Reason != reason {
			t.Fatalf("the pause is %+v, want the operator's for %q", open, reason)
		}
		pauseLine := "pause " + strconv.FormatInt(open.ID, 10) + " since 2026-11-16T09:00:00Z by the operator: " + reason
		if paused != "project paused: "+pauseLine+"\n" {
			t.Fatalf("legion project pause printed %q, want %q", paused, "project paused: "+pauseLine+"\n")
		}
		if code, _, errb := d.legion(append([]string{"project", "pause", "--reason", "again"}, reach...)...); code != 1 || !strings.Contains(errb, "409") || !strings.Contains(errb, "already paused") {
			t.Fatalf("a second legion project pause = %d, stderr %q; want 1 and the daemon's 409 naming the pause that stands", code, errb)
		}

		state := d.succeed(append([]string{"state"}, reach...)...)
		lines := stateLines(state, "paused: ")
		want := "paused: " + pauseLine + "; waits on 1 claim — LEGION-208 implementer"
		if len(lines) != 1 || lines[0] != want {
			t.Fatalf("legion state while paused printed %q among\n%s\nwant the one line %q", lines, state, want)
		}
		if last := stateLines(state, "last pause: "); len(last) != 0 {
			t.Fatalf("legion state while paused printed %q, want no last pause", last)
		}

		d.clock.advance(20 * time.Minute)
		resumed := d.succeed(append([]string{"project", "resume"}, reach...)...)
		endedLine := pauseLine + "; ended 2026-11-16T09:20:00Z by the operator"
		if want := "project resumed: " + endedLine + "; 0 held rows released\n"; resumed != want {
			t.Fatalf("legion project resume printed %q, want %q", resumed, want)
		}
		last, found, err := d.svc.LastEndedPause(context.Background())
		if err != nil || !found || last.ID != open.ID || last.EndedBy.Kind != store.PauseByOperator {
			t.Fatalf("the last pause after legion project resume = %+v (found %t, %v), want pause %d ended by the operator", last, found, err, open.ID)
		}
		if code, _, errb := d.legion(append([]string{"project", "resume"}, reach...)...); code != 1 || !strings.Contains(errb, "409") || !strings.Contains(errb, "not paused") {
			t.Fatalf("legion project resume of a running project = %d, stderr %q; want 1 and the daemon's 409", code, errb)
		}

		state = d.succeed(append([]string{"state"}, reach...)...)
		lines = stateLines(state, "last pause: ")
		if len(lines) != 1 || lines[0] != "last pause: "+endedLine {
			t.Fatalf("legion state after the resume printed %q among\n%s\nwant the one line %q", lines, state, "last pause: "+endedLine)
		}
		if still := stateLines(state, "paused: "); len(still) != 0 {
			t.Fatalf("legion state after the resume printed %q, want no paused line", still)
		}

		var again api.ProjectPauseResponse
		if err := decodeAnswer([]byte(d.succeed(append([]string{"project", "pause", "--reason", "a second outage", "--json"}, reach...)...)), &again); err != nil ||
			again.Pause.ID == open.ID || again.Pause.By.Kind != string(store.PauseByOperator) {
			t.Fatalf("legion project pause --json answered %+v (%v), want a new pause by the operator", again, err)
		}
		var ended api.ProjectResumeResponse
		if err := decodeAnswer([]byte(d.succeed(append([]string{"project", "resume", "--json"}, reach...)...)), &ended); err != nil ||
			ended.Pause.ID != again.Pause.ID || ended.Pause.EndedBy == nil || ended.Pause.EndedBy.Kind != string(store.PauseByOperator) {
			t.Fatalf("legion project resume --json answered %+v (%v), want pause %d ended by the operator", ended, err, again.Pause.ID)
		}
		if n := d.pauses(); n != 2 {
			t.Fatalf("the store holds %d pauses, want the two the commands made", n)
		}
	})

	t.Run("a pause while a project release runs is refused", func(t *testing.T) {
		d := newPauseCommandDaemon(t)
		ctx := context.Background()
		reach := []string{"--operator-token-file", d.tokenFile}
		started := d.clock.now().Add(-time.Minute)
		release, _, err := d.store.StartProjectRelease(ctx, "LEGION", func() time.Time { return started }, 30*time.Minute)
		if err != nil {
			t.Fatalf("record the release: %v", err)
		}
		code, _, errb := d.legion(append([]string{"project", "pause", "--reason", "an outage"}, reach...)...)
		if code != 1 || !strings.Contains(errb, "409") || !strings.Contains(errb, "project release "+strconv.FormatInt(release.ID, 10)+" runs") ||
			!strings.Contains(errb, "nothing was paused") {
			t.Fatalf("legion project pause while release %d runs = %d, stderr %q; want 1 and the daemon's 409 naming the release", release.ID, code, errb)
		}
		if n := d.pauses(); n != 0 {
			t.Fatalf("the refused pause left %d pauses, want none", n)
		}
		if err := d.store.FinishProjectRelease(ctx, release.ID, []byte(`{}`), d.clock.now()); err != nil {
			t.Fatalf("finish the release: %v", err)
		}
		if paused := d.succeed(append([]string{"project", "pause", "--reason", "an outage"}, reach...)...); !strings.HasPrefix(paused, "project paused: ") {
			t.Fatalf("legion project pause once the release finished printed %q, want the pause", paused)
		}
	})

	t.Run("a release runs under an operator pause, and the pause stands", func(t *testing.T) {
		d := newPauseCommandDaemon(t)
		reach := []string{"--operator-token-file", d.tokenFile}
		d.succeed(append([]string{"project", "pause", "--reason", "moving to the other cluster"}, reach...)...)
		code, out, errb := d.legion(append([]string{"project", "release", "--json", "--bound", "15m"}, reach...)...)
		var release api.ProjectReleaseResponse
		if err := decodeAnswer([]byte(out), &release); code != 0 || errb != "" || err != nil || release.ID == 0 || release.FinishedAt == nil {
			t.Fatalf("legion project release under the pause = %d, stdout %q, stderr %q (%v); want 0 and the finished release", code, out, errb, err)
		}
		if lines := stateLines(d.succeed(append([]string{"state"}, reach...)...), "paused: "); len(lines) != 1 || d.pauses() != 1 {
			t.Fatalf("legion state after the release printed %q over %d pauses, want the operator's one pause still standing", lines, d.pauses())
		}
	})

	t.Run("config check names no pause gap", func(t *testing.T) {
		legiontest.LegionState(t)
		tmux, _ := workflowConfig(t, 13370, "")
		for _, tc := range []struct {
			name, config string
		}{
			{"runtime: tmux", tmux},
			{"worker_wakes_per_minute: 0", legiontest.KubernetesCheckConfig(t, "worker_wakes_per_minute: 0\n")},
			{"a kubernetes file", legiontest.KubernetesCheckConfig(t, "")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var out, errb bytes.Buffer
				code := runDaemon(t, context.Background(), []string{"legion", "config", "check", "--config", tc.config}, &out, &errb)
				if code != 0 || errb.Len() != 0 {
					t.Fatalf("legion config check = %d, stderr %q; want 0", code, errb.String())
				}
				if strings.Contains(out.String(), "pause unavailable") {
					t.Fatalf("stdout %q names a pause gap, want none", out.String())
				}
			})
		}
	})
}

type scriptedRelease struct {
	mu         sync.Mutex
	noPod      bool
	noWorkflow bool
	ran        bool
	views      []api.ProjectReleaseResponse
	dry        api.ProjectReleaseResponse
	reads      int
	starts     []api.ProjectReleaseRequest
	startTakes time.Duration
	readTakes  time.Duration
}

func (r *scriptedRelease) Start(ctx context.Context, bound time.Duration, dryRun bool) (api.ProjectReleaseResponse, bool, error) {
	if r.startTakes > 0 {
		select {
		case <-ctx.Done():
		case <-time.After(r.startTakes):
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	request := api.ProjectReleaseRequest{DryRun: dryRun}
	if bound > 0 {
		request.Bound = bound.String()
	}
	r.starts = append(r.starts, request)
	switch {
	case r.noPod:
		return api.ProjectReleaseResponse{}, false, api.ErrProjectReleaseRunsNoPod
	case r.noWorkflow:
		return api.ProjectReleaseResponse{}, false, api.ErrProjectReleaseRunsNoWorkflow
	case r.ran:
		return r.views[0], false, nil
	case dryRun:
		return r.dry, false, nil
	}
	return r.views[0], true, nil
}

func (r *scriptedRelease) Read(ctx context.Context) (api.ProjectReleaseResponse, bool, error) {
	if r.readTakes > 0 {
		select {
		case <-ctx.Done():
		case <-time.After(r.readTakes):
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reads++
	return r.views[min(r.reads, len(r.views)-1)], true, nil
}

func releaseDaemon(t *testing.T, release *scriptedRelease) *operatorDaemon {
	t.Helper()
	poll := projectReleasePoll
	projectReleasePoll = 20 * time.Millisecond
	t.Cleanup(func() { projectReleasePoll = poll })
	return newOperatorDaemon(t, func(o *api.Options) { o.ProjectRelease = release })
}

func (d *operatorDaemon) projectRelease(args ...string) (int, string, string) {
	d.t.Helper()
	var out, errb bytes.Buffer
	code := run(context.Background(), append([]string{"legion", "project", "release"}, args...), &out, &errb)
	for name, stream := range map[string]string{"stdout": out.String(), "stderr": errb.String()} {
		if strings.Contains(stream, claimsOperatorToken) {
			d.t.Fatalf("legion project release %v printed the operator token on %s: %q", args, name, stream)
		}
	}
	return code, out.String(), errb.String()
}

func releaseView(bound time.Duration, sandboxes []api.ReleasedSandbox, claims []api.ReleasedClaim) api.ProjectReleaseResponse {
	started := time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	return api.ProjectReleaseResponse{ID: 7, StartedAt: started, BoundAt: started.Add(bound), Bound: bound.String(),
		Result: api.ProjectReleaseResult{Sandboxes: sandboxes, Claims: claims}.Listed()}
}

func waitingView(bound time.Duration, sandbox api.ReleasedSandbox, held api.ReleasedClaim) api.ProjectReleaseResponse {
	return releaseView(bound, []api.ReleasedSandbox{{Name: sandbox.Name, Kind: sandbox.Kind, Issue: sandbox.Issue, Outcome: api.ReleaseWaiting}},
		[]api.ReleasedClaim{{Token: held.Token, Issue: held.Issue, Role: held.Role, Session: held.Session}})
}

func waitingRelease() api.ProjectReleaseResponse {
	return waitingView(time.Hour, releasedCleanPod, releasedArchitect)
}

func finishedView(view api.ProjectReleaseResponse, sandboxes []api.ReleasedSandbox, claims []api.ReleasedClaim) api.ProjectReleaseResponse {
	finished := view.StartedAt.Add(10 * time.Minute)
	view.FinishedAt = &finished
	view.Result = api.ProjectReleaseResult{Sandboxes: sandboxes, Claims: claims}.Listed()
	return view
}

var (
	releasedCleanPod  = api.ReleasedSandbox{Name: "legion-legion-legion-208", Kind: "issue", Issue: "LEGION-208", Outcome: api.ReleaseDeleted}
	releasedCache     = api.ReleasedSandbox{Name: "legion-legion-cache-acme-widgets", Kind: "cache", Outcome: api.ReleaseDeleted}
	releasedArchitect = api.ReleasedClaim{Token: "legion-legion-legion-208-architect", Issue: "LEGION-208", Role: legionclaim.RoleArchitect,
		Session: "ses_architect", Ended: "project_release", BootStarts: true}
	releasedImplementer = api.ReleasedClaim{Token: "legion-legion-legion-208-implementer", Issue: "LEGION-208", Role: legionclaim.RoleImplementer,
		Session: "ses_implementer", Ended: "project_release", BootStarts: true}
)

func finishingRelease(done []api.ReleasedSandbox, claims []api.ReleasedClaim) *scriptedRelease {
	running := waitingView(time.Minute, done[0], claims[0])
	return &scriptedRelease{views: []api.ProjectReleaseResponse{running, running, finishedView(running, done, claims)}}
}

func TestProjectReleaseRefusesToRunWithoutTheOperatorTokenFile(t *testing.T) {
	t.Parallel()
	release := finishingRelease([]api.ReleasedSandbox{releasedCleanPod}, []api.ReleasedClaim{releasedArchitect})
	d := newOperatorDaemon(t, func(o *api.Options) { o.ProjectRelease = release })
	code, _, errb := d.projectRelease("--port", "1")
	if code != 2 || !strings.Contains(errb, "--operator-token-file is required") {
		t.Fatalf("legion project release with no --operator-token-file = %d, stderr %q; want 2 naming the flag", code, errb)
	}
	d.wantNothingReached()
}

func TestProjectReleaseFindsTheDaemonAsLegionStateDoes(t *testing.T) {
	for name, reach := range map[string]func(t *testing.T, d *operatorDaemon) []string{
		"--port": func(_ *testing.T, d *operatorDaemon) []string { return d.reach() },
		"LEGION_DAEMON_URL": func(t *testing.T, d *operatorDaemon) []string {
			t.Setenv("LEGION_DAEMON_URL", d.url)
			return []string{"--operator-token-file", d.tokenFile}
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := releaseDaemon(t, finishingRelease([]api.ReleasedSandbox{releasedCleanPod}, []api.ReleasedClaim{releasedArchitect}))
			code, _, errb := d.projectRelease(append(reach(t, d), "--bound", "1m")...)
			if code != 0 {
				t.Fatalf("legion project release = %d, stderr %q; want 0", code, errb)
			}
			first := d.operatorRequests()[0]
			var body api.ProjectReleaseRequest
			if err := json.Unmarshal(first.Body, &body); err != nil {
				t.Fatal(err)
			}
			if first.Method != http.MethodPost || first.Path != api.ProjectReleaseRoute || first.Authorization != "Bearer "+claimsOperatorToken ||
				body != (api.ProjectReleaseRequest{Bound: "1m0s"}) {
				t.Fatalf("the first request was %s %s %+v with %q, want the release's POST with the bound and the bearer", first.Method, first.Path, body, first.Authorization)
			}
		})
	}
}

func TestProjectReleasePrintsOneLinePerSandboxAndPerStoppedClaim(t *testing.T) {
	d := releaseDaemon(t, finishingRelease([]api.ReleasedSandbox{releasedCleanPod, releasedCache},
		[]api.ReleasedClaim{releasedArchitect, releasedImplementer}))
	code, out, errb := d.projectRelease(d.reach()...)
	if code != 0 || errb != "" {
		t.Fatalf("legion project release = %d, stderr %q; want 0 and nothing said", code, errb)
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	want := []string{
		"sandbox legion-legion-legion-208 issue LEGION-208 deleted",
		"sandbox legion-legion-cache-acme-widgets cache - deleted",
		"claim legion-legion-legion-208-architect LEGION-208 architect ses_architect project_release (eligible to start again)",
		"claim legion-legion-legion-208-implementer LEGION-208 implementer ses_implementer project_release (eligible to start again)",
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("legion project release printed\n%s\nwant\n%s", out, strings.Join(want, "\n"))
	}
	if gets := len(d.operatorRequests()) - 1; gets < 2 {
		t.Fatalf("the command read the release %d times, want it polled until it finished", gets)
	}
}

func TestProjectReleasePrintsOneJSONObject(t *testing.T) {
	release := finishingRelease([]api.ReleasedSandbox{releasedCleanPod}, []api.ReleasedClaim{releasedArchitect})
	d := releaseDaemon(t, release)
	code, out, errb := d.projectRelease(append(d.reach(), "--json")...)
	if code != 0 {
		t.Fatalf("legion project release --json = %d, stderr %q; want 0", code, errb)
	}
	decoder := json.NewDecoder(strings.NewReader(out))
	var got api.ProjectReleaseResponse
	if err := decoder.Decode(&got); err != nil {
		t.Fatalf("--json printed %q, not one object: %v", out, err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		t.Fatalf("--json printed more than one value: %q", out)
	}
	if got.ID != 7 || got.FinishedAt == nil || len(got.Result.Sandboxes) != 1 || got.Result.Sandboxes[0].Outcome != api.ReleaseDeleted {
		t.Fatalf("--json printed %+v, want the finished release", got)
	}
}

func TestProjectReleaseExitsOneForALeftPod(t *testing.T) {
	left := api.ReleasedSandbox{Name: "legion-legion-legion-209", Kind: "issue", Issue: "LEGION-209", Outcome: api.ReleaseLeft,
		Reason: "its delete failed: the API server answered 503"}
	held := api.ReleasedClaim{Token: "legion-legion-legion-209-implementer", Issue: "LEGION-209", Role: legionclaim.RoleImplementer,
		Session: "ses_held", Ended: "queued"}
	d := releaseDaemon(t, finishingRelease([]api.ReleasedSandbox{left, releasedCleanPod}, []api.ReleasedClaim{held, releasedArchitect}))
	code, out, errb := d.projectRelease(d.reach()...)
	if code != 1 {
		t.Fatalf("legion project release with a left pod = %d, want 1; stdout %q", code, out)
	}
	if !strings.Contains(out, "sandbox legion-legion-legion-209 issue LEGION-209 left: left because its delete failed: the API server answered 503") ||
		!strings.Contains(out, "claim legion-legion-legion-209-implementer LEGION-209 implementer ses_held queued (not eligible to start again)") {
		t.Fatalf("legion project release printed %q, want the left pod's line and its held claim's", out)
	}
	if !strings.Contains(errb, "left 1 Sandbox(es) of the project: legion-legion-legion-209") {
		t.Fatalf("stderr %q does not name the left pod", errb)
	}
}

func TestProjectReleaseExitsOneWhenTheWaitEndsFirst(t *testing.T) {
	d := releaseDaemon(t, &scriptedRelease{views: []api.ProjectReleaseResponse{waitingRelease()}})
	began := time.Now()
	code, out, errb := d.projectRelease(append(d.reach(), "--wait", "300ms")...)
	if code != 1 || !strings.Contains(errb, "goes on in the daemon") || !strings.Contains(errb, "legion state --json") ||
		!strings.Contains(errb, "the command's wait of 300ms ended") {
		t.Fatalf("legion project release --wait 300ms = %d, stderr %q; want 1 with the wait, the running release and the command to read it", code, errb)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Fatalf("the command took %s, want it ended by its --wait", took)
	}
	if !strings.Contains(out, "sandbox legion-legion-legion-208 issue LEGION-208 waiting") {
		t.Fatalf("legion project release printed %q, want the release as it stands", out)
	}
}

func TestProjectReleasePrintsTheReleaseItHoldsWhenTheWaitCutsARead(t *testing.T) {
	d := releaseDaemon(t, &scriptedRelease{views: []api.ProjectReleaseResponse{waitingRelease()}, readTakes: 3 * time.Second})
	code, out, errb := d.projectRelease(append(d.reach(), "--wait", "300ms")...)
	if code != 1 || !strings.Contains(errb, "goes on in the daemon") || !strings.Contains(errb, "legion state --json") {
		t.Fatalf("legion project release --wait 300ms whose read outlasts the wait = %d, stderr %q; want 1 with the running release and the command to read it", code, errb)
	}
	if !strings.Contains(out, "sandbox legion-legion-legion-208 issue LEGION-208 waiting") {
		t.Fatalf("legion project release printed %q (stderr %q), want the release the daemon answered at its start, as it stands", out, errb)
	}
}

func TestProjectReleaseDryRunTheWaitEndsSaysNothingStarted(t *testing.T) {
	d := releaseDaemon(t, &scriptedRelease{startTakes: 3 * time.Second})
	code, _, errb := d.projectRelease(append(d.reach(), "--dry-run", "--wait", "300ms")...)
	if code != 1 || !strings.Contains(errb, "a dry run records and starts nothing") || strings.Contains(errb, "may not have started") {
		t.Fatalf("legion project release --dry-run --wait 300ms = %d, stderr %q; want 1 saying the dry run started nothing", code, errb)
	}
}

func TestProjectReleaseTheWaitEndsBeforeTheStartIsAnsweredSaysItMayNotHaveStarted(t *testing.T) {
	d := releaseDaemon(t, &scriptedRelease{views: []api.ProjectReleaseResponse{waitingRelease()}, startTakes: 3 * time.Second})
	code, out, errb := d.projectRelease(append(d.reach(), "--wait", "300ms")...)
	if code != 1 || !strings.Contains(errb, "may not have started") || !strings.Contains(errb, "legion state --json") || strings.Contains(errb, "goes on in the daemon") {
		t.Fatalf("legion project release --wait 300ms whose start outlasts the wait = %d, stderr %q; want 1 with the uncertain start and the command to read it", code, errb)
	}
	if out != "" {
		t.Fatalf("legion project release printed %q, want nothing: the daemon answered no release", out)
	}
}

func TestProjectReleaseDryRunExitsZeroWhenTheDaemonAnswers(t *testing.T) {
	t.Parallel()
	finished := time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	release := &scriptedRelease{dry: api.ProjectReleaseResponse{DryRun: true, StartedAt: finished, BoundAt: finished.Add(30 * time.Minute),
		Bound: "30m0s", FinishedAt: &finished, Result: api.ProjectReleaseResult{
			Sandboxes: []api.ReleasedSandbox{{Name: "legion-legion-legion-209", Kind: "issue", Issue: "LEGION-209", Outcome: api.ReleaseDeleted,
				OtherImage: true},
				{Name: "legion-legion-legion-210", Kind: "issue", Issue: "LEGION-210", Outcome: api.ReleaseLeft, Reason: "its delete failed: the API server answered 503"}},
			Claims: []api.ReleasedClaim{{Token: "legion-legion-legion-209-implementer", Issue: "LEGION-209", Role: legionclaim.RoleImplementer,
				Session: "ses_implementer", Ended: "project_release", BootStarts: true}},
		}}}
	d := newOperatorDaemon(t, func(o *api.Options) { o.ProjectRelease = release })
	code, out, errb := d.projectRelease(append(d.reach(), "--dry-run")...)
	if code != 0 {
		t.Fatalf("legion project release --dry-run = %d, stderr %q; want 0", code, errb)
	}
	release.mu.Lock()
	starts := slices.Clone(release.starts)
	release.mu.Unlock()
	if len(starts) != 1 || !starts[0].DryRun || len(d.operatorRequests()) != 1 {
		t.Fatalf("the dry run sent %+v in %d requests, want one dry-run request", starts, len(d.operatorRequests()))
	}
	for _, want := range []string{
		"sandbox legion-legion-legion-209 issue LEGION-209 deleted: its pod runs an image other than the daemon's own",
		"sandbox legion-legion-legion-210 issue LEGION-210 left: left because its delete failed: the API server answered 503",
		"claim legion-legion-legion-209-implementer LEGION-209 implementer ses_implementer project_release (it would be eligible to start again)",
	} {
		if !strings.Contains(out, want+"\n") {
			t.Fatalf("the dry run printed %q, want the line %q", out, want)
		}
	}
}

func TestProjectReleaseExitsOneWhenTheDaemonRefuses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		release  *scriptedRelease
		sentence string
	}{
		{"on tmux", &scriptedRelease{noPod: true}, api.ProjectReleaseRunsNoPod},
		{"with no workflow", &scriptedRelease{noWorkflow: true}, api.ProjectReleaseRunsNoWorkflow},
	} {
		d := newOperatorDaemon(t, func(o *api.Options) { o.ProjectRelease = tc.release })
		code, _, errb := d.projectRelease(d.reach()...)
		if code != 1 || !strings.Contains(errb, "409") || !strings.Contains(errb, tc.sentence) {
			t.Fatalf("legion project release %s = %d, stderr %q; want 1 with the daemon's 409 and its sentence", tc.name, code, errb)
		}
	}
}

func TestProjectReleaseDryRunAnsweredWithAReleaseReadsThatRelease(t *testing.T) {
	left := api.ReleasedSandbox{Name: "legion-legion-legion-209", Kind: "issue", Issue: "LEGION-209", Outcome: api.ReleaseLeft,
		Reason: "its delete failed: the API server answered 503"}
	release := finishingRelease([]api.ReleasedSandbox{left, releasedCleanPod}, []api.ReleasedClaim{releasedArchitect})
	release.ran = true
	d := releaseDaemon(t, release)
	code, out, errb := d.projectRelease(append(d.reach(), "--dry-run")...)
	if code != 1 {
		t.Fatalf("legion project release --dry-run answered with a release that left a pod = %d, want 1; stdout %q, stderr %q", code, out, errb)
	}
	release.mu.Lock()
	starts, reads := slices.Clone(release.starts), release.reads
	release.mu.Unlock()
	if len(starts) != 1 || !starts[0].DryRun {
		t.Fatalf("the command sent %+v, want one dry run's request", starts)
	}
	if reads < 2 {
		t.Fatalf("the command read the release %d times, want it read until the release finished", reads)
	}
	if strings.Contains(out, "would") {
		t.Fatalf("the command printed %q, a dry run's words for a release that ran", out)
	}
	if !strings.Contains(out, "claim legion-legion-legion-208-architect LEGION-208 architect ses_architect project_release (eligible to start again)\n") {
		t.Fatalf("the command printed %q, want the release's claim line", out)
	}
	if !strings.Contains(errb, "answered the dry run with that release") || !strings.Contains(errb, "left 1 Sandbox(es) of the project: legion-legion-legion-209") {
		t.Fatalf("stderr %q does not say the dry run was answered with the release, or does not name the left pod", errb)
	}
}

func TestProjectReleaseDryRunAnsweredWithAReleaseSaysThatReleaseGoesOn(t *testing.T) {
	d := releaseDaemon(t, &scriptedRelease{ran: true, views: []api.ProjectReleaseResponse{waitingRelease()}, readTakes: 3 * time.Second})
	code, _, errb := d.projectRelease(append(d.reach(), "--dry-run", "--wait", "300ms")...)
	if code != 1 || !strings.Contains(errb, "goes on in the daemon") || !strings.Contains(errb, "legion state --json") ||
		strings.Contains(errb, "a dry run records and starts nothing") {
		t.Fatalf("legion project release --dry-run --wait 300ms answered with a release = %d, stderr %q; want 1 with the running release and the command to read it", code, errb)
	}
}

func TestProjectReleaseRefusesTheOperatorsStartsThroughTheCommands(t *testing.T) {
	t.Parallel()
	released := &atomic.Bool{}
	d := newOperatorDaemon(t, func(o *api.Options) { o.ProjectReleaseHolds = released.Load })
	d.succeed(d.spawnArgs()...)
	d.ready(architectClaim)
	released.Store(true)
	claim := "--claim=" + string(architectClaim)
	for name, args := range map[string][]string{
		"spawn":   append(d.spawnArgs()[1:], "--wait", "5s"),
		"retry":   append(d.reach(), claim),
		"deliver": append(d.reach(), claim, "--task", "Carry on."),
	} {
		t.Run(name, func(t *testing.T) {
			code, _, errb := d.claims(append([]string{name}, args...)...)
			if code != 1 || !strings.Contains(errb, "409") || !strings.Contains(errb, name+" refused: "+api.ProjectReleaseHeldSentence) {
				t.Fatalf("legion claims %s while released = %d, stderr %q; want 1 with the release's 409", name, code, errb)
			}
		})
	}
}

func TestThePauseLinesShowAReasonAsTerminalText(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)
	ended := since.Add(20 * time.Minute)
	const reason = "\x1b]0;x\x07"
	by := api.PauseActorView{Kind: "controller", Session: "ses-\x07"}
	const words = `pause 7 since 2026-11-16T09:00:00Z by the controller (session ses-\a): \x1b]0;x\a`
	for _, tc := range []struct {
		name, got, want string
	}{
		{name: "an open pause", got: pausedSummary(&api.PausedView{ID: 7, Since: since, By: by, Reason: reason}),
			want: "paused: " + words + "; waits on no claim"},
		{name: "an open pause waiting on a second agent's claim", got: pausedSummary(&api.PausedView{ID: 7, Since: since, By: by, Reason: reason,
			WaitsOn: []api.PauseStopView{{Issue: "LEGION-208", Role: "implementer", Claim: "legion-legion-legion-208-implementer-2"}}}),
			want: "paused: " + words + "; waits on 1 claim — LEGION-208 implementer (claim legion-legion-legion-208-implementer-2)"},
		{name: "the last pause", got: lastPauseSummary(&api.PauseView{ID: 7, Since: since, By: by, Reason: reason,
			EndedAt: &ended, EndedBy: &api.PauseActorView{Kind: "operator"}}),
			want: "last pause: " + words + "; ended 2026-11-16T09:20:00Z by the operator"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.got != tc.want {
				t.Fatalf("the line = %q, want %q", tc.got, tc.want)
			}
			if strings.ContainsAny(tc.got, "\x1b\x07") {
				t.Fatalf("the line = %q, which holds a raw ESC or BEL", tc.got)
			}
		})
	}
}
