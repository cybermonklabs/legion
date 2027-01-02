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
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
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
	stated := fixtureBuildLists(t)
	for i, row := range read {
		if row.commit != commits[i] {
			t.Errorf("announcement %d names the commit %s, want %s", i, row.commit, commits[i])
		}
		requireAnnouncedTupleKinds(t, i, row.commit, row.kinds)
		if !slices.Equal(row.emits, stated.Emits) {
			t.Errorf("announcement %d, of %s, lists the emits %v; want %v, the emits of the shared fixture %s",
				i, row.commit, row.emits, stated.Emits, serverStartedFixture)
		}
		if !slices.Equal(row.fields, stated.EmitsFields) {
			t.Errorf("announcement %d, of %s, lists the emits_fields %#v; want %v, the emits_fields of the shared fixture %s",
				i, row.commit, row.fields, stated.EmitsFields, serverStartedFixture)
		}
		for _, kind := range row.emits {
			if !model.DeclaresEventPayload(kind) {
				t.Errorf("announcement %d, of %s, lists the emit %q, an event type that this build declares no payload for", i, row.commit, kind)
			}
		}
		for _, field := range row.fields {
			if err := eventPayloadCarries(field); err != nil {
				t.Errorf("announcement %d, of %s, lists the emits_field %q: %v", i, row.commit, field, err)
			}
		}
	}
}

const serverStartedFixture = "../../../daemon/internal/intake/testdata/dispatch/server-started.json"

func fixtureBuildLists(t *testing.T) startup.BuildLists {
	t.Helper()
	data, err := os.ReadFile(serverStartedFixture)
	if err != nil {
		t.Fatalf("read the shared server.started fixture: %v", err)
	}
	var fixture contracts.Envelope
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatalf("decode the shared server.started fixture: %v", err)
	}
	var payload startup.Payload
	if err := json.Unmarshal([]byte(fixture.Payload), &payload); err != nil {
		t.Fatalf("decode the shared fixture's payload %q: %v", fixture.Payload, err)
	}
	if len(payload.Emits) == 0 || len(payload.EmitsFields) == 0 {
		t.Fatalf("the shared fixture's payload %q states no emits or no emits_fields", fixture.Payload)
	}
	return payload.BuildLists
}

func requireAnnouncedTupleKinds(t *testing.T, at int, commit string, kinds []string) {
	t.Helper()
	if !slices.IsSorted(kinds) || len(slices.Compact(slices.Clone(kinds))) != len(kinds) {
		t.Errorf("announcement %d, of %s, lists the tuple kinds %v; want them sorted, each once", at, commit, kinds)
	}
	for _, kind := range slices.Concat(pmdoc.LinkKinds(), graphstore.PointerKinds()) {
		if !slices.Contains(kinds, kind) {
			t.Errorf("announcement %d, of %s, lists the tuple kinds %v, without %q, which pmdoc.LinkKinds or graphstore.PointerKinds declares",
				at, commit, kinds, kind)
		}
	}
}

func eventPayloadCarries(emitsField string) error {
	kind, member, ok := strings.Cut(emitsField, ":")
	if !ok {
		return fmt.Errorf("%q is not <event type>:<field>", emitsField)
	}
	payload, err := model.DecodeEventPayload(kind, []byte("{}"))
	if err != nil {
		return err
	}
	declared := reflect.TypeOf(model.DecodedEventPayload(model.Event{Type: kind, Payload: payload}))
	if declared.Kind() != reflect.Struct {
		return fmt.Errorf("the payload declared for %s is a %s, not a struct", kind, declared)
	}
	for i := range declared.NumField() {
		if name, _, _ := strings.Cut(declared.Field(i).Tag.Get("json"), ","); name == member {
			return nil
		}
	}
	return fmt.Errorf("the payload declared for %s, %s, has no member %q", kind, declared, member)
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
