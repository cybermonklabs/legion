//go:build multiprocess

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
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
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const roleBootLog = "dispatch: roles"
const roleJobsLog = "dispatch: jobs"

func startTaggedRole(t *testing.T, database *store.Store, tag, setting string, options dispatchOptions) *dispatchProcess {
	t.Helper()
	address, err := url.Parse(databaseURLOf(t, database))
	if err != nil {
		t.Fatalf("parse the test database URL: %v", err)
	}
	params := address.Query()
	params.Set("application_name", tag)
	address.RawQuery = params.Encode()
	options.Env = maps.Clone(options.Env)
	if options.Env == nil {
		options.Env = make(map[string]string)
	}
	if setting == "" {
		options.Without = append(options.Without, "DISPATCH_ROLES")
	} else {
		options.Env["DISPATCH_ROLES"] = setting
	}
	p := startDispatchProcessWith(t, address.String(), options)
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
	processes := make([]*dispatchProcess, len(settings))
	tags := make([]string, len(settings))
	for i, setting := range settings {
		tags[i] = fmt.Sprintf("role-boot-%d", i)
		processes[i] = startTaggedRole(t, database, tags[i], setting.value, dispatchOptions{
			SigningKey: multiprocessSigningKey,
			Env:        map[string]string{"DISPATCH_PARENT_STATUS_RULE": "off"},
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
	testwait.Until(t, "each role's shared, health, registry and hub connections", func() (map[string]int, bool) {
		counts := roleConnectionCounts(t, database)
		for _, name := range required {
			if counts[name] == 0 {
				return counts, false
			}
		}
		for name := range counts {
			if !allowed[name] {
				t.Errorf("unexpected connection %q; allowed names: %v", name, allowed)
			}
		}
		return counts, true
	})
	for i, p := range processes {
		stopFixBoot(t, p)
		if roleRegistryHas(t, database, instances[i]) {
			t.Errorf("registry still holds %s after %s exited", instances[i], tags[i])
		}
	}
}

func rolesBootJobs(set roles.Set) []string {
	var want []string
	for id, job := range jobs {
		// This boot supplies no profiler, NATS, OIDC issuers, GitHub App or merge-window list.
		switch jobID(id) {
		case jobPprof, jobNATSStreamKeeper, jobSignIn, jobServiceTokens, jobGitHubRateReading,
			jobOutboxPublisher, jobGitHubReadsCopy, jobWebhookRedelivery, jobCIReconcile, jobCIVerify,
			jobMergeWindowReconcile, jobDeliveryIntakes, jobLegionIntake:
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
			// The parent-status rule is off and rooms alone runs no other leased job.
			if set == roomsRole {
				continue
			}
			name = "dispatch-leases"
		case "outbox":
			name = "dispatch-outbox"
		case "display tree fill":
			name = "dispatch-text-trees"
		case "listener: hub", "listener: room-sync sender":
			prefix := docs.ListenerApplicationPrefix
			if row.Name == "listener: room-sync sender" {
				prefix = "dispatch-sender "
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
	dispatchSlots.reserve(t, 1)
	database := storetest.Open(t)
	p := startTaggedRole(t, database, "role-unknown", "web", dispatchOptions{})
	p.WaitExit(t, "an unknown role")
	if p.Cmd.ProcessState.ExitCode() <= 0 || !strings.Contains(roleLogFields(t, p, "dispatch: resolve boot config")["error"], `unknown role "web"`) {
		t.Fatalf("DISPATCH_ROLES=web exited %d, want a boot refusal naming web:\n%s", p.Cmd.ProcessState.ExitCode(), p.Output.String())
	}
}

func TestAProcessThatReservesACallerItsRolesDoNotDeclareRefusesToStart(t *testing.T) {
	dispatchSlots.reserve(t, 1)
	for _, set := range []roles.Set{workerRole, apiRole} {
		t.Run(set.String(), func(t *testing.T) {
			database := storetest.Open(t)
			server, natsURL := multiprocessNATS(t)
			held, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatalf("hold a profiler port: %v", err)
			}
			addr := held.Addr().(*net.TCPAddr)
			if err := held.Close(); err != nil {
				t.Fatalf("release the profiler port: %v", err)
			}
			const tag = "role-extra-caller"
			p := startTaggedRole(t, database, tag, set.String(), dispatchOptions{NATSURL: natsURL, Env: map[string]string{
				"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_EXTRA_LEASE_CALLER": "extra", "DISPATCH_PPROF_PORT": strconv.Itoa(addr.Port),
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
			conn, err := (&net.Dialer{}).DialContext(testwait.Context(t), "tcp", addr.String())
			if err == nil {
				_ = conn.Close()
			}
			if !errors.Is(err, syscall.ECONNREFUSED) {
				t.Errorf("profiler dial at %s = %v, want connection refused", addr, err)
			}
			// Closed connections matter too: the process has already exited. The dedicated NATS
			// server may have its own unnamed probes, but no Dispatch client should appear.
			request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, server.MonitorURL()+"/connz?state=any", nil)
			if err != nil {
				t.Fatal(err)
			}
			response, err := http.DefaultClient.Do(request)
			if err != nil {
				t.Fatalf("read NATS /connz: %v", err)
			}
			defer response.Body.Close()
			var report struct{ Connections []struct{ Name string } }
			if response.StatusCode != http.StatusOK {
				t.Fatalf("NATS /connz answered %s", response.Status)
			}
			if err := json.NewDecoder(response.Body).Decode(&report); err != nil {
				t.Fatalf("decode NATS /connz: %v", err)
			}
			for _, client := range report.Connections {
				if client.Name != "" {
					t.Errorf("NATS recorded a named connection from the refused boot: %q", client.Name)
				}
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

func TestEachRoleRunsTheParentStatusFixAloneOnAFreshDatabase(t *testing.T) {
	dispatchSlots.reserve(t, 1)
	for _, setting := range []string{"api", "rooms"} {
		for _, rule := range []string{"on", "off"} {
			t.Run(setting+"/"+rule, func(t *testing.T) {
				database := breakTheRule(t)
				const tag = "role-parent-fix"
				// The API currently runs the keyword fill. Turn it off to observe only the
				// parent-status fix's use of its role's lease pool, not that of the fill.
				env := map[string]string{"DISPATCH_PARENT_STATUS_RULE": rule, "DISPATCH_SEARCH_FILL": "off"}
				var held pgx.Tx
				if rule == "on" {
					held = holdInTransaction(t, database, `select key from issues where key = 'ACME-2' for update`)
				}
				p := startTaggedRole(t, database, tag, setting, dispatchOptions{Env: env})
				id := roleProcessID(t, p)
				if rule == "on" {
					waitForLockWaiter(t, p, held, "the parent-status fix to wait for the row it unlinks")
					lease, err := duty.LeaseHeld(testwait.Context(t), database.Pool, "parent-status-fix")
					if err != nil || !lease || roleConnectionCounts(t, database)[tag+"/dispatch-leases"] == 0 {
						t.Fatalf("process %s waits to unlink ACME-2: parent-status-fix held = %t (%v), want a lease on its own pool", id, lease, err)
					}
					if roleRegistryHas(t, database, "") {
						t.Error("the process joined the registry before it finished the parent-status fix")
					}
					release(t, held)
				}
				p.waitHealthy(t)
				roleRegistryInstance(t, database, p)
				if rule == "on" {
					if got := fixBootRecords(t, database); got != "1 1" {
						t.Errorf("process %s recorded %q, want one unlink and one status move", id, got)
					}
					requireFixBootIssues(t, database, fixBootFixed())
				} else {
					if got := fixBootRecords(t, database); got != "" {
						t.Errorf("process %s recorded a fix with the rule off: %q", id, got)
					}
					if count := roleConnectionCounts(t, database)[tag+"/dispatch-leases"]; count != 0 {
						t.Errorf("process %s opened %d lease connections with the rule off", id, count)
					}
					requireFixBootIssues(t, database, fixBootLoaded())
				}
				stopFixBoot(t, p)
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
		"GET /auth/start", "GET /auth/callback", "GET /auth/whoami",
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
	defer response.Body.Close()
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
			roleSocketUpgrade(t, p, "/ws/live", session, hasAPI, false)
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
			stopFixBoot(t, p)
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
	defer response.Body.Close()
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
		for _, row := range poolSizeSettings(&defaults) {
			if row.setting != "DISPATCH_POOL_SIZE_SHARED" && *row.size != nil && fields[row.logKey] != strconv.Itoa(**row.size) {
				t.Errorf("worker %s logged %s=%q, want default %d", id, row.logKey, fields[row.logKey], **row.size)
			}
		}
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
			requireBooting(t, p)
			var shared, published, indexed, embedded int
			if err := database.Pool.QueryRow(ctx, `
				select (select count(*) from pg_stat_activity where datname = current_database() and application_name = $1),
				       (select count(*) from events where id = any($2) and published_at is not null),
				       (select count(*) from search_items where project_key = $3 and kind = 'issue'),
				       (select count(*) from embeddings where project_key = $3 and kind = 'issue' and embedding is not null)
			`, tag, eventIDs, textversionstest.Project).Scan(&shared, &published, &indexed, &embedded); err != nil {
				t.Fatalf("read worker %s's connections and progress: %v", id, err)
			}
			if shared < 1 || shared > size {
				t.Fatalf("worker %s holds %d shared connections, want 1 to %d", id, shared, size)
			}
			return fmt.Sprintf("shared=%d published=%d indexed=%d embedded=%d", shared, published, indexed, embedded),
				published == issues && indexed == issues && embedded == issues
		})
		stopFixBoot(t, p)
	})
	for _, test := range []struct{ role, key, value string }{
		{"worker", "DISPATCH_POOL_SIZE_LEASES", strconv.Itoa(store.LeaseCallersFor(workerRole) - 1)},
		{"api", "DISPATCH_POOL_SIZE_OUTBOX", "2"},
	} {
		t.Run(test.key, func(t *testing.T) {
			database := storetest.Open(t)
			p := startTaggedRole(t, database, "role-invalid-pool", test.role, dispatchOptions{
				Env: map[string]string{test.key: test.value},
			})
			p.WaitExit(t, test.key)
			requireRoleBootRefused(t, p, database)
			if fields := roleLogFields(t, p, "dispatch: check pool sizes"); !strings.Contains(fields["error"], test.key) {
				t.Errorf("pool refusal = %q, want %s", fields["error"], test.key)
			}
		})
	}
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
	for _, setting := range poolSizeSettings(&sizes) {
		want := env[setting.setting]
		if want == "" || fields[setting.logKey] != want {
			t.Fatalf("process %s logged %s=%q, want floor %s=%q", id, setting.logKey, fields[setting.logKey], setting.setting, want)
		}
	}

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
	first := p.openEditor(t, artifact, strings.TrimSpace(initial))
	second := p.openEditor(t, artifact, strings.TrimSpace(initial))
	replaceText(t, first, "Before both edits", "After the first edit")
	if err := second.AwaitText(t, markdown, "After the first edit"); err != nil {
		t.Fatal(err)
	}
	replaceText(t, second, "After the first edit", "After both edits")
	if err := first.AwaitText(t, markdown, "After both edits"); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the edits to settle as a new stored version", func() (string, bool) {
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

func TestTheAPIServesWithNoFailedRequestWhileAWorkerDies(t *testing.T) {
	t.Parallel()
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
	one := a.openEditor(t, artifact, "Before either edit")
	two := b.openEditor(t, artifact, "Before either edit")
	replaceText(t, one, "Before either edit", "A edited")
	if err := two.AwaitText(t, markdown, "A edited"); err != nil {
		t.Fatal(err)
	}
	replaceText(t, two, "A edited", "B edited")
	if err := one.AwaitText(t, markdown, "B edited"); err != nil {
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
	defer res.Body.Close()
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
	unitTest string // the loop cannot be driven with the process harness's fake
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

// A ticker reads a completed pass and a real row of work. A fill is read while it holds
// its advisory lock. The three consumer leases guard binding, not handling; their work
// is the bind of the same durable whose hold and queued message the following row reads.
var workerTakeovers = []workerTakeover{
	{name: outboxPublisherHold, doneSQL: `select exists (select from events where issue_key = 'TAKE-1' and payload->>'title' = '` + takeoverOutboxTitle + `' and published_at is not null)`},
	{name: "embeddings-project-key-fill", fill: "embeddings_project_key_backfill",
		doneSQL: `select done and not exists (select from embeddings where kind = 'issue' and id like 'TFILL-%' and project_key is null) from embeddings_project_key_backfill`},
	{name: "search-items-fill", fill: "search_items_fill",
		doneSQL: `select done and (select count(*) from search_items where kind = 'issue' and project_key = 'TFILL') = 201 from search_items_fill`},
	{name: "settlement-resumption", doneSQL: `select not exists (select from doc_settlements_pending where artifact_id = ` + takeoverSettlementDoc + `)`},
	{name: "search-term-stats", doneSQL: `select exists (select from search_term_stats where project_key = 'TAKE' and lexeme = 'zqxpl')`},
	{name: "reference-excerpts", wake: docs.ExcerptsOwedChannel,
		doneSQL: `select exists (select from refs where from_kind = 'artifact' and from_id = ` + takeoverExcerptDoc + `::text and to_kind = 'issue' and to_id = 'TAKE-1' and excerpt_version is not null)`},
	{name: "document-compaction", doneSQL: `select count(*) = 1 from doc_updates where artifact_id = ` + takeoverCompactionDoc},
	{name: "text-tree-fill", fill: "text_tree_rebuild", doneSQL: fmt.Sprintf(`select done from text_tree_rebuild where version = %d`, pmdoc.DisplayTreeVersion)},
	{name: "edit-notices", wake: docs.EditNoticesChannel,
		doneSQL: `select not exists (select from document_edit_notices where artifact_id = ` + takeoverNoticeDoc + `) and exists (select from events where artifact_id = ` + takeoverNoticeDoc + ` and type = 'artifact.human_edited')`},
	{name: docs.BlockIndexLease, doneSQL: `select exists (select from document_block_versions where artifact_id = ` + takeoverBlockDoc + ` and version is not null and store_owed_at is null)`},
	{name: docs.RefsFormsLease, doneSQL: `select not exists (select from refs_forms_owed where kind = 'artifact' and id = ` + takeoverFormsDoc + `)`},
	{name: "issue-ask-repair", doneSQL: `select exists (select from asks where issue_key = 'TAKE-3' and state = 'resolved')`},
	{name: "webhook-redelivery"},
	{name: "ci-reconcile", doneSQL: `select exists (select from pull_request_heads where number = 7 and head_sha = '` + ciReconcileHeadSHA + `' and ci_read_sha = head_sha)`},
	{name: "ci-verify"},
	{name: "merge-window-reconcile", unitTest: "TestAMergeWindowQueueReadOfAHolderThatLostItsLeaseIsRefused"},
	{name: "architecture-import", doneSQL: `select exists (select from architecture_sources where project_key = 'TAKE' and last_commit = '` + takeoverArchitecture + `')`},
	{name: "delivery-reconcile", doneSQL: `select exists (select from delivery_settings where last_reconcile_at is not null and last_error is null)`},
	{name: "delivery-consumer-" + bus.DispatchDeliveryDurable},
	{name: "delivery-intake-" + bus.DispatchDeliveryDurable, durable: bus.DispatchDeliveryDurable,
		doneSQL: `select exists (select from pull_request_heads where repo = 'acme/deploy' and number = 9 and state = 'merged')`},
	{name: "delivery-consumer-" + bus.DispatchJobDurable},
	{name: "delivery-intake-" + bus.DispatchJobDurable, durable: bus.DispatchJobDurable,
		doneSQL: `select exists (select from delivery_run_jobs where repo = 'acme/deploy' and run_id = 500 and name = 'production' and conclusion = 'success')`},
	{name: "delivery-consumer-" + bus.DispatchLegionStateDurable},
	{name: "delivery-intake-" + bus.DispatchLegionStateDurable, durable: bus.DispatchLegionStateDurable,
		doneSQL: `select exists (select from legion_observations where project = 'TAKE' and issue_key = 'TAKE-1' and field = 'phase' and value = '"implementing"')`},
	{name: "legion-facts", wake: api.EventsChannel,
		doneSQL: `select position >= (select id from events where issue_key = 'TAKE-1' and payload->>'title' = '` + takeoverOutboxTitle + `') from issue_facts_cursor where name = 'events'`},
	{name: "suggestion-outcomes", doneSQL: `select not exists (select from request_keys where idempotency_key = 'takeover-expired') and not exists (select from dpop_proofs where jti = 'takeover-expired')`},
	{name: "delivery-resume", doneSQL: `select exists (select from message_deliveries d join messages m on m.id = d.message_id where m.body = 'Owed at takeover' and d.state = 'sent')`},
	{name: "server-processes", doneSQL: `select not exists (select from server_processes where commit = 'takeover-stale')`},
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
		"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL", "DISPATCH_TEST_PROCESS_HEARTBEAT",
	} {
		options.Env[name] = "2s"
	}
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
				if row.name == "ci-verify" {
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
	if err := seed.Commit(testwait.Context(t)); err != nil {
		t.Fatalf("commit the work C leaves behind: %v", err)
	}
	fail := webhook.Record(githubapptest.Attempt{GUID: "takeover-redelivery", Event: "push", Payload: []byte(`{}`)},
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
		case row.name == outboxPublisherHold:
			if !workerHoldIs(t, database, row.name, rig.outboxC) {
				t.Fatal("C lost the outbox hold before SIGKILL")
			}
		}
		if row.doneSQL != "" && rig.sqlBool(row.doneSQL) {
			t.Fatalf("%s: its work was already done before SIGKILL", row.name)
		}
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
			case row.name == "webhook-redelivery":
				testwait.Eventually(t, "D to request exactly the failed delivery", func() bool {
					return slices.Equal(webhook.Requests(), []int64{fail.ID})
				})
			case row.name == "ci-verify":
				testwait.Eventually(t, "D to answer the waiting verify request", func() bool {
					return rig.verified(revision)
				})
				next := rig.requestVerify()
				testwait.Eventually(t, "D to answer the next verify request", func() bool {
					return rig.verified(next)
				})
			case row.durable != "":
				testwait.Eventually(t, "D to acknowledge the durable's pending message", func() bool {
					info := rig.consumer(row.durable)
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
			if row.durable == "" && row.name != outboxPublisherHold {
				want := 1
				if row.fill == "" && row.wake == "" && row.name != "ci-verify" && !strings.HasPrefix(row.name, "delivery-consumer-") {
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
	if slices.Contains(strings.Split(roleLogFields(t, p, roleJobsLog)["jobs"], ", "), "merge window reconcile") {
		t.Fatal("merge window reconcile started without a merge window list")
	}
}

type workerTakeoverRig struct {
	t              *testing.T
	database       *store.Store
	js             natsgo.JetStreamContext
	ci             natsgo.KeyValue
	bindingRig     *dispatchPair
	bindings       map[string]durableBinding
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
		  and l.classid = ('x4C4F4F50'::bit(32)::int)::oid and l.objid = hashtext($2)::oid
	)`, tag, row.name)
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
	testwait.WithinPolling(t, time.Until(deadline), 25*time.Millisecond, "D's three intake holds", func() bool {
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
		return len(remaining) == 0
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
		from generate_series(1, $1::int) n`, max(store.EmbeddingProjectKeyBatch, store.SearchItemsFillBatch)+1)
	r.exec(tx, `update embeddings set project_key = null where kind = 'issue' and id like 'TFILL-%'`)
	r.exec(tx, `update embeddings_project_key_backfill set kind = '', id = '', done = false`)
	r.exec(tx, `delete from search_items`)
	r.exec(tx, `update search_items_fill set kind = '', id = '', done = false, completed_at = null`)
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
		`update pull_request_heads set ci_read_sha = null where number = 7 and head_sha = '` + ciReconcileHeadSHA + `'`,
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
		`insert into asks (issue_key, author, question) values ('TAKE-3', '{"kind":"session","id":"takeover-asker"}', 'What did the closer decide?')`,
		`update issues set status = 'done', closed_at = now(), updated_at = now() where key = 'TAKE-3'`,
		`insert into request_keys (login, idempotency_key, request_digest, method, path, created_at)
			values ('alice', 'takeover-expired', 'digest', 'POST', '/api/v1/issues', now() - interval '2 days')`,
		`insert into dpop_proofs values ('takeover-expired', 'https://dispatch.test/', now() - interval '1 hour')`,
		`insert into server_processes (instance, commit, heartbeat_at, signing_keys)
			values (gen_random_uuid(), 'takeover-stale', now() - interval '11 minutes', '{stale}')`,
	} {
		r.exec(tx, statement)
	}
	r.exec(tx, `with message as (
		insert into messages (issue_key, author, body, target)
		values ('TAKE-1', '{"kind":"user","id":"alice"}', 'Owed at takeover', 'session:' || $1)
		returning id, author
	)
	insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
	select id, 1, 'steer', $1, 'pending', now() - interval '5 minutes', now() - interval '5 minutes', author from message`, resumeSession.SessionID)
	r.compactionHead = r.appendUpdates(tx, takeoverCompactionDoc, "Fold one.", "Fold two.", "Fold three.")
	r.exec(tx, `update doc_updates set created_at = now() - interval '1 hour' where artifact_id = `+takeoverCompactionDoc)
	r.exec(tx, `delete from doc_settlements_pending where artifact_id = `+takeoverCompactionDoc)
	r.appendUpdates(tx, takeoverSettlementDoc, "The version that the surviving worker settles.")
	r.exec(tx, `update doc_settlements_pending set marked_at = now() - interval '2 minutes' where artifact_id = `+takeoverSettlementDoc)
	r.appendEvent(tx, "TAKE-1", "issue.updated", map[string]any{"key": "TAKE-1", "title": takeoverOutboxTitle})
	return tx
}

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

func (r *workerTakeoverRig) appendUpdates(tx pgx.Tx, docQuery string, texts ...string) int64 {
	r.t.Helper()
	ctx := store.WithTransactionTracking(testwait.Context(r.t))
	var artifact string
	if err := tx.QueryRow(ctx, `select `+docQuery+`::text`).Scan(&artifact); err != nil {
		r.t.Fatal(err)
	}
	versioned := docs.NewPgVersioned(r.database)
	document := crdt.New()
	fragment := document.GetXmlFragment("prosemirror")
	var head int64
	for _, text := range texts {
		tree, err := pmdoc.Parse(text)
		if err != nil {
			r.t.Fatal(err)
		}
		prior := document.StateVector()
		if err := document.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, tree) }); err != nil {
			r.t.Fatal(err)
		}
		version, err := versioned.AppendUpdateTx(ctx, tx, artifact, crdt.EncodeStateAsUpdateV1(document, prior), true)
		if err != nil {
			r.t.Fatalf("append update to %s: %v", artifact, err)
		}
		head = int64(version)
	}
	return head
}

func (r *workerTakeoverRig) appendEvent(tx pgx.Tx, issue, kind string, payload map[string]any) {
	r.t.Helper()
	if _, err := events.NewBroker().Append(store.WithTransactionTracking(testwait.Context(r.t)), tx, model.Event{
		IssueKey: &issue, Type: kind, Actor: model.Actor{Kind: "user", ID: "alice"}, Notify: true, Payload: payload,
	}); err != nil {
		r.t.Fatalf("append %s to %s: %v", kind, issue, err)
	}
}

func (r *workerTakeoverRig) appendClose() {
	r.t.Helper()
	tx := r.begin()
	r.appendEvent(tx, "TAKE-3", "issue.closed", map[string]any{"key": "TAKE-3", "status": "done"})
	if err := tx.Commit(testwait.Context(r.t)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *workerTakeoverRig) requestVerify() uint64 {
	r.t.Helper()
	key := cistore.Key(ciReconcileOwner, ciReconcileName, "7", ciReconcileHeadSHA)
	value := fmt.Sprintf(`{"kind":"verify","owner":%q,"repo":%q,"number":"7","sha":%q,"generation":1}`,
		ciReconcileOwner, ciReconcileName, ciReconcileHeadSHA)
	revision, err := r.ci.Put("verify."+key, []byte(value))
	if err != nil {
		r.t.Fatalf("request CI verification: %v", err)
	}
	return revision
}

func (r *workerTakeoverRig) verified(revision uint64) bool {
	r.t.Helper()
	key := cistore.Key(ciReconcileOwner, ciReconcileName, "7", ciReconcileHeadSHA)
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
	r.publish("github", contracts.GithubJobSubject("acme", "deploy", "500", "completed"), "takeover-job",
		`{"kind":"job","repo":"acme/deploy","run_id":"500","job_id":"9001","name":"production","status":"completed","conclusion":"success"}`)
	r.publish("agent", contracts.LegionStateSubject("take"), "takeover-state", fmt.Sprintf(
		`{"project":"TAKE","run":%q,"stateId":%q,"firstSeq":2,"seq":2,"at":%q,"events":[
			{"seq":2,"kind":"change","issue":"TAKE-1","changes":[{"field":"phase","old":"planning","new":"implementing"}]}]}`,
		takeoverStateRun, takeoverStateID, time.Now().UTC().Format(time.RFC3339Nano)))
}

func (r *workerTakeoverRig) publish(source, subject, id, payload string) {
	r.t.Helper()
	envelope, err := json.Marshal(contracts.Envelope{
		EventID: id, Source: source, SourceEventID: id, Topic: subject, DedupeKey: id,
		IssuedAt: time.Now().UnixMilli(), Payload: payload, TraceID: id,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.js.Publish(subject, envelope, natsgo.MsgId(id)); err != nil {
		r.t.Fatalf("publish %s: %v", subject, err)
	}
}

func takeoverGitHub(t *testing.T, architectureURL string) (map[string]string, *githubapptest.Webhook) {
	t.Helper()
	key, pem := githubapptest.Key(t)
	const clientID = "Iv1.multiprocess"
	webhook := githubapptest.NewWebhook(t, &key.PublicKey, clientID, nil)
	ci := startCIReconcileGitHub(t)
	pulls := newMergedPullRequestFake()
	proxy := func(address string) *httputil.ReverseProxy {
		target, err := url.Parse(address)
		if err != nil {
			t.Fatal(err)
		}
		return httputil.NewSingleHostReverseProxy(target)
	}
	hookProxy, architectureProxy := proxy(webhook.URL()), proxy(architectureURL)
	pullProxy := proxy(pulls.serve(t, "worker"))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		path := req.URL.Path
		switch {
		case strings.HasPrefix(path, "/app/hook/deliveries"):
			hookProxy.ServeHTTP(w, req)
		case strings.HasPrefix(path, "/repos/acme/arch/"), strings.HasPrefix(path, "/app/installations/77/"):
			architectureProxy.ServeHTTP(w, req)
		case strings.HasPrefix(strings.ToLower(path), "/repos/"+strings.ToLower(ciReconcileRepository)+"/"):
			ci.Config.Handler.ServeHTTP(w, req)
		case path == "/repos/acme/deploy/actions/runs/500/jobs":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"total_count":1,"jobs":[{"id":9001,"name":"production","status":"completed","conclusion":"success",
				"started_at":"2026-11-29T12:00:00Z","completed_at":"2026-11-29T12:02:00Z"}]}`)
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
