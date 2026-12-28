//go:build basebuild

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const contentCutoverFixtureVariable = "DISPATCH_CONTENT_CUTOVER_FIXTURE_URL"

const contentCutoverSession = "ses_content_cutover"

const contentCutoverSpec = "# Cutover\n\n:::requirement{#public-row}\nCutoverneedle remains readable.\n:::\n"

type contentCutoverCase struct {
	Name     string            `json:"name"`
	Route    string            `json:"route"`
	Method   string            `json:"method"`
	Path     string            `json:"path"`
	Body     string            `json:"body"`
	Headers  http.Header       `json:"headers"`
	Status   int               `json:"status"`
	Volatile []string          `json:"volatile"`
	Keyword  bool              `json:"keyword"`
	Setup    bool              `json:"setup,omitempty"`
	Capture  map[string]string `json:"capture,omitempty"`
}

type contentCutoverFixture struct {
	Env    map[string]string    `json:"env"`
	Cases  []contentCutoverCase `json:"cases"`
	Routes []string             `json:"routes"`
	Values map[string]string    `json:"values"`
}

type contentCutoverObservation struct {
	Answers []httpAnswer
	Frames  []json.RawMessage
	Room    []string
	Reads   map[string]int
}

// contentCutoverSeed is a database of rows and the requests to compare on clones of it.
type contentCutoverSeed struct {
	built      storetest.Built
	fixture    *contentCutoverFixture
	sockets    bool
	mainSchema bool // the main build made the schema, so the candidate migrates stored rows
}

type contentCutoverState struct {
	private bool // projects are private that the caller does not see
	filled  bool // every stored row has its keys; otherwise the key fill waits, as after the migration of a stored database
}

func (state contentCutoverState) String() string {
	name := "all-public"
	if state.private {
		name = "unrelated-private-project"
	}
	if !state.filled {
		name += "-keys-owed"
	}
	return name
}

type contentCutoverSeeds struct {
	builds             *namedBuildRun
	checkout           sourceCheckout
	head               string
	standalone, census contentCutoverSeed
}

// TestTheContentCutoverMatchesTheMainBuild compares the two builds while every stored row has its keys, with every
// project public and then beside private projects that the caller does not see.
func TestTheContentCutoverMatchesTheMainBuild(t *testing.T) {
	seeds := prepareContentCutover(t)
	for _, seed := range []contentCutoverSeed{seeds.standalone, seeds.census} {
		for _, private := range []bool{false, true} {
			contentCutoverCompareClones(t, seeds.builds, seed, contentCutoverState{private: private, filled: true})
		}
	}
	seeds.checkout.requireTree(t, seeds.head, "after the content comparison")
}

// TestTheContentCutoverMatchesTheMainBuildOnTheDayOfTheRelease compares the two builds on the database that a release
// meets: rows at the main build's own schema, which the candidate migrates and which have no keys while the key fill
// waits for an operator. No project can be private then.
func TestTheContentCutoverMatchesTheMainBuildOnTheDayOfTheRelease(t *testing.T) {
	seeds := prepareContentCutover(t)
	for _, seed := range []contentCutoverSeed{seeds.standalone, contentCutoverAtMainSchema(t, seeds.standalone, seeds.census)} {
		contentCutoverCompareClones(t, seeds.builds, seed, contentCutoverState{})
	}
	seeds.checkout.requireTree(t, seeds.head, "after the content comparison")
}

func prepareContentCutover(t *testing.T) contentCutoverSeeds {
	t.Helper()
	if checkout := os.Getenv("CONTENT_CUTOVER_SOURCE_CHECKOUT"); checkout != "" {
		here, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chdir(filepath.Join(checkout, "packages", "envoy", "cmd", "dispatch")); err != nil {
			t.Fatalf("enter the recorded source checkout: %v", err)
		}
		t.Cleanup(func() {
			if err := os.Chdir(here); err != nil {
				t.Errorf("restore the test working directory: %v", err)
			}
		})
	}
	contentCutoverStartFixture(t)
	if runfiles := os.Getenv("CONTENT_CUTOVER_BINARY_RUNFILES"); runfiles != "" {
		t.Setenv("TEST_SRCDIR", runfiles)
	}
	fixtureURL := contentCutoverFixtureURL(t)
	builds := prepareNamedBuilds(t)
	checkout := openCheckout(t)
	head, base := builds.build(t, headBuild), builds.build(t, baselineBuild)
	mergeBase, err := checkout.output(nil, "merge-base", "origin/main", head.Commit)
	if err != nil || !fullCommitID.MatchString(mergeBase) || mergeBase != base.Commit {
		t.Fatalf("BASELINE_SHA=%s is not the exact merge-base of origin/main and HEAD_SHA=%s: %q (%v)", base.Commit, head.Commit, mergeBase, err)
	}
	for _, build := range []*namedBuild{base, head} {
		build.requireRecordedBinary(t)
	}
	if base.BinarySHA256 == head.BinarySHA256 {
		t.Fatal("the main baseline and candidate have identical executable digests")
	}

	listener := contentCutoverListener(t)
	standalone := &contentCutoverFixture{}
	census := &contentCutoverFixture{}
	return contentCutoverSeeds{
		builds: builds, checkout: checkout, head: head.Commit,
		standalone: contentCutoverSeed{fixture: standalone, sockets: true, mainSchema: true, built: storetest.Built{
			Key:  t.Name() + "/main-seeded/" + base.Commit,
			From: storetest.Template1,
			Build: func(ctx context.Context, databaseURL string) error {
				process := builds.start(t, baselineBuild, databaseURL, dispatchOptions{Env: map[string]string{"ENVOY_URL": listener.URL}})
				defer stopProcess(t, process)
				*standalone = seedContentCutover(t, process, databaseURL)
				standalone.Env["ENVOY_URL"] = listener.URL
				return nil
			},
		}},
		census: contentCutoverSeed{fixture: census, built: storetest.Built{
			Key:  t.Name() + "/mounted-census/" + head.Commit,
			From: storetest.Template1,
			Build: func(ctx context.Context, databaseURL string) error {
				*census = contentCutoverLoadFixture(t, fixtureURL, databaseURL)
				return nil
			},
		}},
	}
}

func contentCutoverConnect(ctx context.Context, databaseURL string, work func(*pgx.Conn) error) error {
	connection, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer connection.Close(context.Background())
	return work(connection)
}

// contentCutoverFilled is a database of the main build after the candidate's migrations and after the key fill.
func contentCutoverFilled(from storetest.Built) storetest.Built {
	return storetest.Built{
		Key:  from.Key + "/filled",
		From: &from,
		Build: func(ctx context.Context, databaseURL string) error {
			database, err := store.Open(ctx, databaseURL, store.WithPoolBudget(store.MinBudget()))
			if err != nil {
				return err
			}
			defer database.Pool.Close()
			if err := database.Migrate(ctx); err != nil {
				return fmt.Errorf("run the candidate's migrations on the main build's rows: %w", err)
			}
			if _, err := database.Pool.Exec(ctx, `update key_fill_control set paused = false`); err != nil {
				return fmt.Errorf("start the key fill: %w", err)
			}
			return database.FillKeys(ctx, slog.New(slog.DiscardHandler))
		},
	}
}

// contentCutoverAtMainSchema is the census in a database whose schema the main build made, so each row holds only what
// that build can store.
func contentCutoverAtMainSchema(t *testing.T, standalone, census contentCutoverSeed) contentCutoverSeed {
	t.Helper()
	source := storetest.OpenBuilt(t, census.built)
	sourceURL := source.Pool.Config().ConnString()
	source.Pool.Close()
	return contentCutoverSeed{fixture: census.fixture, mainSchema: true, built: storetest.Built{
		Key:  census.built.Key + "/at-the-main-schema",
		From: &standalone.built,
		Build: func(ctx context.Context, databaseURL string) error {
			return contentCutoverConnect(ctx, sourceURL, func(from *pgx.Conn) error {
				return contentCutoverConnect(ctx, databaseURL, func(to *pgx.Conn) error {
					return contentCutoverReplaceRows(ctx, from, to)
				})
			})
		},
	}}
}

func contentCutoverColumns(ctx context.Context, connection *pgx.Conn) (map[string][]string, error) {
	rows, err := connection.Query(ctx, `
		select c.oid::regclass::text, array_agg(quote_ident(a.attname) order by a.attnum)
		  from pg_class c
		  join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped and a.attgenerated = ''
		 where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and not c.relispartition
		   and c.relname <> 'schema_migrations'
		 group by c.oid`)
	if err != nil {
		return nil, fmt.Errorf("list the tables to copy: %w", err)
	}
	tables := map[string][]string{}
	var table string
	var columns []string
	if _, err := pgx.ForEachRow(rows, []any{&table, &columns}, func() error {
		tables[table] = slices.Clone(columns)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("list the tables to copy: %w", err)
	}
	return tables, nil
}

// contentCutoverReplaceRows gives each table of to the rows that from holds, in the columns that both have.
// session_replication_role stops every trigger and foreign key but those that fire in each session, and those would
// store marks beside the copied ones.
func contentCutoverReplaceRows(ctx context.Context, from, to *pgx.Conn) error {
	held, err := contentCutoverColumns(ctx, from)
	if err != nil {
		return err
	}
	taken, err := contentCutoverColumns(ctx, to)
	if err != nil {
		return err
	}
	tables := slices.Sorted(maps.Keys(taken))
	return pgx.BeginFunc(ctx, to, func(tx pgx.Tx) error {
		var disable, enable string
		if err := tx.QueryRow(ctx, `
			select string_agg(format('alter table %s disable trigger %I', tgrelid::regclass, tgname), '; '),
			       string_agg(format('alter table %s enable %s trigger %I', tgrelid::regclass,
			         case tgenabled when 'A' then 'always' else 'replica' end, tgname), '; ')
			  from pg_trigger
			 where not tgisinternal and tgparentid = 0 and tgenabled in ('A', 'R')`).Scan(&disable, &enable); err != nil {
			return fmt.Errorf("read the triggers that fire in each session: %w", err)
		}
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica; `+disable+`; truncate table `+strings.Join(tables, ", ")); err != nil {
			return fmt.Errorf("empty the main build's tables: %w", err)
		}
		for _, table := range tables {
			shared := slices.DeleteFunc(taken[table], func(column string) bool { return !slices.Contains(held[table], column) })
			if len(shared) == 0 {
				continue
			}
			columns := strings.Join(shared, ", ")
			var rows bytes.Buffer
			if _, err := from.PgConn().CopyTo(ctx, &rows, `copy (select `+columns+` from `+table+`) to stdout`); err != nil {
				return fmt.Errorf("read the rows of %s: %w", table, err)
			}
			if _, err := to.PgConn().CopyFrom(ctx, &rows, `copy `+table+` (`+columns+`) from stdin`); err != nil {
				return fmt.Errorf("store the rows of %s at the main build's schema: %w", table, err)
			}
		}
		var sequences []string
		var values []int64
		if err := from.QueryRow(ctx, `
			select array_agg(format('%I.%I', schemaname, sequencename) order by sequencename), array_agg(last_value order by sequencename)
			  from pg_sequences where schemaname = 'public' and last_value is not null`).Scan(&sequences, &values); err != nil {
			return fmt.Errorf("read the sequences: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			select setval(name::regclass, value) from unnest($1::text[], $2::bigint[]) sequences (name, value)
			 where to_regclass(name) is not null`, sequences, values); err != nil {
			return fmt.Errorf("set the sequences: %w", err)
		}
		_, err := tx.Exec(ctx, enable)
		return err
	})
}

// requireContentCutoverKeysOwed fails unless the candidate served rows without keys while the key fill waited.
func requireContentCutoverKeysOwed(t *testing.T, databaseURL string) {
	t.Helper()
	if err := contentCutoverConnect(t.Context(), databaseURL, func(connection *pgx.Conn) error {
		var paused bool
		if err := connection.QueryRow(t.Context(), `select paused from key_fill_control`).Scan(&paused); err != nil {
			return err
		}
		if !paused {
			t.Error("the key fill runs after the migration of stored rows, want it to wait")
		}
		for table, key := range map[string]string{"artifact_versions": "project_key", "asks": "project_key", "comments": "project_key", "events": "subject_project", "messages": "project_key"} {
			var owed int
			if err := connection.QueryRow(t.Context(), `select count(*) from `+table+` where `+key+` is null`).Scan(&owed); err != nil {
				return err
			}
			if owed == 0 {
				t.Errorf("no row of %s is without its key, so the comparison met none", table)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("read the keys that the candidate's database owes: %v", err)
	}
}

func contentCutoverStartFixture(t *testing.T) {
	t.Helper()
	binary := os.Getenv("CONTENT_CUTOVER_API_FIXTURE_BINARY")
	if binary == "" {
		return
	}
	if strings.TrimSpace(os.Getenv(contentCutoverFixtureVariable)) != "" {
		t.Fatal("the declared API fixture and an external fixture URL cannot both own the content comparison")
	}
	directory := t.TempDir()
	output := filepath.Join(directory, "fixture.env")
	cmd := exec.Command(binary, "-test.run=^TestContentCutoverFixtureService$", "-test.timeout=55s", "-test.v")
	cmd.Dir = filepath.Join("..", "..", "internal", "dispatch", "api")
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if name != "TEST_SRCDIR" && name != "TEST_WORKSPACE" && name != "RUNFILES_DIR" {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, "DISPATCH_CONTENT_CUTOVER_FIXTURE_ENV_FILE="+output, "DISPATCH_TEST_LAZY_TEMPLATES=1", "GO_TEST_WRAP=0")
	fixture := cmdtest.Start(t, "the content comparison API fixture", cmd)
	prefix := "content cutover fixture ready:"
	testwait.UntilChanged(t, "the declared API fixture to publish its loopback address", func() (string, bool, <-chan struct{}) {
		text, changed := fixture.Output.Snapshot()
		select {
		case <-fixture.Exited:
			t.Fatalf("the API fixture exited before readiness:\n%s", text)
		default:
		}
		return text, strings.Contains(text, prefix), changed
	})
	raw, err := os.ReadFile(output)
	if err != nil {
		t.Fatalf("read the API fixture address: %v", err)
	}
	address, found := strings.CutPrefix(strings.TrimSpace(string(raw)), contentCutoverFixtureVariable+"=")
	if !found {
		t.Fatalf("the API fixture wrote no address: %q", raw)
	}
	t.Setenv(contentCutoverFixtureVariable, address)
	t.Cleanup(func() {
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, address+"/shutdown", nil)
		if err != nil {
			t.Error(err)
			return
		}
		response, err := dispatchTestClient.Do(request)
		if err != nil {
			t.Errorf("shut down the API fixture: %v", err)
			return
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusNoContent {
			t.Errorf("the API fixture shutdown answered %d", response.StatusCode)
		}
		testwait.Receive(t, "the API fixture to end after shutdown", fixture.Exited)
		if !fixture.Cmd.ProcessState.Success() {
			t.Errorf("the API fixture failed:\n%s", fixture.Output.String())
		}
	})
}

func contentCutoverFixtureURL(t *testing.T) string {
	t.Helper()
	raw := strings.TrimSpace(os.Getenv(contentCutoverFixtureVariable))
	parsed, err := url.Parse(raw)
	if err != nil || parsed == nil || parsed.Scheme != "http" || parsed.Host == "" || parsed.User != nil {
		t.Fatalf("%s must name the running API census fixture's loopback HTTP service, got %q (%v)", contentCutoverFixtureVariable, raw, err)
	}
	host := parsed.Hostname()
	ip := net.ParseIP(host)
	if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		t.Fatalf("%s must be loopback: the seed request carries a disposable database URL", contentCutoverFixtureVariable)
	}
	return strings.TrimRight(raw, "/")
}

func contentCutoverLoadFixture(t *testing.T, base, databaseURL string) contentCutoverFixture {
	t.Helper()
	body, err := json.Marshal(map[string]string{"database_url": databaseURL})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+"/seed", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		t.Fatalf("seed the full mounted content census: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		answer, _ := io.ReadAll(response.Body)
		t.Fatalf("the content census fixture answered %d: %s", response.StatusCode, answer)
	}
	var fixture contentCutoverFixture
	decoder := json.NewDecoder(response.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&fixture); err != nil {
		t.Fatalf("decode the content census fixture: %v", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		t.Fatalf("the content census fixture must answer exactly one JSON object: %v", err)
	}
	contentCutoverRequireCensus(t, fixture)
	return fixture
}

func contentCutoverRequireCensus(t *testing.T, fixture contentCutoverFixture) {
	t.Helper()
	if len(fixture.Cases) == 0 || len(fixture.Routes) == 0 {
		t.Fatal("the mounted content census has no cases or routes")
	}
	held := make(map[string]bool, len(fixture.Routes))
	for _, route := range fixture.Routes {
		if _, exists := held[route]; exists || !strings.Contains(route, " /api/v") {
			t.Fatalf("the mounted content census has a duplicate or invalid route %q", route)
		}
		held[route] = false
	}
	names := map[string]bool{}
	for _, drive := range fixture.Cases {
		if drive.Name == "" || names[drive.Name] || drive.Method == "" || !strings.HasPrefix(drive.Path, "/api/v") || drive.Status < 200 || drive.Status >= 500 {
			t.Fatalf("the mounted content census has an invalid case: %+v", drive)
		}
		names[drive.Name] = true
		_, declared := held[drive.Route]
		if !strings.HasPrefix(drive.Route, drive.Method+" ") || declared == drive.Setup {
			t.Fatalf("case %s names no matching mounted route or marks an owned route as setup: %s", drive.Name, drive.Route)
		}
		if !drive.Setup && drive.Status >= http.StatusOK && drive.Status < http.StatusMultipleChoices {
			held[drive.Route] = true
		}
		if contentCutoverRestoreRoute(drive.Route) && drive.Status == http.StatusConflict {
			if len(drive.Volatile) != 0 || drive.Keyword || len(drive.Capture) != 0 {
				t.Fatalf("restore case %s must compare its exact refusal body without normalization", drive.Name)
			}
			held[drive.Route] = true
		}
	}
	for route, driven := range held {
		if !driven {
			t.Fatalf("mounted content route %s has no executable drive", route)
		}
	}
	for key := range fixture.Env {
		switch key {
		case "DATABASE_URL", "DISPATCH_PORT", "DISPATCH_LISTEN_HOST", "DISPATCH_LISTEN_FD", "DISPATCH_SIGNING_KEY", "DISPATCH_NATS_DISABLED", "NATS_URLS":
			t.Fatalf("the content fixture cannot override the comparison's %s", key)
		}
	}
	t.Logf("mounted content census: %d routes, %d behavioral cases", len(fixture.Routes), len(fixture.Cases))
}

func contentCutoverCompareClones(t *testing.T, builds *namedBuildRun, seed contentCutoverSeed, state contentCutoverState) {
	t.Helper()
	stateSeed := seed.built
	if state.private {
		stateSeed = storetest.Built{
			Key:  seed.built.Key + "/unrelated-private",
			From: &seed.built,
			Build: func(ctx context.Context, databaseURL string) error {
				return contentCutoverConnect(ctx, databaseURL, func(connection *pgx.Conn) error {
					if _, err := connection.Exec(ctx, `
						insert into people (email, member_kind) values ('cutover-other@example.com', 'full') on conflict do nothing;
						insert into projects (key, name, default_assignee, owner, visibility)
						values ('CUTOTHER', 'Unrelated private project', 'cutover-other@example.com', 'cutover-other@example.com', 'private')
					`); err != nil {
						return fmt.Errorf("seed the unrelated private project: %w", err)
					}
					if seed.sockets {
						if _, err := connection.Exec(ctx, `update projects set owner = 'cutover-other@example.com', visibility = 'private' where key = 'CUTPRIVATE'`); err != nil {
							return fmt.Errorf("hide the parent-write target: %w", err)
						}
					}
					return nil
				})
			},
		}
	}
	var baseline contentCutoverObservation
	for _, role := range []buildRole{baselineBuild, headBuild} {
		opened := stateSeed
		if role == headBuild && state.filled && seed.mainSchema {
			opened = contentCutoverFilled(stateSeed)
		}
		database := storetest.OpenBuilt(t, opened)
		databaseURL := database.Pool.Config().ConnString()
		database.Pool.Close()
		drives := slices.Clone(seed.fixture.Cases)
		if seed.sockets && state.private {
			drives = append(drives, contentCutoverHiddenWrites(seed.fixture.Values)...)
		}
		observation := contentCutoverRun(t, builds, role, databaseURL, *seed.fixture, drives, seed.sockets)
		if role == baselineBuild {
			baseline = observation
			continue
		}
		for index, drive := range drives {
			contentCutoverSameAnswer(t, state.String()+"/"+drive.Name, drive, baseline.Answers[index], observation.Answers[index])
		}
		if !reflect.DeepEqual(baseline.Frames, observation.Frames) || !slices.Equal(baseline.Room, observation.Room) || !maps.Equal(baseline.Reads, observation.Reads) {
			t.Errorf("%s socket behavior differs: main frames=%s room=%q reads=%v; candidate frames=%s room=%q reads=%v", state,
				baseline.Frames, baseline.Room, baseline.Reads, observation.Frames, observation.Room, observation.Reads)
		}
		if !state.filled {
			requireContentCutoverKeysOwed(t, databaseURL)
		}
	}
}

func contentCutoverRun(t *testing.T, builds *namedBuildRun, role buildRole, databaseURL string, fixture contentCutoverFixture, drives []contentCutoverCase, sockets bool) contentCutoverObservation {
	t.Helper()
	proxy, recorded := contentCutoverRecordSQL(t, databaseURL)
	options := dispatchOptions{Env: maps.Clone(fixture.Env)}
	if !sockets {
		if options.Env == nil {
			options.Env = map[string]string{}
		}
		reservation, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("reserve the content comparison's HTTP address: %v", err)
		}
		options.BindPort = reservation.Addr().(*net.TCPAddr).Port
		if err := reservation.Close(); err != nil {
			t.Fatal(err)
		}
		origin := "http://127.0.0.1:" + strconv.Itoa(options.BindPort)
		if previous := options.Env["DISPATCH_PROOF_ORIGINS"]; previous != "" {
			options.Env["DISPATCH_PROOF_ORIGINS"] = previous + "," + origin
		} else {
			options.Env["DISPATCH_PROOF_ORIGINS"] = origin
		}
	}
	process := builds.start(t, role, proxy, options)
	defer stopProcess(t, process)
	builds.build(t, role).requireRecordedBinary(t)
	values := maps.Clone(fixture.Values)
	if values == nil {
		values = map[string]string{}
	}
	captured := map[string]any{}
	observation := contentCutoverObservation{}
	for _, drive := range drives {
		path := contentCutoverExpand(t, drive.Path, values)
		body := contentCutoverExpand(t, drive.Body, values)
		header := drive.Headers.Clone()
		if len(header) == 0 {
			header = asUser(dispatchTestLogin)
		}
		for key, entries := range header {
			for index, value := range entries {
				header[key][index] = contentCutoverExpand(t, value, values)
			}
		}
		if !sockets {
			fresh := contentCutoverFreshHeaders(t, drive.Name, drive.Method, process.url(path))
			for key, entries := range fresh {
				header[http.CanonicalHeaderKey(key)] = entries
			}
			if fresh.Get("Authorization") != "" {
				header.Del("X-Dispatch-User")
			}
		}
		var restoreFinished func(httpAnswer)
		if contentCutoverRestoreRoute(drive.Route) && drive.Status == http.StatusConflict {
			restoreFinished = contentCutoverRestoreControl(t, builds, role, process, databaseURL, path)
		}
		answer := process.send(t, drive.Method, path, body, header)
		contentCutoverKeep(t, builds, role, drive.Method, path, answer)
		if answer.status != drive.Status {
			t.Fatalf("%s %s: %s %s answered %s, want independently specified status %d", role.name, drive.Name, drive.Method, path, answer, drive.Status)
		}
		if restoreFinished != nil {
			restoreFinished(answer)
		}
		if len(drive.Capture) != 0 {
			var decoded any
			if err := json.Unmarshal(answer.body, &decoded); err != nil {
				t.Fatalf("decode captures for %s: %v", drive.Name, err)
			}
			for name, path := range drive.Capture {
				value, ok := contentCutoverAt(decoded, strings.Split(path, "."))
				if !ok || value == nil {
					t.Fatalf("%s captures absent member %s", drive.Name, path)
				}
				switch value := value.(type) {
				case string:
					values[name] = value
				case float64:
					values[name] = strconv.FormatFloat(value, 'f', -1, 64)
				default:
					t.Fatalf("%s captures nonscalar member %s", drive.Name, path)
				}
				if values[name] == "" {
					t.Fatalf("%s captures empty member %s", drive.Name, path)
				}
				captured[name] = value
			}
		}
		observation.Answers = append(observation.Answers, answer)
	}
	for index, drive := range drives {
		observation.Answers[index].body = contentCutoverCanonical(t, drive, observation.Answers[index].body, captured)
	}
	if sockets {
		observation.Frames, observation.Room, observation.Reads = contentCutoverSockets(t, process, databaseURL, fixture.Values, recorded)
	}
	if failures := recorded.problems(); len(failures) != 0 {
		t.Fatalf("the %s process's SQL recording was incomplete: %v", role.name, failures)
	}
	return observation
}

func contentCutoverRestoreRoute(route string) bool {
	return route == "POST /api/v1/artifacts/{id}/restores" || route == "POST /api/v2/artifacts/{id}/restores"
}

func contentCutoverRestoreControl(t *testing.T, builds *namedBuildRun, role buildRole, process *dispatchProcess, databaseURL, path string) func(httpAnswer) {
	t.Helper()
	target := strings.TrimSuffix(strings.Split(path, "?")[0], "/restores")
	parts := strings.Split(strings.Trim(target, "/"), "/")
	if len(parts) != 4 || parts[2] != "artifacts" {
		t.Fatalf("the restore case names no artifact path: %s", path)
	}
	id := parts[3]
	connection, err := pgx.Connect(t.Context(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connection.Close(context.Background()) })
	state := func() string {
		t.Helper()
		var value string
		if err := connection.QueryRow(t.Context(), `
			select concat_ws(E'\n',
				(select to_jsonb(a)::text from artifacts a where a.id = $1::uuid),
				(select string_agg(to_jsonb(d)::text, ',' order by d.artifact_id) from artifact_deletions d where d.artifact_id = $1::uuid),
				(select string_agg(to_jsonb(v)::text, ',' order by v.number) from artifact_versions v where v.artifact_id = $1::uuid),
				(select string_agg(to_jsonb(u)::text, ',' order by u.version) from doc_updates u where u.artifact_id = $1::uuid),
				(select string_agg(to_jsonb(k)::text, ',' order by k.id) from asks k where k.artifact_id = $1::uuid or k.block_artifact_id = $1::uuid),
				(select string_agg(to_jsonb(n)::text, ',' order by n.id) from graph_nodes n where n.kind = 'artifact' and n.id = (select ref_key from artifacts where id = $1::uuid)),
				(select count(*)::text from events))
		`, id).Scan(&value); err != nil {
			t.Fatalf("read the restore's domain state: %v", err)
		}
		return value
	}
	read := func() httpAnswer {
		t.Helper()
		answer := process.send(t, http.MethodGet, target, "", asUser(dispatchTestLogin))
		contentCutoverKeep(t, builds, role, http.MethodGet, target, answer)
		if answer.status != http.StatusOK {
			t.Fatalf("restore control GET %s answered %s, want successful 200 on that same artifact", target, answer)
		}
		return answer
	}
	beforeRead := read()
	before := state()
	return func(answer httpAnswer) {
		t.Helper()
		if answer.status != http.StatusConflict || answer.code() != "RESTORE_NOT_AVAILABLE" {
			t.Fatalf("restore %s answered %s, want exactly 409 RESTORE_NOT_AVAILABLE", path, answer)
		}
		afterRead := read()
		if after := state(); after != before {
			t.Fatalf("restore %s changed domain state:\nbefore: %s\nafter: %s", path, before, after)
		}
		drive := contentCutoverCase{Name: "the same artifact before and after its refused restore", Route: "GET " + target}
		beforeRead.body = contentCutoverCanonical(t, drive, beforeRead.body, nil)
		afterRead.body = contentCutoverCanonical(t, drive, afterRead.body, nil)
		contentCutoverSameAnswer(t, drive.Name, drive, beforeRead, afterRead)
		if err := connection.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

func contentCutoverFreshHeaders(t *testing.T, name, method, target string) http.Header {
	t.Helper()
	body, err := json.Marshal(map[string]string{"name": name, "method": method, "url": target})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, contentCutoverFixtureURL(t)+"/headers", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		t.Fatalf("refresh the real process request's fixture credential for %s: %v", name, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		answer, _ := io.ReadAll(response.Body)
		t.Fatalf("the fixture's credential refresh for %s answered %d: %s", name, response.StatusCode, answer)
	}
	var header http.Header
	if err := json.NewDecoder(response.Body).Decode(&header); err != nil {
		t.Fatalf("decode fresh headers for %s: %v", name, err)
	}
	return header
}

func contentCutoverKeep(t *testing.T, builds *namedBuildRun, role buildRole, method, path string, answer httpAnswer) {
	t.Helper()
	build := builds.build(t, role)
	digest := sha256.Sum256(answer.body)
	record := namedAnswer{Sequence: len(builds.answers) + 1, Role: role.name, Commit: build.Commit, Method: method, Path: path,
		Status: answer.status, ContentType: answer.header.Get("Content-Type"), BodySHA256: hex.EncodeToString(digest[:])}
	if builds.evidence != "" {
		record.File = filepath.Join("answers", fmt.Sprintf("%04d-%s.http", record.Sequence, role.name))
		if err := os.WriteFile(filepath.Join(builds.evidence, record.File), rawAnswer(answer), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	builds.answers = append(builds.answers, record)
}

func contentCutoverExpand(t *testing.T, text string, values map[string]string) string {
	t.Helper()
	for {
		start := strings.Index(text, "${")
		if start < 0 {
			return text
		}
		end := strings.IndexByte(text[start+2:], '}')
		if end < 0 {
			t.Fatalf("request has an unclosed fixture value in %q", text)
		}
		end += start + 2
		name := text[start+2 : end]
		value, ok := values[name]
		if !ok {
			t.Fatalf("request names unbound fixture value %q in %q", name, text)
		}
		text = text[:start] + value + text[end+1:]
	}
}

func contentCutoverAt(value any, path []string) (any, bool) {
	if len(path) == 0 {
		return value, true
	}
	switch value := value.(type) {
	case map[string]any:
		child, ok := value[path[0]]
		if !ok {
			return nil, false
		}
		return contentCutoverAt(child, path[1:])
	case []any:
		index, err := strconv.Atoi(path[0])
		if err == nil && index >= 0 && index < len(value) {
			return contentCutoverAt(value[index], path[1:])
		}
	}
	return nil, false
}

func contentCutoverDrop(value any, path []string) {
	if len(path) == 0 {
		return
	}
	switch value := value.(type) {
	case map[string]any:
		if path[0] == "*" {
			for key, child := range value {
				if len(path) == 1 {
					delete(value, key)
				} else {
					contentCutoverDrop(child, path[1:])
				}
			}
		} else if len(path) == 1 {
			delete(value, path[0])
		} else {
			contentCutoverDrop(value[path[0]], path[1:])
		}
	case []any:
		if path[0] == "*" {
			for _, child := range value {
				contentCutoverDrop(child, path[1:])
			}
		} else if index, err := strconv.Atoi(path[0]); err == nil && index >= 0 && index < len(value) {
			contentCutoverDrop(value[index], path[1:])
		}
	}
}

func contentCutoverCanonical(t *testing.T, drive contentCutoverCase, raw []byte, captured map[string]any) []byte {
	t.Helper()
	if contentCutoverRestoreRoute(drive.Route) && drive.Status == http.StatusConflict {
		return slices.Clone(raw)
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		if len(drive.Volatile) != 0 || drive.Keyword || len(drive.Capture) != 0 {
			t.Fatalf("%s requires JSON normalization but answered %q: %v", drive.Name, raw, err)
		}
		return raw
	}
	for _, path := range drive.Volatile {
		contentCutoverDrop(value, strings.Split(path, "."))
	}
	value = contentCutoverReplaceCaptured(value, captured)
	if drive.Keyword {
		object, ok := value.(map[string]any)
		if !ok {
			t.Fatalf("%s keyword response is not an object", drive.Name)
		}
		key := "results"
		if strings.HasPrefix(drive.Path, "/api/v2/") {
			key = "items"
		}
		items, ok := object[key].([]any)
		if !ok || len(items) == 0 {
			t.Fatalf("%s returned no real keyword hits: %s", drive.Name, raw)
		}
		for _, item := range items {
			row, ok := item.(map[string]any)
			if !ok || row["id"] == nil || row["kind"] == nil {
				t.Fatalf("%s returned an invalid keyword hit: %v", drive.Name, item)
			}
			delete(row, "rank")
		}
		slices.SortFunc(items, func(a, b any) int {
			left, _ := json.Marshal(a)
			right, _ := json.Marshal(b)
			return bytes.Compare(left, right)
		})
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func contentCutoverReplaceCaptured(value any, captured map[string]any) any {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			typed[key] = contentCutoverReplaceCaptured(child, captured)
		}
	case []any:
		for index, child := range typed {
			typed[index] = contentCutoverReplaceCaptured(child, captured)
		}
	case string:
		for _, name := range slices.Sorted(maps.Keys(captured)) {
			if original, ok := captured[name].(string); ok && original != "" {
				typed = strings.ReplaceAll(typed, original, "${"+name+"}")
			}
		}
		return typed
	case float64:
		for _, name := range slices.Sorted(maps.Keys(captured)) {
			if original, ok := captured[name].(float64); ok && original == typed {
				return "${" + name + "}"
			}
		}
	}
	return value
}

func contentCutoverSameAnswer(t *testing.T, name string, drive contentCutoverCase, baseline, candidate httpAnswer) {
	t.Helper()
	for _, header := range []string{"Content-Type", "Content-Disposition", "Cache-Control", "Vary"} {
		if baseline.header.Get(header) != candidate.header.Get(header) {
			t.Errorf("%s %s differs: main %q, candidate %q", name, header, baseline.header.Get(header), candidate.header.Get(header))
		}
	}
	if baseline.status != candidate.status || !bytes.Equal(baseline.body, candidate.body) {
		t.Errorf("%s (%s) differs outside its declared volatile fields %v and keyword order/score=%t:\nmain: %s\ncandidate: %s", name, drive.Route, drive.Volatile, drive.Keyword, baseline, candidate)
	}
}

func contentCutoverListener(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && (r.URL.Path == "/v1/registry/"+contentCutoverSession || r.URL.Path == "/v1/sessions"):
			row := `{"session_id":"` + contentCutoverSession + `","title":"Cutover","state":"live","capabilities":["aside","btw","steer"],"last_seen":1790000000000}`
			if r.URL.Path == "/v1/sessions" {
				row = "[" + row + "]"
			}
			_, _ = io.WriteString(w, row)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var body struct {
				TargetSession string `json:"target_session"`
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.TargetSession != contentCutoverSession {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = fmt.Fprintf(w, `{"event_id":"cutover-envelope","recipient":%q}`, contentCutoverSession)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func seedContentCutover(t *testing.T, process *dispatchProcess, databaseURL string) contentCutoverFixture {
	t.Helper()
	process.createProject(t, "CUT", "Public cutover")
	process.createProject(t, "CUTPRIVATE", "A parent that will be hidden")
	issue, document := createCensusIssue(t, process, "CUT", "Cutoverneedle public issue", contentCutoverSpec)
	hidden, _ := createCensusIssue(t, process, "CUTPRIVATE", "Hidden parent cutover marker", "# Hidden parent\n")
	id := func(body []byte) string {
		t.Helper()
		var row struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(body, &row); err != nil || row.ID == "" {
			t.Fatalf("read the seeded row ID: %v: %s", err, body)
		}
		return row.ID
	}
	comment := id(process.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", `{"body":"Cutoverneedle comment before correction."}`, http.StatusCreated))
	process.call(t, http.MethodPatch, "/api/v1/comments/"+comment, `{"body":"Cutoverneedle corrected comment."}`, http.StatusOK)
	process.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", encodeJSON(t, map[string]string{"body": "Cutoverneedle reply.", "in_reply_to": comment}), http.StatusCreated)
	message := id(censusAgentCall(t, process, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{
		"body": "Cutoverneedle message.", "actor": map[string]string{"kind": "session", "id": contentCutoverSession},
	}, http.StatusCreated))
	ask := id(process.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", `{"question":"Cutoverneedle: keep the same answer?","options":[{"label":"Yes"},{"label":"No"}]}`, http.StatusCreated))
	projectDocument := censusProjectDocument(t, process, "CUT", "guide.md", "# Cutoverneedle guide\n\nPublic project words.\n")
	projectComment := id(process.call(t, http.MethodPost, "/api/v1/artifacts/"+projectDocument+"/comments", `{"body":"Cutoverneedle project document comment."}`, http.StatusCreated))
	projectAsk := id(process.call(t, http.MethodPost, "/api/v1/artifacts/"+projectDocument+"/asks", `{"question":"Cutoverneedle project document question?","options":[{"label":"Yes"},{"label":"No"}]}`, http.StatusCreated))
	censusAgentCall(t, process, http.MethodPost, "/api/v1/issues/"+issue+"/handoffs/planning", map[string]any{
		"body": `{"plan":"Cutoverneedle handoff"}`, "actor": map[string]string{"kind": "session", "id": contentCutoverSession},
	}, http.StatusCreated)
	process.call(t, http.MethodPut, "/api/v1/me/issues/"+issue+"/state", `{"pinned":true}`, http.StatusOK)
	process.call(t, http.MethodPut, "/api/v1/me/documents/"+document+"/read", `{"version":1}`, http.StatusOK)
	process.call(t, http.MethodPut, "/api/v1/me/agents/"+contentCutoverSession+"/state", `{"pinned":true}`, http.StatusOK)
	connection, err := pgx.Connect(t.Context(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close(context.Background())
	for _, artifact := range []string{document, projectDocument} {
		settledDocument(t, t.Context(), process, connection, artifact)
	}
	process.call(t, http.MethodGet, "/api/v1/agents", "", http.StatusOK)
	testwait.Until(t, "the baseline corpus's search queue to drain", func() (int, bool) {
		var pending int
		if err := connection.QueryRow(t.Context(), `select count(*) from search_items_queue`).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		return pending, pending == 0
	})
	values := map[string]string{"issue": issue, "document": document, "hidden": hidden, "comment": comment, "message": message, "ask": ask,
		"guide": projectDocument, "project_comment": projectComment, "project_ask": projectAsk, "session": contentCutoverSession}
	fixture := contentCutoverFixture{Env: map[string]string{}, Values: values}
	get := func(route, path string, volatile ...string) {
		fixture.Cases = append(fixture.Cases, contentCutoverCase{Name: route, Route: "GET " + route, Method: http.MethodGet, Path: path, Status: http.StatusOK, Volatile: volatile})
	}
	for _, row := range [][2]string{
		{"/api/v1/issues/{key}/comments", "/api/v1/issues/${issue}/comments"},
		{"/api/v2/issues/{key}/comments", "/api/v2/issues/${issue}/comments"},
		{"/api/v1/comments/{id}", "/api/v1/comments/${comment}"},
		{"/api/v2/comments/{id}", "/api/v2/comments/${comment}?include=blocks"},
		{"/api/v1/comments/{id}/blocks", "/api/v1/comments/${comment}/blocks"},
		{"/api/v2/comments/{id}/body", "/api/v2/comments/${comment}/body"},
		{"/api/v1/comments/{id}/history", "/api/v1/comments/${comment}/history"},
		{"/api/v2/comments/{id}/corrections", "/api/v2/comments/${comment}/corrections"},
		{"/api/v1/comments/{id}/followers", "/api/v1/comments/${comment}/followers"},
		{"/api/v1/issues/{key}/messages", "/api/v1/issues/${issue}/messages"},
		{"/api/v2/issues/{key}/messages", "/api/v2/issues/${issue}/messages"},
		{"/api/v1/messages/{id}", "/api/v1/messages/${message}"},
		{"/api/v2/messages/{id}", "/api/v2/messages/${message}?include=blocks"},
		{"/api/v1/messages/{id}/blocks", "/api/v1/messages/${message}/blocks"},
		{"/api/v1/issues/{key}/asks", "/api/v1/issues/${issue}/asks?thread=1"},
		{"/api/v2/issues/{key}/asks", "/api/v2/issues/${issue}/asks?include=thread&limit=10"},
		{"/api/v1/asks/{id}", "/api/v1/asks/${ask}"},
		{"/api/v2/asks/{id}", "/api/v2/asks/${ask}?include=thread"},
		{"/api/v1/asks/{id}/followers", "/api/v1/asks/${ask}/followers"},
		{"/api/v1/issues/{key}/artifacts", "/api/v1/issues/${issue}/artifacts"},
		{"/api/v2/issues/{key}/artifacts", "/api/v2/issues/${issue}/artifacts?include=text,blocks&limit=10"},
		{"/api/v1/artifacts/{id}", "/api/v1/artifacts/${document}"},
		{"/api/v2/artifacts/{id}", "/api/v2/artifacts/${document}?include=text,blocks"},
		{"/api/v1/artifacts/{id}/text", "/api/v1/artifacts/${document}/text?blocks=true"},
		{"/api/v1/artifacts/{id}/blocks", "/api/v1/artifacts/${document}/blocks"},
		{"/api/v1/artifacts/{id}/versions/{number}", "/api/v1/artifacts/${document}/versions/1"},
		{"/api/v2/artifacts/{id}/versions/{number}", "/api/v2/artifacts/${document}/versions/1?include=blocks"},
		{"/api/v2/artifacts/{id}/versions", "/api/v2/artifacts/${document}/versions"},
		{"/api/v1/issues/{key}/artifacts/{slug}", "/api/v1/issues/${issue}/artifacts/spec"},
		{"/api/v1/issues/{key}/artifacts/{slug}/text", "/api/v1/issues/${issue}/artifacts/spec/text"},
		{"/api/v1/issues/{key}/artifacts/{slug}/blocks", "/api/v1/issues/${issue}/artifacts/spec/blocks"},
		{"/api/v1/issues/{key}/artifacts/{slug}/versions/{number}", "/api/v1/issues/${issue}/artifacts/spec/versions/1"},
		{"/api/v1/projects/{key}/artifacts", "/api/v1/projects/CUT/artifacts"},
		{"/api/v2/projects/{key}/artifacts", "/api/v2/projects/CUT/artifacts?include=text,blocks&limit=10"},
		{"/api/v1/artifacts/{id}/comments", "/api/v1/artifacts/${guide}/comments"},
		{"/api/v2/artifacts/{id}/comments", "/api/v2/artifacts/${guide}/comments"},
		{"/api/v1/artifacts/{id}/asks", "/api/v1/artifacts/${guide}/asks"},
		{"/api/v2/artifacts/{id}/asks", "/api/v2/artifacts/${guide}/asks?include=thread&limit=10"},
		{"/api/v1/artifacts/{id}/events", "/api/v1/artifacts/${guide}/events"},
		{"/api/v2/artifacts/{id}/events", "/api/v2/artifacts/${guide}/events"},
		{"/api/v1/artifacts/{id}/reviews", "/api/v1/artifacts/${guide}/reviews"},
		{"/api/v1/issues/{key}/events", "/api/v1/issues/${issue}/events"},
		{"/api/v2/issues/{key}/events", "/api/v2/issues/${issue}/events"},
		{"/api/v1/events/log", "/api/v1/events/log?after=0"},
		{"/api/v2/events", "/api/v2/events?after=0"},
		{"/api/v2/events/pages", "/api/v2/events/pages?issue=${issue}"},
		{"/api/v1/issues/{key}/handoffs", "/api/v1/issues/${issue}/handoffs"},
		{"/api/v2/issues/{key}/handoffs", "/api/v2/issues/${issue}/handoffs"},
		{"/api/v1/issues/{key}/handoffs/{phase}/latest", "/api/v1/issues/${issue}/handoffs/planning/latest"},
		{"/api/v1/agents/known", "/api/v1/agents/known?id=${session}"},
		{"/api/v2/known-sessions", "/api/v2/known-sessions?id=${session}"},
		{"/api/v1/agents/{session_id}/messages", "/api/v1/agents/${session}/messages"},
		{"/api/v2/agents/{session_id}/messages", "/api/v2/agents/${session}/messages"},
		{"/api/v1/me/state", "/api/v1/me/state"},
		{"/api/v1/me/agents/state", "/api/v1/me/agents/state"},
		{"/api/v1/me/documents/{id}/read", "/api/v1/me/documents/${document}/read"},
		{"/api/v1/me/asks/waiting-count", "/api/v1/me/asks/waiting-count"},
		{"/api/v2/me/asks/waiting-count", "/api/v2/me/asks/waiting-count"},
		{"/api/v1/me/asks/by-session", "/api/v1/me/asks/by-session"},
		{"/api/v1/me/answers", "/api/v1/me/answers"},
		{"/api/v1/me/agreements", "/api/v1/me/agreements"},
		{"/api/v2/me/marks", "/api/v2/me/marks?kind=issue"},
		{"/api/v1/projects/{key}/architecture-sources", "/api/v1/projects/CUT/architecture-sources"},
		{"/api/v1/projects/{key}/results", "/api/v1/projects/CUT/results?commit=0123456789abcdef0123456789abcdef01234567"},
		{"/api/v1/projects/{key}/plans", "/api/v1/projects/CUT/plans"},
	} {
		get(row[0], row[1])
	}
	for _, version := range []string{"1", "2"} {
		path := "/api/v" + version + "/projects/CUT/architecture"
		fixture.Cases = append(fixture.Cases, contentCutoverCase{Name: path + "/no-source", Route: "GET /api/v" + version + "/projects/{key}/architecture",
			Method: http.MethodGet, Path: path, Status: http.StatusNotFound})
	}
	for _, path := range []string{"/api/v1/search?q=Cutoverneedle&project=CUT&limit=200", "/api/v1/search/results?q=Cutoverneedle&project=CUT&limit=200&keywords_only=true", "/api/v2/search-results?q=Cutoverneedle&project=CUT&limit=200&keywords_only=true"} {
		fixture.Cases = append(fixture.Cases, contentCutoverCase{Name: path, Route: "GET " + strings.Split(path, "?")[0], Method: http.MethodGet, Path: path,
			Status: http.StatusOK, Volatile: []string{"took_ms", "search_id"}, Keyword: true})
	}
	fixture.Cases = append(fixture.Cases, contentCutoverRunsAbout("CUT-999999")...)
	for _, drive := range fixture.Cases {
		fixture.Routes = append(fixture.Routes, drive.Route)
	}
	return fixture
}

// contentCutoverRunsAbout starts a command bar run from the page of each issue and reads it back. The server records the
// issue that a page names without looking it up, so an issue that does not exist or that the caller cannot see stops no
// run.
func contentCutoverRunsAbout(issues ...string) []contentCutoverCase {
	var drives []contentCutoverCase
	for _, issue := range issues {
		run := "run_" + issue
		drives = append(drives, contentCutoverCase{Name: "a run from the page of " + issue, Route: "POST /api/v2/going-runs", Method: http.MethodPost, Path: "/api/v2/going-runs",
			Body: `{"words":"Which way now?","context":{"path":"/issues/` + issue + `","issue":"` + issue + `"}}`, Status: http.StatusCreated,
			Volatile: []string{"created_at"}, Capture: map[string]string{run: "id"}},
			contentCutoverCase{Name: "the run from the page of " + issue + ", read back", Route: "GET /api/v2/going-runs/{id}", Method: http.MethodGet,
				Path: "/api/v2/going-runs/${" + run + "}", Status: http.StatusOK, Volatile: []string{"created_at"}})
	}
	return drives
}

func contentCutoverHiddenWrites(values map[string]string) []contentCutoverCase {
	drives := contentCutoverRunsAbout(values["hidden"], "CUTPRIVATE-999999")
	for _, version := range []string{"1", "2"} {
		for _, collection := range []string{"comments", "messages", "asks", "artifacts"} {
			for _, body := range []string{"{", `{}`, `{"body":"must not be stored","question":"must not be stored","name":"hidden-write.md","content":"must not be stored"}`} {
				for _, target := range []string{values["hidden"], "CUTPRIVATE-999999"} {
					path := "/api/v" + version + "/issues/" + target + "/" + collection
					drives = append(drives, contentCutoverCase{Name: path + "/" + body, Route: "POST /api/v" + version + "/issues/{key}/" + collection,
						Method: http.MethodPost, Path: path, Body: body, Status: http.StatusNotFound,
						Headers: asKeyed(dispatchTestLogin, fmt.Sprintf("cutover-hidden-%s-%s-%d-%s", version, collection, len(body), target))})
				}
			}
		}
	}
	return drives
}

func contentCutoverSockets(t *testing.T, process *dispatchProcess, databaseURL string, values map[string]string, recorded *contentCutoverSQL) ([]json.RawMessage, []string, map[string]int) {
	t.Helper()
	first := process.openLiveEvents(t)
	second := process.openLiveEvents(t)
	defer first.Close()
	defer second.Close()
	before := recorded.snapshot()
	connection, err := pgx.Connect(t.Context(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close(context.Background())
	tx, err := connection.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	var start int64
	if err := tx.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&start); err != nil {
		t.Fatal(err)
	}
	for index := 1; index <= 6; index++ {
		if _, err := tx.Exec(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			select $1, coalesce(max(seq), 0) + 1, 'cutover.compatibility', '{"kind":"person","id":"alice"}'::jsonb,
			jsonb_build_object('ordinal', $2::int, 'body', 'Cutoverneedle public socket batch'), false, '2026-12-01T00:00:00Z'::timestamptz
			from events where issue_key = $1`, values["issue"], index); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(t.Context(), `update issues set last_seq = (select max(seq) from events where issue_key = $1) where key = $1`, values["issue"]); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `select pg_notify('dispatch_events', '')`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	frames := make([]json.RawMessage, 0, 6)
	for ordinal := 1; ordinal <= 6; ordinal++ {
		left := contentCutoverNextFrame(t, first, "event")
		right := contentCutoverNextFrame(t, second, "event")
		if !bytes.Equal(left, right) {
			t.Fatalf("two public subscribers received different frames: %s; %s", left, right)
		}
		var frame struct {
			ID    string `json:"id"`
			Event struct {
				Type    string `json:"type"`
				Issue   string `json:"issue_key"`
				Payload struct {
					Ordinal int `json:"ordinal"`
				} `json:"payload"`
			} `json:"event"`
		}
		if err := json.Unmarshal(left, &frame); err != nil || frame.ID != strconv.FormatInt(start+int64(ordinal), 10) || frame.Event.Type != "cutover.compatibility" || frame.Event.Issue != values["issue"] || frame.Event.Payload.Ordinal != ordinal {
			t.Fatalf("public socket frame %d: %s (%v)", ordinal, left, err)
		}
		frames = append(frames, left)
	}
	reads := map[string]int{"event_batch": recorded.countSince(before, "select e.id, e.issue_key,")}
	if reads["event_batch"] != 1 {
		t.Fatalf("two public sockets read one six-event batch %d times, want one shared database read", reads["event_batch"])
	}
	if err := first.WriteJSON(map[string]any{"type": "subscribe", "sub": "replay", "view": map[string]any{"kind": "events"}, "resume": map[string]string{"since": strconv.FormatInt(start, 10)}}); err != nil {
		t.Fatal(err)
	}
	begin := contentCutoverNextFrame(t, first, "events_start")
	var replay struct {
		Since    string `json:"since"`
		Complete bool   `json:"replay_complete"`
	}
	if err := json.Unmarshal(begin, &replay); err != nil || !replay.Complete || replay.Since != strconv.FormatInt(start, 10) {
		t.Fatalf("public replay did not cover the batch: %s (%v)", begin, err)
	}
	for _, want := range frames {
		got := contentCutoverNextFrame(t, first, "event")
		var value map[string]any
		if err := json.Unmarshal(got, &value); err != nil {
			t.Fatal(err)
		}
		value["sub"] = "events"
		got, _ = json.Marshal(value)
		if !bytes.Equal(got, want) {
			t.Fatalf("public replay differs from live delivery: %s; want %s", got, want)
		}
	}
	before = recorded.snapshot()
	peer, err := docspeer.DialContext(t.Context(), process.documentURL(values["document"]), asUser(dispatchTestLogin), values["document"], crdt.New())
	if err != nil {
		t.Fatalf("open the public document socket: %v", err)
	}
	defer peer.Close()
	if _, err := peer.Authenticate(strconv.Itoa(pmdoc.SchemaVersion()), 10*time.Second); err != nil {
		t.Fatalf("authenticate the public document socket: %v", err)
	}
	var documents []string
	for index := range 3 {
		if index != 0 {
			if err := peer.AskForDocument(); err != nil {
				t.Fatal(err)
			}
		}
		answer := testwait.Receive(t, "the public room's document frames", peer.Answers)
		document, err := docspeer.AnswerDoc(answer)
		if err != nil {
			t.Fatal(err)
		}
		text := renderDocument(document)
		if !strings.Contains(text, "Cutoverneedle remains readable.") || !strings.Contains(text, "public-row") {
			t.Fatalf("the public document socket omitted its seeded requirement: %q", text)
		}
		documents = append(documents, text)
	}
	reads["room_project"] = recorded.countSince(before, "coalesce(a.project_key, ''), coalesce(p.visibility")
	if reads["room_project"] != 1 {
		t.Fatalf("the public room read its project %d times for one upgrade and three document batches, want the one upgrade guard", reads["room_project"])
	}
	missing := "ws" + strings.TrimPrefix(process.url("/ws/doc/00000000-0000-4000-8000-000000000000?schema_version="+strconv.Itoa(pmdoc.SchemaVersion())), "http")
	wrong, response, err := gws.DefaultDialer.DialContext(t.Context(), missing, asUser(dispatchTestLogin))
	if wrong != nil {
		wrong.Close()
	}
	if response != nil {
		defer response.Body.Close()
	}
	if err == nil || response == nil || response.StatusCode != http.StatusNotFound {
		t.Fatalf("a nonexistent document socket answered %v (%v), want 404", response, err)
	}
	return frames, documents, reads
}

func contentCutoverNextFrame(t *testing.T, socket *gws.Conn, kind string) json.RawMessage {
	t.Helper()
	if err := socket.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	defer socket.SetReadDeadline(time.Time{})
	for {
		var raw json.RawMessage
		if err := socket.ReadJSON(&raw); err != nil {
			t.Fatalf("read the socket's %s frame: %v", kind, err)
		}
		var frame struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &frame); err != nil {
			t.Fatal(err)
		}
		if frame.Type == "heartbeat" {
			continue
		}
		if frame.Type != kind {
			t.Fatalf("the socket answered %s, want %s: %s", frame.Type, kind, raw)
		}
		var value any
		if err := json.Unmarshal(raw, &value); err != nil {
			t.Fatal(err)
		}
		canonical, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return canonical
	}
}

type contentCutoverSQL struct {
	mu         sync.Mutex
	statements []string
	failures   []string
}

func (r *contentCutoverSQL) record(sql string) {
	r.mu.Lock()
	r.statements = append(r.statements, sql)
	r.mu.Unlock()
}

func (r *contentCutoverSQL) fail(err error) {
	r.mu.Lock()
	r.failures = append(r.failures, err.Error())
	r.mu.Unlock()
}

func (r *contentCutoverSQL) snapshot() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.statements)
}

func (r *contentCutoverSQL) countSince(after int, fragment string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	var count int
	for _, sql := range r.statements[after:] {
		if strings.Contains(sql, fragment) {
			count++
		}
	}
	return count
}

func (r *contentCutoverSQL) problems() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.failures)
}

func contentCutoverRecordSQL(t *testing.T, databaseURL string) (string, *contentCutoverSQL) {
	t.Helper()
	configuration, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	network, upstream := pgconn.NetworkAddress(configuration.Host, configuration.Port)
	recorded := &contentCutoverSQL{}
	var mu sync.Mutex
	var connections []net.Conn
	var workers sync.WaitGroup
	var closing bool
	track := func(connection net.Conn) bool {
		mu.Lock()
		defer mu.Unlock()
		if closing {
			connection.Close()
			return false
		}
		connections = append(connections, connection)
		return true
	}
	address := listenPostgresProxy(t, func(client net.Conn) {
		mu.Lock()
		if closing {
			mu.Unlock()
			client.Close()
			return
		}
		workers.Add(1)
		connections = append(connections, client)
		mu.Unlock()
		defer workers.Done()
		defer client.Close()
		first, cancel, err := restoreStartup(client)
		if err != nil {
			if err != io.EOF {
				recorded.fail(err)
			}
			return
		}
		server, err := (&net.Dialer{}).DialContext(t.Context(), network, upstream)
		if err != nil {
			recorded.fail(err)
			return
		}
		if !track(server) {
			return
		}
		defer server.Close()
		if _, err := server.Write(first); err != nil || cancel {
			return
		}
		copied := make(chan struct{})
		go func() {
			defer close(copied)
			_, _ = io.Copy(client, server)
			client.Close()
		}()
		defer func() {
			server.Close()
			client.Close()
			<-copied
		}()
		statements := map[string]string{}
		portals := map[string]string{}
		for {
			frame, err := restoreFrame(client)
			if err != nil {
				return
			}
			switch frame[0] {
			case 'Q':
				var query pgproto3.Query
				if err := query.Decode(frame[5:]); err != nil {
					recorded.fail(err)
					return
				}
				recorded.record(query.String)
			case 'P':
				var parse pgproto3.Parse
				if err := parse.Decode(frame[5:]); err != nil {
					recorded.fail(err)
					return
				}
				statements[parse.Name] = parse.Query
			case 'B':
				var bind pgproto3.Bind
				if err := bind.Decode(frame[5:]); err != nil {
					recorded.fail(err)
					return
				}
				statement, exists := statements[bind.PreparedStatement]
				if !exists {
					recorded.fail(fmt.Errorf("Bind names unknown statement %q", bind.PreparedStatement))
					return
				}
				portals[bind.DestinationPortal] = statement
			case 'E':
				var execute pgproto3.Execute
				if err := execute.Decode(frame[5:]); err != nil {
					recorded.fail(err)
					return
				}
				statement, exists := portals[execute.Portal]
				if !exists {
					recorded.fail(fmt.Errorf("Execute names unknown portal %q", execute.Portal))
					return
				}
				recorded.record(statement)
			}
			if _, err := server.Write(frame); err != nil {
				return
			}
		}
	})
	t.Cleanup(func() {
		mu.Lock()
		closing = true
		for _, connection := range connections {
			connection.Close()
		}
		mu.Unlock()
		testwait.Returns(t, "the content comparison's PostgreSQL proxy to close", workers.Wait)
	})
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	parsed.Host = address
	query := parsed.Query()
	query.Set("sslmode", "disable")
	query.Del("host")
	query.Del("port")
	parsed.RawQuery = query.Encode()
	return parsed.String(), recorded
}
