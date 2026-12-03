//go:build multiprocess

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
