//go:build multiprocess && testhooks

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const fleetBuildC2 = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"

// If this test fails because it is brittle, delete it.
func TestTwoProcessesAnnounceTheirBuildOnce(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	c1 := stampedDispatchFixture(t)
	pair := newRollingPair(t, c1)
	c2 := cmdtest.BuildStamped(t, "envoy-dispatch-c2", fleetBuildC2, serverTag)
	start := func(binary string) *dispatchProcess {
		t.Helper()
		return startDispatchProcessWith(t, pair.databaseURL(t), dispatchOptions{
			NATSURL: pair.nats, SkipProvision: true, SigningKey: multiprocessSigningKey, Binary: binary,
		})
	}
	instanceID := func(p *dispatchProcess) string {
		t.Helper()
		lines := p.linesMatching(registeredLine)
		if len(lines) != 1 {
			t.Fatalf("Dispatch logged %d successful registrations, want 1:\n%s", len(lines), p.Output.String())
		}
		id, _ := lines[0].Field("instance")
		if id == "" {
			t.Fatalf("the registration names no instance: %s", lines[0].Raw)
		}
		return id
	}
	registryCtx := testwait.Context(t)
	requireRegistry := func(want ...string) {
		t.Helper()
		var got []string
		if err := pair.database.Pool.QueryRow(registryCtx,
			`select array(select instance::text from server_processes order by server_processes.instance)`).Scan(&got); err != nil {
			t.Fatalf("read the server process registry: %v", err)
		}
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("server_processes holds instances %v, want %v", got, want)
		}
	}
	replace := func(process, peer *dispatchProcess, name, binary string) *dispatchProcess {
		t.Helper()
		process.Terminate(t)
		process.WaitExit(t, "SIGTERM to "+name)
		survivor := instanceID(peer)
		requireRegistry(survivor)
		next := start(binary)
		next.waitHealthy(t)
		requireRegistry(survivor, instanceID(next))
		both := outputs{{name, next}, {"the surviving process", peer}}
		testwait.Until(t, "the replacement's build announcement pass to see both live processes", func() (fmt.Stringer, bool) {
			return both, next.loggedLine(logLine("dispatch: read whether every live server process serves one build", "processes", "2"))
		})
		return next
	}
	conn := testnats.Connect(t, pair.nats)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream context: %v", err)
	}
	head := streamHead(t, js)
	announced := func() []contracts.Envelope {
		var starts []contracts.Envelope
		for _, item := range readStreamFrom(t, js, head) {
			if item.Topic == startup.Subject {
				starts = append(starts, item)
			}
		}
		return starts
	}

	a, b := start(c1), start(c1)
	a.waitHealthy(t)
	b.waitHealthy(t)
	waitForFleetCommit(t, fleetBuildC1, a, b)
	requireFleetAnnounced(t, pair.database, announced, fleetBuildC1)

	b = replace(b, a, "B", c1)
	waitForFleetCommit(t, fleetBuildC1, a, b)
	requireFleetAnnounced(t, pair.database, announced, fleetBuildC1)

	b = replace(b, a, "B", c2)
	waitForFleetCommit(t, fleetBuildC1, a, b)
	requireFleetAnnounced(t, pair.database, announced, fleetBuildC1)

	a = replace(a, b, "A", c2)
	waitForFleetCommit(t, fleetBuildC2, a, b)
	requireFleetAnnounced(t, pair.database, announced, fleetBuildC1, fleetBuildC2)
}

func TestHealthzListsEveryPodsFlagAndCommit(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := newPair(t)
	ctx := testwait.Context(t)
	const (
		heartbeat  = 2 * time.Second
		liveWindow = 3 * heartbeat
		poll       = 50 * time.Millisecond
	)
	type pod struct {
		Pod            string `json:"pod"`
		Commit         string `json:"commit"`
		DocumentDelete string `json:"document_delete"`
	}
	wantA := pod{Pod: "dispatch-healthz-a", Commit: fleetBuildC1, DocumentDelete: "on"}
	wantB := pod{Pod: "dispatch-healthz-b", Commit: fleetBuildC2, DocumentDelete: "project"}
	start := func(name, flagValue string, want pod) (*dispatchProcess, string) {
		t.Helper()
		flag := writeFile(t, "document-delete", flagValue+"\n")
		binary := cmdtest.BuildStamped(t, name, want.Commit, serverTag)
		process := startDispatchProcessWith(t, pair.databaseURL(t), dispatchOptions{
			NATSURL: pair.nats, SkipProvision: true, SigningKey: multiprocessSigningKey, Binary: binary,
			Env: map[string]string{
				"DISPATCH_TEST_FLEET_POD_NAME":    want.Pod,
				"DISPATCH_DOCUMENT_DELETE_FILE":   flag,
				"DISPATCH_TEST_PROCESS_HEARTBEAT": heartbeat.String(),
			},
		})
		return process, flag
	}
	a, _ := start("envoy-dispatch-c1", "on", wantA)
	b, flagB := start("envoy-dispatch-c2", "project:SDCHECK", wantB)
	a.waitHealthy(t)
	b.waitHealthy(t)

	type health struct {
		Commit         string          `json:"commit"`
		DocumentDelete string          `json:"document_delete"`
		FleetPods      json.RawMessage `json:"fleet_pods"`
	}
	read := func(ctx context.Context, url string, local pod) (health, error) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return health{}, err
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return health{}, err
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return health{}, fmt.Errorf("HTTP %d, want %d", response.StatusCode, http.StatusOK)
		}
		var report health
		if err := json.NewDecoder(response.Body).Decode(&report); err != nil {
			return report, err
		}
		if report.Commit != local.Commit || report.DocumentDelete != local.DocumentDelete {
			return report, fmt.Errorf("local commit %q and flag %q, want %q and %q",
				report.Commit, report.DocumentDelete, local.Commit, local.DocumentDelete)
		}
		return report, nil
	}
	confirmLocal := func(process *dispatchProcess, local pod) {
		t.Helper()
		url := process.url("/healthz")
		report, err := read(ctx, url, local)
		if err != nil {
			t.Fatalf("GET %s for %s: %v", url, local.Pod, err)
		}
		t.Logf("GET %s for %s returned HTTP 200, commit %s, flag %s", url, local.Pod, report.Commit, report.DocumentDelete)
	}
	confirmLocal(a, wantA)
	confirmLocal(b, wantB)

	waitForFleet := func(process *dispatchProcess, local pod, within time.Duration, want ...pod) {
		t.Helper()
		bounded, cancel := context.WithTimeout(ctx, within)
		defer cancel()
		url := process.url("/healthz")
		var report health
		var err error
		if !testwait.Holds(within, poll, func() bool {
			if bounded.Err() != nil {
				return false
			}
			report, err = read(bounded, url, local)
			if err != nil {
				return false
			}
			if len(report.FleetPods) == 0 {
				t.Fatalf("GET %s returned HTTP 200 for %s but fleet_pods is missing", url, local.Pod)
			}
			var fleet []pod
			if err := json.Unmarshal(report.FleetPods, &fleet); err != nil {
				t.Fatalf("GET %s returned an invalid fleet_pods: %v", url, err)
			}
			if len(fleet) != len(want) {
				return false
			}
			for _, expected := range want {
				if !slices.Contains(fleet, expected) {
					return false
				}
			}
			return bounded.Err() == nil
		}) {
			t.Fatalf("GET %s did not list %+v within %v: last fleet_pods = %s, read error = %v\n%s",
				url, want, within, report.FleetPods, err, process.Output.String())
		}
		t.Logf("GET %s fleet_pods = %s", url, report.FleetPods)
	}
	waitForFleet(a, wantA, 2*liveWindow, wantA, wantB)
	waitForFleet(b, wantB, 2*liveWindow, wantA, wantB)

	if err := os.WriteFile(flagB+".next", []byte("not-a-flag\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(flagB+".next", flagB); err != nil {
		t.Fatal(err)
	}
	wantB.DocumentDelete = "invalid"
	waitForFleet(a, wantA, liveWindow, wantA, wantB)

	midway, cancel := context.WithTimeout(ctx, liveWindow)
	defer cancel()
	testwait.WithinPolling(t, liveWindow, poll, "B's heartbeat to be between one quarter and one half of a beat old", func() bool {
		var ready bool
		if err := pair.database.Pool.QueryRow(midway, `
			select clock_timestamp() - heartbeat_at between make_interval(secs => $2) and make_interval(secs => $3)
			from server_processes where commit = $1`, wantB.Commit, heartbeat.Seconds()/4, heartbeat.Seconds()/2).Scan(&ready); err != nil {
			t.Fatalf("read the age of B's heartbeat: %v", err)
		}
		return ready
	})
	b.kill(t)
	stopped := time.Now()
	waitForFleet(a, wantA, liveWindow, wantA)
	observed := time.Since(stopped)

	var expired bool
	if err := pair.database.Pool.QueryRow(ctx, `
		select heartbeat_at <= clock_timestamp() - make_interval(secs => $2)
		from server_processes where commit = $1`, wantB.Commit, liveWindow.Seconds()).Scan(&expired); err != nil {
		t.Fatalf("read B's registry row after expiry (it must not be deleted): %v", err)
	}
	if !expired {
		t.Fatal("B disappeared from fleet_pods while its heartbeat still counted as live")
	}
	t.Logf("A stopped listing B %v after SIGKILL exit (registry live window %v)", observed.Round(time.Millisecond), liveWindow)
}

type heldFleetPublication struct {
	t       *testing.T
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (*heldFleetPublication) Connected() bool { return true }

func (p *heldFleetPublication) PublishReportingDuplicateWithin(ctx context.Context, _ contracts.Envelope) (bool, error) {
	p.once.Do(func() { close(p.entered) })
	if _, released := testwait.Within(p.release, 15*time.Second); !released {
		p.t.Error("the fleet replacement fixture did not release its held publication within 15 seconds")
	}
	return false, ctx.Err()
}

type heldFleetFileProbe struct {
	files.Store
	entered chan struct{}
	release chan struct{}
}

func (p *heldFleetFileProbe) Healthy(ctx context.Context) error {
	close(p.entered)
	select {
	case <-p.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestHealthzListsTheReplacementBeforeTheAnnouncerCanRefresh(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	keys := auth.SingleSigningKey("rollout-test-key")
	register := func(commit string) *processes.Registration {
		t.Helper()
		r, err := processes.Register(ctx, database.Pool, processes.Instance{
			Commit: commit, SigningKeys: keys.Fingerprints(),
			Clock: clocktest.New(time.Now()),
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := r.Deregister(context.Background()); err != nil {
				t.Error(err)
			}
		})
		if _, err := database.Pool.Exec(ctx, `update server_processes set heartbeat_at = now() + interval '1 hour' where instance = $1`, r.ID); err != nil {
			t.Fatal(err)
		}
		return r
	}
	a, b := register(fleetBuildC1), register(fleetBuildC2)
	if _, err := database.Pool.Exec(ctx, `insert into server_build_announcements (commit, tuple_kinds) values ($1, '{}')`, fleetBuildC1); err != nil {
		t.Fatal(err)
	}
	publisher := &heldFleetPublication{t: t, entered: make(chan struct{}), release: make(chan struct{})}
	announcerDB := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns = 2
		config.MinConns = 0
		config.MinIdleConns = 0
	})
	announcer := startup.New(startup.Deps{
		Pool: announcerDB.Pool, Publisher: publisher, Commit: fleetBuildC1,
		PodReports: &startup.PodReportConfig{RegistrationID: func() string { return a.ID }, SigningKeys: keys},
	})
	runCtx, cancel := context.WithCancel(ctx)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		announcer.Run(runCtx)
	}()
	defer func() {
		cancel()
		close(publisher.release)
		if _, released := testwait.Within(finished, 5*time.Second); !released {
			t.Error("the announcer did not stop within 5 seconds after the fleet replacement fixture released it")
		}
	}()
	testwait.Receive(t, "the announcer to start publishing", publisher.entered)

	type identity struct {
		Pod    string `json:"pod"`
		Commit string `json:"commit"`
	}
	type display struct {
		Rows []identity `json:"fleet_pods"`
		Age  *int64     `json:"fleet_pods_age_ms"`
	}
	deadline := clock.DeadlineAt(testwait.GiveUpAt(t))
	handler := healthzHandler(database, clock.Real(), deadline, natsHealth{}, nil, nil, fleetBuildC1, announcer, issuers{}, nil, "")
	request := func(handler http.Handler) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequestWithContext(ctx, http.MethodGet, "/healthz", nil))
		return recorder
	}
	decode := func(recorder *httptest.ResponseRecorder) display {
		t.Helper()
		if recorder.Code != http.StatusOK {
			t.Fatalf("GET /healthz answered %d: %s", recorder.Code, recorder.Body)
		}
		var response display
		if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		return response
	}
	check := func(response display, second *processes.Registration) {
		t.Helper()
		wantA := identity{a.ID, fleetBuildC1}
		wantSecond := identity{second.ID, fleetBuildC2}
		if len(response.Rows) != 2 || !slices.Contains(response.Rows, wantA) || !slices.Contains(response.Rows, wantSecond) {
			t.Fatalf("GET /healthz listed %+v, want only registrations %s and %s", response.Rows, a.ID, second.ID)
		}
	}
	check(decode(request(handler)), b)
	started := time.Now()
	if _, err := database.Pool.Exec(ctx, `delete from server_processes where instance = $1`, b.ID); err != nil {
		t.Fatal(err)
	}
	c := register(fleetBuildC2)
	live, err := processes.Live(ctx, database.Pool)
	if err != nil || len(live) != 2 || !slices.ContainsFunc(live, func(p processes.Process) bool { return p.ID == c.ID }) {
		t.Fatalf("after replacement the registry holds %+v (%v), want A and C", live, err)
	}
	response := decode(request(handler))
	check(response, c)
	if response.Age == nil || *response.Age < 0 || time.Duration(*response.Age)*time.Millisecond >= time.Since(started) {
		t.Fatalf("the replacement response has roster age %v, want a nonnegative age from this read", response.Age)
	}
	t.Logf("first roster after replacing %s with %s: %+v, after %s, age %d ms", b.ID, c.ID, response.Rows, time.Since(started).Round(time.Millisecond), *response.Age)
	var rosterPID uint32
	if err := announcerDB.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&rosterPID); err != nil {
		t.Fatal(err)
	}

	hold, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Rollback(context.Background()) }()
	if _, err := hold.Exec(ctx, `lock table server_processes in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	bucket := &heldFleetFileProbe{entered: make(chan struct{}), release: make(chan struct{})}
	releaseFileProbe := sync.OnceFunc(func() { close(bucket.release) })
	defer releaseFileProbe()
	delayedHandler := healthzHandler(database, clock.Real(), deadline, natsHealth{}, nil, bucket, fleetBuildC1, announcer, issuers{}, nil, "")
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- request(delayedHandler) }()
	testwait.Receive(t, "the separate file probe to block", bucket.entered)
	if early, answered := storetest.WaitForQueuedBehind(t, hold, rosterPID, answer); answered {
		t.Fatalf("health answered %d before its roster query reached the registry lock", early.Code)
	}
	releaseFileProbe()
	const minimumAge = 50 * time.Millisecond
	timer := time.NewTimer(minimumAge)
	defer timer.Stop()
	select {
	case <-answer:
		t.Fatal("health returned a roster without reading the locked registry")
	case <-timer.C:
	}
	if err := hold.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	delayed := decode(testwait.Receive(t, "the roster reply after the registry lock clears", answer))
	check(delayed, c)
	if delayed.Age == nil {
		t.Fatal("the delayed roster has no age")
	}
	if *delayed.Age < minimumAge.Milliseconds() {
		t.Fatalf("the delayed roster has age %d ms, want at least %s", *delayed.Age, minimumAge)
	}
	t.Logf("roster age after a deliberately held registry read: %d ms", *delayed.Age)
}

func requireAnnouncedBuildLists(t *testing.T, database *store.Store, commits ...string) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select commit, tuple_kinds, emits, emits_fields from server_build_announcements order by seq`)
	if err != nil {
		t.Fatalf("read the announcements: %v", err)
	}
	type announcement struct {
		commit string
		kinds  []string
		emits  []string
		fields []string
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (announcement, error) {
		var a announcement
		err := row.Scan(&a.commit, &a.kinds, &a.emits, &a.fields)
		return a, err
	})
	if err != nil {
		t.Fatalf("scan the announcements: %v", err)
	}
	if len(read) != len(commits) {
		t.Fatalf("server_build_announcements holds %d rows, want %d naming %v: %+v", len(read), len(commits), commits, read)
	}
	want := refs.TupleKinds()
	emits := []string{"step.recorded", "plan.recorded", "milestone.recorded"}
	fields := []string{"handoff.recorded:waits_for", "result.recorded:request_id", "result.recorded:attempt_id", "result.recorded:ran"}
	for i, row := range read {
		if row.commit != commits[i] {
			t.Errorf("announcement %d names the commit %s, want %s", i, row.commit, commits[i])
		}
		if !slices.Equal(row.kinds, want) {
			t.Errorf("announcement %d, of %s, lists the tuple kinds %v; want %v, refs.TupleKinds, the list main wires into its announcer",
				i, row.commit, row.kinds, want)
		}
		if !slices.Equal(row.emits, emits) {
			t.Errorf("announcement %d, of %s, lists the emits %v; want %v, the events this build publishes for step, plan and milestone writes",
				i, row.commit, row.emits, emits)
		}
		if !slices.Equal(row.fields, fields) {
			t.Errorf("announcement %d, of %s, lists the emits_fields %#v; want %v, the fields this build adds to existing events",
				i, row.commit, row.fields, fields)
		}
	}
}

func requireFleetAnnounced(t *testing.T, database *store.Store, announced func() []contracts.Envelope, commits ...string) {
	t.Helper()
	testwait.Until(t, "every row of server_build_announcements to be published", func() (int, bool) {
		var unpublished int
		if err := database.Pool.QueryRow(context.Background(),
			`select count(*) from server_build_announcements where published_at is null`).Scan(&unpublished); err != nil {
			t.Fatalf("count the unpublished announcements: %v", err)
		}
		return unpublished, unpublished == 0
	})
	requireAnnouncedBuildLists(t, database, commits...)
	requireAnnouncements(t, announced(), commits...)
}

func requireAnnouncements(t *testing.T, got []contracts.Envelope, commits ...string) {
	t.Helper()
	if len(got) != len(commits) {
		t.Fatalf("the stream holds %d server.started envelopes, want %d naming %v: %+v", len(got), len(commits), commits, got)
	}
	for i, item := range got {
		var payload startup.Payload
		if err := json.Unmarshal([]byte(item.Payload), &payload); err != nil {
			t.Fatalf("decode server.started payload %q: %v", item.Payload, err)
		}
		if item.Source != startup.Source || payload.Commit != commits[i] ||
			!strings.HasPrefix(item.EventID, "dispatch-server-started-"+commits[i]+"-") {
			t.Fatalf("server.started envelope %d = %+v, want one from dispatch announcing %s", i, item, commits[i])
		}
	}
}

func waitForFleetCommit(t *testing.T, want string, processes ...*dispatchProcess) {
	t.Helper()
	for _, process := range processes {
		testwait.Until(t, fmt.Sprintf("%s to answer fleet_commit %s", process.url("/healthz"), want), func() (string, bool) {
			response, err := http.Get(process.url("/healthz"))
			if err != nil {
				t.Fatalf("GET /healthz: %v", err)
			}
			var health struct {
				FleetCommit *string `json:"fleet_commit"`
			}
			err = json.NewDecoder(response.Body).Decode(&health)
			_ = response.Body.Close()
			if err != nil {
				t.Fatalf("decode /healthz: %v", err)
			}
			fleet := "null"
			if health.FleetCommit != nil {
				fleet = *health.FleetCommit
			}
			return fleet, fleet == want
		})
	}
}

type dashboardBuild struct {
	dir    string
	assets map[string][]byte
}

func writeDashboardBuild(t *testing.T, name string) dashboardBuild {
	t.Helper()
	build := dashboardBuild{dir: t.TempDir(), assets: map[string][]byte{}}
	entry := "/assets/index-" + name + ".js"
	build.assets[entry] = []byte("import './chunk-" + name + "-0.js'; console.log('" + name + "')")
	for i, size := range []int{1_747_955, 420_000, 96_000, 12_000, 2_000, 300, 1} {
		build.assets[fmt.Sprintf("/assets/chunk-%s-%d.js", name, i)] = bytes.Repeat([]byte(name), size)
	}
	build.assets["/assets/fonts/inter-"+name+".woff2"] = []byte{0x77, 0x4f, 0x46, 0x32, 0x00, byte(len(name))}
	build.assets["/assets/yjs-shared.js"] = []byte("export const yjs = 'the same in every build'")
	files := map[string][]byte{"index.html": []byte(`<!doctype html><html><head><script type="module" crossorigin src="` + entry + `"></script></head><body><div id="root"></div></body></html>`)}
	for path, content := range build.assets {
		files[strings.TrimPrefix(path, "/")] = content
	}
	for name, content := range files {
		file := filepath.Join(build.dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return build
}

func startOnBuild(t *testing.T, database, natsURL string, build dashboardBuild) *dispatchProcess {
	t.Helper()
	process := startDispatchProcessWith(t, database, dispatchOptions{
		NATSURL: natsURL, SkipProvision: true, SigningKey: multiprocessSigningKey, Env: map[string]string{"DISPATCH_WEB_DIST": build.dir},
	})
	process.waitHealthy(t)
	return process
}

func getAsset(client *http.Client, p *dispatchProcess, path string, want []byte) error {
	response, err := client.Get(p.url(path))
	if err != nil {
		return fmt.Errorf("GET %s: %w", path, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return fmt.Errorf("GET %s: read: %w", path, err)
	}
	if response.StatusCode != http.StatusOK || !bytes.Equal(body, want) {
		return fmt.Errorf("GET %s: status %d with %d bytes, want 200 with the %d bytes on disk", path, response.StatusCode, len(body), len(want))
	}
	if got := response.Header.Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		return fmt.Errorf("GET %s: Cache-Control %q, want the immutable year", path, got)
	}
	return nil
}

func TestDashboardServesEveryFileOfEitherBuildFromBothProcesses(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	database := (&dispatchPair{database: storetest.Open(t)}).databaseURL(t)
	_, natsURL := multiprocessNATS(t)
	builds := []dashboardBuild{writeDashboardBuild(t, "a"), writeDashboardBuild(t, "b")}
	processes := []*dispatchProcess{startOnBuild(t, database, natsURL, builds[0]), startOnBuild(t, database, natsURL, builds[1])}

	for i, process := range processes {
		for j, build := range builds {
			for path, content := range build.assets {
				if err := getAsset(http.DefaultClient, process, path, content); err != nil {
					t.Errorf("process %s, build %s's file: %v", "AB"[i:i+1], "ab"[j:j+1], err)
				}
			}
		}
	}
}

func TestDashboardServesABurstOfTheOtherBuildsFiles(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	database := (&dispatchPair{database: storetest.Open(t)}).databaseURL(t)
	_, natsURL := multiprocessNATS(t)
	a := writeDashboardBuild(t, "a")
	startOnBuild(t, database, natsURL, a)
	b := startOnBuild(t, database, natsURL, writeDashboardBuild(t, "b"))
	paths := slices.Sorted(maps.Keys(a.assets))

	const burst = 200
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: burst}}
	failures := make([]error, burst)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range burst {
		wg.Go(func() {
			<-start
			path := paths[i%len(paths)]
			failures[i] = getAsset(client, b, path, a.assets[path])
		})
	}
	close(start)
	wg.Wait()

	failed := 0
	for _, err := range failures {
		if err != nil {
			failed++
			t.Error(err)
		}
	}
	if failed > 0 {
		t.Fatalf("%d of %d concurrent requests for A's files to B failed:\n%s", failed, burst, b.Output.String())
	}
}

func TestDashboardRestartOnTheSameBuildWritesNoAssetBytes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pair := &dispatchPair{database: storetest.Open(t)}
	database := pair.databaseURL(t)
	_, natsURL := multiprocessNATS(t)
	build := writeDashboardBuild(t, "a")
	first := startOnBuild(t, database, natsURL, build)
	if !first.loggedLine(logLine("dispatch: published dashboard assets", "assets", strconv.Itoa(len(build.assets)), "written", strconv.Itoa(len(build.assets)))) {
		t.Fatalf("the first boot did not write every one of the build's %d files:\n%s", len(build.assets), first.Output.String())
	}
	assetRows := func() string {
		var rows string
		if err := pair.database.Pool.QueryRow(ctx, `select string_agg(path || ':' || xmin::text || ':' || created_at::text, ',' order by path) from dashboard_assets`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	lastStarted := func() time.Time {
		var at time.Time
		if err := pair.database.Pool.QueryRow(ctx, `select last_started_at from dashboard_builds`).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	rowsBefore, startedBefore := assetRows(), lastStarted()
	first.Terminate(t)
	first.WaitExit(t, "SIGTERM")

	restarted := startOnBuild(t, database, natsURL, build)

	if !restarted.loggedLine(logLine("dispatch: published dashboard assets", "assets", strconv.Itoa(len(build.assets)), "written", "0")) {
		t.Errorf("the restart wrote asset bytes, want none:\n%s", restarted.Output.String())
	}
	if rowsAfter := assetRows(); rowsAfter != rowsBefore {
		t.Errorf("the restart changed asset rows: before %s, after %s", rowsBefore, rowsAfter)
	}
	if startedAfter := lastStarted(); !startedAfter.After(startedBefore) {
		t.Errorf("the build's last start is %s after the restart, want later than %s", startedAfter, startedBefore)
	}
	for path, content := range build.assets {
		if err := getAsset(http.DefaultClient, restarted, path, content); err != nil {
			t.Error(err)
		}
	}
}

func dashboardBuildsOf(t *testing.T, p *dispatchProcess) (serving string, live []string) {
	t.Helper()
	var answer struct {
		Serving string   `json:"serving"`
		Live    []string `json:"live"`
	}
	if err := json.Unmarshal(p.call(t, http.MethodGet, "/api/v1/dashboard/builds", "", http.StatusOK), &answer); err != nil {
		t.Fatal(err)
	}
	return answer.Serving, answer.Live
}

func TestDashboardBuildsAnswersTheBuildsTheLiveProcessesServe(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	ctx := context.Background()
	pair := &dispatchPair{database: storetest.Open(t)}
	database := pair.databaseURL(t)
	const entryA, entryB = "/assets/index-a.js", "/assets/index-b.js"
	_, natsURL := multiprocessNATS(t)
	buildB := writeDashboardBuild(t, "b")
	a := startOnBuild(t, database, natsURL, writeDashboardBuild(t, "a"))
	b := startOnBuild(t, database, natsURL, buildB)

	for _, process := range []struct {
		name    string
		p       *dispatchProcess
		serving string
	}{{"A", a, entryA}, {"B", b, entryB}} {
		if serving, live := dashboardBuildsOf(t, process.p); serving != process.serving || !slices.Equal(live, []string{entryA, entryB}) {
			t.Errorf("process %s with both live: serving %q, live %q; want %q and both builds", process.name, serving, live, process.serving)
		}
	}

	b.Terminate(t)
	b.WaitExit(t, "SIGTERM")
	if serving, live := dashboardBuildsOf(t, a); serving != entryA || !slices.Equal(live, []string{entryA}) {
		t.Fatalf("after B shut down: serving %q, live %q; want %q alone", serving, live, entryA)
	}

	var instance string
	if err := pair.database.Pool.QueryRow(ctx, `
		insert into server_processes (instance, dashboard_build, signing_keys, schema_version, schema_creatable, owner_lock_protocol)
		values (gen_random_uuid(), $1, '{fingerprint}', $2, $3, $4)
		returning instance::text`, routes.DashboardBuild(buildB.dir), pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(), store.OwnerLockProtocol).Scan(&instance); err != nil {
		t.Fatal(err)
	}
	if _, live := dashboardBuildsOf(t, a); !slices.Equal(live, []string{entryA, entryB}) {
		t.Fatalf("with a beating process on B's build: live %q, want both builds", live)
	}
	if _, err := pair.database.Pool.Exec(ctx, `
		update server_processes set heartbeat_at = now() - make_interval(secs => $2) where instance = $1::uuid`,
		instance, processes.LiveWindow.Seconds()+1); err != nil {
		t.Fatal(err)
	}
	if _, live := dashboardBuildsOf(t, a); !slices.Equal(live, []string{entryA}) {
		t.Fatalf("after its heartbeat aged past the live window: live %q, want %q alone", live, entryA)
	}
}
