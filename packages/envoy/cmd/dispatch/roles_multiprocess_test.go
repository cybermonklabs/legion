//go:build multiprocess

package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

const roleBootLog = "dispatch: roles"
const roleJobsLog = "dispatch: jobs"

// floorWorkBound is how long TestAProcessAtEveryFloorDoesItsWork gives a process at its pool
// floors for all its work, past the minute each of its own waits takes at most.
const floorWorkBound = 4 * time.Minute

func startTaggedRole(t *testing.T, database *store.Store, tag, setting string, options dispatchOptions) *dispatchProcess {
	t.Helper()
	address := testdb.WithApplicationName(t, databaseURLOf(t, database), tag)
	options.Env = maps.Clone(options.Env)
	if options.Env == nil {
		options.Env = make(map[string]string)
	}
	if setting == "" {
		options.Without = append(options.Without, "DISPATCH_ROLES")
	} else {
		options.Env["DISPATCH_ROLES"] = setting
	}
	p := startDispatchProcessWith(t, address, options)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s (%s):\n%s", dispatchOutputHeading, tag, p.Output.String())
		}
	})
	return p
}

// slog's text handler quotes fields containing spaces, including the entire jobs list.
var roleLogField = regexp.MustCompile(`(?:^| )([^ =]+)=("(?:[^"\\]|\\.)*"|[^ ]*)`)

func roleLogFields(t *testing.T, p *dispatchProcess, message string) map[string]string {
	t.Helper()
	p.WaitForOutput(t, "msg="+strconv.Quote(message))
	for line := range strings.SplitSeq(p.Output.String(), "\n") {
		if !strings.Contains(line, " msg="+strconv.Quote(message)) {
			continue
		}
		fields := make(map[string]string)
		for _, match := range roleLogField.FindAllStringSubmatch(line, -1) {
			value := match[2]
			if strings.HasPrefix(value, `"`) {
				var err error
				value, err = strconv.Unquote(value)
				if err != nil {
					t.Fatalf("decode %s field in %q: %v", match[1], line, err)
				}
			}
			fields[match[1]] = value
		}
		if fields["msg"] == message {
			delete(fields, "time")
			return fields
		}
	}
	t.Fatalf("no %q log line", message)
	return nil
}

func roleProcessID(t *testing.T, p *dispatchProcess) string {
	t.Helper()
	id := roleLogFields(t, p, roleBootLog)["process"]
	if id == "" {
		t.Fatal("the roles line has no process id")
	}
	return id
}

// The room-sync id and the registry instance are separate UUIDs, both logged by the same child.
func roleRegistryInstance(t *testing.T, database *store.Store, p *dispatchProcess) string {
	t.Helper()
	id := roleLogFields(t, p, "dispatch: registered this server process")["instance"]
	if id == "" || !roleRegistryHas(t, database, id) {
		t.Fatalf("server_processes has no row for instance %q", id)
	}
	return id
}

func roleRegistryHas(t *testing.T, database *store.Store, id string) bool {
	t.Helper()
	var present bool
	if err := database.Pool.QueryRow(testwait.Context(t), `
		select exists (select 1 from server_processes where $1 = '' or instance::text = $1)
	`, id).Scan(&present); err != nil {
		t.Fatalf("read server_processes: %v", err)
	}
	return present
}

func TestEachRoleBootsAloneOnItsOwnPoolsAndCallers(t *testing.T) {
	t.Parallel()
	settings := []struct {
		value string
		set   roles.Set
	}{
		{"api", apiRole}, {"rooms", roomsRole}, {"worker", workerRole},
		{"api,rooms", apiRole | roomsRole}, {"all", roles.All}, {"", roles.All},
	}
	dispatchSlots.reserve(t, len(settings))
	database := storetest.Open(t)
	requireProductionPools(t, serverPoolBudget(t, databaseURLOf(t, database)),
		"this test reads each role's connections in pg_stat_activity against its demand at the default sizes")
	processes := make([]*dispatchProcess, len(settings))
	tags := make([]string, len(settings))
	for i, setting := range settings {
		tags[i] = fmt.Sprintf("role-boot-%d", i)
		processes[i] = startTaggedRole(t, database, tags[i], setting.value, dispatchOptions{
			SigningKey: multiprocessSigningKey,
			Without:    []string{"DISPATCH_TEST_HOOKS", "DISPATCH_TEST_HORIZON_STALL_AFTER", "DISPATCH_TEST_HORIZON_WARN_EVERY"},
		})
	}
	allowed := make(map[string]bool)
	var required []string
	instances := make([]string, len(settings))
	var allRoles, allJobs map[string]string
	for i, setting := range settings {
		p := processes[i]
		p.waitHealthy(t)
		instances[i] = roleRegistryInstance(t, database, p)
		for path, status := range map[string]int{"/healthz": http.StatusOK, "/livez": http.StatusNoContent, "/metrics": http.StatusOK} {
			p.call(t, http.MethodGet, path, "", status)
		}
		fields := roleLogFields(t, p, roleBootLog)
		wantDemand := store.ConnectionsFor(setting.set, store.DefaultPoolSizes(setting.set))
		if fields["roles"] != setting.set.String() || fields["connections"] != strconv.Itoa(wantDemand) ||
			fields["lease_callers"] != strconv.Itoa(store.LeaseCallersFor(setting.set)) {
			t.Errorf("DISPATCH_ROLES=%q logged %v; want roles=%s connections=%d lease_callers=%d", setting.value,
				fields, setting.set, wantDemand, store.LeaseCallersFor(setting.set))
		}
		jobFields := roleLogFields(t, p, roleJobsLog)
		gotJobs := strings.Split(jobFields["jobs"], ", ")
		slices.Sort(gotJobs)
		if want := rolesBootJobs(setting.set); !slices.Equal(gotJobs, want) {
			t.Errorf("DISPATCH_ROLES=%q jobs %q, want %q", setting.value, gotJobs, want)
		}
		id := roleProcessID(t, p)
		for _, name := range rolePoolNames(t, setting.set, tags[i], id) {
			allowed[name] = true
		}
		required = append(required, tags[i], tags[i]+"/dispatch-health", tags[i]+"/dispatch-registry", docs.ListenerApplicationPrefix+id)
		if setting.set&workerRole != 0 {
			// This boot supplies no NATS: a worker runs the outbox as the delivery relay all the
			// same (startOutbox), on the relay's pool it opens whole at boot (store.Pool.OpenRelay).
			required = append(required, tags[i]+"/dispatch-relay")
		}
		delete(fields, "process")
		switch setting.value {
		case "all":
			allRoles, allJobs = fields, jobFields
		case "":
			if !maps.Equal(fields, allRoles) || !maps.Equal(jobFields, allJobs) {
				t.Errorf("unset roles logged %v, %v; all logged %v, %v", fields, jobFields, allRoles, allJobs)
			}
		}
	}

	// Shared and separate pools carry the child's tag; the room-sync sockets instead carry
	// its process id. Wait for every hub's LISTEN connection, which starts asynchronously.
	counts := testwait.Until(t, "each role's shared, health, registry and hub connections", func() (map[string]int, bool) {
		counts := roleConnectionCounts(t, database)
		for _, name := range required {
			if counts[name] == 0 {
				return counts, false
			}
		}
		return counts, true
	})
	for name := range counts {
		if !allowed[name] {
			t.Errorf("unexpected connection %q; allowed names: %v", name, allowed)
		}
	}
	for i, p := range processes {
		stopRepairBoot(t, p)
		if roleRegistryHas(t, database, instances[i]) {
			t.Errorf("registry still holds %s after %s exited", instances[i], tags[i])
		}
	}
}

func rolesBootJobs(set roles.Set) []string {
	var want []string
	for id, job := range jobs {
		// This boot supplies no profiler, NATS, OIDC issuers, GitHub App, merge-window list,
		// merge-group cancel list or ClickHouse, and its search table is small enough for the
		// boot to build the search indexes before it serves. The outbox runs with no NATS, as the
		// delivery relay (startOutbox).
		switch jobID(id) {
		case jobPprof, jobNATSStreamPresence, jobGitHubRatePublisher, jobSignIn, jobServiceTokens, jobGitHubRateReading,
			jobGitHubSnippetEvictions, jobGitHubReadsCopy, jobWebhookRedelivery,
			jobCIReconcile, jobCIVerify, jobMergeStateReads, jobMergeWindowReconcile, jobMergeWindow, jobMergeBot,
			jobMergeGroupCancel, jobDeliveryIntakes, jobLegionIntake, jobCIIntake, jobPrivateProjects, jobSearchIndexBuild,
			jobEventStoreMigrations:
			continue
		}
		if set&job.roles != 0 {
			want = append(want, job.name)
		}
	}
	slices.Sort(want)
	return want
}

// The table controls which pools a role may use. PoolRow's application name is private to
// store, so spell out the names observed by Postgres, and fail if any row has no witness.
func rolePoolNames(t *testing.T, set roles.Set, tag, id string) []string {
	t.Helper()
	var names []string
	for _, row := range store.PoolTable() {
		if row.Roles&set == 0 {
			continue
		}
		var name string
		switch row.Name {
		case "shared":
			names = append(names, tag)
			continue
		case "health":
			name = "dispatch-health"
		case "health retirement":
			// No pool: a retiring health connection still carries the health pool's name.
			continue
		case "GitHub bulk GraphQL", "GitHub targeted GraphQL":
			// A lane opens at a GraphQL query's first slot, which a process with no GitHub App never
			// takes.
			continue
		case "registry":
			name = "dispatch-registry"
		case "event horizon":
			name = "dispatch-horizon"
		case "rooms":
			name = "dispatch-rooms"
		case "room appends":
			name = "dispatch-room-appends"
		case "compaction":
			name = "dispatch-compaction"
		case "lease":
			// rooms reserves no lease caller, so its lease pool never opens.
			if set == roomsRole {
				continue
			}
			name = "dispatch-leases"
		case "outbox":
			name = "dispatch-outbox"
		case "delivery relay":
			name = "dispatch-relay"
		case "display tree fill":
			name = "dispatch-text-trees"
		case "HNSW freeze":
			// Each pass dials it under its own name, which carries no process tag.
			names = append(names, hnswfreeze.ApplicationName)
			continue
		case "listener: hub", "listener: room-sync sender":
			prefix := docs.ListenerApplicationPrefix
			if row.Name == "listener: room-sync sender" {
				prefix = store.RoomSyncSenderApplicationPrefix
			}
			names = append(names, prefix+id)
			continue
		case "listener: event relay":
			name = store.RelayListenerApplicationName
		case "listener: delivery hub":
			name = store.DeliveryHubListenerApplicationName
		case "listener: outbox LISTEN":
			name = store.OutboxListenerApplicationName
		default:
			t.Fatalf("pool %q has no application-name expectation", row.Name)
		}
		names = append(names, tag+"/"+name)
	}
	return names
}

func roleConnectionCounts(t *testing.T, database *store.Store) map[string]int {
	t.Helper()
	rows, err := database.Pool.Query(testwait.Context(t), `
		select application_name, count(*) from pg_stat_activity
		where datname = current_database() and application_name <> $1 group by application_name
	`, database.Pool.Config().ConnConfig.RuntimeParams["application_name"])
	if err != nil {
		t.Fatalf("query process connections: %v", err)
	}
	counts := make(map[string]int)
	var name string
	var count int
	if _, err := pgx.ForEachRow(rows, []any{&name, &count}, func() error {
		counts[name] = count
		return nil
	}); err != nil {
		t.Fatalf("read process connections: %v", err)
	}
	return counts
}

func TestARolesSettingWithAnUnknownWordStopsTheBoot(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 1)
	database := storetest.Open(t)
	p := startTaggedRole(t, database, "role-unknown", "web", dispatchOptions{})
	p.WaitExit(t, "an unknown role")
	if p.Cmd.ProcessState.ExitCode() <= 0 || !strings.Contains(roleLogFields(t, p, "dispatch: resolve boot config")["error"], `unknown role "web"`) {
		t.Fatalf("DISPATCH_ROLES=web exited %d, want a boot refusal naming web:\n%s", p.Cmd.ProcessState.ExitCode(), p.Output.String())
	}
}

func TestAProcessThatReservesACallerItsRolesDoNotDeclareRefusesToStart(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 1)
	for _, set := range []roles.Set{workerRole, apiRole} {
		t.Run(set.String(), func(t *testing.T) {
			database := storetest.Open(t)
			server, natsURL := multiprocessNATS(t)
			const tag = "role-extra-caller"
			p := startTaggedRole(t, database, tag, set.String(), dispatchOptions{NATSURL: natsURL, Env: map[string]string{
				"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_EXTRA_LEASE_CALLER": "extra", "DISPATCH_PPROF_PORT": "0",
			}})
			p.WaitExit(t, "the undeclared caller")
			requireRoleBootRefused(t, p, database)
			fields := roleLogFields(t, p, "dispatch: check the lease callers")
			declared := store.LeaseCallersFor(set)
			prefix := fmt.Sprintf("lease callers for roles %s: %d reserved, %d declared; reserved: ", set, declared+1, declared)
			reserved, rest, found := strings.Cut(strings.TrimPrefix(fields["error"], prefix), "; missing: ")
			if !strings.HasPrefix(fields["error"], prefix) || !found || rest != `[]; undeclared: ["extra"]` {
				t.Fatalf("lease reservation error = %q, want prefix %q, no missing callers and only extra undeclared", fields["error"], prefix)
			}
			want := append(leaseCallersOf(set), "extra")
			if reserved != fmt.Sprintf("%q", want) {
				t.Errorf("reserved caller names = %s, want %q", reserved, want)
			}
			// Closed connections matter too: the process has already exited. The name of every
			// client of the server starts with dispatch, and no name of the harness's own does.
			var names []string
			for _, connection := range server.Connections(t) {
				if strings.HasPrefix(connection.Name, "dispatch") {
					names = append(names, connection.Name)
				}
			}
			if len(names) > 0 {
				t.Errorf("NATS recorded the server's connections %q after the refused boot: the boot connected", names)
			}
		})
	}
}

func requireRoleBootRefused(t *testing.T, p *dispatchProcess, database *store.Store) {
	t.Helper()
	if p.Cmd.ProcessState.ExitCode() <= 0 {
		t.Errorf("Dispatch exited %d, want a nonzero exit status", p.Cmd.ProcessState.ExitCode())
	}
	for _, message := range []string{roleBootLog, roleJobsLog, "dispatch: registered this server process", "dispatch: listening", "dispatch: pprof listening"} {
		if strings.Contains(p.Output.String(), "msg="+strconv.Quote(message)) {
			t.Errorf("refused process logged %q", message)
		}
	}
	if roleRegistryHas(t, database, "") {
		t.Error("server_processes is not empty after refusing boot")
	}
	if counts := roleConnectionCounts(t, database); len(counts) != 0 {
		t.Errorf("database still holds connections of the refused process: %v", counts)
	}
}

// TestEachRoleRunsTheParentStatusRepairAloneOnAFreshDatabase: a process of each role, alone on a
// database where a done parent holds an open child (closeOverAnOpenIssue), repairs that tree before
// it serves when the rule holds its project, and leaves it as loaded when the rule holds none. The
// repair takes no lease, so a process of a role that runs no leased work opens no lease connection.
func TestEachRoleRunsTheParentStatusRepairAloneOnAFreshDatabase(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 1)
	for _, setting := range []string{"api", "rooms", "worker"} {
		for _, listed := range []bool{true, false} {
			rule := "off"
			if listed {
				rule = "on"
			}
			t.Run(setting+"/"+rule, func(t *testing.T) {
				database := closeOverAnOpenIssue(t)
				const tag = "role-parent-repair"
				// The API runs the keyword fill, the one leased work of its role. Turn it off so
				// that no lease connection of the process can be the repair's.
				env := map[string]string{"DISPATCH_SEARCH_FILL": "off"}
				if listed {
					maps.Copy(env, repairBootListed)
				}
				p := startTaggedRole(t, database, tag, setting, dispatchOptions{Env: env})
				p.waitHealthy(t)
				roleRegistryInstance(t, database, p)
				if listed {
					requireRepairBootIssues(t, database, repairBootRepaired())
					requireRepairBootComments(t, database, "ACME-1")
				} else {
					requireRepairBootIssues(t, database, repairBootLoaded())
				}
				if setting != "worker" {
					if count := roleConnectionCounts(t, database)[tag+"/dispatch-leases"]; count != 0 {
						t.Errorf("process %s opened %d lease connections", roleProcessID(t, p), count)
					}
				}
				stopRepairBoot(t, p)
			})
		}
	}
}

type roleRoute struct{ Method, Path string }

func roleHTTPRoutes(t *testing.T) []roleRoute {
	t.Helper()
	var routes []roleRoute
	for _, version := range []int{1, 2} {
		var body bytes.Buffer
		if err := api.WriteRouteIndex(&body, version); err != nil {
			t.Fatal(err)
		}
		var index struct{ Routes, Items []roleRoute }
		if err := json.Unmarshal(body.Bytes(), &index); err != nil {
			t.Fatal(err)
		}
		routes = append(routes, slices.Concat(index.Routes, index.Items)...)
	}
	// Like TestEachRoleMountsExactlyItsRoutes, include the mounts that WriteRouteIndex
	// omits: the router's own routes and the test hooks.
	for _, spec := range []string{
		"GET /auth/start", "GET /auth/callback", "GET /auth/whoami", "POST /api/v2/rum/forward",
		"GET /api/github/rest/", "GET /auth/_dev/signin",
		"POST /api/v1/agents/{session_id}/stream/_test/publish",
		"GET /api/v1/artifacts/{id}/_test/ask-attributes",
		"POST /api/v1/artifacts/{id}/_test/hold-persistence",
		"DELETE /api/v1/artifacts/{id}/_test/live-write-pauses/{point}",
		"GET /api/v1/artifacts/{id}/_test/live-write-pauses/{point}",
		"PUT /api/v1/artifacts/{id}/_test/live-write-pauses/{point}",
		"POST /api/v1/artifacts/{id}/_test/newer-content",
		"POST /api/v1/artifacts/{id}/_test/outside-schema",
		"GET /api/v1/artifacts/{id}/_test/room-counters",
		"POST /api/v1/artifacts/_test/quiesce",
		"GET /api/v1/artifacts/_test/rooms",
		"POST /api/v1/live/_test/disconnect",
		"POST /api/v1/live/_test/rotate",
		"GET /api/v1/messages/_test/queued",
		"POST /api/v1/settings/new-issue/_test",
		"POST /api/v1/writes/_test/slow",
	} {
		method, path, _ := strings.Cut(spec, " ")
		routes = append(routes, roleRoute{method, path})
		if strings.HasPrefix(path, "/api/v1/") {
			v2 := strings.Replace(path, "/_test", "", 1)
			v2 = strings.Replace(v2, "/api/v1", "/api/v2/_test", 1)
			routes = append(routes, roleRoute{method, v2})
		}
	}
	return routes
}

const roleRouteOrigin = "http://127.0.0.1"

func roleRouteRequest(t *testing.T, p *dispatchProcess, method, path, body string, session *http.Cookie) httpAnswer {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, p.url(path), strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Host = "127.0.0.1"
	request.Header.Set("Origin", roleRouteOrigin)
	request.Header.Set("Content-Type", "application/json")
	if session != nil {
		request.AddCookie(session)
	}
	client := http.Client{Timeout: testwait.Bounded(t, 30*time.Second, time.Second),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = response.Body.Close() }()
	payload, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read %s %s: %v", method, path, err)
	}
	return httpAnswer{status: response.StatusCode, header: response.Header, body: payload}
}

func TestEachRoleServesOnlyItsRoutes(t *testing.T) {
	t.Parallel()
	// The role sets run in order so each can reuse the previous API's session.
	dispatchSlots.reserve(t, 1)
	database := storetest.Open(t)
	textversionstest.SeedProject(t, database)
	var issue textversionstest.WrittenIssue
	textversionstest.Commit(t, database, func(tx pgx.Tx) {
		issue = textversionstest.InsertIssue(t, tx, 1, "Role route fixture", "Role route text")
	})
	webDist := t.TempDir()
	const shell = "<!doctype html><title>Role route shell</title>"
	if err := os.WriteFile(filepath.Join(webDist, "index.html"), []byte(shell), 0o600); err != nil {
		t.Fatal(err)
	}
	routes := roleHTTPRoutes(t)
	probe := regexp.MustCompile(`\{[^}]+\}`)
	var session *http.Cookie
	for set := roles.Set(1); set <= roles.All; set++ {
		t.Run(set.String(), func(t *testing.T) {
			p := startTaggedRole(t, database, fmt.Sprintf("role-routes-%d", set), set.String(), dispatchOptions{
				WebDist: webDist,
				Env: map[string]string{
					"DISPATCH_DEV_SIGNIN": "1", "DISPATCH_DEV_SIGNIN_SHARED_KEY": multiprocessSigningKey,
					"DISPATCH_IDENTITY": "cookie", "DISPATCH_INSECURE_COOKIE": "1", "DISPATCH_SERVER_URL": roleRouteOrigin,
				},
				Without: []string{"DISPATCH_IDENTITY_HEADER_TRUSTED"},
			})
			p.waitHealthy(t)
			id := roleProcessID(t, p)
			hasAPI := set.Has(roles.API)
			if hasAPI {
				session = roleRouteSession(t, p)
			}
			if session == nil {
				t.Fatal("the API role did not mint a session for the remaining role sets")
			}
			wantStatus := http.StatusNotFound
			if hasAPI {
				wantStatus = http.StatusOK
			}
			for path, wantBody := range map[string]string{"/": shell, "/issues/" + issue.Key: shell, "/api/v1/issues/" + issue.Key: issue.Title} {
				answer := roleRouteRequest(t, p, http.MethodGet, path, "", session)
				if answer.status != wantStatus || (hasAPI && !strings.Contains(string(answer.body), wantBody)) {
					t.Errorf("process %s GET %s = %s, want %d (with %q when mounted)", id, path, answer, wantStatus, wantBody)
				}
			}
			var wantedLogs []string
			for _, route := range routes {
				path := probe.ReplaceAllString(route.Path, "00000000-0000-4000-8000-000000000001")
				if path == "/api/github/rest/" {
					path += "user"
				}
				// Invalid input avoids mutating the fixture. An API handler may itself
				// answer 404; its access log proves which route ran.
				answer := roleRouteRequest(t, p, route.Method, path, "{", session)
				if hasAPI {
					wantedLogs = append(wantedLogs, fmt.Sprintf(" method=%s route=%s path=%s ", route.Method, route.Path, path))
				} else if answer.status != http.StatusNotFound || string(answer.body) != "404 page not found\n" {
					t.Errorf("process %s %s %s = %s, want the unmounted route's 404", id, route.Method, path, answer)
				}
			}
			roleSocketUpgrade(t, p, "/ws/live?"+contracts.LiveSocketWebBuildParam+"=dev", session, hasAPI, false)
			_, docPath, _ := strings.Cut(p.documentURL(issue.Artifact), "/ws/doc/")
			roleSocketUpgrade(t, p, "/ws/doc/"+docPath, session, set.Has(roles.Rooms), hasAPI)
			logout := roleRouteRequest(t, p, http.MethodPost, "/auth/logout", "", session)
			if hasAPI {
				if logout.status != http.StatusOK {
					t.Errorf("POST /auth/logout = %s, want 200", logout)
				}
				wantedLogs = append(wantedLogs, " method=POST route=/auth/logout path=/auth/logout ")
				// Mint a replacement for roles without an API, which verify the same
				// signed session but cannot mint one themselves.
				session = roleRouteSession(t, p)
			} else if logout.status != http.StatusNotFound {
				t.Errorf("POST /auth/logout = %s, want 404", logout)
			}
			if hasAPI {
				testwait.Until(t, "access logs for the API route probes", func() ([]string, bool) {
					output := strings.Join(accesslogtest.Lines(p.Output.String()), "\n")
					var missing []string
					for _, route := range wantedLogs {
						if !strings.Contains(output, route) {
							missing = append(missing, route)
						}
					}
					return missing, len(missing) == 0
				})
			}
			stopRepairBoot(t, p)
		})
	}
}

func roleRouteSession(t *testing.T, p *dispatchProcess) *http.Cookie {
	t.Helper()
	answer := roleRouteRequest(t, p, http.MethodGet, "/auth/_dev/signin?login="+url.QueryEscape(dispatchTestLogin), "", nil)
	response := http.Response{Header: answer.header}
	if cookies := response.Cookies(); answer.status == http.StatusFound && len(cookies) == 1 {
		return cookies[0]
	}
	t.Fatalf("dev sign-in answered %s; want 302 and a session cookie", answer)
	return nil
}

func roleSocketUpgrade(t *testing.T, p *dispatchProcess, path string, session *http.Cookie, mounted, apiFallback bool) {
	t.Helper()
	headers := http.Header{"Host": {"127.0.0.1"}, "Origin": {roleRouteOrigin}, "Cookie": {session.Name + "=" + session.Value}}
	socket, response, err := websocket.DefaultDialer.DialContext(testwait.Context(t), "ws"+strings.TrimPrefix(p.url(path), "http"), headers)
	if mounted {
		if err != nil || response.StatusCode != http.StatusSwitchingProtocols {
			t.Fatalf("upgrade %s: response %v, error %v; want 101", path, response, err)
		}
		_ = socket.Close()
		return
	}
	if socket != nil {
		_ = socket.Close()
	}
	if !errors.Is(err, websocket.ErrBadHandshake) || response == nil || response.StatusCode != http.StatusNotFound {
		t.Fatalf("upgrade %s: response %v, error %v; want 404", path, response, err)
	}
	defer func() { _ = response.Body.Close() }()
	if apiFallback {
		var body struct{ Code, Error string }
		target, _, _ := strings.Cut(path, "?")
		if err := json.NewDecoder(response.Body).Decode(&body); err != nil || body.Code != "NOT_FOUND" || body.Error != "no route for GET "+target {
			t.Errorf("upgrade %s: API fallback answered %+v (%v), want its no-route refusal", path, body, err)
		}
	}
}

func TestAWorkerRunsAtThePoolSizesItsSettingsGive(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 1)
	t.Run("shared size", func(t *testing.T) {
		database := storetest.Open(t)
		requireProductionPools(t, serverPoolBudget(t, databaseURLOf(t, database)),
			"this row reads each pool's size against the size its setting or default gives")
		_, natsURL := multiprocessNATS(t)
		const tag, size = "role-worker-shared", 16
		options := devEmbedderOptions
		options.NATSURL = natsURL
		options.Env = maps.Clone(options.Env)
		options.Env["DISPATCH_POOL_SIZE_SHARED"] = strconv.Itoa(size)
		p := startTaggedRole(t, database, tag, "worker", options)
		p.waitHealthy(t)
		id := roleProcessID(t, p)
		defaults := store.DefaultPoolSizes(workerRole)
		wantDemand := store.ConnectionsFor(workerRole, defaults) - (*defaults.Shared - size)
		fields := roleLogFields(t, p, roleBootLog)
		if fields["shared"] != strconv.Itoa(size) || fields["connections"] != strconv.Itoa(wantDemand) {
			t.Errorf("worker %s logged %v, want shared=%d connections=%d", id, fields, size, wantDemand)
		}
		for _, row := range defaults.Settings() {
			if row.Setting != "DISPATCH_POOL_SIZE_SHARED" && *row.Size != nil && fields[row.LogKey] != strconv.Itoa(**row.Size) {
				t.Errorf("worker %s logged %s=%q, want default %d", id, row.LogKey, fields[row.LogKey], **row.Size)
			}
		}
		requireWorkerPoolSizes(t, p, size)
		textversionstest.SeedProject(t, database)
		const issues = size * 2
		var eventIDs []int64
		broker := events.NewBroker()
		textversionstest.Commit(t, database, func(tx pgx.Tx) {
			writes := make([]model.Event, 0, issues)
			for i := 1; i <= issues; i++ {
				title := fmt.Sprintf("Index and publish worker issue %d", i)
				issue := textversionstest.InsertIssue(t, tx, i, title)
				writes = append(writes, issue.Event("issue.created", title))
			}
			if err := broker.LockOwners(t.Context(), tx, writes...); err != nil {
				t.Fatalf("lock the issues' event owners: %v", err)
			}
			eventIDs = textversionstest.AppendEvents(t, tx, broker, writes...)
		})
		ctx := testwait.Context(t)
		testwait.Until(t, "the worker to publish, index and embed the SQL-seeded issues", func() (string, bool) {
			requireRepairBootRunning(t, p)
			var published, indexed, embedded int
			if err := database.Pool.QueryRow(ctx, `
				select (select count(*) from events where id = any($1) and published_at is not null),
				       (select count(*) from search_items where project_key = $2 and kind = 'issue'),
				       (select count(*) from embeddings where project_key = $2 and kind = 'issue' and embedding is not null)
			`, eventIDs, textversionstest.Project).Scan(&published, &indexed, &embedded); err != nil {
				t.Fatalf("read worker %s's progress: %v", id, err)
			}
			return fmt.Sprintf("published=%d indexed=%d embedded=%d", published, indexed, embedded),
				published == issues && indexed == issues && embedded == issues
		})
		stopRepairBoot(t, p)
	})
	t.Run("rooms at its lease floor of 0", func(t *testing.T) {
		database := storetest.Open(t)
		const tag = "role-rooms-no-leases"
		p := startTaggedRole(t, database, tag, "rooms", dispatchOptions{
			Env: map[string]string{"DISPATCH_POOL_SIZE_LEASES": "0"},
		})
		p.waitHealthy(t)
		demand := store.ConnectionsFor(roomsRole, store.DefaultPoolSizes(roomsRole))
		if fields := roleLogFields(t, p, roleBootLog); fields["leases"] != "0" || fields["lease_callers"] != "0" || fields["connections"] != strconv.Itoa(demand) {
			t.Errorf("rooms with DISPATCH_POOL_SIZE_LEASES=0 logged %v, want leases=0 lease_callers=0 connections=%d", fields, demand)
		}
		if count := roleConnectionCounts(t, database)[tag+"/dispatch-leases"]; count != 0 {
			t.Errorf("rooms with DISPATCH_POOL_SIZE_LEASES=0 opened %d lease connections", count)
		}
	})
	leaseFloor := store.LeaseCallersFor(workerRole)
	for _, test := range []struct{ role, key, value, want string }{
		{"worker", "DISPATCH_POOL_SIZE_LEASES", strconv.Itoa(leaseFloor - 1),
			fmt.Sprintf("DISPATCH_POOL_SIZE_LEASES: pool lease size %d is below its floor of %d", leaseFloor-1, leaseFloor)},
		{"worker", "DISPATCH_POOL_SIZE_COMPACTION", "0", "DISPATCH_POOL_SIZE_COMPACTION: pool compaction size 0 is below its floor of 1"},
		{"api", "DISPATCH_POOL_SIZE_OUTBOX", "2", "DISPATCH_POOL_SIZE_OUTBOX"},
	} {
		t.Run(test.key+"="+test.value, func(t *testing.T) {
			database := storetest.Open(t)
			p := startTaggedRole(t, database, "role-invalid-pool", test.role, dispatchOptions{
				Env: map[string]string{test.key: test.value},
			})
			p.WaitExit(t, test.key)
			requireRoleBootRefused(t, p, database)
			if fields := roleLogFields(t, p, "dispatch: check pool sizes"); !strings.Contains(fields["error"], test.want) {
				t.Errorf("pool refusal = %q, want %s", fields["error"], test.want)
			}
		})
	}
}

func requireWorkerPoolSizes(t *testing.T, p *dispatchProcess, shared int) {
	t.Helper()
	want := make(map[string]int)
	// A GitHub GraphQL lane opens at its first query's slot, which may come after /healthz or
	// never, so its series is checked where it shows and not waited for.
	lanes := make(map[string]int)
	for _, row := range store.PoolTable() {
		if workerRole&row.Roles == 0 {
			continue
		}
		label, size := row.Field, row.DefaultFor(workerRole)
		switch row.Field {
		case "pool":
			label, size = "requests", shared
		case "rooms", "roomAppends":
			// These pools open when a document is loaded or edited; this worker only
			// has issue events to process.
			continue
		case "hnswFreeze", "":
			// Each HNSW freeze pass dials a connection of its own, and a retiring health
			// connection is no pool's: neither has a series.
			continue
		case "textTrees":
			label = "text-trees"
		case "githubGraphQLBulk":
			lanes["github-graphql-bulk"] = size
			continue
		case "githubGraphQLTargeted":
			lanes["github-graphql-targeted"] = size
			continue
		}
		// The listener rows use the same one-connection dialer, not one pool each.
		want[label] = size
	}

	const metric = "dispatch_db_pool_max_conns"
	// Startup jobs open some pools on their first pass, which can follow /healthz.
	testwait.Until(t, "the worker to expose its pool sizes", func() (string, bool) {
		requireRepairBootRunning(t, p)
		got := make(map[string]int, len(want))
		for line := range strings.SplitSeq(scrapeMetrics(t, p), "\n") {
			if !strings.HasPrefix(line, metric+"{") && !strings.HasPrefix(line, metric+" ") {
				continue
			}
			labels, ok := strings.CutPrefix(line, metric+`{pool="`)
			label, value, hasValue := strings.Cut(labels, `"} `)
			size, err := strconv.Atoi(value)
			if !ok || !hasValue || err != nil {
				t.Fatalf("invalid %s series: %q", metric, line)
			}
			if lane, ok := lanes[label]; ok {
				if size != lane {
					t.Fatalf("worker %s{pool=%q} = %d, want %d", metric, label, size, lane)
				}
				continue
			}
			expected, ok := want[label]
			if !ok {
				t.Fatalf("unexpected worker pool in %s: %q", metric, label)
			}
			if _, duplicate := got[label]; duplicate {
				t.Fatalf("duplicate %s series for worker pool %q", metric, label)
			}
			if size != expected {
				t.Fatalf("worker %s{pool=%q} = %d, want %d", metric, label, size, expected)
			}
			got[label] = size
		}
		return fmt.Sprintf("got %v, want %v", got, want), len(got) == len(want)
	})
}

func TestAProcessAtEveryFloorDoesItsWork(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 1)
	database := storetest.Open(t)
	_, natsURL := multiprocessNATS(t)
	listener := startFakeListener(t, resumeSession)
	env := listener.quickSweepEnv()
	for _, pool := range store.PoolTable() {
		if pool.Configurable {
			env[pool.Setting] = strconv.Itoa(pool.FloorFor(roles.All))
		}
	}
	p := startTaggedRole(t, database, "role-all-floors", "all", dispatchOptions{
		NATSURL: natsURL, Env: env, SettleDelay: 300 * time.Millisecond,
	})
	p.waitHealthy(t)
	id := roleProcessID(t, p)
	roleRegistryInstance(t, database, p)
	fields := roleLogFields(t, p, roleBootLog)
	var sizes store.PoolSizes
	for _, setting := range sizes.Settings() {
		want := env[setting.Setting]
		if want == "" || fields[setting.LogKey] != want {
			t.Fatalf("process %s logged %s=%q, want floor %s=%q", id, setting.LogKey, fields[setting.LogKey], setting.Setting, want)
		}
	}
	// A pool sized below what one of its callers holds at once makes that caller wait on itself
	// and every other caller wait behind it, so the process never fails a request: it never answers
	// one. The test bounds its own work so such a floor fails here, naming the process, the floors
	// and the connections the process holds, with the goroutine dump SIGQUIT makes the process print.
	watchCtx, stopWatch := context.WithCancel(context.Background())
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		timer := time.NewTimer(floorWorkBound)
		defer timer.Stop()
		select {
		case <-watchCtx.Done():
			return
		case <-timer.C:
		}
		ctx, cancel := context.WithTimeout(watchCtx, 5*time.Second)
		defer cancel()
		var held []string
		rows, err := database.Pool.Query(ctx, `
			select application_name || ' ' || coalesce(state, '') || ' ' || left(query, 80)
			from pg_stat_activity where datname = current_database() and application_name like 'role-all-floors%'`)
		if err == nil {
			held, err = pgx.CollectRows(rows, pgx.RowTo[string])
		}
		t.Errorf("process %s, with every pool at its floor (%v), did not finish its work within %s; its connections (%v): %q",
			id, env, floorWorkBound, err, held)
		_ = p.Cmd.Process.Signal(syscall.SIGQUIT)
	}()
	defer func() {
		stopWatch()
		<-watchDone
	}()

	const project, title = "FLOOR", "Issue made at the pool floors"
	p.createProject(t, project, "Pool floors")
	nc := testnats.Connect(t, natsURL)
	t.Cleanup(nc.Close)
	// Subscribe before writing the first issue in the project, in both subject forms.
	expected := contracts.TopicForms(contracts.DispatchIssueTopicPrefix + project + "-1.issue.created")
	publication := make(chan *natsgo.Msg, len(expected))
	for _, subject := range expected {
		if _, err := nc.ChanSubscribe(subject, publication); err != nil {
			t.Fatalf("subscribe to %s: %v", subject, err)
		}
	}
	if err := nc.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the NATS subscriptions: %v", err)
	}
	issue, artifact := p.createIssueIn(t, project, title, "Before both edits")
	if read := p.call(t, http.MethodGet, "/api/v1/issues/"+issue, "", http.StatusOK); !bytes.Contains(read, []byte(title)) {
		t.Fatalf("read of %s did not return its title: %s", issue, read)
	}
	msg, received := testwait.Within(publication, testwait.Bounded(t, time.Minute, time.Second))
	if !received {
		t.Fatalf("process %s did not publish issue.created for %s", id, issue)
	}
	var envelope contracts.Envelope
	var event model.Event
	if err := json.Unmarshal(msg.Data, &envelope); err != nil {
		t.Fatalf("decode the published envelope: %v", err)
	}
	if err := json.Unmarshal([]byte(envelope.Payload), &event); err != nil || event.Type != "issue.created" || event.IssueKey == nil || *event.IssueKey != issue {
		t.Fatalf("published event = %+v (%v), want issue.created for %s", event, err, issue)
	}

	version, initial, _ := latestVersion(t, database, artifact)
	// The editors render the document's markdown, which ends in a newline (openEditor).
	first := p.openEditor(t, artifact, strings.TrimSpace(initial)+"\n")
	second := p.openEditor(t, artifact, strings.TrimSpace(initial)+"\n")
	replaceText(t, first, "Before both edits", "After the first edit")
	if err := second.AwaitText(t, markdown, "After the first edit\n"); err != nil {
		t.Fatal(err)
	}
	replaceText(t, second, "After the first edit", "After both edits")
	if err := first.AwaitText(t, markdown, "After both edits\n"); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the edits to settle as a new stored version", func() (string, bool) {
		if hasExited(p) {
			t.Fatalf("Dispatch exited before the edits settled:\n%s", p.Output.String())
		}
		number, text, _ := latestVersion(t, database, artifact)
		return fmt.Sprintf("version %d: %q", number, text),
			number > version && strings.TrimSpace(text) == "After both edits" && !settlementOwed(t, database, artifact)
	})

	ctx := testwait.Context(t)
	var messageID string
	if err := database.Pool.QueryRow(ctx, `
		with message as (
			insert into messages (issue_key, author, body, target)
			values ($1, '{"kind":"user","id":"alice"}', 'Owed at the pool floors', 'session:' || $2)
			returning id, author
		)
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		select id, 1, 'steer', $2, 'pending', now() - interval '5 minutes', now() - interval '5 minutes', author from message
		returning message_id::text
	`, issue, resumeSession.SessionID).Scan(&messageID); err != nil {
		t.Fatalf("seed an owed delivery: %v", err)
	}
	owed := messageDelivery("the delivery at the pool floors", messageID+":steer")
	testwait.Until(t, "the owed delivery to finish", func() ([]string, bool) {
		if hasExited(p) {
			t.Fatalf("Dispatch exited before the owed delivery finished:\n%s", p.Output.String())
		}
		attempts := owed.attempts(t, database)
		return attempts, slices.Equal(attempts, []string{"1:sent"})
	})
	if sends := listener.sendsUnder(owed.key); len(sends) != 1 || sends[0].Duplicate || sends[0].Recipient != resumeSession.SessionID {
		t.Errorf("the listener answered %+v for %s, want one new send to %s", sends, owed.key, resumeSession.SessionID)
	}
	if receipts := owed.receipts(t, database); receipts != 1 {
		t.Errorf("the owed delivery has %d receipts, want one", receipts)
	}
}

const outboxPublisherHold = "dispatch-outbox"

//nolint:paralleltest // it holds each poll of A and B to its client's 2 s timeout, a wall-clock bound that the package's parallel tests could break by slowing each connection A or B opens on the shared Postgres.
func TestTheAPIServesWithNoFailedRequestWhileAWorkerDies(t *testing.T) {
	dispatchSlots.reserve(t, 4)
	database := storetest.Open(t)
	_, natsURL := multiprocessNATS(t)
	options := dispatchOptions{NATSURL: natsURL, SigningKey: multiprocessSigningKey}
	a := startTaggedRole(t, database, "split-a", "api,rooms", options)
	b := startTaggedRole(t, database, "split-b", "api,rooms", options)
	c := startTaggedRole(t, database, "split-c", "worker", options)
	cHolder := roleLogFields(t, c, "dispatch outbox: took the publisher hold")["instance"]
	testwait.Eventually(t, "C's live outbox hold", func() bool {
		return workerHoldIs(t, database, outboxPublisherHold, cHolder)
	})
	d := startTaggedRole(t, database, "split-d", "worker", options)
	for _, p := range []*dispatchProcess{a, b, c, d} {
		p.waitHealthy(t)
		roleProcessID(t, p)
	}

	const project = "SPLIT"
	a.createProject(t, project, "Split serving")
	issue, artifact := a.createIssueIn(t, project, "Before the kill", "Before either edit")
	one := a.openEditorAs(t, dispatchTestLogin, artifact, "Before either edit\n")
	two := b.openEditorAs(t, dispatchTestLogin, artifact, "Before either edit\n")
	replaceText(t, one, "Before either edit", "A edited")
	if err := two.WaitForText(markdown, "A edited\n", 10*time.Second); err != nil {
		t.Fatal(err)
	}
	replaceText(t, two, "A edited", "B edited")
	if err := one.WaitForText(markdown, "B edited\n", 10*time.Second); err != nil {
		t.Fatal(err)
	}

	nc := testnats.Connect(t, natsURL)
	t.Cleanup(nc.Close)
	subject := contracts.DispatchIssueTopicPrefix + project + "-2.issue.created"
	sub, err := nc.SubscribeSync(subject)
	if err != nil {
		t.Fatal(err)
	}
	if err := nc.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}

	targets := []string{
		a.url("/api/v1/agents/" + resumeSession.SessionID + "/answers"),
		a.url("/api/v1/issues/" + issue),
		b.url("/api/v1/agents/" + resumeSession.SessionID + "/answers"),
		b.url("/api/v1/issues/" + issue),
	}
	const period, duration = 250 * time.Millisecond, time.Minute
	pollCtx, stop := context.WithTimeout(t.Context(), duration+5*time.Second)
	defer stop()
	polls := make(chan splitRolePoll, len(targets)*int(duration/period))
	started := time.Now()
	go pollSplitRoles(pollCtx, int(duration/period), period, targets, polls)
	kill := time.NewTimer(time.Until(started.Add(20 * time.Second)))
	defer kill.Stop()
	select {
	case <-kill.C:
	case <-pollCtx.Done():
		t.Fatal(pollCtx.Err())
	}
	if !workerHoldIs(t, database, outboxPublisherHold, cHolder) {
		t.Fatal("C did not hold the outbox at the kill")
	}
	killed := c.signal(t, syscall.SIGKILL)
	c.WaitExit(t, "SIGKILL")
	written, _ := a.createIssueIn(t, project, "After the kill", "")
	if written != project+"-2" {
		t.Fatalf("the post-kill write made %q, want %s-2", written, project)
	}
	requireWorkerOutboxTakeover(t, database, d, cHolder, killed)
	msg, err := sub.NextMsg(testwait.Bounded(t, 10*time.Second, time.Second))
	if err != nil {
		t.Fatalf("read the post-kill issue.created event: %v", err)
	}
	var envelope contracts.Envelope
	var event model.Event
	if err := json.Unmarshal(msg.Data, &envelope); err != nil {
		t.Fatalf("decode the outbox envelope: %v", err)
	}
	if err := json.Unmarshal([]byte(envelope.Payload), &event); err != nil || event.Type != "issue.created" || event.IssueKey == nil || *event.IssueKey != written {
		t.Fatalf("event = %+v (%v), want issue.created for %s", event, err, written)
	}

	attempted, completed := make([]int, len(targets)), make([]int, len(targets))
	for poll := range polls {
		attempted[poll.target]++
		if poll.err != nil {
			t.Errorf("%s: %v", targets[poll.target], poll.err)
		} else {
			completed[poll.target]++
		}
	}
	for i, target := range targets {
		t.Logf("%s: attempted %d, completed %d", target, attempted[i], completed[i])
		if want := int(duration / period); attempted[i] != want || completed[i] != want {
			t.Errorf("%s: want %d attempts and %d successful completions", target, want, want)
		}
	}
	if duplicate, _, err := sub.Pending(); err != nil || duplicate != 0 {
		t.Fatalf("the post-kill subscriber has %d additional messages (error %v)", duplicate, err)
	}
}

type splitRolePoll struct {
	target int
	err    error
}

func pollSplitRoles(ctx context.Context, rounds int, period time.Duration, targets []string, results chan<- splitRolePoll) {
	defer close(results)
	client := &http.Client{Timeout: 2 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var inFlight sync.WaitGroup
	defer inFlight.Wait()
	tick := time.NewTicker(period)
	defer tick.Stop()
	for round := range rounds {
		if round != 0 {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
		for i, target := range targets {
			inFlight.Go(func() { results <- splitRolePoll{i, splitRoleRead(ctx, client, target)} })
		}
	}
}

func splitRoleRead(ctx context.Context, client *http.Client, target string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Dispatch-User", dispatchTestLogin)
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", res.StatusCode)
	}
	_, err = io.Copy(io.Discard, res.Body)
	return err
}

func workerHoldIs(t *testing.T, database *store.Store, name, holder string) bool {
	t.Helper()
	if holder == "" {
		t.Fatalf("no holder identity for %s", name)
	}
	var held bool
	if err := database.Pool.QueryRow(testwait.Context(t), `
		select exists (select from duty_holds where name = $1 and holder::text = $2 and expires_at > now())
	`, name, holder).Scan(&held); err != nil {
		t.Fatalf("read hold %s: %v", name, err)
	}
	return held
}

type workerTakeover struct {
	name     string
	doneSQL  string
	fill     string // progress table of a one-pass fill
	wake     string // Postgres channel, if the loop requires an explicit wake
	durable  string // NATS consumer protected by this hold
	pull     string // NATS pull consumer protected by this hold, which the CI intake fetches from
	unitTest string // the loop cannot be driven with the process harness's fake
	// otherTest is the multi-process test that kills this lease's holder with work outstanding,
	// for a lease whose work needs seeds this harness does not plant.
	otherTest string
}

const (
	takeoverCompactionDoc = `(select id from artifacts where issue_key = 'TAKE-1' and is_primary)`
	takeoverSettlementDoc = `(select id from artifacts where issue_key = 'TAKE-2' and is_primary)`
	takeoverNoticeDoc     = `(select id from artifacts where issue_key = 'TAKE-4' and is_primary)`
	takeoverExcerptDoc    = `(select id from artifacts where issue_key = 'TAKE-5' and is_primary)`
	takeoverBlockDoc      = `(select id from artifacts where issue_key = 'TAKE-6' and is_primary)`
	takeoverFormsDoc      = `(select id from artifacts where issue_key = 'TAKE-7' and is_primary)`
	takeoverArchitecture  = "2222222222222222222222222222222222222222"
	takeoverOutboxTitle   = "Worker takeover marker"
	takeoverWorkerC       = "takeover-c"
	takeoverWorkerD       = "takeover-d"
)

// bootRepairTakeoverTest kills the holder of each one-shot boot repair's lease with its later
// unit blocked, and reads that the other process finishes it.
const bootRepairTakeoverTest = "TestEachBootRepairResumesOnTheOtherProcessAfterItsHolderIsKilled"

const takeoverFillIssues = max(store.EmbeddingProjectKeyBatch, store.SearchItemsFillBatch) + 1

// A ticker reads a completed pass and a real row of work. A fill is read while it holds
// its advisory lock. The three consumer leases guard binding, not handling; their work
// is the bind of the same durable whose hold and queued message the following row reads.
var workerTakeovers = []workerTakeover{
	{name: outboxPublisherHold, doneSQL: `select exists (select from events where issue_key = 'TAKE-1' and payload->>'title' = '` + takeoverOutboxTitle + `' and published_at is not null)`},
	{name: "embeddings-project-key-fill", fill: "embeddings_project_key_backfill",
		doneSQL: `select done and not exists (select from embeddings where kind = 'issue' and id like 'TFILL-%' and project_key is null) from embeddings_project_key_backfill`},
	{name: "search-items-fill", fill: "search_items_fill",
		doneSQL: fmt.Sprintf(`select done and (select count(*) from search_items where kind = 'issue' and project_key = 'TFILL') = %d from search_items_fill`, takeoverFillIssues)},
	{name: "meaning-vectors-fill", fill: "meaning_vectors_fill", doneSQL: `select done from meaning_vectors_fill`},
	{name: "settlement-resumption", doneSQL: `select not exists (select from doc_settlements_pending where artifact_id = ` + takeoverSettlementDoc + `)`},
	{name: "search-term-stats", doneSQL: `select exists (select from search_term_stats where project_key = 'TAKE' and lexeme = 'zqxpl')`},
	{name: docs.ReferenceExcerptLease, wake: docs.ExcerptsOwedChannel,
		doneSQL: `select exists (select from refs where from_kind = 'artifact' and from_id = ` + takeoverExcerptDoc + `::text and to_kind = 'issue' and to_id = 'TAKE-1' and excerpt_version is not null)`},
	{name: "document-compaction", doneSQL: `select count(*) = 1 from doc_updates where artifact_id = ` + takeoverCompactionDoc},
	{name: "text-tree-fill", fill: "text_tree_rebuild", doneSQL: fmt.Sprintf(`select done from text_tree_rebuild where version = %d`, pmdoc.DisplayTreeVersion)},
	// The freeze writes nothing on a database whose heaps are young; its passes are its work.
	{name: hnswfreeze.Lease},
	{name: "edit-notices", wake: docs.EditNoticesChannel,
		doneSQL: `select not exists (select from document_edit_notices where artifact_id = ` + takeoverNoticeDoc + `) and exists (select from events where issue_key = 'TAKE-4' and type = 'artifact.human_edited' and payload->>'artifact_id' = (` + takeoverNoticeDoc + `)::text)`},
	{name: docs.BlockIndexLease, doneSQL: `select exists (select from document_block_versions where artifact_id = ` + takeoverBlockDoc + ` and version is not null and store_owed_at is null)`},
	{name: docs.RefsFormsLease, doneSQL: `select not exists (select from refs_forms_owed where kind = 'artifact' and id = ` + takeoverFormsDoc + `)`},
	{name: "issue-ask-repair", doneSQL: `select exists (select from asks where issue_key = 'TAKE-3' and state = 'resolved')`},
	{name: "webhook-redelivery"},
	{name: cireconcile.Lease},
	{name: cireconcile.VerifyLease},
	{name: "merge-window-reconcile", unitTest: "TestAMergeWindowQueueReadOfAHolderThatLostItsLeaseIsRefused"},
	{name: "merge-window", unitTest: "TestALostPublicationLeaseCannotOverwriteItsSuccessor"},
	{name: "architecture-import", doneSQL: `select exists (select from architecture_sources where project_key = 'TAKE' and last_commit = '` + takeoverArchitecture + `')`},
	{name: "delivery-reconcile", doneSQL: `select exists (select from delivery_settings where last_reconcile_at is not null and last_error is null)`},
	{name: "delivery-consumer-" + bus.DispatchDeliveryDurable},
	{name: "delivery-intake-" + bus.DispatchDeliveryDurable, durable: bus.DispatchDeliveryDurable,
		doneSQL: `select exists (select from pull_request_heads where repo = 'acme/deploy' and number = 9 and state = 'merged')`},
	{name: "delivery-consumer-" + bus.DispatchJobDurable},
	{name: "delivery-intake-" + bus.DispatchJobDurable, durable: bus.DispatchJobDurable,
		doneSQL: `select exists (select from delivery_run_jobs where repo = 'acme/deploy' and run_id = 500 and name = 'production' and conclusion = 'success')`},
	{name: "delivery-intake-" + bus.DispatchCIDurable, pull: bus.DispatchCIDurable,
		doneSQL: `select exists (select from ci_event_positions where durable = '` + bus.DispatchCIDurable + `' and last_applied_seq > 0)`},
	{name: "delivery-consumer-" + bus.DispatchLegionStateDurable},
	{name: "delivery-intake-" + bus.DispatchLegionStateDurable, durable: bus.DispatchLegionStateDurable,
		doneSQL: `select exists (select from legion_observations where project = 'TAKE' and issue_key = 'TAKE-1' and field = 'phase' and value = '"implementing"')`},
	// The settler takes each issue's lease, check-states:<issue>, and its marks are its work.
	{name: "check-states:", doneSQL: `select not exists (select from check_states_owed where issue_key in ('TAKE-2', 'TAKE-5'))`},
	{name: legionfacts.Lease, wake: api.EventsChannel,
		doneSQL: `select position >= (select id from events where issue_key = 'TAKE-1' and payload->>'title' = '` + takeoverOutboxTitle + `') from issue_facts_cursor where name = 'events'`},
	{name: "suggestion-outcomes", doneSQL: `select not exists (select from request_keys where idempotency_key = 'takeover-expired') and not exists (select from dpop_proofs where jti = 'takeover-expired')`},
	// The delivery resume sends no delivery attempt (the outbox's relay does): its work is the
	// settle of an owed attempt nothing can send, a mention its comment no longer holds.
	{name: api.DeliveryResumeLease, doneSQL: `select exists (select from comment_deliveries d join comments c on c.id = d.comment_id where c.body = 'Owed at takeover' and d.state = 'failed')`},
	{name: "server-processes", doneSQL: `select not exists (select from server_processes where commit = 'takeover-stale')`},
	{name: "parent-status-repair-once-ready", otherTest: bootRepairTakeoverTest},
	{name: "retire-plain-refresh-tokens", otherTest: bootRepairTakeoverTest},
	{name: "restore-decided-wordings", otherTest: bootRepairTakeoverTest},
	{name: "fill-review-content-hashes", otherTest: bootRepairTakeoverTest},
}

func TestEveryLeaseAndHoldOfTheWorkerHasATakeoverRow(t *testing.T) {
	t.Parallel()
	found := make(map[string]int)
	for _, row := range workerTakeovers {
		found[row.name]++
	}
	for _, job := range jobs {
		if job.roles&workerRole == 0 {
			continue
		}
		if len(job.callers) != 0 && len(job.duties) == 0 {
			t.Errorf("worker job %q reserves lease callers but declares no lease or hold", job.name)
		}
		for _, name := range job.duties {
			if found[name] != 1 {
				t.Errorf("worker job %q: %d takeover rows for %q, want one", job.name, found[name], name)
			}
			delete(found, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(found)) {
		t.Errorf("takeover row %q has no worker lease or hold", name)
	}
}

// resumingSettleDelay is the settle delay of a worker whose settlement resumption runs every 2 s
// (DISPATCH_TEST_LEASE_INTERVAL) and that a test waits on to settle an owed document. Each pass
// arms again the settlement of every document still owing one, which stops the timer the pass
// before armed and supersedes a settlement already running (scheduleSettle). At the default
// settle delay, also 2 s, each pass comes due with the timer the pass before armed: the worker
// settles the document only when a timer fires first and the pass lands while its settlement
// loads the room, and a pass that lands after the load leaves the room loaded, so the passes can
// stop or supersede every settlement until the room's idle minute ends. A quarter of the interval
// runs each armed settlement well before the next pass, as production's 2 s delay runs well
// before its one-minute pass (docs.SettlementResumeInterval).
const resumingSettleDelay = 500 * time.Millisecond

func TestASurvivingWorkerTakesEveryLeaseAndHoldOfAKilledOne(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 3)
	database := storetest.Open(t)
	natsServer, natsURL := multiprocessNATS(t)
	makeCIStateBucket(t, natsURL)
	nc := testnats.Connect(t, natsURL)
	t.Cleanup(nc.Close)
	js, err := nc.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	rig := workerTakeoverRig{
		t: t, database: database, js: js, ci: ciStateBucket(t, natsURL),
		bindingRig: &dispatchPair{database: database, natsServer: natsServer},
		bindings:   make(map[string]durableBinding),
		pulls:      make(map[string]durableHold),
	}
	listener := startFakeListener(t, resumeSession)
	architecture := startArchitectureGitHub(t, takeoverArchitecture, map[string]map[string]string{
		takeoverArchitecture: {"queue.md": "---\ntitle: Queue\n---\nThe queue.\n"},
	})
	github, webhook := takeoverGitHub(t, architecture.server.URL)
	options := dispatchOptions{NATSURL: natsURL, SigningKey: multiprocessSigningKey}
	a := startTaggedRole(t, database, "takeover-a", "api,rooms", options)
	a.waitHealthy(t)
	roleProcessID(t, a)
	rig.seed(a)
	gate := rig.holdFillCursors()

	options.Env = github
	maps.Copy(options.Env, listener.processEnv())
	for _, name := range []string{
		"DISPATCH_TEST_LEASE_INTERVAL", "DISPATCH_TEST_CI_RECONCILE_INTERVAL",
		"DISPATCH_TEST_REDELIVERY_INTERVAL", "DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL",
		"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL", "DISPATCH_TEST_PROCESS_HEARTBEAT", "DISPATCH_TEST_HNSW_FREEZE_INTERVAL",
	} {
		options.Env[name] = "2s"
	}
	options.Env["DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE"] = clock.DeadlineAt(testwait.GiveUpAt(t)).String()
	options.SettleDelay = resumingSettleDelay
	options.OwnProcessGroup = true
	c := startTaggedRole(t, database, takeoverWorkerC, "worker", options)
	c.waitHealthy(t)
	roleProcessID(t, c)
	rig.outboxC = roleLogFields(t, c, "dispatch outbox: took the publisher hold")["instance"]

	// The periodic loops run at least once on C. Woken loops must run after our own
	// notification, not merely after LISTEN or at boot.
	firstRevision := rig.requestVerify()
	for _, row := range workerTakeovers {
		t.Run("C/"+row.name, func(t *testing.T) {
			rig := rig
			rig.t = t
			switch {
			case row.unitTest != "":
				requireMergeWindowOff(t, c)
				t.Logf("no merge-window GraphQL fixture; covered by %s", row.unitTest)
			case row.otherTest != "":
				t.Logf("covered by %s", row.otherTest)
			case row.pull != "":
				rig.pulls[row.pull] = rig.awaitPullHold(c, row.pull)
			case row.fill != "":
				rig.waitForFillLock(row, takeoverWorkerC)
			case row.durable != "":
				rig.bindings[row.durable] = testwait.Until(t, "C to bind "+row.durable, func() (durableBinding, bool) {
					bind := readDurableBinding(t, rig.bindingRig, js, row.durable)
					return bind, bind.bound() && len(deliveryOutcomeFor(c, row.durable).bound) > 0
				})
			case row.name == outboxPublisherHold:
				testwait.Eventually(t, "C's live outbox hold", func() bool {
					return workerHoldIs(t, database, row.name, rig.outboxC)
				})
			case row.wake != "":
				rig.wakeAfterPass(c, row)
			default:
				testwait.Eventually(t, "C to log a completed pass", func() bool {
					return countLease(c, leaseRan, row.name) > 0
				})
				switch row.name {
				case cireconcile.Lease:
					awaitCIReconcileHeadRecord(t, rig.ci, cistore.Key(ciReconcileOwner, ciReconcileName, "7", ciReconcileHeadSHA))
				case cireconcile.VerifyLease:
					testwait.Eventually(t, "C to answer the first verify request", func() bool { return rig.verified(firstRevision) })
				}
			}
		})
	}
	if t.Failed() {
		t.FailNow()
	}
	testwait.Eventually(t, "C's Legion intake to have read the starting state", func() bool {
		return rig.sqlBool(`select exists (select from legion_reads where project = 'TAKE' and ok)`)
	})

	// Freeze C before committing the work, so an arbitrary ticker phase cannot
	// finish it before SIGKILL. A fill parked on its cursor cannot finish either.
	seed := rig.stageOwedWork()
	c.signal(t, syscall.SIGSTOP)
	t.Cleanup(func() { _ = c.Cmd.Process.Signal(syscall.SIGCONT) })
	waitFrozen(t, c, 5*time.Second)
	// SIGSTOP stops C's process, not its Postgres backends.
	rig.cancelStagedWaiters(seed)
	if err := seed.Commit(testwait.Context(t)); err != nil {
		t.Fatalf("commit the work C leaves behind: %v", err)
	}
	ciKey := cistore.Key(ciReconcileOwner, ciReconcileName, "7", ciReconcileHeadSHA)
	if err := rig.ci.Purge(ciKey); err != nil {
		t.Fatalf("purge C's CI reconcile record before SIGKILL: %v", err)
	}
	fail := webhook.Record(githubtest.Attempt{GUID: "takeover-redelivery", Event: "push", Payload: []byte(`{}`)},
		"", 7, http.StatusServiceUnavailable, time.Now().Add(-time.Minute))
	revision := rig.requestVerify()
	rig.publishIntakes()
	for _, row := range workerTakeovers {
		switch {
		case row.fill != "":
			if !rig.fillHeld(row, takeoverWorkerC) || !rig.fillPending(row) {
				t.Fatalf("%s: C no longer holds the lock over an unfinished fill", row.name)
			}
		case row.durable != "":
			info := rig.consumer(row.durable)
			before := rig.bindings[row.durable]
			if !workerHoldIs(t, database, row.name, before.hold.holder) ||
				info.Config.DeliverSubject != before.subject || info.NumPending+uint64(info.NumAckPending) == 0 {
				t.Fatalf("%s: C no longer holds the durable with a pending message: %+v", row.name, info)
			}
		case row.pull != "":
			info := rig.consumer(row.pull)
			if !workerHoldIs(t, database, row.name, rig.pulls[row.pull].holder) || info.NumPending == 0 {
				t.Fatalf("%s: C no longer holds the durable with an undelivered message: %+v", row.name, info)
			}
		case row.name == outboxPublisherHold:
			if !workerHoldIs(t, database, row.name, rig.outboxC) {
				t.Fatal("C lost the outbox hold before SIGKILL")
			}
		}
		if row.doneSQL != "" && rig.sqlBool(row.doneSQL) {
			t.Fatalf("%s: its work was already done before SIGKILL", row.name)
		}
	}
	if _, err := rig.ci.Get(ciKey); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("ci-reconcile record %s was not absent before SIGKILL: %v", ciKey, err)
	}
	if rig.verified(revision) || len(webhook.Requests()) != 0 {
		t.Fatal("the verify or redelivery work was already done before SIGKILL")
	}

	d := startTaggedRole(t, database, takeoverWorkerD, "worker", options)
	killed := c.signal(t, syscall.SIGKILL)
	c.WaitExit(t, "SIGKILL")
	rig.requireHoldsAfterKill(d, killed)
	d.waitHealthy(t)
	roleProcessID(t, d)
	dInstance := roleRegistryInstance(t, database, d)
	// The boot's unleased issue-ask repair never finds a closing event. Make the
	// closer visible only once D is serving, so only the periodic pass can repair it.
	rig.appendClose()
	for _, row := range workerTakeovers {
		if row.fill != "" {
			rig.waitForFillLock(row, takeoverWorkerD)
		}
	}
	if err := gate.Rollback(testwait.Context(t)); err != nil {
		t.Fatalf("release the fills' progress rows: %v", err)
	}
	for _, row := range workerTakeovers {
		if row.wake != "" {
			rig.wakeAfterPass(d, row)
		}
	}
	for _, row := range workerTakeovers {
		t.Run("D/"+row.name, func(t *testing.T) {
			rig := rig
			rig.t = t
			switch {
			case row.unitTest != "":
				requireMergeWindowOff(t, d)
				return
			case row.otherTest != "":
				return
			case row.name == cireconcile.Lease:
				awaitCIReconcileHeadRecord(t, rig.ci, ciKey)
				testwait.Eventually(t, "D to record a completed CI reconcile pass", func() bool {
					return rig.sqlBool(`select exists (select from ci_reconcile_passes where instance = $1 and outcome = 'complete' and heads >= 1)`, dInstance)
				})
			case row.name == "webhook-redelivery":
				testwait.Eventually(t, "D to request exactly the failed delivery", func() bool {
					return slices.Equal(webhook.Requests(), []int64{fail.ID})
				})
			case row.name == cireconcile.VerifyLease:
				testwait.Eventually(t, "D to answer the waiting verify request", func() bool {
					return rig.verified(revision)
				})
				next := rig.requestVerify()
				testwait.Eventually(t, "D to answer the next verify request", func() bool {
					return rig.verified(next)
				})
			case row.durable != "" || row.pull != "":
				testwait.Eventually(t, "D to acknowledge the durable's pending message", func() bool {
					info := rig.consumer(cmp.Or(row.durable, row.pull))
					return info.NumPending == 0 && info.NumAckPending == 0
				})
			}
			if row.doneSQL != "" {
				testwait.Eventually(t, "D to finish the pending work", func() bool {
					return rig.sqlBool(row.doneSQL)
				})
			}
			if row.name == "document-compaction" {
				if !rig.sqlBool(`select max(version) = $1 from doc_updates where artifact_id = `+takeoverCompactionDoc, rig.compactionHead) {
					t.Fatalf("compaction did not retain head version %d", rig.compactionHead)
				}
			}
			if row.durable == "" && row.pull == "" && row.name != outboxPublisherHold {
				want := 1
				if row.fill == "" && row.wake == "" && row.name != cireconcile.VerifyLease && !strings.HasPrefix(row.name, "delivery-consumer-") {
					want = 2
				}
				testwait.Eventually(t, fmt.Sprintf("D to complete %d %s passes after the kill", want, row.name), func() bool {
					var completed int
					for _, line := range d.logLines(leaseRan, "lease="+row.name) {
						if !workerLogTime(line).Before(killed.Truncate(time.Millisecond)) {
							completed++
						}
					}
					return completed >= want
				})
			}
		})
	}
}

func requireMergeWindowOff(t *testing.T, p *dispatchProcess) {
	t.Helper()
	started := strings.Split(roleLogFields(t, p, roleJobsLog)["jobs"], ", ")
	for _, id := range [...]jobID{jobMergeWindowReconcile, jobMergeWindow} {
		if name := jobs[id].name; slices.Contains(started, name) {
			t.Fatalf("%s started without a merge window list", name)
		}
	}
}

type workerTakeoverRig struct {
	t              *testing.T
	database       *store.Store
	js             natsgo.JetStreamContext
	ci             natsgo.KeyValue
	bindingRig     *dispatchPair
	bindings       map[string]durableBinding
	pulls          map[string]durableHold
	outboxC        string
	compactionHead int64
}

func (r *workerTakeoverRig) sqlBool(query string, args ...any) bool {
	r.t.Helper()
	var yes bool
	if err := r.database.Pool.QueryRow(testwait.Context(r.t), query, args...).Scan(&yes); err != nil {
		r.t.Fatalf("read %s: %v", query, err)
	}
	return yes
}

func (r *workerTakeoverRig) fillPending(row workerTakeover) bool {
	where := ""
	if row.fill == "text_tree_rebuild" {
		where = fmt.Sprintf(" where version = %d", pmdoc.DisplayTreeVersion)
	}
	return r.sqlBool("select not done from " + row.fill + where)
}

func (r *workerTakeoverRig) fillHeld(row workerTakeover, tag string) bool {
	return r.sqlBool(`select exists (
		select from pg_locks l join pg_stat_activity a using (pid)
		where a.application_name = $1 || '/dispatch-leases' and a.datname = current_database()
		  and l.locktype = 'advisory' and l.granted and l.objsubid = 2
		  and l.classid = $3::int::oid and l.objid = hashtext($2)::oid
	)`, tag, row.name, duty.LeaseNamespace)
}

func (r *workerTakeoverRig) waitForFillLock(row workerTakeover, tag string) {
	r.t.Helper()
	testwait.Eventually(r.t, tag+" to hold "+row.name+" with its fill still owed", func() bool {
		if !r.fillPending(row) {
			r.t.Fatalf("%s finished before %s was observed holding its lock", row.name, tag)
		}
		return r.fillHeld(row, tag)
	})
}

func (r *workerTakeoverRig) wakeAfterPass(p *dispatchProcess, row workerTakeover) {
	r.t.Helper()
	testwait.Eventually(r.t, row.name+" boot pass before the wake", func() bool {
		return countLease(p, leaseRan, row.name) > 0
	})
	before := countLease(p, leaseRan, row.name)
	if _, err := r.database.Pool.Exec(testwait.Context(r.t), `select pg_notify($1, '')`, row.wake); err != nil {
		r.t.Fatalf("wake %s: %v", row.name, err)
	}
	testwait.Eventually(r.t, row.name+" pass after the wake", func() bool {
		return countLease(p, leaseRan, row.name) > before
	})
}

func (r *workerTakeoverRig) consumer(name string) *natsgo.ConsumerInfo {
	r.t.Helper()
	info, err := r.js.ConsumerInfo(bus.Stream, name)
	if err != nil {
		r.t.Fatalf("read consumer %s: %v", name, err)
	}
	return info
}

func workerLogTime(line string) time.Time {
	stamp, _, _ := strings.Cut(strings.TrimPrefix(line, "time="), " ")
	at, _ := time.Parse(time.RFC3339Nano, stamp)
	return at
}

func requireWorkerOutboxTakeover(t *testing.T, database *store.Store, d *dispatchProcess, previous string, killed time.Time) {
	t.Helper()
	const message = "dispatch outbox: took the publisher hold"
	deadline := killed.Add(10 * time.Second)
	testwait.WithinPolling(t, time.Until(deadline), 25*time.Millisecond, "D's live outbox hold", func() bool {
		lines := d.logLines("msg=" + strconv.Quote(message))
		if len(lines) == 0 {
			return false
		}
		at := workerLogTime(lines[0])
		holder := roleLogFields(t, d, message)["instance"]
		return !at.Before(killed.Truncate(time.Millisecond)) && !at.After(deadline) &&
			holder != previous && workerHoldIs(t, database, outboxPublisherHold, holder)
	})
}

func (r *workerTakeoverRig) requireHoldsAfterKill(d *dispatchProcess, killed time.Time) {
	t := r.t
	t.Helper()
	requireWorkerOutboxTakeover(t, r.database, d, r.outboxC, killed)
	remaining := maps.Clone(r.bindings)
	deadline := killed.Add(17 * time.Second)
	testwait.WithinPolling(t, time.Until(deadline), 25*time.Millisecond, "D's intake holds", func() bool {
		for name, before := range remaining {
			hold := readDurableHold(t, r.database, name)
			takes := d.logLines(`msg="dispatch delivery: took the intake's hold"`, "name="+name)
			if hold.live && hold.holder != before.hold.holder && len(takes) != 0 {
				at := workerLogTime(takes[0])
				if !at.Before(killed.Truncate(time.Millisecond)) && !at.After(deadline) {
					delete(remaining, name)
				}
			}
		}
		for durable, before := range r.pulls {
			hold := readDurableHold(t, r.database, durable)
			takes := d.logLines(`msg="dispatch ci intake: took the hold"`, "durable="+durable)
			if !hold.live || hold.holder == before.holder || len(takes) == 0 {
				return false
			}
			if at := workerLogTime(takes[0]); at.Before(killed.Truncate(time.Millisecond)) || at.After(deadline) {
				return false
			}
		}
		return len(remaining) == 0
	})
}

// awaitPullHold waits for p to hold the pull consumer durable's hold, having made the durable, and
// answers the hold.
func (r *workerTakeoverRig) awaitPullHold(p *dispatchProcess, durable string) durableHold {
	r.t.Helper()
	return testwait.Until(r.t, "the process to take "+durable+"'s hold", func() (durableHold, bool) {
		hold := readDurableHold(r.t, r.database, durable)
		_, err := r.js.ConsumerInfo(bus.Stream, durable)
		return hold, hold.live && err == nil &&
			len(p.logLines(`msg="dispatch ci intake: took the hold"`, "durable="+durable)) > 0
	})
}

const (
	takeoverStateID     = "3f6b2c8e-91d4-4a7b-b5e0-6c2d8f1a9e47"
	takeoverStateRun    = "5f0c7a3e-2b9d-4e61-8c47-1d3a9b6e2f80"
	takeoverStateSchema = 20261126163320
)

func (r *workerTakeoverRig) seed(a *dispatchProcess) {
	t := r.t
	t.Helper()
	a.createProject(t, "TAKE", "Worker takeover")
	specs := []string{
		"Compaction base.", "Settlement base.", "Ask repair base.", "Edit-notice base.",
		"See dispatch://TAKE-1.", "Block index base.", "Read dispatch://TAKE-1/spec.",
	}
	for i, spec := range specs {
		key, _ := a.createIssueIn(t, "TAKE", fmt.Sprintf("Test document %d", i+1), spec)
		if want := fmt.Sprintf("TAKE-%d", i+1); key != want {
			t.Fatalf("created %s, want %s", key, want)
		}
	}
	// Create the ask through the API while TAKE-3 is open so it carries its ask.created event;
	// stageOwedWork closes TAKE-3 while C is frozen, and appendClose appends issue.closed once D serves.
	a.call(t, http.MethodPost, "/api/v1/issues/TAKE-3/asks",
		`{"question":"What did the closer decide?","options":[{"label":"Keep"},{"label":"Drop"}]}`, http.StatusCreated)
	seedMergedPullRequestSettings(t, r.database)
	seedCIReconcileHead(t, r.database)
	now := time.Now().UTC()
	if err := delivery.UpsertRun(testwait.Context(t), r.database.Pool, delivery.DeliveryRun{
		Repo: "acme/deploy", RunID: 500, Kind: delivery.DeliveryRunKindDeploy,
		HeadSHA: strings.Repeat("1", 40), HeadCommitAt: now, StartedAt: now, CreatedAt: &now,
		URL: "https://github.com/acme/deploy/actions/runs/500",
	}); err != nil {
		t.Fatalf("seed the tracked deploy run: %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /legion/v1/state", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"daemon":{"project":"TAKE","schemaVersion":%d,"stateSeq":1,"stateId":%q,"stateRun":%q},
			"settings":{"dispatch_url":"http://dispatch.internal.example"},
			"issues":{"TAKE-1":{"key":"TAKE-1","phase":"planning","tree":"TAKE-1","status":"doing","slot":{"index":0}}}}`,
			takeoverStateSchema, takeoverStateID, takeoverStateRun)
	})
	legion := httptest.NewServer(mux)
	t.Cleanup(legion.Close)
	tx := r.begin()
	r.exec(tx, `insert into legion_settings (project, state_url, created_by) values ('TAKE', $1, '{"kind":"user","id":"alice"}')`, legion.URL)
	r.exec(tx, `insert into projects (key, name, default_assignee) values ('TFILL', 'Fill inputs', 'alice')`)
	r.exec(tx, `insert into issues (key, project_key, number, title, created_by, rank)
		select 'TFILL-' || n, 'TFILL', n, 'Fill issue ' || n, '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
		from generate_series(1, $1::int) n`, takeoverFillIssues)
	r.exec(tx, `update embeddings set project_key = null where kind = 'issue' and id like 'TFILL-%'`)
	r.exec(tx, `update embeddings_project_key_backfill set kind = '', id = '', done = false`)
	r.exec(tx, `delete from search_items`)
	r.exec(tx, `update search_items_fill set kind = '', id = '', done = false, completed_at = null`)
	r.exec(tx, `update meaning_vectors_fill set kind = '', id = '', done = false, paused = false, requires_backup = false`)
	// C's boot pass settles this mark; stageOwedWork leaves two more for D.
	r.exec(tx, `insert into check_states_owed (issue_key) values ('TAKE-1')`)
	r.exec(tx, `insert into comments (issue_key, author, body, created_at)
		select 'TAKE-1', '{"kind":"user","id":"alice"}', 'Takeover text ' || n, now() - n * interval '1 second'
		from generate_series(1, 1001) n`)
	// Keep the live search queue from satisfying the pre-trigger fill's seed.
	r.exec(tx, `delete from search_items_queue`)
	r.exec(tx, `insert into text_tree_rebuild (version, through, done) values ($1, now(), false)
		on conflict (version) do update set through = excluded.through, done = false`, pmdoc.DisplayTreeVersion)
	if err := tx.Commit(testwait.Context(t)); err != nil {
		t.Fatalf("commit the fill seeds: %v", err)
	}
}

func (r *workerTakeoverRig) holdFillCursors() pgx.Tx {
	r.t.Helper()
	tx := r.begin()
	for _, row := range workerTakeovers {
		if row.fill == "" {
			continue
		}
		if row.fill == "text_tree_rebuild" {
			r.exec(tx, `select 1 from text_tree_rebuild where version = $1 for update`, pmdoc.DisplayTreeVersion)
		} else {
			r.exec(tx, `select 1 from `+row.fill+` for update`)
		}
	}
	return tx
}

func (r *workerTakeoverRig) stageOwedWork() pgx.Tx {
	r.t.Helper()
	tx := r.begin()
	for _, statement := range []string{
		`insert into architecture_sources (project_key, repo, branch, enabled, installation_id, created_by)
			values ('TAKE', 'acme/arch', 'main', true, 77, '{"kind":"user","id":"alice"}')`,
		// ci-reconcile's pending work is purged from the CI KV bucket while C is frozen.
		`update delivery_settings set last_reconcile_at = null, last_error = null`,
		`insert into comments (issue_key, author, body) values ('TAKE-1', '{"kind":"user","id":"alice"}', 'zqxpl')`,
		`update refs set excerpt_version = null where from_kind = 'artifact' and from_id = ` + takeoverExcerptDoc + `::text and to_kind = 'issue' and to_id = 'TAKE-1'`,
		`insert into artifact_versions (artifact_id, number, markdown, authors)
			select artifact_id, max(number) + 1, 'After a human edit.', '[]' from artifact_versions
			where artifact_id = ` + takeoverNoticeDoc + ` group by artifact_id`,
		`insert into document_edit_notices (artifact_id, from_version, to_version, editors, last_editor, due_at)
			select artifact_id, max(number) - 1, max(number), '["alice"]', '{"kind":"user","id":"alice"}', now() - interval '1 second'
			from artifact_versions where artifact_id = ` + takeoverNoticeDoc + ` group by artifact_id`,
		`insert into document_block_versions (artifact_id) values (` + takeoverBlockDoc + `)
			on conflict (artifact_id) do update set version = null, store_owed_at = now()`,
		`insert into refs_forms_owed (kind, id) values ('artifact', ` + takeoverFormsDoc + `)
			on conflict (kind, id) do update set enqueued_at = now()`,
		`update issues set status = 'done', closed_at = now(), updated_at = now() where key = 'TAKE-3'`,
		`insert into request_keys (login, idempotency_key, request_digest, method, path, created_at)
			values ('alice', 'takeover-expired', 'digest', 'POST', '/api/v1/issues', now() - interval '2 days')`,
		`insert into dpop_proofs values ('takeover-expired', 'https://dispatch.test/', now() - interval '1 hour')`,
		`insert into server_processes (instance, commit, heartbeat_at, signing_keys, owner_lock_protocol)
			values (gen_random_uuid(), 'takeover-stale', now() - interval '11 minutes', '{stale}', ` + strconv.Itoa(store.OwnerLockProtocol) + `)`,
		`insert into check_states_owed (issue_key) values ('TAKE-2'), ('TAKE-5')`,
	} {
		r.exec(tx, statement)
	}
	// A mention attempt owed with no delivery intent, as a build before the intents left it,
	// whose comment no longer holds its mention: nothing can send it, so the delivery resume
	// settles it.
	r.exec(tx, `with comment as (
		insert into comments (issue_key, author, body)
		values ('TAKE-1', '{"kind":"user","id":"alice"}', 'Owed at takeover')
		returning id
	)
	insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at)
	select id, 'session:' || $1, 1, 'steer', $1, 'pending', now() - interval '10 minutes', now() - interval '10 minutes' from comment`, resumeSession.SessionID)
	appendUpdates := func(docQuery string, texts ...string) int64 {
		r.t.Helper()
		ctx := poolguard.WithTransactionTracking(testwait.Context(r.t))
		var artifact string
		if err := tx.QueryRow(ctx, `select `+docQuery+`::text`).Scan(&artifact); err != nil {
			r.t.Fatal(err)
		}
		return appendDocUpdates(r.t, ctx, r.database, tx, artifact, texts...)
	}
	r.compactionHead = appendUpdates(takeoverCompactionDoc, "Fold one.", "Fold two.", "Fold three.")
	r.exec(tx, `update doc_updates set created_at = now() - interval '1 hour' where artifact_id = `+takeoverCompactionDoc)
	r.exec(tx, `delete from doc_settlements_pending where artifact_id = `+takeoverCompactionDoc)
	appendUpdates(takeoverSettlementDoc, "The version that the surviving worker settles.")
	r.exec(tx, `update doc_settlements_pending set marked_at = now() - interval '2 minutes' where artifact_id = `+takeoverSettlementDoc)
	r.appendEvent(tx, "TAKE-1", "issue.updated", map[string]any{"key": "TAKE-1", "title": takeoverOutboxTitle})
	return tx
}

// cancelStagedWaiters cancels each statement of C that waits on a lock the staged transaction
// holds, and waits until none is left and no statement of C still runs, so that no update C sent
// before it stopped commits after the staged work: SIGSTOP stops C's process, not its Postgres
// backends. A statement of C that waits on another session's lock is left alone. The waiters are
// read from the lock queue (pg_blocking_pids), because a waiting backend's wait_event_type can read
// no wait (packages/envoy/lockwaittest). The wait holds once its read has found nothing for
// stagedWaitersQuiet, which a statement C sent just before it stopped reaches its backend within.
func (r *workerTakeoverRig) cancelStagedWaiters(seed pgx.Tx) {
	r.t.Helper()
	ctx := testwait.Context(r.t)
	var blocker int32
	if err := seed.QueryRow(ctx, `select pg_backend_pid()`).Scan(&blocker); err != nil {
		r.t.Fatalf("read the staged transaction's backend PID: %v", err)
	}
	var quietSince time.Time
	testwait.Until(r.t, "no statement of C that the staged transaction blocks or that still runs",
		func() ([]string, bool) {
			var pending []string
			if err := r.database.Pool.QueryRow(ctx, `
				with activity as materialized (
					select pid, application_name, query, state,
					       pg_blocking_pids(pid) as blockers
					from pg_stat_activity
					where datname = current_database() and starts_with(application_name, $1)
				)
				select array_agg(format('%s (pid %s, %s): %s', application_name, pid,
				                         case when $2 = any(blockers) then 'cancel sent: ' || pg_cancel_backend(pid)::text
				                              else 'still running' end, query))
				from activity
				where $2 = any(blockers) or (state = 'active' and cardinality(blockers) = 0)
			`, takeoverWorkerC, blocker).Scan(&pending); err != nil {
				r.t.Fatalf("read C's statements before committing the staged work: %v", err)
			}
			if len(pending) > 0 {
				quietSince = time.Time{}
				return pending, false
			}
			if quietSince.IsZero() {
				quietSince = time.Now()
			}
			return nil, time.Since(quietSince) >= stagedWaitersQuiet
		})
}

// stagedWaitersQuiet is how long cancelStagedWaiters reads no statement of C before it holds.
const stagedWaitersQuiet = 100 * time.Millisecond

func (r *workerTakeoverRig) begin() pgx.Tx {
	r.t.Helper()
	tx, err := r.database.Pool.Begin(testwait.Context(r.t))
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.t.Context()), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(ctx)
	})
	return tx
}

func (r *workerTakeoverRig) exec(tx pgx.Tx, query string, args ...any) {
	r.t.Helper()
	if _, err := tx.Exec(testwait.Context(r.t), query, args...); err != nil {
		r.t.Fatalf("seed %s: %v", query, err)
	}
}

func appendDocUpdates(t *testing.T, ctx context.Context, database *store.Store, tx pgx.Tx, artifact string, texts ...string) int64 {
	t.Helper()
	versioned := docs.NewPgVersioned(database)
	document := crdt.New()
	fragment := document.GetXmlFragment("prosemirror")
	var head int64
	for _, text := range texts {
		tree, err := pmdoc.Parse(text)
		if err != nil {
			t.Fatal(err)
		}
		prior := document.StateVector()
		if err := document.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, tree) }); err != nil {
			t.Fatal(err)
		}
		version, err := versioned.AppendUpdateTx(ctx, tx, artifact, crdt.EncodeStateAsUpdateV1(document, prior), true)
		if err != nil {
			t.Fatalf("append update to %s: %v", artifact, err)
		}
		head = int64(version)
	}
	return head
}

func (r *workerTakeoverRig) appendEvent(tx pgx.Tx, issue, kind string, payload map[string]any) {
	r.t.Helper()
	if _, err := events.NewBroker().Append(poolguard.WithTransactionTracking(testwait.Context(r.t)), tx, model.Event{
		IssueKey: &issue, Type: kind, Actor: model.Actor{Kind: "user", ID: "alice"}, Notify: true, Payload: payload,
	}); err != nil {
		r.t.Fatalf("append %s to %s: %v", kind, issue, err)
	}
}

func (r *workerTakeoverRig) appendClose() {
	r.t.Helper()
	tx := r.begin()
	r.appendEvent(tx, "TAKE-3", "issue.closed", map[string]any{"key": "TAKE-3", "title": "Test document 3", "status": "done"})
	if err := tx.Commit(testwait.Context(r.t)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *workerTakeoverRig) requestVerify() uint64 {
	r.t.Helper()
	// Use PR #8 so ci-verify writes a distinct KV key from ci-reconcile's PR #7.
	key := cistore.Key(ciReconcileOwner, ciReconcileName, "8", ciReconcileHeadSHA)
	value := fmt.Sprintf(`{"kind":"verify","owner":%q,"repo":%q,"number":"8","sha":%q,"generation":1}`,
		ciReconcileOwner, ciReconcileName, ciReconcileHeadSHA)
	revision, err := r.ci.Put("verify."+key, []byte(value))
	if err != nil {
		r.t.Fatalf("request CI verification: %v", err)
	}
	return revision
}

func (r *workerTakeoverRig) verified(revision uint64) bool {
	r.t.Helper()
	key := cistore.Key(ciReconcileOwner, ciReconcileName, "8", ciReconcileHeadSHA)
	entry, err := r.ci.Get(key)
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return false
	}
	if err != nil {
		r.t.Fatal(err)
	}
	var state cistore.State
	if err := json.Unmarshal(entry.Value(), &state); err != nil {
		r.t.Fatal(err)
	}
	return state.VerifiedRev >= revision
}

func (r *workerTakeoverRig) publishIntakes() {
	r.t.Helper()
	publishMergedPullRequests(r.t, r.js, "takeover", 9, 1, 0)
	publishEnvelope(r.t, r.js, "github", contracts.GithubJobSubject("acme", "deploy", "500", "completed"), "takeover-job",
		`{"kind":"job","repo":"acme/deploy","run_id":"500","job_id":"9001","name":"production","status":"completed","conclusion":"success"}`)
	publishEnvelope(r.t, r.js, "agent", contracts.LegionStateSubject("take"), "takeover-state", fmt.Sprintf(
		`{"project":"TAKE","run":%q,"stateId":%q,"firstSeq":2,"seq":2,"at":%q,"events":[
			{"seq":2,"kind":"change","issue":"TAKE-1","changes":[{"field":"phase","old":"planning","new":"implementing"}]}]}`,
		takeoverStateRun, takeoverStateID, time.Now().UTC().Format(time.RFC3339Nano)))
	// A fetch C made before it froze waits on the server for its fetch wait, and would take the
	// copy for an acknowledgement C never sends, held from D for the durable's ack wait.
	testwait.Until(r.t, "C's last fetch of "+bus.DispatchCIDurable+" to expire", func() (int, bool) {
		waiting := r.consumer(bus.DispatchCIDurable).NumWaiting
		return waiting, waiting == 0
	})
	subject := contracts.GithubCICopySubject("acme", "takeover", "workflow_job", "completed")
	data, err := json.Marshal(contracts.Envelope{
		EventID: "event-ci-takeover", Source: "github", SourceEventID: "ci-takeover", Topic: subject,
		DedupeKey: contracts.GithubCICopyDedupeKey("ci-takeover"), IssuedAt: 1, PayloadSummary: "workflow_job", Payload: `{}`,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.js.PublishMsg(&natsgo.Msg{Subject: subject, Data: data, Header: natsgo.Header{natsgo.MsgIdHdr: []string{"ci-takeover"}}}); err != nil {
		r.t.Fatalf("publish a CI copy: %v", err)
	}
}

func publishEnvelope(t *testing.T, js natsgo.JetStreamContext, source, subject, id, payload string) {
	t.Helper()
	envelope, err := json.Marshal(contracts.Envelope{
		EventID: id, Source: source, SourceEventID: id, Topic: subject, DedupeKey: id,
		IssuedAt: time.Now().UnixMilli(), Payload: payload, TraceID: id,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish(subject, envelope, natsgo.MsgId(id)); err != nil {
		t.Fatalf("publish %s: %v", subject, err)
	}
}

func takeoverGitHub(t *testing.T, architectureURL string) (map[string]string, *githubtest.Webhook) {
	t.Helper()
	return workerGitHub(t, architectureURL, newMergedPullRequestFake(), nil)
}

func workerGitHub(t *testing.T, architectureURL string, pulls *mergedPullRequestFake, rate *serverRateGitHub) (map[string]string, *githubtest.Webhook) {
	t.Helper()
	key, pem := githubtest.Key(t)
	const clientID = "Iv1.multiprocess"
	webhook := githubtest.NewWebhook(t, &key.PublicKey, clientID, nil)
	ci := startCIReconcileGitHub(t)
	proxy := func(address string) *httputil.ReverseProxy {
		target, err := url.Parse(address)
		if err != nil {
			t.Fatal(err)
		}
		return httputil.NewSingleHostReverseProxy(target)
	}
	hookProxy, architectureProxy, ciProxy := proxy(webhook.URL()), proxy(architectureURL), proxy(ci.URL)
	pullProxy := proxy(pulls.serve(t, "worker"))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		path := req.URL.Path
		switch {
		case strings.HasPrefix(path, "/app/hook/deliveries"):
			hookProxy.ServeHTTP(w, req)
		case strings.HasPrefix(path, "/repos/acme/arch/"), strings.HasPrefix(path, "/app/installations/77/"):
			architectureProxy.ServeHTTP(w, req)
		case rate != nil && (path == "/app" || path == "/app/installations" ||
			path == "/installation/repositories" || path == serverCoreReadPath || path == "/rate_limit"):
			rate.serve(w, req)
		case strings.HasPrefix(strings.ToLower(path), "/repos/"+strings.ToLower(ciReconcileRepository)+"/"):
			ciProxy.ServeHTTP(w, req)
		case path == "/repos/acme/deploy/actions/runs/500/jobs":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"total_count":1,"jobs":[{"id":9001,"name":"production","status":"completed","conclusion":"success",
				"started_at":"2026-11-29T12:00:00Z","completed_at":"2026-11-29T12:02:00Z"}]}`)
		case req.Method == http.MethodPost && path == "/graphql":
			body, err := io.ReadAll(req.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if answer, ok := workerAloneMergeStateAnswer(body); ok {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, answer)
				return
			}
			req.Body = io.NopCloser(bytes.NewReader(body))
			pullProxy.ServeHTTP(w, req)
		default:
			pullProxy.ServeHTTP(w, req)
		}
	}))
	t.Cleanup(server.Close)
	env := githubAppEnv(t, server.URL)
	env["DISPATCH_APP_PEM_B64"] = base64.StdEncoding.EncodeToString([]byte(pem))
	env["DISPATCH_REVIEWER_APP_ID"] = ciReconcileReviewerApp
	return env, webhook
}

// workerAloneRow is one worker job's row of the worker-alone test. unitTests names the unit tests
// of the job's work this rig cannot run: all of it in a row with no check, and the rest of it
// beside one.
type workerAloneRow struct {
	job       jobID
	wait      time.Duration
	seed      func(*workerAloneRig)
	after     func(*workerAloneRig)
	check     func(*workerAloneRig)
	unitTests []string
}

var workerAloneWork = []workerAloneRow{
	{job: jobOutboxPublisher, wait: 6 * time.Second, seed: (*workerAloneRig).seedOutbox, check: (*workerAloneRig).checkOutbox},
	{job: jobEmbeddingQueue, wait: 5 * time.Second, check: workerAloneSQL(`select exists (
		select from embeddings where kind = 'issue' and id = 'ACME-1' and embedding is not null and model <> '' and embedded_at is not null)`)},
	{job: jobEmbeddingProjectKeyFill, seed: (*workerAloneRig).seedEmbeddingProjectKey, check: workerAloneSQL(`select
		(select done from embeddings_project_key_backfill)
		and exists (select from embeddings where kind = 'issue' and id = 'ACME-1' and project_key = 'ACME')`)},
	{job: jobMeaningVectorsFill, seed: (*workerAloneRig).seedMeaningVectorsFill, check: workerAloneSQL(`select done from meaning_vectors_fill`)},
	{job: jobMeaningVectorIndexBuild, unitTests: []string{
		"TestMeaningVectorIndexPassBuildsAfterPartitionListFailure",
		"TestMeaningVectorIndexesWaitForFillAndRepairLeftovers",
	}},
	{job: jobSearchItemsWorker, wait: time.Second, after: (*workerAloneRig).seedLiveSearch, check: (*workerAloneRig).checkLiveSearch},
	{job: jobSearchItemsFill, seed: (*workerAloneRig).seedSearchFill, check: workerAloneSQL(`select
		(select done from search_items_fill)
		and exists (select from search_items where kind = 'issue' and id = 'ACME-1')
		and exists (select from search_items s join comments c on s.kind = 'comment' and s.id = c.id::text
			where c.issue_key = 'ACME-1' and c.body = 'Term statistics input zqxpl.')`)},
	// This rig's search table is small, so its boot builds the indexes and starts no build.
	{job: jobSearchIndexBuild, unitTests: []string{"TestABootOnALargeSearchTableBuildsTheSearchIndexesWhileItServes"}},
	{job: jobIndexRetirement, seed: (*workerAloneRig).seedRetiredIndexes, check: workerAloneSQL(
		`select to_regclass('public.embeddings_cosine') is null`)},
	{job: jobPriorityMembersFill, seed: (*workerAloneRig).seedPriorityMembersFill, check: workerAloneSQL(`select
		(select done from priority_members_fill)
		and exists (select from priority_members where priority_id = 'alone-priority' and issue_key = 'ACME-1' and own)`)},
	{job: jobPriorityMembersFieldsFill, seed: (*workerAloneRig).seedPriorityMembersFieldsFill, check: workerAloneSQL(`select
		(select done from priority_members_fields_fill)
		and exists (select from priority_members m join issues i on i.key = m.issue_key
			where m.priority_id = 'alone-priority' and m.issue_key = 'ACME-1' and m.status = i.status)
		and not exists (select from priority_members where issue_key = 'GONE-1')`)},
	{job: jobPriorityMembersOrderFill, seed: (*workerAloneRig).seedPriorityMembersOrderFill, check: workerAloneSQL(`select done from priority_members_order_fill`)},
	{job: jobMergeWindowJournalPrune, seed: (*workerAloneRig).seedMergeWindowJournal, check: workerAloneSQL(`select
		not exists (select from merge_window_events where repo = 'acme/alone')
		and not exists (select from merge_window_dispatch_changes where issue = 'ACME-1' and source_id = 'alone')`)},
	{job: jobIssueResolvedFill, seed: (*workerAloneRig).seedIssueResolvedFill, check: workerAloneSQL(`select
		(select done from issue_resolved_fill)
		and exists (select from issue_resolved where issue_key = 'ACME-1')`)},
	{job: jobSettlementResumption, seed: (*workerAloneRig).seedSettlement, check: (*workerAloneRig).checkSettlement},
	{job: jobTermStatisticsRefresh, check: workerAloneSQL(`select
		exists (select from search_term_totals where project_key = 'ACME' and items > 0)
		and exists (select from search_term_stats where project_key = 'ACME' and lexeme = 'zqxpl' and ndoc = 1)`)},
	{job: jobTaskProgressReconciliation, check: workerAloneSQL(`select exists (
		select from issues where key = 'ACME-2' and tasks_done = 1 and tasks_total = 2 and tasks_version = 1)`)},
	{job: jobReferenceExcerptReconciliation, seed: (*workerAloneRig).seedExcerpt, check: (*workerAloneRig).checkExcerpt},
	{job: jobCompactionSweep, seed: (*workerAloneRig).seedCompaction, check: (*workerAloneRig).checkCompaction},
	// The coverage fixture includes the component prose that the display tree fill reads.
	{job: jobSearchCoverageCounts, seed: (*workerAloneRig).seedCoverage, check: (*workerAloneRig).checkCoverage},
	{job: jobDisplayTreeFill, seed: (*workerAloneRig).seedDisplayTrees, check: (*workerAloneRig).checkDisplayTrees},
	// A young test database has no heap to freeze, so the row reads the leased pass alone.
	{job: jobHNSWFreeze, check: (*workerAloneRig).checkHNSWFreeze, unitTests: []string{
		"TestHNSWFreezeRunsOneVacuumAcrossTwoServerProcesses",
		"TestTheFirstFreezePassNamesEveryHNSWTableAndItsAge",
	}},
	{job: jobEditNotices, seed: (*workerAloneRig).seedEditNotice, check: (*workerAloneRig).checkEditNotice},
	{job: jobBlockIndexReconciliation, seed: (*workerAloneRig).seedBlockIndex, check: (*workerAloneRig).checkBlockIndex},
	// The step ticks every docs.BlockIndexReconcileInterval, and a tick that finds the seeded
	// documents still owing their block index leaves them to the next one. This rig runs one
	// build, so no process of another build appends what the second phase catches up, and that
	// phase's unit test stays named.
	{job: jobDecisionStep, wait: 2 * docs.BlockIndexReconcileInterval, seed: (*workerAloneRig).seedDecisionStep,
		check: (*workerAloneRig).checkDecisionStep, unitTests: []string{"TestACatchUpWhoseApplyFailsOnTheFinalPassIsAppliedOnTheNextTick"}},
	{job: jobRefsFormsReconciliation, seed: (*workerAloneRig).seedRefsForms, check: (*workerAloneRig).checkRefsForms},
	{job: jobKeptCounts, seed: (*workerAloneRig).seedKeptCount, check: (*workerAloneRig).checkKeptCount},
	{job: jobIssueAskRepair, wait: 2 * time.Second, after: (*workerAloneRig).seedAsk, check: workerAloneSQL(`select exists (
		select from asks where issue_key = 'ACME-3' and state = 'resolved' and resolution->>'kind' = 'withdrawn')`)},
	{job: jobGitHubReadsCopy, seed: (*workerAloneRig).seedGitHubReads, check: (*workerAloneRig).checkGitHubReads},
	{job: jobWebhookRedelivery, wait: 2 * time.Second, seed: (*workerAloneRig).seedRedelivery, check: (*workerAloneRig).checkRedelivery},
	{job: jobCIReconcile, wait: 2 * time.Second, seed: (*workerAloneRig).seedCI, check: (*workerAloneRig).checkCI},
	{job: jobCIVerify, unitTests: []string{
		"TestAReadyHeadIsPublishedByTheFirstVerifyPassAfterItsRequest",
		"TestTheVerifyLoopTakesItsLeaseOnlyWhenARequestWaits",
	}},
	{job: jobMergeStateReads, seed: (*workerAloneRig).seedMergeState, check: (*workerAloneRig).checkMergeState},
	{job: jobMergeWindowReconcile, unitTests: []string{
		"TestWindowReconcileReadsGitHubsCapturedAnswers",
		"TestAPullRequestNoEventReachedGetsItsHeadRow",
	}},
	{job: jobMergeWindow, unitTests: []string{
		"TestEventsRecomputeTouchedVerdicts",
		"TestReconcileFindsALostEvent",
	}},
	// Both need a merge window or merge-group cancel list, which this rig gives none.
	{job: jobMergeBot, unitTests: []string{"TestMergeBotStagingRuntime"}},
	{job: jobMergeGroupCancel, unitTests: []string{"TestMergeGroupCancelInTwoDispatchProcesses"}},
	{job: jobArchitectureImport, seed: (*workerAloneRig).seedArchitecture, check: (*workerAloneRig).checkArchitecture},
	{job: jobGitHubRateReading, check: (*workerAloneRig).checkRateReading},
	{job: jobDeliveryReconcile, seed: (*workerAloneRig).seedDeliverySettings, check: (*workerAloneRig).checkDeliveryReconcile},
	{job: jobDeployFanOut, seed: (*workerAloneRig).seedDeployFanOut, check: workerAloneSQL(`select
		(select count(*) from events where type = 'deploy.recorded' and issue_key = 'ACME-9'
			and payload->>'repo' = 'acme/fan-out' and payload->>'program' = 'worker-alone') = 1
		and exists (select from deploys where repo = 'acme/fan-out' and program = 'worker-alone'
			and fanned_out_at is not null and fan_out_cursor is null)`)},
	{job: jobDeliveryIntakes, wait: 5 * time.Second, seed: (*workerAloneRig).seedDeliveryRun,
		after: (*workerAloneRig).publishDelivery, check: (*workerAloneRig).checkDeliveryIntakes},
	{job: jobLegionIntake, wait: 5 * time.Second, seed: (*workerAloneRig).seedLegionIntake,
		after: (*workerAloneRig).publishLegion, check: (*workerAloneRig).checkLegionIntake},
	{job: jobSuggestionOutcomeSweep, wait: time.Minute, seed: (*workerAloneRig).seedSuggestion, check: (*workerAloneRig).checkSuggestion},
	{job: jobCheckStates, seed: (*workerAloneRig).seedCheckStates, check: workerAloneSQL(`select not exists (
		select from check_states_owed where issue_key = 'ACME-2')`), unitTests: []string{
		"TestAMarkWrittenBeforeTheSettlerStartsIsSettledByItsPassAtStart",
		"TestTwoWritersAndTheSettlerEndWithThePublishedStateDispatchComputes",
	}},
	{job: jobLegionFacts, wait: 2 * time.Second, seed: (*workerAloneRig).seedFacts, check: (*workerAloneRig).checkFacts},
	{job: jobMaintenanceSweep, wait: 2 * time.Second, seed: (*workerAloneRig).seedMaintenance, check: workerAloneSQL(`select
		not exists (select from request_keys where idempotency_key = 'worker-alone-expired')
		and not exists (select from dpop_proofs where jti = 'worker-alone-expired')`)},
	{job: jobDeliveryResume, wait: 2 * time.Second, seed: (*workerAloneRig).seedResume, check: (*workerAloneRig).checkResume},
	{job: jobRegistryPrune, wait: 2 * time.Second, seed: (*workerAloneRig).seedRegistry, check: (*workerAloneRig).checkRegistry},
	// This rig configures no ClickHouse, so the job does not start here.
	{job: jobEventStoreMigrations, unitTests: []string{
		"TestDispatchAppliesTheEventStoreAtBoot",
		"TestRunTriesAgainUntilARunAppliesEveryMigration",
		"TestRunStoresTheBootSnapshotAfterTheMigrations",
	}},
	// The review hash fill is the one-shot repair the rig can seed; the rig has no sign-in pool
	// for the refresh-token retirement, and the parent status pass runs once a step-on gate opens.
	{job: jobBootRepairs, seed: (*workerAloneRig).seedLegacyReview, check: workerAloneSQL(`select exists (
		select from artifact_reviews r join artifacts a on a.id = r.artifact_id
		where a.slug = 'legacy-review' and r.content_sha256_source = 'backfill'
			and r.content_sha256 = artifact_version_text_sha256(r.artifact_id, r.version))`),
		unitTests: []string{"TestEachBootRepairResumesOnTheOtherProcessAfterItsHolderIsKilled"}},
	{job: jobCIIntake, after: (*workerAloneRig).publishCICopy, check: workerAloneSQL(`select exists (
		select from ci_event_positions where durable = '` + bus.DispatchCIDurable + `' and last_applied_seq > 0)`)},
	{job: jobPrivateProjects, seed: (*workerAloneRig).seedPrivateProject, check: (*workerAloneRig).checkPrivateProject},
}

func TestEveryWorkerJobHasAWorkerAloneRow(t *testing.T) {
	t.Parallel()
	found := make(map[string]int)
	for _, row := range workerAloneWork {
		if row.check == nil && len(row.unitTests) == 0 {
			t.Errorf("worker-alone row %q: want a result check, named unit tests or both", jobs[row.job].name)
		}
		found[jobs[row.job].name]++
	}
	for _, job := range jobs {
		// All-role infrastructure is covered by the role boot tests.
		if job.roles == roles.All || job.roles&workerRole == 0 {
			continue
		}
		if found[job.name] != 1 {
			t.Errorf("worker job %q: %d worker-alone rows, want one", job.name, found[job.name])
		}
		delete(found, job.name)
	}
	for _, name := range slices.Sorted(maps.Keys(found)) {
		t.Errorf("worker-alone row %q has no worker job", name)
	}
}

func TestAWorkerAloneDoesTheWorkOfEachLoop(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 1)
	binary := cmdtest.BuildStamped(t, "envoy-dispatch-worker-alone", workerAloneBuild, serverTag)
	db := storetest.Open(t)
	natsServer, natsURL := multiprocessNATS(t)
	makeCIStateBucket(t, natsURL)
	conn := testnats.Connect(t, natsURL)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	listener := startFakeListener(t, resumeSession)
	architecture := startArchitectureGitHub(t, takeoverArchitecture, map[string]map[string]string{
		takeoverArchitecture: {"queue.md": "---\ntitle: Queue\n---\nThe queue.\n"},
	})
	architecture.holdBlobs(takeoverArchitecture)
	pulls := newMergedPullRequestFake()
	rate := &serverRateGitHub{graphQLReset: time.Now().Add(time.Hour).Unix(), coreResetReady: make(chan struct{})}
	env, webhook := workerGitHub(t, architecture.server.URL, pulls, rate)
	ctx, cancel := context.WithTimeout(testwait.Context(t), time.Minute)
	defer cancel()
	r := workerAloneRig{
		t: t, ctx: ctx, db: db, listener: listener, conn: conn, js: js, ci: ciStateBucket(t, natsURL),
		natsServer: natsServer, webhook: webhook, pulls: pulls,
	}
	r.seedIssues()
	for _, row := range workerAloneWork {
		if row.seed != nil {
			row.seed(&r)
		}
	}
	maps.Copy(env, devEmbedderOptions.Env)
	maps.Copy(env, listener.quickSweepEnv())
	for _, name := range []string{"DISPATCH_TEST_LEASE_INTERVAL", "DISPATCH_TEST_CI_RECONCILE_INTERVAL", "DISPATCH_TEST_REDELIVERY_INTERVAL"} {
		env[name] = "2s"
	}
	env["DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE"] = clock.DeadlineAt(testwait.GiveUpAt(t)).String()
	for _, name := range []string{"DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START", "DISPATCH_TEST_RECONCILE_AT_START", "DISPATCH_TEST_CI_RECONCILE_AT_START"} {
		env[name] = "1"
	}
	r.p = startTaggedRole(t, db, "worker-alone", "worker", dispatchOptions{Binary: binary, NATSURL: natsURL, Env: env, SettleDelay: resumingSettleDelay})
	r.p.waitHealthy(t)
	if fields := roleLogFields(t, r.p, roleBootLog); fields["roles"] != "worker" {
		t.Fatalf("started roles %q, want worker alone", fields["roles"])
	}
	r.instance = roleRegistryInstance(t, db, r.p)
	t.Run(jobs[jobGitHubReadsCopy].name, func(t *testing.T) {
		r := r.forRow(t, 0)
		defer r.cancel()
		defer architecture.releaseHeld()
		r.checkGitHubReads()
	})
	for _, row := range workerAloneWork {
		if row.after != nil {
			t.Run(jobs[row.job].name+" seed after boot", func(t *testing.T) {
				r := r.forRow(t, row.wait)
				defer r.cancel()
				row.after(&r)
			})
		}
	}
	check := func(t *testing.T, row workerAloneRow) {
		if len(row.unitTests) != 0 {
			t.Logf("what this rig cannot run is covered by %s", strings.Join(row.unitTests, ", "))
		}
		if row.check == nil {
			return
		}
		r := r.forRow(t, row.wait)
		defer r.cancel()
		row.check(&r)
	}
	usesEventGap := func(job jobID) bool { return job == jobSuggestionOutcomeSweep || job == jobLegionFacts }
	// The rows run one at a time. A parallel subtest waits for a -parallel slot while this test
	// holds its process slots, and the tests that hold those slots can be waiting for process slots
	// (dispatchSlots), so neither side would move.
	t.Run("startup and live work", func(t *testing.T) {
		for _, row := range workerAloneWork {
			if row.job == jobGitHubReadsCopy || usesEventGap(row.job) {
				continue
			}
			t.Run(jobs[row.job].name, func(t *testing.T) {
				check(t, row)
			})
		}
	})
	// A new process's first suggestion pass awaits a proven in-memory horizon.
	// Open the gap only after that pass, then read both cursors during an actual
	// pass with the lower transaction still open.
	t.Run("event cursor fence", func(t *testing.T) {
		fence := r.forRow(t, 2*time.Minute)
		defer fence.cancel()
		fence.waitSQL(`select event_id > 0 from suggestion_outcome_cursor`)
		fence.openEventGap()
		fence.checkHeldCursors()
		if err := fence.lowTx.Commit(fence.ctx); err != nil {
			t.Fatalf("commit the lower event %d: %v", fence.low, err)
		}
		r.high = fence.high
		for _, row := range workerAloneWork {
			if usesEventGap(row.job) {
				t.Run(jobs[row.job].name, func(t *testing.T) {
					check(t, row)
				})
			}
		}
	})
}

type workerAloneRig struct {
	t          *testing.T
	ctx        context.Context
	cancel     context.CancelFunc
	db         *store.Store
	p          *dispatchProcess
	instance   string
	listener   *fakeListener
	conn       *natsgo.Conn
	natsServer *testnats.Server
	js         natsgo.JetStreamContext
	ci         natsgo.KeyValue
	webhook    *githubtest.Webhook
	pulls      *mergedPullRequestFake

	settlement, compaction, excerpt, editNotice, blockIndex, refsForms string
	compactionHead                                                     int64
	facts                                                              legiontest.Fixture
	lowTx                                                              pgx.Tx
	low, high                                                          int64
	highAt                                                             time.Time
	outboxIDs                                                          []int64
	subs                                                               []*natsgo.Subscription
	redelivery                                                         int64
	owed                                                               deliveryUnderTest
	unsendable                                                         string
	keptAsk                                                            string
}

// forRow bounds one row's check from the moment it runs: a parallel subtest can wait for a free
// slot of the test binary long after the worker booted, and its bound counts none of that wait.
func (r workerAloneRig) forRow(t *testing.T, wait time.Duration) workerAloneRig {
	r.t = t
	r.ctx, r.cancel = context.WithTimeout(testwait.Context(t), wait+30*time.Second)
	return r
}

func (r *workerAloneRig) waitFor(what string, holds func() bool) {
	r.t.Helper()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		if holds() {
			return
		}
		select {
		case <-r.ctx.Done():
			r.t.Fatalf("waiting for %s: %v", what, r.ctx.Err())
		case <-r.p.Exited:
			r.t.Fatalf("worker exited while waiting for %s: %v", what, r.p.Cmd.ProcessState)
		case <-tick.C:
		}
	}
}

func (r *workerAloneRig) exec(query string, args ...any) {
	r.t.Helper()
	if _, err := r.db.Pool.Exec(r.ctx, query, args...); err != nil {
		r.t.Fatalf("seed worker input: %v\n%s", err, query)
	}
}

func (r *workerAloneRig) scan(query string, args []any, dest ...any) {
	r.t.Helper()
	if err := r.db.Pool.QueryRow(r.ctx, query, args...).Scan(dest...); err != nil {
		r.t.Fatalf("read worker fixture or result: %v\n%s", err, query)
	}
}

func (r *workerAloneRig) sqlBool(query string, args ...any) bool {
	r.t.Helper()
	var held bool
	r.scan(query, args, &held)
	return held
}

func (r *workerAloneRig) waitSQL(query string, args ...any) {
	r.t.Helper()
	r.waitFor(query, func() bool { return r.sqlBool(query, args...) })
}

func workerAloneSQL(query string) func(*workerAloneRig) {
	return func(r *workerAloneRig) { r.waitSQL(query) }
}

const workerAloneActor = `'{"kind":"user","id":"alice"}'`

func (r *workerAloneRig) seedIssues() {
	textversionstest.SeedIssue(r.t, r.db)
	textversionstest.Commit(r.t, r.db, func(tx pgx.Tx) {
		textversionstest.InsertIssue(r.t, tx, 2, "Uncounted tasks", "- [x] a\n- [ ] b")
		textversionstest.InsertIssue(r.t, tx, 3, "Open ask to withdraw")
	})
	r.exec(`insert into comments (issue_key, author, body) values ('ACME-1', ` + workerAloneActor + `, 'Term statistics input zqxpl.')`)
}

// seedLegacyReview writes an approval review of a document on ACME-1 with no content hash, as a
// build before the hash column wrote it, for the review hash fill among the boot repairs.
func (r *workerAloneRig) seedLegacyReview() {
	r.t.Helper()
	tx, err := r.db.Pool.Begin(r.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(r.ctx) }()
	if _, err := tx.Exec(r.ctx, `
		with document as (
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ('ACME-1', 'ACME', 'legacy-review', 'legacy-review.md', 'doc', false, `+workerAloneActor+`)
			returning id
		)
		insert into artifact_versions (artifact_id, number, markdown) select id, 1, 'The reviewed document.' from document`); err != nil {
		r.t.Fatalf("seed the reviewed document: %v", err)
	}
	if _, err := tx.Exec(r.ctx, `alter table artifact_reviews disable trigger artifact_reviews_content_sha256_insert`); err != nil {
		r.t.Fatal(err)
	}
	if _, err := tx.Exec(r.ctx, `
		insert into artifact_reviews (artifact_id, version, state, actor)
		select id, 1, 'approved', `+workerAloneActor+` from artifacts where slug = 'legacy-review'`); err != nil {
		r.t.Fatalf("seed the legacy review: %v", err)
	}
	// The review's deferred constraint triggers fire first, as seedLegacyBootReviews has them: a
	// table with pending trigger events takes no ALTER TABLE.
	if _, err := tx.Exec(r.ctx, `
		set constraints all immediate;
		alter table artifact_reviews enable trigger artifact_reviews_content_sha256_insert`); err != nil {
		r.t.Fatal(err)
	}
	if err := tx.Commit(r.ctx); err != nil {
		r.t.Fatal(err)
	}
}

// publishCICopy publishes a GitHub delivery on the CI lane, as the listener stores one, once the CI
// intake has made its durable, so the copy is the durable's to take.
func (r *workerAloneRig) publishCICopy() {
	r.t.Helper()
	r.waitFor("the CI intake's durable", func() bool {
		_, err := r.js.ConsumerInfo(bus.Stream, bus.DispatchCIDurable)
		return err == nil
	})
	subject := contracts.GithubCICopySubject("acme", "ci-alone", "workflow_job", "completed")
	data, err := json.Marshal(contracts.Envelope{
		EventID: "event-ci-alone", Source: "github", SourceEventID: "ci-alone", Topic: subject,
		DedupeKey: contracts.GithubCICopyDedupeKey("ci-alone"), IssuedAt: 1, PayloadSummary: "workflow_job", Payload: `{}`,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.js.PublishMsg(&natsgo.Msg{Subject: subject, Data: data, Header: natsgo.Header{natsgo.MsgIdHdr: []string{"ci-alone"}}}); err != nil {
		r.t.Fatalf("publish a CI copy: %v", err)
	}
}

// seedPrivateProject makes a private project of no issue, for the private-projects bucket's writer.
func (r *workerAloneRig) seedPrivateProject() {
	r.exec(`insert into people (email, member_kind) values ('olga@example.com', 'full') on conflict do nothing`)
	r.exec(`insert into projects (key, name, default_assignee, owner, visibility)
		values ('PRIV', 'Private', 'olga@example.com', 'olga@example.com', 'private')`)
}

// checkPrivateProject waits for the private-projects bucket to hold the private project's key.
func (r *workerAloneRig) checkPrivateProject() {
	r.t.Helper()
	kv, err := r.js.KeyValue(bus.PrivateProjectsBucket)
	if err != nil {
		r.t.Fatalf("open the private-projects bucket: %v", err)
	}
	r.waitFor("the private-projects bucket to hold PRIV", func() bool {
		_, err := kv.Get("PRIV")
		return err == nil
	})
}

func (r *workerAloneRig) seedEmbeddingProjectKey() {
	r.exec(`update embeddings set project_key = null where kind = 'issue' and id = 'ACME-1'`)
	r.exec(`update embeddings_project_key_backfill set kind = '', id = '', done = false`)
}

func (r *workerAloneRig) seedSearchFill() {
	r.exec(`delete from search_items`)
	r.exec(`delete from search_items_queue`)
	r.exec(`update search_items_fill set kind = '', id = '', done = false, completed_at = null`)
}

// seedRetiredIndexes builds the indexes this release retires again, as a database of the release
// before holds them.
func (r *workerAloneRig) seedRetiredIndexes() {
	for _, statement := range store.RetiredIndexRebuildsForTest() {
		r.exec(statement)
	}
}

// seedPriorityMembersFill leaves the stored membership empty under one advances tuple and the
// fill's record not done, as a database migrated before the triggers holds it.
func (r *workerAloneRig) seedPriorityMembersFill() {
	r.exec(`insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('issue', 'ACME-1', 'advances', 'priority', 'alone-priority', now(), ` + workerAloneActor + `, 0, true)`)
	r.exec(`delete from priority_members`)
	r.exec(`update priority_members_fill set cursor = '', done = false, completed_at = null`)
}

// seedPriorityMembersFieldsFill leaves a stored row with its fields unfilled and the fields fill's
// record not done, as a database holds the row of an issue deleted before 20261206010101 created
// the trigger that deletes a deleted issue's rows. The membership fill writes ACME-1's row with its
// fields (priority_members_recompute writes them since 20261206010100), and the two fills run at
// once, so this row, of an issue no issues row holds, is the one only the fields fill changes: its
// last batch deletes it. It runs after seedPriorityMembersFill, whose delete would take it too.
func (r *workerAloneRig) seedPriorityMembersFieldsFill() {
	r.exec(`insert into priority_members (priority_id, issue_key, own, inherited) values ('alone-priority', 'GONE-1', true, false)`)
	r.exec(`update priority_members_fields_fill set cursor = '', done = false, completed_at = null`)
}

// seedIssueResolvedFill leaves the stored resolutions empty and the fill's record not done, as a
// database migrated before the triggers holds it.
func (r *workerAloneRig) seedIssueResolvedFill() {
	r.exec(`delete from issue_resolved`)
	r.exec(`update issue_resolved_fill set cursor = '', done = false, completed_at = null`)
}

// seedMergeWindowJournal leaves a journal row older than the journal's life (30 days) and a
// Dispatch change older than a change's (one day), as a window that stopped reading leaves them.
func (r *workerAloneRig) seedMergeWindowJournal() {
	r.exec(`insert into merge_window_events (repo, number, head, kind, source, event_at)
		values ('acme/alone', 1, 'h', 'push', 'github', now() - interval '31 days')`)
	r.exec(`insert into merge_window_dispatch_changes (issue, kind, source_id, changed_at)
		values ('ACME-1', 'result', 'alone', now() - interval '2 days')`)
}

// seedPriorityMembersOrderFill leaves the order fill's record not done, as a database migrated
// before 20261206095644's fill finished holds it.
func (r *workerAloneRig) seedPriorityMembersOrderFill() {
	r.exec(`update priority_members_order_fill set cursor = '', done = false, completed_at = null`)
}

// seedMeaningVectorsFill leaves the meaning vector fill owed and running, as a database whose
// operator resumed the fill after its backup holds it.
func (r *workerAloneRig) seedMeaningVectorsFill() {
	r.exec(`update meaning_vectors_fill set kind = '', id = '', done = false, paused = false, requires_backup = false`)
}

// seedCheckStates marks ACME-2's check states owed, as a write of an input of them does.
func (r *workerAloneRig) seedCheckStates() {
	r.exec(`insert into check_states_owed (issue_key) values ('ACME-2')`)
}

func (r *workerAloneRig) checkHNSWFreeze() {
	r.waitFor("the worker's leased HNSW freeze pass", func() bool { return countLease(r.p, leaseRan, hnswfreeze.Lease) > 0 })
}

func (r *workerAloneRig) seedLiveSearch() {
	// The one-shot fill must be finished, so only the live queue can write these items.
	r.waitSQL(`select done from search_items_fill`)
	textversionstest.Commit(r.t, r.db, func(tx pgx.Tx) {
		textversionstest.InsertIssue(r.t, tx, 4, "Live search queue issue")
		if _, err := tx.Exec(r.ctx, `insert into comments (issue_key, author, body)
			values ('ACME-4', `+workerAloneActor+`, 'Live search queue comment.')`); err != nil {
			r.t.Fatal(err)
		}
	})
}

func (r *workerAloneRig) checkLiveSearch() {
	r.waitSQL(`select exists (select from search_items where kind = 'issue' and id = 'ACME-4')
		and exists (select from search_items s join comments c on s.kind = 'comment' and s.id = c.id::text
			where c.issue_key = 'ACME-4' and c.body = 'Live search queue comment.')`)
}

func (r *workerAloneRig) seedDocument(slug, markdown string) string {
	r.t.Helper()
	var id string
	r.scan(`insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('ACME-1', 'ACME', $1, $1 || '.md', 'doc', `+workerAloneActor+`) returning id::text`, []any{slug}, &id)
	r.exec(`insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, $2, '[]')`, id, markdown)
	return id
}

func (r *workerAloneRig) seedUpdates(id string, texts ...string) int64 {
	r.t.Helper()
	var head int64
	textversionstest.Commit(r.t, r.db, func(tx pgx.Tx) {
		ctx := poolguard.WithTransactionTracking(testwait.Context(r.t))
		head = appendDocUpdates(r.t, ctx, r.db, tx, id, texts...)
	})
	return head
}

func (r *workerAloneRig) seedSettlement() {
	r.settlement = r.seedDocument("settlement", "Before settlement.")
	r.seedUpdates(r.settlement, "Owed settlement.")
	r.exec(`update doc_settlements_pending set marked_at = now() - interval '2 minutes' where artifact_id = $1`, r.settlement)
}

func (r *workerAloneRig) checkSettlement() {
	r.waitFor("the worker's resumed document settlements line", func() bool {
		return r.p.logged("dispatch: resumed owed document settlements")
	})
	r.waitSQL(`select not exists (select from doc_settlements_pending where artifact_id = $1)
		and exists (select from artifact_versions where artifact_id = $1 and markdown like '%Owed settlement.%')`, r.settlement)
}

func (r *workerAloneRig) seedExcerpt() {
	const text = "# Worker excerpt\n\nSee dispatch://ACME-2 here.\n"
	r.excerpt = r.seedDocument("excerpt", text)
	r.seedUpdates(r.excerpt, text)
	r.exec(`delete from doc_settlements_pending where artifact_id = $1`, r.excerpt)
	r.exec(`insert into refs (from_kind, from_id, to_kind, to_id)
		values ('artifact', $1, 'issue', 'ACME-2')`, r.excerpt)
}

func (r *workerAloneRig) checkExcerpt() {
	r.waitSQL(`select exists (select from refs where from_kind = 'artifact' and from_id = $1
		and to_kind = 'issue' and to_id = 'ACME-2' and excerpt_version is not null)`, r.excerpt)
}

func (r *workerAloneRig) seedCompaction() {
	r.compaction = r.seedDocument("compact", "Before compaction.")
	r.compactionHead = r.seedUpdates(r.compaction, "Fold one.", "Fold two.", "Fold three.")
	r.exec(`update doc_updates set created_at = now() - interval '1 hour' where artifact_id = $1`, r.compaction)
	r.exec(`delete from doc_settlements_pending where artifact_id = $1`, r.compaction)
}

func (r *workerAloneRig) checkCompaction() {
	r.waitSQL(`select count(*) = 1 and coalesce(max(version) = $2, false) from doc_updates where artifact_id = $1`, r.compaction, r.compactionHead)
}

func (r *workerAloneRig) seedEditNotice() {
	r.editNotice = r.seedDocument("notice", "Before the human edit.")
	r.exec(`insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 2, 'After the human edit.', '[]')`, r.editNotice)
	r.exec(`insert into document_edit_notices (artifact_id, from_version, to_version, editors, last_editor, due_at)
		values ($1, 1, 2, '["alice"]', `+workerAloneActor+`, now() - interval '1 second')`, r.editNotice)
}

func (r *workerAloneRig) checkEditNotice() {
	r.waitSQL(`select not exists (select from document_edit_notices where artifact_id = $1) and
		exists (select from events where issue_key = 'ACME-1' and type = 'artifact.human_edited'
			and payload->>'artifact_id' = $1::text)`, r.editNotice)
}

func (r *workerAloneRig) seedBlockIndex() {
	r.blockIndex = r.seedDocument("block-index", "# An unindexed block")
	r.exec(`insert into document_block_versions (artifact_id) values ($1)
		on conflict (artifact_id) do update set version = null, store_owed_at = now()`, r.blockIndex)
}

func (r *workerAloneRig) checkBlockIndex() {
	r.waitSQL(`select exists (select from document_block_versions
		where artifact_id = $1 and version = 1 and store_owed_at is null)`, r.blockIndex)
}

// seedDecisionStep leaves issue ACME-8 owing the decisions step's third phase what the release
// before leaves an issue: a decisions document of one section that cites no ask, which the phase
// converts into a decision of the spec, and an answered ask whose block version 2 of the spec took
// out, which the phase writes back. No row names its node, so the boot's first phase states them,
// the ask's answer among them, and each document's room holds its newest version, as a room the
// release before wrote does.
func (r *workerAloneRig) seedDecisionStep() {
	const spec = "# Spec\n\nThe corpus is written once.\n"
	const ask = ":::ask{#q-alone urgency=\"med\" multiple=\"false\"}\nWhich build writes the corpus?\n:::\n"
	const decisions = "# Decisions\n\n## Files stay out of the corpus\n\nWe write no file beside the database.\n"
	var issue textversionstest.WrittenIssue
	textversionstest.Commit(r.t, r.db, func(tx pgx.Tx) {
		issue = textversionstest.InsertIssue(r.t, tx, 8, "Decisions to convert", spec+"\n"+ask, spec)
	})
	var document string
	r.scan(`insert into artifacts (issue_key, project_key, slug, name, kind, role, created_by)
		values ('ACME-8', 'ACME', 'decisions-md', 'decisions.md', 'doc', 'decisions', `+workerAloneActor+`)
		returning id::text`, nil, &document)
	r.exec(`insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, $2, '[]')`, document, decisions)
	r.seedUpdates(issue.Artifact, spec)
	r.seedUpdates(document, decisions)
	r.exec(`delete from doc_settlements_pending where artifact_id in ($1, $2)`, issue.Artifact, document)
	r.exec(`insert into asks (issue_key, author, question, state, answer, block_id, block_artifact_id, created_at)
		values ('ACME-8', `+workerAloneActor+`, 'Which build writes the corpus?', 'answered',
			'{"user":"alice","selected":[],"text":"The base release.","at":"2026-11-01T01:00:00Z"}',
			'q-alone', $1, '2026-11-01T00:00:00Z')`, issue.Artifact)
}

// checkDecisionStep reads the third phase's work as its pass leaves the store: ACME-8's decisions
// document retired, with a moved_to from its section's heading and the decision that section became
// among the spec's blocks, and the answered ask's block back among them. The spec's blocks are its
// block index's, which reads the version the pass wrote.
func (r *workerAloneRig) checkDecisionStep() {
	r.waitSQL(`select exists (select from artifacts a join artifact_retirements r on r.artifact_id = a.id
			where a.issue_key = 'ACME-8' and a.slug = 'decisions-md')
		and exists (select from artifacts a join graph_tuples t on starts_with(t.from_id, a.ref_key || '#')
			where a.issue_key = 'ACME-8' and a.slug = 'decisions-md'
				and t.from_kind = 'block' and t.kind = 'moved_to' and t.asserted)
		and exists (select from artifacts spec join document_blocks d on d.artifact_id = spec.id
			where spec.issue_key = 'ACME-8' and spec.is_primary and d.type = 'decision')`)
	r.waitSQL(`select exists (select from artifacts spec join document_blocks d on d.artifact_id = spec.id
		where spec.issue_key = 'ACME-8' and spec.is_primary and d.type = 'ask' and d.block_id = 'q-alone')`)
}

func (r *workerAloneRig) seedRefsForms() {
	const text = "Read dispatch://ACME-2/plan for more."
	r.refsForms = r.seedDocument("refs-forms", text)
	r.seedUpdates(r.refsForms, text)
	r.exec(`delete from doc_settlements_pending where artifact_id = $1`, r.refsForms)
	r.exec(`insert into refs_forms_owed (kind, id) values ('artifact', $1)
		on conflict (kind, id) do update set enqueued_at = now()`, r.refsForms)
}

func (r *workerAloneRig) checkRefsForms() {
	r.waitSQL(`select not exists (select from refs_forms_owed where kind = 'artifact' and id = $1)`, r.refsForms)
}

// seedKeptCount opens an ask that holds no kept count, which the worker's first unit fills.
func (r *workerAloneRig) seedKeptCount() {
	r.scan(`insert into asks (issue_key, author, question) values ('ACME-2', $1, 'Is this ask counted?')
		returning id::text`, []any{model.Actor{Kind: "session", ID: "worker-alone-asker"}}, &r.keptAsk)
}

func (r *workerAloneRig) checkKeptCount() {
	r.waitSQL(`select exists (select from backlink_counts where target_kind = 'ask' and target_id = $1)`, r.keptAsk)
}

func (r *workerAloneRig) seedAsk() {
	textversionstest.Commit(r.t, r.db, func(tx pgx.Tx) {
		issue := "ACME-3"
		asker := model.Actor{Kind: "session", ID: "worker-alone-asker"}
		const question = "What happened?"
		var id string
		if err := tx.QueryRow(r.ctx, `insert into asks (issue_key, author, question)
			values ($1, $2, $3) returning id::text`, issue, asker, question).Scan(&id); err != nil {
			r.t.Fatal(err)
		}
		if _, err := tx.Exec(r.ctx, `update issues set status = 'done', closed_at = now(), updated_at = now() where key = $1`, issue); err != nil {
			r.t.Fatal(err)
		}
		textversionstest.AppendEvents(r.t, tx, events.NewBroker(),
			model.Event{IssueKey: &issue, Type: "ask.opened", Actor: asker,
				Payload: model.NewAskEventPayload(model.Ask{ID: id, IssueKey: &issue, Author: asker,
					Kind: "question", Question: question, State: "open"}, model.ReferenceChanges{}, "")},
			model.Event{IssueKey: &issue, Type: "issue.closed", Actor: model.Actor{Kind: "user", ID: "alice"},
				Payload: map[string]any{"key": issue, "status": "done"}})
	})
}

func (r *workerAloneRig) seedMaintenance() {
	r.exec(`insert into request_keys (login, idempotency_key, request_digest, method, path, created_at)
		values ('alice', 'worker-alone-expired', 'digest', 'POST', '/api/v1/issues', now() - interval '2 days')`)
	r.exec(`insert into dpop_proofs values ('worker-alone-expired', 'https://dispatch.test/', now() - interval '1 hour')`)
}

func (r *workerAloneRig) seedRegistry() {
	r.exec(`insert into server_processes (instance, commit, heartbeat_at, signing_keys, owner_lock_protocol)
		values (gen_random_uuid(), 'worker-alone-stale', now() - interval '11 minutes', '{stale}', $1)`, store.OwnerLockProtocol)
}

func (r *workerAloneRig) checkRegistry() {
	r.waitSQL(`select not exists (select from server_processes where commit = 'worker-alone-stale')`)
	r.waitFor("one pruned registry row", func() bool {
		return r.p.logged("pruned server processes gone without deregistering", "rows=1")
	})
}

func (r *workerAloneRig) seedResume() {
	var message string
	r.scan(`with message as (
		insert into messages (issue_key, author, body, target)
		values ('ACME-1', `+workerAloneActor+`, 'Owed to a session before the worker starts.', 'session:' || $1)
		returning id, author
	)
	insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
	select id, 1, 'steer', $1, 'pending', author from message returning message_id::text`,
		[]any{resumeSession.SessionID}, &message)
	backDatePendingAttempts(r.t, r.db)
	r.owed = messageDelivery("the worker's owed delivery", message+":steer")
	// A mention attempt owed with no delivery intent, whose comment no longer holds its mention:
	// nothing can send it, so the delivery resume settles it.
	r.scan(`with comment as (
		insert into comments (issue_key, author, body)
		values ('ACME-1', `+workerAloneActor+`, 'A mention its comment no longer holds.')
		returning id
	)
	insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at)
	select id, 'session:' || $1, 1, 'steer', $1, 'pending', now() - interval '10 minutes', now() - interval '10 minutes'
	from comment returning comment_id::text`, []any{resumeSession.SessionID}, &r.unsendable)
}

// checkResume reads the relay's one send of the owed message attempt, which its intent pass
// adopts (the delivery resume sends nothing), and the delivery resume's settle of the attempt
// nothing can send, with its one receipt.
func (r *workerAloneRig) checkResume() {
	r.waitSQL(`select exists (select from message_deliveries where message_id = $1 and attempt = 1 and state = 'sent')`,
		strings.TrimSuffix(r.owed.key, ":steer"))
	// The wait above uses the row deadline; this shared check now reads the attempts,
	// the listener's sends and the event receipts without waiting for a pending attempt.
	requireDeliveredOnce(r.t, &dispatchPair{database: r.db, a: r.p, b: r.p}, r.listener, 0, r.owed)
	r.waitSQL(`select exists (select from comment_deliveries where comment_id = $1::uuid and attempt = 1
		and state = 'failed' and error = 'not sent: the comment no longer mentions this target')`, r.unsendable)
	var receipts int
	r.scan(`select count(*) from events where type = 'comment.delivery' and payload->>'comment_id' = $1`,
		[]any{r.unsendable}, &receipts)
	if receipts != 1 {
		r.t.Errorf("the settled attempt of comment %s has %d receipts, want one", r.unsendable, receipts)
	}
}

// backDatePendingAttempts moves every pending attempt's claim and creation two minutes back, past
// the one-minute claim lease after which an attempt is owed (model.DeliveryClaimLapse), so a row
// does not wait real minutes for its attempts to be owed.
func backDatePendingAttempts(t *testing.T, database *store.Store) {
	t.Helper()
	for _, table := range []string{"message_deliveries", "comment_deliveries"} {
		if _, err := database.Pool.Exec(context.Background(), `
			update `+table+`
			set claimed_at = claimed_at - interval '2 minutes', created_at = created_at - interval '2 minutes'
			where state = 'pending'
		`); err != nil {
			t.Fatalf("back-date the pending attempts of %s: %v", table, err)
		}
	}
}

func (r *workerAloneRig) seedCoverage() {
	for _, stmt := range []string{
		`select embeddings_enqueue_window('document_block', 'document_block/alone#b1', 'A window for the coverage census.', array['b1'])`,
		`insert into architecture_sources (project_key, repo, branch, enabled, installation_id, created_by)
			values ('ACME', 'acme/coverage', 'main', false, 1, ` + workerAloneActor + `)`,
		`insert into architecture_snapshots (project_key, commit, files) values ('ACME', 'deadbeef', '{}')`,
		`insert into components (project_key, id, title, prose, snapshot_id, source_id)
			select 'ACME', 'coverage', 'Coverage', 'The coverage component prose.', snapshot.id, source.id
			from architecture_snapshots snapshot, architecture_sources source
			where snapshot.project_key = 'ACME' and source.repo = 'acme/coverage'`,
	} {
		r.exec(stmt)
	}
}

func (r *workerAloneRig) checkCoverage() {
	r.waitSQL(`select exists (select from search_coverage_filled where done_at is not null)`)
	r.waitFor(coverageFilledLine, func() bool { return r.p.logged(coverageFilledLine) })
}

func (r *workerAloneRig) seedDisplayTrees() {
	doc := r.seedDocument("display-tree", "Display tree document.")
	for _, stmt := range []string{
		`insert into messages (issue_key, author, body) values ('ACME-1', ` + workerAloneActor + `, 'Display tree message.')`,
		`insert into broadcasts (author, body, delivery) values (` + workerAloneActor + `, 'Display tree broadcast.', 'all')`,
		`insert into asks (issue_key, author, question, options, state, answer) values ('ACME-1', ` + workerAloneActor + `,
			'Display tree question?', '[{"id":"o1","label":"Display tree option","description":"Display tree option detail."}]',
			'answered', '{"user":"alice","selected":["o1"],"text":"Display tree answer.","at":"2026-11-01T00:00:00Z"}')`,
		`insert into asks (issue_key, author, question, state, resolution) values ('ACME-1', ` + workerAloneActor + `,
			'Display tree withdrawn question?', 'resolved',
			'{"kind":"withdrawn","reason":"Display tree resolution.","actor":{"kind":"user","id":"alice"},"at":"2026-11-01T00:00:00Z"}')`,
	} {
		r.exec(stmt)
	}
	r.exec(`insert into artifact_reviews (artifact_id, version, state, actor, reason)
		values ($1, 1, 'changes_requested', `+workerAloneActor+`, 'Display tree review.')`, doc)
	r.exec(`insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
		check_version, check_sha256, role, observed, commit_sha, verdict, actor)
		values ('ACME-1', 'ACME-1', $1, 'k1', 1, 'sum', 'tester', 'Display tree result.',
			$2, 'pass', `+workerAloneActor+`)`, doc, strings.Repeat("a", 40))
	r.exec(`insert into text_tree_rebuild (version, through, done) values ($1, now(), false)
		on conflict (version) do update set through = excluded.through, done = false`, pmdoc.DisplayTreeVersion)
}

func (r *workerAloneRig) checkDisplayTrees() {
	r.waitSQL(`select done from text_tree_rebuild where version = $1`, pmdoc.DisplayTreeVersion)
	for _, group := range []struct {
		mode  pmdoc.DisplayMode
		texts []string
	}{
		{pmdoc.DisplayBody, []string{"Term statistics input zqxpl.", "Display tree message.", "Display tree broadcast."}},
		{pmdoc.DisplayLatest, []string{
			"Display tree question?", "Display tree option", "Display tree option detail.", "Display tree answer.",
			"Display tree withdrawn question?", "Display tree resolution.", "Display tree document.",
			"Display tree review.", "Display tree result.", "The coverage component prose.",
		}},
	} {
		for _, text := range group.texts {
			sum := pmdoc.TextSum(text)
			if !r.sqlBool(`select exists (select from text_trees where sum = $1 and mode = $2 and version = $3)`,
				sum[:], int(group.mode), pmdoc.DisplayTreeVersion) {
				r.t.Errorf("no display tree for %q in mode %d", text, group.mode)
			}
		}
	}
}

func (r *workerAloneRig) seedOutbox() {
	for i, issue := range []string{"ACME-1", "ACME-2"} {
		kind := []string{"issue.created", "issue.updated"}[i]
		// The outbox publishes the issue's event once, on its legacy issue subject.
		sub, err := r.conn.SubscribeSync(contracts.DispatchIssueTopicPrefix + issue + "." + kind)
		if err != nil {
			r.t.Fatal(err)
		}
		r.subs = append(r.subs, sub)
		id := textversionstest.CommitEvents(r.t, r.db, events.NewBroker(), model.Event{
			IssueKey: &issue, Type: kind, Notify: true, Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: map[string]any{"key": issue, "title": "The outbox's " + kind},
		})[0]
		r.outboxIDs = append(r.outboxIDs, id)
	}
	if err := r.conn.FlushWithContext(r.ctx); err != nil {
		r.t.Fatal(err)
	}
	r.exec(`insert into outbox_role_undelivered_notes
		(event_id, role, issue_key, event_type, keeps, reason, window_opened_at)
		values ($1, 'reviewer', 'ACME-1', 'issue.created', 1, 'expired', now() - interval '2 hours')`, r.outboxIDs[0])
}

func (r *workerAloneRig) checkOutbox() {
	r.waitSQL(`select count(*) = $2 from events where id = any($1::bigint[]) and published_at is not null`, r.outboxIDs, len(r.outboxIDs))
	r.waitSQL(`select exists (select from outbox_role_undelivered_notes n join messages m on m.id = n.message_id
		where n.event_id = $1 and n.role = 'reviewer' and n.posted_at is not null and m.issue_key = 'ACME-1'
		and m.body like '%reviewer%' and m.body like '%issue.created%')`, r.outboxIDs[0])
	for i, sub := range r.subs {
		msg, err := sub.NextMsgWithContext(r.ctx)
		if err != nil {
			r.t.Fatalf("no publication on %s: %v", sub.Subject, err)
		}
		var env contracts.Envelope
		var event model.Event
		if err := json.Unmarshal(msg.Data, &env); err != nil {
			r.t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(env.Payload), &event); err != nil {
			r.t.Fatal(err)
		}
		if want := r.outboxIDs[i]; event.ID != want {
			r.t.Errorf("subscription %s got event %d, want %d", sub.Subject, event.ID, want)
		}
		info, err := r.js.StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: sub.Subject}, natsgo.Context(r.ctx))
		if err != nil {
			r.t.Fatal(err)
		}
		if count := info.State.Subjects[sub.Subject]; count != 1 {
			r.t.Errorf("stream has %d copies on %s, want one", count, sub.Subject)
		}
	}
}

func (r *workerAloneRig) seedSuggestion() {
	textversionstest.Commit(r.t, r.db, func(tx pgx.Tx) {
		// No document in the other fixtures may cite the suggested issue.
		textversionstest.InsertIssue(r.t, tx, 5, "Suggestion source")
		textversionstest.InsertIssue(r.t, tx, 6, "Suggested issue for the lower event")
		textversionstest.InsertIssue(r.t, tx, 7, "Issue for the higher event")
	})
	r.exec(`insert into write_suggestions
		(source_kind, source_issue_key, actor_kind, actor_id, role, rank, suggested_kind, suggested_id, suggested_issue_key, created_at)
		values ('issue', 'ACME-5', 'session', 'worker-alone', 'related', 0, 'issue', 'ACME-6', 'ACME-6', now() - interval '2 minutes')`)
}

func (r *workerAloneRig) seedFacts() {
	r.facts = legiontest.Seed(r.t, r.db.Pool, legiontest.Spec{Trees: 3})
	if len(r.facts.PhaseWork) == 0 {
		r.t.Fatal("the Legion fixture has no issues with phase work")
	}
}

// Use different owners so the higher event does not wait on the lower event's issue lock.
func (r *workerAloneRig) openEventGap() {
	// The startup pass already ran. Recording the start of this write also
	// distinguishes the Legion facts pass it wakes from the startup pass.
	r.scan(`select clock_timestamp()`, nil, &r.highAt)
	ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
	defer cancel()
	var err error
	r.lowTx, err = r.db.Pool.Begin(ctx)
	if err != nil {
		r.t.Fatalf("begin the lower event: %v", err)
	}
	rollback := func(tx pgx.Tx) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.t.Context()), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(ctx)
	}
	r.t.Cleanup(func() { rollback(r.lowTx) })
	appendEvent := func(tx pgx.Tx, issue string) int64 {
		event, err := events.NewBroker().Append(ctx, tx, model.Event{
			IssueKey: &issue, Type: "test.concurrent", Actor: model.Actor{Kind: "session", ID: "worker-alone"},
			Payload: map[string]any{},
		})
		if err != nil {
			r.t.Fatalf("append an event on %s: %v", issue, err)
		}
		return event.ID
	}
	r.low = appendEvent(r.lowTx, "ACME-6")
	higher, err := r.db.Pool.Begin(ctx)
	if err != nil {
		r.t.Fatalf("begin the higher event while the lower one is open: %v", err)
	}
	defer rollback(higher)
	r.high = appendEvent(higher, "ACME-7")
	if r.low >= r.high {
		r.t.Fatalf("expected ordered ids low < high; got %d, %d", r.low, r.high)
	}
	// The sweep also waits for a minute of editing to settle. This independent
	// suggestion is not due until every visible event through the higher ID is
	// old enough to be read if the horizon were ignored.
	if _, err := higher.Exec(ctx, `insert into write_suggestions
		(source_kind, source_issue_key, actor_kind, actor_id, role, rank, suggested_kind, suggested_id, suggested_issue_key, created_at)
		select 'issue', 'ACME-7', 'session', 'sweep-witness', 'related', 0, 'issue', 'ACME-5', 'ACME-5', max(created_at)
		from events where id <= $1`, r.high); err != nil {
		r.t.Fatalf("write the held sweep's witness: %v", err)
	}
	if err := higher.Commit(ctx); err != nil {
		r.t.Fatalf("commit the higher event while the lower one is open: %v", err)
	}
}

const workerAloneCursorSQL = `select coalesce((select event_id from suggestion_outcome_cursor), 0),
	coalesce((select position from issue_facts_cursor where name = 'events'), 0),
	exists (select from write_suggestions where actor_id = 'sweep-witness' and swept)`

func (r *workerAloneRig) checkHeldCursors() {
	r.waitFor("both worker jobs to pass while the lower event is still open", func() bool {
		var suggestions, facts int64
		var suggestionsRan bool
		r.scan(workerAloneCursorSQL, nil, &suggestions, &facts, &suggestionsRan)
		if suggestions >= r.low || facts >= r.low {
			r.t.Fatalf("cursors passed uncommitted event %d (later event %d is committed): suggestion=%d Legion facts=%d",
				r.low, r.high, suggestions, facts)
		}
		return suggestionsRan && r.factsPassedSince(r.highAt)
	})
	var higherVisible, lowerVisible bool
	var outcome string
	r.scan(`select exists (select from events where id = $1), exists (select from events where id = $2),
		(select outcome from write_suggestions where source_issue_key = 'ACME-5' and suggested_id = 'ACME-6')`,
		[]any{r.high, r.low}, &higherVisible, &lowerVisible, &outcome)
	if !higherVisible || lowerVisible || outcome != "ignored" {
		r.t.Fatalf("before the lower commit: higher event %d visible=%t, lower event %d visible=%t, suggestion=%q; want true, false, ignored",
			r.high, higherVisible, r.low, lowerVisible, outcome)
	}
}

// factsPassedSince is whether a Legion facts pass that started after since ended without failing.
// It reads the pass's end line, not the events cursor's stamp: a pass that finds every feed at its
// head writes nothing (legionfacts' idlePass), which is what a pass does while the lower event is
// open.
func (r *workerAloneRig) factsPassedSince(since time.Time) bool {
	for _, line := range r.p.logLines(" msg="+strconv.Quote("dispatch: Legion facts pass")+" ", " failed=false ") {
		raw := logAttributes(line)["started"]
		started, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			r.t.Fatalf("the Legion facts pass line %q has no started time (%q): %v", line, raw, err)
		}
		if started.After(since) {
			return true
		}
	}
	return false
}

func (r *workerAloneRig) checkSuggestion() {
	r.waitSQL(`select event_id >= $1 from suggestion_outcome_cursor`, r.high)
	r.waitSQL(`select exists (select from write_suggestions where source_issue_key = 'ACME-5' and suggested_id = 'ACME-6'
		and outcome = 'acted_on' and outcome_detail = 'the suggested issue was updated directly')`)
}

func (r *workerAloneRig) checkFacts() {
	r.waitSQL(`select coalesce((select position >= $1 from issue_facts_cursor where name = 'events'), false)`, r.high)
	r.waitSQL(`select
		(select count(*) from issue_facts where project_key = $1 and issue_key = any($2::text[])) = cardinality($2::text[])
		and exists (select from issue_facts_computed where project_key = $1 and computed_build = $3)`,
		r.facts.Project, r.facts.PhaseWork, workerAloneBuild)
}

const workerAloneBuild = "a10ea10ea10ea10ea10ea10ea10ea10ea10ea10e"

func (r *workerAloneRig) seedGitHubReads() {
	r.exec(`insert into github_read_attempts (read, at, succeeded, cause)
		values ('architecture_import', now() - interval '1 minute', false, 'the worker-alone stored failure')`)
}

func (r *workerAloneRig) checkGitHubReads() {
	r.waitFor("/healthz to name the failed GitHub read already in the database", func() bool {
		answer := r.p.readHealthz(r.t, r.ctx)
		read := answer.reads["architecture_import"]
		return answer.status == http.StatusOK && read.State == "failed" &&
			read.Cause != nil && *read.Cause == "the worker-alone stored failure"
	})
}

func (r *workerAloneRig) seedRedelivery() {
	attempt := r.webhook.Record(githubtest.Attempt{GUID: "worker-alone-redelivery", Event: "push", Payload: []byte(`{}`)},
		"", 7, http.StatusServiceUnavailable, time.Now().Add(-time.Minute))
	r.redelivery = attempt.ID
}

func (r *workerAloneRig) checkRedelivery() {
	r.waitFor("one request to redeliver the failed webhook", func() bool { return len(r.webhook.Requests()) > 0 })
	r.waitFor("the worker's completed redelivery pass", func() bool {
		return countLease(r.p, leaseRan, "webhook-redelivery") > 0
	})
	if got := r.webhook.Requests(); !slices.Equal(got, []int64{r.redelivery}) {
		r.t.Errorf("webhook redelivery requests = %v, want only %d", got, r.redelivery)
	}
}

func (r *workerAloneRig) seedCI() {
	seedCIReconcileHead(r.t, r.db)
}

func (r *workerAloneRig) checkCI() {
	r.waitFor("a CI reconcile pass with one unread head and two requests", func() bool {
		return slices.ContainsFunc(ciReconcilePasses(r.p.Output.String()), func(pass map[string]string) bool {
			return pass["heads_unread"] == "1" && pass["heads"] == "1" && pass["requests"] == "2" && pass["heads_failed"] == "0"
		})
	})
	// At-start CI can read the head before the process is registered. Subsequent
	// passes record their completion under the registered instance.
	r.waitSQL(`select exists (select from ci_reconcile_passes where instance = $1 and outcome = 'complete')`, r.instance)
	key := cistore.Key(ciReconcileOwner, ciReconcileName, "7", ciReconcileHeadSHA)
	entry, err := r.ci.Get(key)
	if err != nil {
		r.t.Fatal(err)
	}
	var state cistore.State
	if err := json.Unmarshal(entry.Value(), &state); err != nil {
		r.t.Fatal(err)
	}
	suite := false
	for _, s := range state.Suites {
		suite = suite || (s.ID == "21" && s.Conclusion == "success")
	}
	if state.Checks["build"].Conclusion != "success" || state.Checks["tester"].Conclusion != "success" || !suite {
		r.t.Errorf("CI state lacks the two checks and the successful suite: %s", entry.Value())
	}
}

// workerAloneMergeState is the pull request whose merge-state record the worker-alone rig seeds,
// and workerAloneMergeStateHead the head GitHub's answer gives it.
var workerAloneMergeState = mergestate.PullRequest{Owner: "acme", Repo: "merge-state", Number: "7"}

const workerAloneMergeStateHead = "7777777777777777777777777777777777777777"

// workerAloneMergeStateAnswer is GitHub's answer to the merge-state reader's query when body is
// that query for workerAloneMergeState: the pull request open and conflicting with its base.
func workerAloneMergeStateAnswer(body []byte) (string, bool) {
	var request struct {
		Query     string            `json:"query"`
		Variables map[string]string `json:"variables"`
	}
	p := workerAloneMergeState
	if json.Unmarshal(body, &request) != nil || request.Variables["owner"] != p.Owner || request.Variables["name"] != p.Repo ||
		request.Query != mergestate.Query([]string{p.Number}) {
		return "", false
	}
	return fmt.Sprintf(`{"data":{"repository":{"p%s":{"number":%s,"state":"OPEN","headRefOid":%q,"baseRefName":"main","mergeable":%q}}}}`,
		p.Number, p.Number, workerAloneMergeStateHead, mergestate.Conflicting), true
}

// natsConnection is a test's NATS connection and its JetStream context, as mergestate.Open takes
// them.
type natsConnection struct {
	conn *natsgo.Conn
	js   natsgo.JetStreamContext
}

func (c natsConnection) Connection() *natsgo.Conn    { return c.conn }
func (c natsConnection) JS() natsgo.JetStreamContext { return c.js }

// seedMergeState makes the merge-state bucket, which the listener makes in production, and one
// record of it that owes a read.
func (r *workerAloneRig) seedMergeState() {
	if err := mergestate.Open(r.ctx, natsConnection{r.conn, r.js}, 1); err != nil {
		r.t.Fatalf("make the merge-state bucket: %v", err)
	}
	bucket, err := r.js.KeyValue(bus.MergeStateBucket)
	if err != nil {
		r.t.Fatalf("open the merge-state bucket: %v", err)
	}
	record, err := json.Marshal(mergestate.Record{PullRequest: workerAloneMergeState, Base: "main", Owed: true, OwedSeq: 1})
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := bucket.Create(mergestate.Key(workerAloneMergeState), record); err != nil {
		r.t.Fatalf("seed the merge-state record: %v", err)
	}
}

// checkMergeState waits for the worker's read of the seeded record: GitHub's conflicting answer
// ends the owed read and starts the first of the two reads that confirm a conflict, and a check
// that runs past mergestate.ConfirmWait after it finds the second read's confirmed conflict.
func (r *workerAloneRig) checkMergeState() {
	bucket, err := r.js.KeyValue(bus.MergeStateBucket)
	if err != nil {
		r.t.Fatalf("open the merge-state bucket: %v", err)
	}
	var record mergestate.Record
	r.waitFor("the worker's read of the seeded merge-state record", func() bool {
		entry, err := bucket.Get(mergestate.Key(workerAloneMergeState))
		if err != nil {
			r.t.Fatalf("read the merge-state record: %v", err)
		}
		record = mergestate.Record{}
		if err := json.Unmarshal(entry.Value(), &record); err != nil {
			r.t.Fatalf("decode the merge-state record %s: %v", entry.Value(), err)
		}
		return !record.Owed && record.Claim == nil
	})
	first := record.First != nil && record.First.Head == workerAloneMergeStateHead && record.First.Base == "main"
	confirmed := record.Standing != nil && record.Standing.Head == workerAloneMergeStateHead && record.Standing.Base == "main"
	if !first && !confirmed {
		r.t.Errorf("merge-state record after the read = %+v, want a conflicting read of %s against main",
			record, workerAloneMergeStateHead)
	}
}

func (r *workerAloneRig) seedArchitecture() {
	r.exec(`insert into projects (key, name, default_assignee) values ('ALONEARCH', 'Worker architecture', 'alice')`)
	r.exec(`insert into architecture_sources (project_key, repo, branch, enabled, installation_id, created_by)
		values ('ALONEARCH', 'acme/arch', 'main', true, 77, ` + workerAloneActor + `)`)
}

func (r *workerAloneRig) checkArchitecture() {
	r.waitSQL(`select exists (select from architecture_sources where project_key = 'ALONEARCH' and last_commit = $1)
		and exists (select from components where project_key = 'ALONEARCH' and id = 'queue')
		and exists (select from events where project_key = 'ALONEARCH' and type = 'architecture.synced' and payload->>'commit' = $1)`,
		takeoverArchitecture)
}

func (r *workerAloneRig) checkRateReading() {
	const marker = `"msg":"github_rate_reading"`
	r.waitFor("the GitHub rate reading JSON line", func() bool { return r.p.logged(marker) })
	// The boot reading comes first. The fake's core counter resets 62 seconds after its first read,
	// so a check that runs past the minute before that reset also finds that minute's reading
	// (before_reset), which the loop writes too (ratereading.go).
	lines := r.p.logLines(marker)
	for i, line := range lines {
		var got struct {
			ID            string `json:"installation_id"`
			Installations int    `json:"installations"`
			Error         string `json:"error"`
			BeforeReset   bool   `json:"before_reset"`
		}
		if err := json.Unmarshal([]byte(line), &got); err != nil || got.ID != "1" || got.Installations != 1 || got.Error != "" {
			r.t.Fatalf("GitHub rate reading %d = %s (%v), want one successful installation reading", i, line, err)
		}
		if got.BeforeReset != (i > 0) {
			r.t.Fatalf("GitHub rate reading %d has before_reset=%t, want the boot reading first and only pre-reset readings after it: %v", i, got.BeforeReset, lines)
		}
	}
}

func (r *workerAloneRig) seedDeliverySettings() {
	seedDeliverySettings(r.t, r.db)
	addPopulationAuthor(r.t, r.db, mergedPullRequestAuthor)
}

func (r *workerAloneRig) checkDeliveryReconcile() {
	r.waitSQL(`select exists (select from delivery_settings where last_reconcile_at is not null and last_error is null)`)
	r.waitFor("the delivery reconcile pass to finish", func() bool { return countLease(r.p, leaseRan, "delivery-reconcile") > 0 })
	if lines := r.p.logLines("level=ERROR", "dispatch delivery:"); len(lines) != 0 {
		r.t.Errorf("worker logged delivery errors:\n%s", strings.Join(lines, "\n"))
	}
}

func (r *workerAloneRig) seedDeployFanOut() {
	var issue textversionstest.WrittenIssue
	textversionstest.Commit(r.t, r.db, func(tx pgx.Tx) {
		issue = textversionstest.InsertIssue(r.t, tx, 9, "Deploy fan-out", "A live production check.")
	})
	r.exec(`update issues set repo = 'acme/fan-out' where key = $1`, issue.Key)
	r.exec(`insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
		check_version, check_sha256, role, commit_sha, verdict, actor, check_subject, check_program)
		values ($1, $1, $2, 'live', 1, 'digest', 'tester', $3, 'pass', `+workerAloneActor+`, 'production', 'worker-alone')`,
		issue.Key, issue.Artifact, strings.Repeat("5", 40))
	if _, created, err := delivery.RecordDeploy(r.ctx, r.db.Pool, events.NewBroker(), displaymodel.Deploy{
		Repo: "acme/fan-out", Program: "worker-alone", Commit: strings.Repeat("5", 40),
		DeployedAt: time.Now().UTC(), Source: "route", RecordedBy: model.Actor{Kind: "user", ID: "alice"},
	}); err != nil || !created {
		r.t.Fatalf("seed the deploy whose live check needs an announcement: created %t, %v", created, err)
	}
}

func (r *workerAloneRig) seedDeliveryRun() {
	now := time.Now().UTC()
	if err := delivery.UpsertRun(r.ctx, r.db.Pool, delivery.DeliveryRun{
		Repo: "acme/deploy", RunID: 500, Kind: delivery.DeliveryRunKindDeploy,
		HeadSHA: strings.Repeat("1", 40), HeadCommitAt: now, StartedAt: now, CreatedAt: &now,
		URL: "https://github.com/acme/deploy/actions/runs/500",
	}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *workerAloneRig) publishDelivery() {
	publishMergedPullRequests(r.t, r.js, "worker-alone", 9, 1, 0)
	publishEnvelope(r.t, r.js, "github", contracts.GithubJobSubject("acme", "deploy", "500", "completed"), "alone-job",
		`{"kind":"job","repo":"acme/deploy","run_id":"500","job_id":"9001","name":"production","status":"completed","conclusion":"success"}`)
}

func (r *workerAloneRig) checkDeliveryIntakes() {
	r.waitFor("both live delivery-intake holds and a fetch of pull request 9 by the worker", func() bool {
		return r.hasIntakeHold(bus.DispatchDeliveryDurable) && r.hasIntakeHold(bus.DispatchJobDurable) &&
			slices.ContainsFunc(r.pulls.handled()[9], func(h pullRequestHandling) bool { return h.process == "worker" })
	})
	r.waitSQL(`select exists (select from pull_request_heads where repo = 'acme/deploy' and number = 9 and state = 'merged')
		and exists (select from delivery_run_jobs where repo = 'acme/deploy' and run_id = 500 and name = 'production' and conclusion = 'success')`)
}

func (r *workerAloneRig) seedLegionIntake() {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /legion/v1/state", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"daemon":{"project":"ACME","schemaVersion":%d,"stateSeq":1,"stateId":%q,"stateRun":%q},
			"settings":{"dispatch_url":"http://dispatch.internal.example"},
			"issues":{"ACME-1":{"key":"ACME-1","phase":"planning","tree":"ACME-1","status":"doing","slot":{"index":0}}}}`,
			takeoverStateSchema, takeoverStateID, takeoverStateRun)
	})
	server := httptest.NewServer(mux)
	r.t.Cleanup(server.Close)
	r.exec(`insert into legion_settings (project, state_url, created_by) values ('ACME', $1, `+workerAloneActor+`)`, server.URL)
}

func (r *workerAloneRig) publishLegion() {
	r.waitSQL(`select exists (select from legion_reads where project = 'ACME' and ok)`)
	publishEnvelope(r.t, r.js, "agent", contracts.LegionStateSubject("acme"), "alone-state", fmt.Sprintf(
		`{"project":"ACME","run":%q,"stateId":%q,"firstSeq":2,"seq":2,"at":%q,"events":[
			{"seq":2,"kind":"change","issue":"ACME-1","changes":[{"field":"phase","old":"planning","new":"implementing"}]}]}`,
		takeoverStateRun, takeoverStateID, time.Now().UTC().Format(time.RFC3339Nano)))
}

func (r *workerAloneRig) checkLegionIntake() {
	r.waitFor("the Legion state intake hold", func() bool { return r.hasIntakeHold(bus.DispatchLegionStateDurable) })
	r.waitSQL(`select exists (select from legion_reads where project = 'ACME' and ok)
		and exists (select from legion_observations where project = 'ACME' and issue_key = 'ACME-1'
			and field = 'phase' and value = '"implementing"')`)
}

func (r *workerAloneRig) hasIntakeHold(name string) bool {
	binding := readDurableBinding(r.t, &dispatchPair{database: r.db, natsServer: r.natsServer}, r.js, name)
	return binding.bound() && len(deliveryOutcomeFor(r.p, name).bound) != 0
}

func TestRoomSyncAndChangesReachRoomsOfEveryRole(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 3)
	pair := newPair(t)
	options := dispatchOptions{NATSURL: pair.nats, SigningKey: multiprocessSigningKey, SettleDelay: 10 * time.Minute}
	pair.a = startTaggedRole(t, pair.database, "room-sync-a", "api,rooms", options)
	pair.b = startTaggedRole(t, pair.database, "room-sync-b", "api,rooms", options)
	options.SettleDelay = resumingSettleDelay
	options.Env = map[string]string{"DISPATCH_TEST_LEASE_INTERVAL": "2s"}
	c := startTaggedRole(t, pair.database, "room-sync-c", "worker", options)
	a, b := pair.a, pair.b
	for _, p := range []*dispatchProcess{a, b, c} {
		p.waitHealthy(t)
	}
	aID, bID, cID := roleProcessID(t, a), roleProcessID(t, b), roleProcessID(t, c)
	members := map[string]int{
		docs.ListenerApplicationPrefix + aID: 1,
		docs.ListenerApplicationPrefix + bID: 1,
		docs.ListenerApplicationPrefix + cID: 1,
	}
	waitUntil(t, 10*time.Second, "one room-sync listener connection for each of A, B and C", func() bool {
		connections := roleConnectionCounts(t, pair.database)
		maps.DeleteFunc(connections, func(name string, _ int) bool {
			return !strings.HasPrefix(name, docs.ListenerApplicationPrefix)
		})
		return maps.Equal(connections, members)
	})

	b.createProject(t, "SYNC", "Room sync across roles")
	_, artifact := b.createIssueIn(t, "SYNC", "Editors across roles", "Before the API edit.")
	editorB := b.openEditorAs(t, dispatchTestLogin, artifact, "Before the API edit.\n")
	watchCtx, cancel := context.WithTimeout(testwait.Context(t), 10*time.Second)
	defer cancel()
	observer, err := pgx.Connect(watchCtx, pair.databaseURL(t))
	if err != nil {
		t.Fatalf("connect the room query observer: %v", err)
	}
	defer func(ctx context.Context) { _ = observer.Close(ctx) }(testwait.Context(t))
	if _, err := observer.Exec(watchCtx, `listen dispatch_doc_query; listen dispatch_doc_answer; listen dispatch_doc_head`); err != nil {
		t.Fatalf("listen for room sync notifications: %v", err)
	}
	// As in the rebuild test, B holds the room and A does not. A must ask the
	// other members and refuse because B answers that its room is open.
	rebuild := a.requestInBackground(http.MethodPost, rebuildPath(artifact), `{}`, asUser(dispatchTestLogin)).
		await(t, 10*time.Second, "A's rebuild query with an editor open on B", a)
	if rebuild.status != http.StatusConflict || rebuild.code() != "DOCUMENT_LIVE" {
		t.Fatalf("rebuild on A answered %v, want 409 DOCUMENT_LIVE from B's held room", rebuild)
	}
	requireRoleRoomAnswers(t, watchCtx, observer, artifact, aID, bID, cID)
	cancel()

	edited := a.requestInBackground(http.MethodPost, editPath(artifact),
		editBody(t, "Before the API edit.", "After the API edit.", "", false), asUser(dispatchTestLogin)).
		await(t, 10*time.Second, "the API edit on A", a)
	if edited.status != http.StatusOK {
		t.Fatalf("API edit on A answered %v, want 200", edited)
	}
	if err := editorB.WaitForText(markdown, "After the API edit.\n", 10*time.Second); err != nil {
		t.Fatalf("the editor on B did not see A's API edit: %v", err)
	}
	editorA := a.openEditorAs(t, dispatchTestLogin, artifact, "After the API edit.\n")

	// Browser appends do not stamp missing block IDs. Use an ask block,
	// whose stamped ID changes the rendered Markdown, not just the Yjs tree.
	const question = "Can the worker finish this document?"
	ask, err := pmdoc.Parse(":::ask{urgency=\"med\" multiple=\"false\"}\n" + question + "\n:::\n")
	if err != nil {
		t.Fatal(err)
	}
	ask.Children[0].Attrs.BlockID = pmdoc.Attr[string]{}
	before := storedHead(t, pair, artifact)
	if err := rewriteDocument(editorA, func(tree *pmdoc.Node) error {
		tree.Children = append(tree.Children, ask.Children...)
		return nil
	}); err != nil {
		t.Fatalf("append the unstamped ask on A: %v", err)
	}
	if !peerHasUnstampedAsk(editorA, question) {
		t.Fatalf("A's editor did not hold the unstamped ask after appending it")
	}
	waitUntil(t, 10*time.Second, "B's editor to see the unstamped ask before settlement", func() bool {
		return peerHasUnstampedAsk(editorB, question)
	})
	ctx, stop := context.WithTimeout(testwait.Context(t), 20*time.Second)
	defer stop()
	waitUntil(t, 5*time.Second, "A's browser append to be durable before C resumes the settlement", func() bool {
		return storedHead(t, pair, artifact) > before
	})
	// Make it old only after the append is durable, so the worker cannot arm
	// the previous pending version instead of the browser's unstamped change.
	if tag, err := pair.database.Pool.Exec(ctx, `
		update doc_settlements_pending set marked_at = now() - interval '2 minutes'
		where artifact_id = $1 and (select max(version) from doc_updates where artifact_id = $1) > $2
	`, artifact, before); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("age the document's pending browser change: %s, %v", tag, err)
	}
	requireWorkerDocumentHead(t, ctx, observer, artifact, cID)
	waitUntil(t, 5*time.Second, "C to log the document's resumed settlement", func() bool {
		return c.logged("dispatch: resumed owed document settlements", "documents=1")
	})
	var settled string
	waitUntil(t, 5*time.Second, "C to save the stamped Markdown and clear the pending settlement", func() bool {
		var owed bool
		if err := pair.database.Pool.QueryRow(ctx, `
			select coalesce((select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1), ''),
			       exists(select from doc_settlements_pending where artifact_id = $1)
		`, artifact).Scan(&settled, &owed); err != nil {
			t.Fatalf("read the worker's saved document version: %v", err)
		}
		return !owed && strings.Contains(settled, ":::ask{#") && strings.Contains(settled, question)
	})
	for _, tab := range []struct {
		name string
		peer *docstest.Peer
	}{{"A", editorA}, {"B", editorB}} {
		if err := tab.peer.WaitForText(markdown, settled, 10*time.Second); err != nil {
			t.Fatalf("the editor on %s did not see C's settled text: %v", tab.name, err)
		}
		pair.requireConnected(t, artifact, "the editor on "+tab.name, tab.peer, "after C's settlement")
	}
	for _, p := range []*dispatchProcess{a, b, c} {
		if lines := p.logLines("level=WARN", "other processes did not answer a document room query"); len(lines) > 0 {
			t.Errorf("process %d logged missing room query answers:\n%s", p.Cmd.Process.Pid, strings.Join(lines, "\n"))
		}
	}
}

func peerHasUnstampedAsk(peer *docstest.Peer, question string) bool {
	fragment := peer.Doc.GetXmlFragment("prosemirror")
	var tree *pmdoc.Node
	peer.Doc.Transact(func(txn *crdt.Transaction) {
		tree, _ = pmdoc.ReadInTransaction(txn, fragment)
	}, nil)
	if tree == nil {
		return false
	}
	var found bool
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type != "ask" {
			return true
		}
		if node.ID() != "" {
			return true
		}
		var text strings.Builder
		pmdoc.Walk(node, func(child *pmdoc.Node) bool {
			text.WriteString(child.Text)
			return true
		})
		if strings.Contains(text.String(), question) {
			found = true
			return false
		}
		return true
	})
	return found
}

func requireRoleRoomAnswers(t *testing.T, ctx context.Context, observer *pgx.Conn, artifact, aID, bID, cID string) {
	t.Helper()
	var queryID string
	answers := make(map[string]bool, 2)
	for len(answers) < 2 {
		note, err := observer.WaitForNotification(ctx)
		if err != nil {
			t.Fatalf("observe A's holds query for %s and answers from B (%s) and C (%s): query %q, answers %v: %v",
				artifact, bID, cID, queryID, answers, err)
		}
		switch note.Channel {
		case "dispatch_doc_query":
			var query struct {
				ID, Room, Kind string
				Sender         string `json:"s"`
			}
			if err := json.Unmarshal([]byte(note.Payload), &query); err != nil {
				t.Fatalf("decode room query: %v", err)
			}
			if query.Room == artifact && query.Sender == aID && query.Kind == "holds" {
				queryID = query.ID
			}
		case "dispatch_doc_answer":
			var answer struct {
				ID      string
				Process string `json:"p"`
				Holds   *bool
				Last    bool
			}
			if err := json.Unmarshal([]byte(note.Payload), &answer); err != nil {
				t.Fatalf("decode room answer: %v", err)
			}
			if queryID != "" && answer.ID == queryID && answer.Last {
				if answer.Holds == nil {
					t.Fatalf("room answer from %s did not say whether it held the room", answer.Process)
				}
				answers[answer.Process] = *answer.Holds
			}
		}
	}
	if !maps.Equal(answers, map[string]bool{bID: true, cID: false}) {
		t.Fatalf("A's query %s got %v, want B (%s) to hold the room and C (%s) not to hold it", queryID, answers, bID, cID)
	}
}

func requireWorkerDocumentHead(t *testing.T, ctx context.Context, observer *pgx.Conn, artifact, workerID string) {
	t.Helper()
	for {
		note, err := observer.WaitForNotification(ctx)
		if err != nil {
			t.Fatalf("observe C (%s) announce a committed update to document %s: %v", workerID, artifact, err)
		}
		if note.Channel != "dispatch_doc_head" {
			continue
		}
		var head struct {
			Room    string `json:"r"`
			Process string `json:"p"`
		}
		if err := json.Unmarshal([]byte(note.Payload), &head); err != nil {
			t.Fatalf("decode document head notification: %v", err)
		}
		if head.Room == artifact && head.Process == workerID {
			return
		}
	}
}

func TestAKeyedWriteWhoseCommitFailsOnARolesProcessLeavesNoWriteAndNoMark(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 1)
	database := storetest.Open(t)
	a := startTaggedRole(t, database, "key-commit-a", "api,rooms", dispatchOptions{})
	a.waitHealthy(t)
	roleProcessID(t, a)
	a.createProject(t, "KEYMARK", "Keyed commit")

	ctx := testwait.Context(t)
	if _, err := database.Pool.Exec(ctx, `
		create function refuse_keyed_issue_commit() returns trigger language plpgsql as $$
		begin
			if not exists (
				select from request_keys where idempotency_key = 'roles-commit' and committed_at is not null
			) then
				raise exception 'keyed issue reached commit before the mark' using errcode = 'RK001';
			end if;
			raise exception 'refused keyed issue at commit after the mark' using errcode = 'RK002';
		end $$;
		create constraint trigger refuse_keyed_issue_commit after insert on issues
			deferrable initially deferred for each row when (new.title = 'Commit with its key')
			execute function refuse_keyed_issue_commit();
	`); err != nil {
		t.Fatalf("install the deferred commit refusal: %v", err)
	}
	post := func() httpAnswer {
		t.Helper()
		return a.requestInBackground(http.MethodPost, "/api/v1/issues",
			`{"project":"KEYMARK","title":"Commit with its key","spec":"The keyed write.","force":true}`,
			asKeyed(dispatchTestLogin, "roles-commit")).await(t, 30*time.Second, "the keyed issue write on A", a)
	}
	// The handler's ERROR line carries the failure's SQLSTATE and not its text, so each branch of
	// the trigger raises a code of its own. The handler writes that line after its answer
	// (handler_errors.go), so the test waits for the line that each 500 answer writes, whatever its
	// cause.
	if first := post(); first.status != http.StatusInternalServerError {
		t.Fatalf("A answered %v, want a 500 from the deferred constraint", first)
	}
	a.awaitLog(t, "level=ERROR", `msg="dispatch: API handler failed"`)
	if !a.logged("level=ERROR", "error.sqlstate=RK002") {
		t.Fatalf("A's 500 is not the trigger's refusal after the key's mark (RK002); RK001 is its refusal before the mark, and no SQLSTATE is another failure:\n%s", a.Output.String())
	}
	requireRows := func(wantIssues, wantKeys, wantMarks int) {
		t.Helper()
		var issues, keys, marks int
		if err := database.Pool.QueryRow(ctx, `
			select (select count(*) from issues where project_key = 'KEYMARK' and title = 'Commit with its key'),
			       count(*), count(committed_at)
			from request_keys where login = $1 and idempotency_key = 'roles-commit'
		`, dispatchTestLogin).Scan(&issues, &keys, &marks); err != nil {
			t.Fatalf("read the issue and its key: %v", err)
		}
		if issues != wantIssues || keys != wantKeys || marks != wantMarks {
			t.Fatalf("store holds %d issues, %d key rows, %d committed marks; want %d, %d, %d",
				issues, keys, marks, wantIssues, wantKeys, wantMarks)
		}
	}
	requireRows(0, 0, 0)
	if _, err := database.Pool.Exec(ctx, `drop trigger refuse_keyed_issue_commit on issues`); err != nil {
		t.Fatalf("drop the deferred commit refusal: %v", err)
	}
	created := post()
	if created.status != http.StatusCreated || created.header.Get(contracts.IdempotencyReplayedHeader) != "" {
		t.Fatalf("repeat after dropping the trigger answered %v, want a fresh 201", created)
	}
	if replay := post(); replay.status != http.StatusCreated ||
		replay.header.Get(contracts.IdempotencyReplayedHeader) != "?1" || !bytes.Equal(replay.body, created.body) {
		t.Fatalf("repeat after the successful commit answered %v, want the same 201 replayed", replay)
	}
	requireRows(1, 1, 1)
}

// The delivery resume on #10316's relay (spec R4, check c-maintenance): it sends no delivery
// attempt, since the outbox's relay sends each owed one once, and each pass, under its own lease,
// clears the side questions whose wait ended, hands the owed side questions to its four send
// workers without waiting for one to free, and settles the mention attempts nothing can send
// while those sends run, all until one interval has passed. The listener holds every send, so the
// pass's side-question sends wait out the listener client's window (dispatchenvoy.CallWindow);
// the pass ends within the interval, that window, each send's record and the statement in flight.
// While a pass holds delivery-resume, the other worker runs the maintenance sweep's deletes.
func TestTheDeliveryResumeHoldsNoOtherSweepAndEndsWithinItsBound(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 3)
	pair := newPair(t)
	listener := startFakeListener(t, resumeSession)
	held := listener.hold(listenerSend)
	var arrivalsMu sync.Mutex
	firstArrival := make(map[string]time.Time)
	frames := make(map[string]int)
	// Record each key's first call and every call: a send's retry can repeat a key, and the
	// listener's hold answers every one once released. Lookups go straight to the fake listener.
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" {
			at := time.Now()
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read the listener send: %v", err)
				return
			}
			var send struct {
				Key string `json:"idempotency_key"`
			}
			if err := json.Unmarshal(body, &send); err != nil || send.Key == "" {
				t.Errorf("read the listener send's key: %v, payload %s", err, body)
				return
			}
			arrivalsMu.Lock()
			if firstArrival[send.Key].IsZero() {
				firstArrival[send.Key] = at
			}
			frames[send.Key]++
			arrivalsMu.Unlock()
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		listener.serve(w, r)
	}))
	t.Cleanup(front.Close)
	t.Cleanup(held.Release)

	const tagC, tagD = "resume-c", "resume-d"
	const sendsLog = "dispatch: resume side questions a process left owed"
	const interval = quickMaintenanceSweep
	const sendWorkers, owedQuestions, attempts, backlog = 4, 9, 300, 3000
	// One interval, then the side-question sends the pass started, which run at once on its four
	// workers and each end within the listener client's window, and each one's record and the
	// statement in flight, for which 2 s is ample on the test's database.
	const passBound = interval + dispatchenvoy.CallWindow + 2*time.Second
	ctx := testwait.Context(t)
	options := dispatchOptions{NATSURL: pair.nats, SigningKey: multiprocessSigningKey}
	a := startTaggedRole(t, pair.database, "resume-a", "api,rooms", options)
	a.waitHealthy(t)
	roleProcessID(t, a)
	a.createProject(t, "RESUME", "Delivery resume")
	issue, spec := a.createIssueIn(t, "RESUME", "The owed deliveries", "An issue for the stalled sends.")

	// The owed attempts, each with its delivery intent, both claims lapsed: the relay's to send.
	rows, err := pair.database.Pool.Query(ctx, `
		with made as (
			insert into messages (issue_key, author, body, target)
			select $1, `+workerAloneActor+`, 'Owed delivery ' || n, 'session:' || $2
			from generate_series(1, $3) as n
			returning id, author
		), attempts as (
			insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
			select id, 1, 'steer', $2, 'pending', now() - interval '10 minutes', now() - interval '10 minutes', author from made
			returning message_id
		)
		insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, claimed_at, created_at)
		select $4, message_id, 'session:' || $2, 1, $2, $5, 'steer', message_id::text || ':steer',
		       now() - interval '10 minutes', now() - interval '10 minutes'
		from attempts returning post_id::text
	`, issue, resumeSession.SessionID, attempts, model.IntentPostMessage, model.IntentReasonDirect)
	if err != nil {
		t.Fatalf("plant the owed attempts: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) != attempts {
		t.Fatalf("planted %d owed attempts, want %d: %v", len(ids), attempts, err)
	}
	// The owed side questions, past the client's window and well inside their wait, and one whose
	// wait has ended.
	rows, err = pair.database.Pool.Query(ctx, `
		insert into definitions (id, person, artifact_id, words, writer, agent_question, question_owed, created_at)
		select gen_random_uuid(), $1, $2::uuid, array['word ' || n], $3, 'What is word ' || n || '?', true, now() - interval '6 seconds'
		from generate_series(1, $4) as n
		returning id::text
	`, dispatchTestLogin, spec, resumeSession.SessionID, owedQuestions)
	if err != nil {
		t.Fatalf("plant the owed side questions: %v", err)
	}
	questions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(questions) != owedQuestions {
		t.Fatalf("planted %d owed side questions, want %d: %v", len(questions), owedQuestions, err)
	}
	var lapsed string
	if err := pair.database.Pool.QueryRow(ctx, `
		insert into definitions (id, person, artifact_id, words, writer, agent_question, question_owed, created_at)
		values (gen_random_uuid(), $1, $2::uuid, array['lapsed'], $3, 'What did lapsed mean?', true, now() - interval '61 seconds')
		returning id::text
	`, dispatchTestLogin, spec, resumeSession.SessionID).Scan(&lapsed); err != nil {
		t.Fatalf("plant the lapsed side question: %v", err)
	}
	// The backlog: mention attempts with no intent, owed, whose comments no longer hold their
	// mention, more than three intervals of settles.
	if _, err := pair.database.Pool.Exec(ctx, `
		with made as (
			insert into comments (issue_key, author, body)
			select $1, `+workerAloneActor+`, 'A mention no longer held ' || n from generate_series(1, $3) as n
			returning id
		)
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at)
		select id, 'session:' || $2, 1, 'steer', $2, 'pending', now() - interval '10 minutes', now() - interval '10 minutes'
		from made
	`, issue, resumeSession.SessionID, backlog); err != nil {
		t.Fatalf("plant the backlog: %v", err)
	}
	settledBacklog := func() int {
		t.Helper()
		var settled int
		if err := pair.database.Pool.QueryRow(ctx, `
			select count(*) from comment_deliveries d join comments c on c.id = d.comment_id
			where c.issue_key = $1 and d.state = 'failed'
		`, issue).Scan(&settled); err != nil {
			t.Fatalf("read the settled backlog: %v", err)
		}
		return settled
	}
	lapsedCleared := func() bool {
		t.Helper()
		var cleared bool
		if err := pair.database.Pool.QueryRow(ctx, `
			select not question_owed and writer is null and agent_question is null from definitions where id = $1::uuid
		`, lapsed).Scan(&cleared); err != nil {
			t.Fatalf("read the lapsed side question: %v", err)
		}
		return cleared
	}

	options.Env = listener.quickSweepEnv()
	options.Env["ENVOY_URL"] = front.URL
	options.OwnProcessGroup = true
	c := startTaggedRole(t, pair.database, tagC, "worker", options)
	d := startTaggedRole(t, pair.database, tagD, "worker", options)
	for _, p := range []*dispatchProcess{c, d} {
		p.waitHealthy(t)
		roleProcessID(t, p)
	}
	pair.a, pair.b = c, d

	// The first pass hands one side question to each of its four send workers, which the listener
	// holds; by the fourth it has cleared the lapsed side question, which it clears first. The
	// relay's sends arrive on the same hold, so every arrival is drained here, or a full arrival
	// queue would keep the listener from answering anything once released.
	isQuestion := func(key string) bool { return strings.HasPrefix(key, "definition:") }
	var heldMu sync.Mutex
	heldQuestions := map[string]bool{}
	go func() {
		for {
			select {
			case send := <-held.arrived:
				if isQuestion(send.subject) {
					heldMu.Lock()
					heldQuestions[send.subject] = true
					heldMu.Unlock()
				}
			case <-ctx.Done():
				return
			}
		}
	}()
	waitUntil(t, time.Minute, "one held side-question send per send worker", func() bool {
		heldMu.Lock()
		defer heldMu.Unlock()
		return len(heldQuestions) >= sendWorkers
	})
	if !lapsedCleared() {
		t.Fatal("the first pass started its side-question sends before it cleared the side question whose wait had ended")
	}
	tag, periodRead := roleSweepLeaseHolder(t, ctx, pair.database, api.DeliveryResumeLease)
	holder, other, otherTag := c, d, tagD
	switch tag {
	case tagC + "/dispatch-leases":
	case tagD + "/dispatch-leases":
		holder, other, otherTag = d, c, tagC
	default:
		t.Fatalf("delivery-resume lease belongs to %q, want C or D", tag)
	}
	waitUntil(t, 2*time.Second, tag+" to log the start of its side-question sends", func() bool {
		return holder.logged(sendsLog)
	})
	dispatching := workerLogTime(holder.logLines(sendsLog)[0])
	// The pass settles mention attempts while its four sends are held: it does not wait for a
	// send worker to free before its mention rounds.
	waitUntil(t, interval, tag+" to settle mention attempts while its side-question sends are held", func() bool {
		return settledBacklog() > 0
	})
	var ended time.Time
	testwait.WithinPolling(t, time.Until(periodRead.Add(passBound)), 20*time.Millisecond, tag+" to end its first delivery-resume pass within its bound", func() bool {
		ended = roleResumePassEnd(holder, dispatching)
		return !ended.IsZero()
	})
	if ended.Sub(periodRead) > passBound {
		t.Errorf("%s: first pass ended at %v, want by %v", tag, ended, periodRead.Add(passBound))
	}
	if settled := settledBacklog(); settled == 0 || settled >= backlog {
		t.Errorf("%s's first pass settled %d of the %d attempts of the backlog, want part of it", tag, settled, backlog)
	}
	arrivalsMu.Lock()
	for key, at := range firstArrival {
		if isQuestion(key) && at.After(periodRead.Add(interval)) && at.Before(ended) {
			t.Errorf("%s started side-question send %s %v into its first pass, want none after %v", tag, key, at.Sub(periodRead), interval)
		}
	}
	arrivalsMu.Unlock()

	// While a later pass holds delivery-resume and the backlog is still being settled, the other
	// worker deletes an expired key and a spent proof within two intervals: freeze the holder
	// between its maintenance passes, so its lease connection keeps delivery-resume and only the
	// other worker can sweep.
	var frozen *dispatchProcess
	testwait.WithinPolling(t, 4*interval, 20*time.Millisecond, "a worker to hold delivery-resume without suggestion-outcomes, the backlog not yet settled", func() bool {
		resumer, _ := roleSweepLeaseHolder(t, ctx, pair.database, api.DeliveryResumeLease)
		for _, p := range []struct {
			proc *dispatchProcess
			tag  string
		}{{c, tagC}, {d, tagD}} {
			if resumer != p.tag+"/dispatch-leases" {
				continue
			}
			p.proc.signal(t, syscall.SIGSTOP)
			waitFrozen(t, p.proc, time.Second)
			resumerNow, _ := roleSweepLeaseHolder(t, ctx, pair.database, api.DeliveryResumeLease)
			if maintainer, _ := roleSweepLeaseHolder(t, ctx, pair.database, "suggestion-outcomes"); resumerNow == resumer && maintainer != resumer {
				frozen = p.proc
				if p.proc == c {
					other, otherTag = d, tagD
				} else {
					other, otherTag = c, tagC
				}
				return true
			}
			p.proc.signal(t, syscall.SIGCONT)
		}
		return false
	})
	if settled := settledBacklog(); settled >= backlog {
		t.Fatalf("the backlog was settled before a later pass could hold delivery-resume (%d of %d)", settled, backlog)
	}
	defer func() { _ = frozen.Cmd.Process.Signal(syscall.SIGCONT) }()
	planted := time.Now()
	prove := time.NewTimer(interval)
	defer prove.Stop()
	firstProbe := plantRoleSweepProbe(t, ctx, pair.database, 1)
	secondAt := <-prove.C
	secondProbe := plantRoleSweepProbe(t, ctx, pair.database, 2)
	for _, probe := range []struct {
		key      string
		planted  time.Time
		deadline time.Time
	}{
		{firstProbe, planted, planted.Add(2 * interval)},
		{secondProbe, secondAt, secondAt.Add(2 * interval)},
	} {
		waitRoleSweepProbe(t, ctx, pair.database, other, otherTag, probe.key, probe.planted, probe.deadline)
	}
	frozen.signal(t, syscall.SIGCONT)
	held.Release()

	waitUntil(t, time.Minute, "the relays of C and D to send all 300 owed attempts", func() bool {
		var sent int
		if err := pair.database.Pool.QueryRow(ctx, `
			select count(*) from message_deliveries where message_id = any($1::uuid[]) and attempt = 1 and state = 'sent'
		`, ids).Scan(&sent); err != nil {
			t.Fatalf("read the sent attempts: %v", err)
		}
		return sent == attempts
	})
	// Each owed attempt reaches the session once: attempt 1 alone, sent, with one receipt, and one
	// send the listener answers as new. A relay batch whose held sends outlast the publisher hold's
	// deadline is left unrecorded and sent again under the same keys by the hold's next term
	// (internal/dispatch/outbox), which the listener answers as repeats, so a repeat is counted and
	// not refused.
	repeats := 0
	for _, id := range ids {
		delivery := messageDelivery("owed message "+id, id+":steer")
		if states := delivery.attempts(t, pair.database); !slices.Equal(states, []string{"1:sent"}) {
			t.Errorf("%s reads %v; want attempt 1 alone, sent", delivery.what, states)
		}
		if receipts := delivery.receipts(t, pair.database); receipts != 1 {
			t.Errorf("%s: attempt 1 has %d delivery receipts, want one", delivery.what, receipts)
		}
		fresh := 0
		for _, send := range listener.sendsUnder(delivery.key) {
			switch {
			case send.Recipient != resumeSession.SessionID:
				t.Errorf("%s: the listener sent to %s under %s, want %s", delivery.what, send.Recipient, delivery.key, resumeSession.SessionID)
			case send.Duplicate:
				repeats++
			default:
				fresh++
			}
		}
		if fresh != 1 {
			t.Errorf("%s: the listener answered %d new sends under %s, want one", delivery.what, fresh, delivery.key)
		}
	}
	t.Logf("the listener answered %d repeats among the sends of the %d owed attempts", repeats, attempts)
	waitUntil(t, time.Minute, "C and D to settle the whole backlog", func() bool { return settledBacklog() == backlog })
	var doubled int
	if err := pair.database.Pool.QueryRow(ctx, `
		select count(*) from comments c
		where c.issue_key = $1 and c.body like 'A mention no longer held %'
		  and (select count(*) from events e where e.type = 'comment.delivery' and e.payload->>'comment_id' = c.id::text) <> 1
	`, issue).Scan(&doubled); err != nil {
		t.Fatalf("read the backlog's receipts: %v", err)
	}
	if doubled != 0 {
		t.Errorf("%d attempts of the backlog have other than one receipt, want each settled once", doubled)
	}
	arrivalsMu.Lock()
	defer arrivalsMu.Unlock()
	for _, id := range append(questions, lapsed) {
		if n := frames["definition:"+id]; n > 1 {
			t.Errorf("the listener took %d frames under side question %s's key, want at most one", n, id)
		}
	}
	if frames["definition:"+lapsed] != 0 {
		t.Errorf("the side question whose wait had ended was sent %d times, want none", frames["definition:"+lapsed])
	}
}

func roleResumePassEnd(p *dispatchProcess, dispatched time.Time) time.Time {
	for _, line := range p.logLines(leaseRan, "lease="+api.DeliveryResumeLease) {
		if at := workerLogTime(line); !at.Before(dispatched) {
			return at
		}
	}
	return time.Time{}
}

func roleSweepLeaseHolder(t *testing.T, ctx context.Context, database *store.Store, lease string) (string, time.Time) {
	t.Helper()
	var tag string
	var periodRead time.Time
	if err := database.Pool.QueryRow(ctx, `
		select a.application_name, a.query_start from pg_locks l join pg_stat_activity a using (pid)
		where a.datname = current_database() and l.locktype = 'advisory' and l.granted and l.objsubid = 2
		  and l.classid = $2::int::oid and l.objid = hashtext($1)::oid
	`, lease, duty.LeaseNamespace).Scan(&tag, &periodRead); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read the backend holding %s: %v", lease, err)
	}
	return tag, periodRead
}

func plantRoleSweepProbe(t *testing.T, ctx context.Context, database *store.Store, round int) string {
	t.Helper()
	key := fmt.Sprintf("maintenance-expired-%d", round)
	if _, err := database.Pool.Exec(ctx, `
		with expired as (
			insert into request_keys (login, idempotency_key, request_digest, method, path, created_at)
			values ($1, $2, 'digest', 'POST', '/api/v1/issues', now() - interval '2 days')
		)
		insert into dpop_proofs (jti, htu, expires_at) values ($2, 'https://dispatch.test/', now() - interval '1 hour')
	`, dispatchTestLogin, key); err != nil {
		t.Fatalf("plant the expired key and spent proof %s: %v", key, err)
	}
	return key
}

func waitRoleSweepProbe(t *testing.T, ctx context.Context, database *store.Store, p *dispatchProcess, name, key string, planted, deadline time.Time) {
	t.Helper()
	testwait.WithinPolling(t, time.Until(deadline), 20*time.Millisecond,
		name+" to delete the expired key and proof "+key+" in a logged pass within two intervals", func() bool {
			var gone bool
			if err := database.Pool.QueryRow(ctx, `
				select not exists (select from request_keys where login = $1 and idempotency_key = $2)
				   and not exists (select from dpop_proofs where jti = $2)
			`, dispatchTestLogin, key).Scan(&gone); err != nil {
				t.Fatalf("read expired key and spent proof %s: %v", key, err)
			}
			if !gone {
				return false
			}
			return slices.ContainsFunc(p.logLines(leaseRan, "lease=suggestion-outcomes"), func(line string) bool {
				at := workerLogTime(line)
				return !at.Before(planted.Truncate(time.Millisecond)) && !at.After(deadline)
			})
		})
}
