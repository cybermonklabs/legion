//go:build multiprocess && testhooks

package main

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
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
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	dispatchgithubtest "github.com/sjawhar/envoy/internal/dispatch/github/githubtest"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/push/webpush/webpushtest"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	dispatchversions "github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
	"github.com/sjawhar/envoy/testnatsstream"
)

const roleBootLog = "dispatch: roles"

const floorWorkBound = 4 * time.Minute

func roleProcessID(t *testing.T, p *dispatchProcess) string {
	t.Helper()
	id := roleLogFields(t, p, roleBootLog)["process"]
	if id == "" {
		t.Fatal("the roles line has no process id")
	}
	return id
}

func sessionName(t *testing.T, p *dispatchProcess, name string) string {
	t.Helper()
	return store.SessionName(name, uuid.MustParse(roleProcessID(t, p)))
}

//nolint:paralleltest // it runs before the package's parallel tests, so main's 60 s case cap measures its own processes and not its wait for the binary's Dispatch process slots.
func TestEachRoleBootsAloneOnItsOwnPoolsAndCallers(t *testing.T) {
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
			SigningKey: multiprocessSigningKey, Binary: cmdtest.Build(t, "envoy-dispatch"), ListedSettingsOnly: true,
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
		if !upkeepSQLBool(t, database, `select exists (select from server_process_search_upkeep where instance::text = $1)`, instances[i]) {
			t.Errorf("DISPATCH_ROLES=%q registered no knowledge of the search upkeep, which keeps it from activating", setting.value)
		}
		for path, status := range map[string]int{"/healthz": http.StatusOK, "/livez": http.StatusNoContent, "/metrics": http.StatusOK} {
			p.call(t, http.MethodGet, path, "", status)
		}
		testwait.Eventually(t, "/metrics of DISPATCH_ROLES="+setting.value+" to serve "+store.DBXidNextMetric, func() bool {
			return metricSample(t, scrapeMetrics(t, p), store.DBXidNextMetric) > 0
		})
		scrape := scrapeMetrics(t, p)
		for sample, want := range map[string]bool{
			"# TYPE " + store.DBTableBytesMetric + " ": setting.set&workerRole != 0,
			"\nenvoy_dispatch_horizon_lag_seconds ":    setting.set&(apiRole|workerRole) != 0,
		} {
			if got := strings.Contains(scrape, sample); got != want {
				t.Errorf("DISPATCH_ROLES=%q serves %q: %t, want %t", setting.value, strings.TrimSpace(sample), got, want)
			}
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
		if ran, want := p.loggedLine(recipientsCatchUpBootLine), setting.set.Has(roles.API); ran != want {
			t.Errorf("DISPATCH_ROLES=%q ran the recipients' catch-up pass before serving: %t, want %t", setting.value, ran, want)
		}
		id := roleProcessID(t, p)
		for _, name := range rolePoolNames(t, setting.set, tags[i], id) {
			allowed[sessionName(t, p, name)] = true
		}
		needed := []string{tags[i], tags[i] + "/dispatch-health", tags[i] + "/dispatch-registry", tags[i] + "/dispatch-event-wakes", store.ListenerApplicationPrefix + id}
		if setting.set&workerRole != 0 {
			needed = append(needed, tags[i]+"/dispatch-relay")
		}
		for _, name := range needed {
			required = append(required, sessionName(t, p, name))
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

	feeds := make(map[string]*liveFrames)
	var writer *dispatchProcess
	for i, setting := range settings {
		if setting.set&apiRole == 0 {
			continue
		}
		writer = processes[i]
		feed := writer.openLiveFrames(t)
		feed.subscribe(t, "events", map[string]any{"kind": "events"})
		feed.await(t, fmt.Sprintf("the start of the feed of DISPATCH_ROLES=%q", setting.value), func(frame liveFrame) bool { return frame.sub == "events" })
		feeds[setting.value] = feed
	}
	project := uniqueProjectKey(t, "RL")
	writer.createProject(t, project, "Roles")
	issue, _ := writer.createIssueIn(t, project, "On every feed", "one paragraph")
	for value, feed := range feeds {
		feed.await(t, fmt.Sprintf("the new issue on the feed of DISPATCH_ROLES=%q", value), func(frame liveFrame) bool {
			return frame.event.Type == "issue.created" && frame.event.IssueKey == issue
		})
	}
	if listeners := eventLogListeners(t, database); len(listeners) != 0 {
		t.Errorf("with a feed open on each process that serves one, these connections listen on %s, want none: %q", events.EventsChannel, listeners)
	}
	for _, feed := range feeds {
		_ = feed.conn.Close()
	}

	for i, p := range processes {
		fault := logLineStarting("dispatch: could not open the event horizon's pool")
		if settings[i].set == roomsRole {
			fault = logLineStarting("").at("ERROR")
		}
		stopRepairBoot(t, p)
		if faults := p.linesMatching(fault); len(faults) != 0 {
			t.Errorf("DISPATCH_ROLES=%q logged:\n%s", settings[i].value, rawLines(faults))
		}
		if roleRegistryHas(t, database, instances[i]) {
			t.Errorf("registry still holds %s after %s exited", instances[i], tags[i])
		}
		lines := eventLinesOf(p.Output.String())
		if len(lines) == 0 || lines[0].fields["event"] != "envoy.mark" || lines[0].fields["program"] != "dispatch" || lines[0].fields["line"] != float64(1) {
			t.Errorf("DISPATCH_ROLES=%q: %s's first event line is not its Log's first mark: %v", settings[i].value, tags[i], lines)
		}
	}
}

func rolesBootJobs(set roles.Set) []string {
	var want []string
	for id, job := range jobs {
		switch jobID(id) {
		case jobPprof, jobNATSStreamPresence, jobGitHubRatePublisher, jobSignIn, jobServiceTokens, jobGitHubRateReading,
			jobNATSAccess,
			jobGitHubSnippetEvictions, jobGitHubReadsCopy, jobWebhookRedelivery,
			jobCIReconcile, jobCIVerify, jobMergeStateReads, jobMergeWindowReconcile, jobMergeWindow, jobMergeBot,
			jobMergeGroupCancel, jobDeliveryIntakes, jobLegionIntake, jobCIIntake, jobPrivateProjects, jobSearchIndexBuild,
			jobEventStoreMigrations, jobPushSender, jobEmbedderKeepWarm, jobMeaningVectorPrewarm:
			continue
		}
		if set&job.roles != 0 {
			want = append(want, job.name)
		}
	}
	slices.Sort(want)
	return want
}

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
			continue
		case "GitHub bulk GraphQL", "GitHub targeted GraphQL", "listener: event relay":
			continue
		case "registry":
			name = "dispatch-registry"
		case "event horizon":
			name = "dispatch-horizon"
		case "event wakes":
			name = "dispatch-event-wakes"
		case "rooms":
			name = "dispatch-rooms"
		case "document checks":
			name = "dispatch-document-checks"
		case "room appends":
			name = "dispatch-room-appends"
		case "compaction":
			name = "dispatch-compaction"
		case "lease":
			if store.LeaseCallersFor(set) == 0 {
				continue
			}
			name = "dispatch-leases"
		case "outbox":
			name = "dispatch-outbox"
		case "delivery relay":
			name = "dispatch-relay"
		case "display tree fill":
			name = "dispatch-text-trees"
		case "background index builds":
			name = "dispatch-background-builds"
		case "HNSW freeze":
			names = append(names, hnswfreeze.ApplicationName)
			continue
		case "listener: hub":
			names = append(names, store.ListenerApplicationPrefix+id)
			continue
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

func eventLogListeners(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(testwait.Context(t), `
		select application_name || ': ' || query from pg_stat_activity
		where datname = current_database() and pid <> pg_backend_pid()
			and (query ~* ('listen ' || $1::text || '\M') or strpos(application_name, $2::text) > 0)
	`, events.EventsChannel, store.RelayListenerApplicationName)
	if err != nil {
		t.Fatalf("query the connections that listen on %s: %v", events.EventsChannel, err)
	}
	listeners, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the connections that listen on %s: %v", events.EventsChannel, err)
	}
	return listeners
}

//nolint:paralleltest // it runs before the package's parallel tests, so main's 60 s case cap measures its own processes and not its wait for the binary's Dispatch process slots.
func TestARolesSettingWithAnUnknownWordStopsTheBoot(t *testing.T) {
	dispatchSlots.reserve(t, 1)
	database := storetest.Open(t)
	p := startTaggedRole(t, database, "role-unknown", "web", dispatchOptions{})
	p.WaitExit(t, "an unknown role")
	if p.Cmd.ProcessState.ExitCode() <= 0 || !strings.Contains(roleLogFields(t, p, "dispatch: resolve boot config")["error"], `unknown role "web"`) {
		t.Fatalf("DISPATCH_ROLES=web exited %d, want a boot refusal naming web:\n%s", p.Cmd.ProcessState.ExitCode(), p.Output.String())
	}
}

//nolint:paralleltest // it runs before the package's parallel tests, so main's 60 s case cap measures its own processes and not its wait for the binary's Dispatch process slots.
func TestAProcessThatReservesACallerItsRolesDoNotDeclareRefusesToStart(t *testing.T) {
	dispatchSlots.reserve(t, 1)
	for _, set := range []roles.Set{workerRole, apiRole} {
		t.Run(set.String(), func(t *testing.T) {
			database := storetest.Open(t)
			server, natsURL := multiprocessNATS(t)
			const tag = "role-extra-caller"
			p := startTaggedRole(t, database, tag, set.String(), dispatchOptions{NATSURL: natsURL, Env: map[string]string{
				"DISPATCH_TEST_EXTRA_LEASE_CALLER": "extra", "DISPATCH_PPROF_PORT": "0",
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
		if p.loggedLine(logLine(message)) {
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

//nolint:paralleltest // it runs before the package's parallel tests, so main's 60 s case cap measures its own processes and not its wait for the binary's Dispatch process slots.
func TestEachRoleRunsTheParentStatusRepairAloneOnAFreshDatabase(t *testing.T) {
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
					if count := roleConnectionCounts(t, database)[sessionName(t, p, tag+"/dispatch-leases")]; count != 0 {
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
		if err := app.WriteRouteIndex(&body, version); err != nil {
			t.Fatal(err)
		}
		var index struct{ Routes, Items []roleRoute }
		if err := json.Unmarshal(body.Bytes(), &index); err != nil {
			t.Fatal(err)
		}
		routes = append(routes, slices.Concat(index.Routes, index.Items)...)
	}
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

//nolint:paralleltest // it runs before the package's parallel tests, so main's 60 s case cap measures its own processes and not its wait for the binary's Dispatch process slots.
func TestEachRoleServesOnlyItsRoutes(t *testing.T) {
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
			var wantedLogs []lineWant
			for _, route := range routes {
				path := probe.ReplaceAllString(route.Path, "00000000-0000-4000-8000-000000000001")
				if path == "/api/github/rest/" {
					path += "user"
				}
				answer := roleRouteRequest(t, p, route.Method, path, "{", session)
				if hasAPI {
					wantedLogs = append(wantedLogs, logLine(accesslog.Message, "method", route.Method, "route", route.Path, "path", accesslog.ClipShown(path)))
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
				wantedLogs = append(wantedLogs, logLine(accesslog.Message, "method", http.MethodPost, "route", "/auth/logout", "path", "/auth/logout"))
				session = roleRouteSession(t, p)
			} else if logout.status != http.StatusNotFound {
				t.Errorf("POST /auth/logout = %s, want 404", logout)
			}
			if hasAPI {
				testwait.Until(t, "access logs for the API route probes", func() ([]lineWant, bool) {
					lines := p.linesMatching(logLine(accesslog.Message))
					var missing []lineWant
					for _, want := range wantedLogs {
						if !slices.ContainsFunc(lines, want.holds) {
							missing = append(missing, want)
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

//nolint:paralleltest // it runs before the package's parallel tests, so main's 60 s case cap measures its own processes and not its wait for the binary's Dispatch process slots.
func TestAWorkerRunsAtThePoolSizesItsSettingsGive(t *testing.T) {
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
		requireWorkerPoolSizes(t, p, size-store.IndexBuildConnections)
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
		if count := roleConnectionCounts(t, database)[sessionName(t, p, tag+"/dispatch-leases")]; count != 0 {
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
			if fields := roleLogFields(t, p, "dispatch: resolve boot config"); !strings.Contains(fields["error"], test.want) {
				t.Errorf("pool refusal = %q, want %s", fields["error"], test.want)
			}
		})
	}
}

func requireWorkerPoolSizes(t *testing.T, p *dispatchProcess, shared int) {
	t.Helper()
	want := make(map[string]int)
	lanes := make(map[string]int)
	for _, row := range store.PoolTable() {
		if workerRole&row.Roles == 0 {
			continue
		}
		label, size := row.Field, row.DefaultFor(workerRole)
		switch row.Field {
		case "pool":
			label, size = "requests", shared
		case "rooms", "documentChecks", "roomAppends":
			continue
		case "hnswFreeze", "":
			continue
		case "textTrees":
			label = "text-trees"
		case "eventWakes":
			label = "event-wakes"
		case "githubGraphQLBulk":
			lanes["github-graphql-bulk"] = size
			continue
		case "githubGraphQLTargeted":
			lanes["github-graphql-targeted"] = size
			continue
		case "indexBuilds":
			lanes["index-builds"] = size
			continue
		}
		want[label] = size
	}

	const metric = "dispatch_db_pool_max_conns"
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

//nolint:paralleltest // it runs before the package's parallel tests, so main's 60 s case cap measures its own processes and not its wait for the binary's Dispatch process slots.
func TestAProcessAtEveryFloorDoesItsWork(t *testing.T) {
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
			from pg_stat_activity where datname = current_database() and right(application_name, 36) = $1`, id)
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
	expected := contracts.TopicForms(contracts.DispatchIssueTopicPrefix + project + "-1.issue.created")
	publication := make(chan *natsgo.Msg, len(expected))
	for _, subject := range expected {
		if _, err := nc.ChanSubscribe(subject, publication); err != nil {
			t.Fatalf("subscribe to %s: %v", subject, err)
		}
	}
	if err := nc.FlushWithContext(testnats.Context(t)); err != nil {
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
		insert into messages (issue_key, author, body, target)
		values ($1, '{"kind":"user","id":"alice"}', 'Owed at the pool floors', 'session:' || $2)
		returning id::text
	`, issue, resumeSession.SessionID).Scan(&messageID); err != nil {
		t.Fatalf("seed the message of an owed delivery: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		with attempt as (
			insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
			select id, 1, 'steer', $2, 'pending', now() - interval '5 minutes', now() - interval '5 minutes', author
			from messages where id = $1::uuid
			returning message_id
		)
		insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, claimed_at, created_at)
		select $3, message_id, 'session:' || $2, 1, $2, $4, 'steer', message_id::text || ':steer',
		       now() - interval '5 minutes', now() - interval '5 minutes'
		from attempt
	`, messageID, resumeSession.SessionID, model.IntentPostMessage, model.IntentReasonDirect); err != nil {
		t.Fatalf("seed an owed delivery: %v", err)
	}
	owed := commentDelivery("the delivery at the pool floors", messageID+":steer")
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

//nolint:paralleltest // it holds each poll of A and B to its client's 5 s timeout, a wall-clock bound that the package's parallel tests could break by slowing each connection A or B opens on the shared Postgres.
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
	if err := nc.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}

	targets := []string{
		a.url("/api/v1/agents/" + resumeSession.SessionID + "/answers"),
		a.url("/api/v1/issues/" + issue),
		b.url("/api/v1/agents/" + resumeSession.SessionID + "/answers"),
		b.url("/api/v1/issues/" + issue),
	}
	const period, beforeKill, afterKill = 250 * time.Millisecond, 10 * time.Second, 20 * time.Second
	stopPolls := make(chan struct{})
	endPolls := sync.OnceFunc(func() { close(stopPolls) })
	defer endPolls()
	polls := make(chan splitRolePoll, len(targets)*int((beforeKill+afterKill)/period+1))
	started := time.Now()
	go pollSplitRoles(t.Context(), stopPolls, period, targets, polls)
	testwait.Span(t, time.Until(started.Add(beforeKill)), "the length of the sampling before the kill")
	testwait.Eventually(t, "C to hold the outbox's hold at the kill", func() bool {
		return workerHoldIs(t, database, outboxPublisherHold, cHolder)
	})
	killed := c.signal(t, syscall.SIGKILL)
	pollsEnd := time.Now().Add(afterKill)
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
	testwait.Span(t, time.Until(pollsEnd), "the length of the sampling after the kill")
	endPolls()
	attempted, completed := make([]int, len(targets)), make([]int, len(targets))
	type pollTimes struct {
		count   int
		slowest time.Duration
	}
	before, after := make([]pollTimes, len(targets)), make([]pollTimes, len(targets))
	for poll := range polls {
		attempted[poll.target]++
		if poll.err != nil {
			t.Errorf("%s: %v", targets[poll.target], poll.err)
		} else {
			completed[poll.target]++
		}
		side := &after[poll.target]
		if poll.started.Before(killed) {
			side = &before[poll.target]
		}
		side.count++
		side.slowest = max(side.slowest, poll.took)
	}
	for i, target := range targets {
		t.Logf("%s: attempted %d, completed %d; %d polls before the kill, the slowest %v; %d after it, the slowest %v",
			target, attempted[i], completed[i], before[i].count, before[i].slowest.Round(time.Millisecond), after[i].count, after[i].slowest.Round(time.Millisecond))
		if least := int((beforeKill + afterKill) / period); attempted[i] < least || completed[i] != attempted[i] {
			t.Errorf("%s: want at least %d attempts, each completed", target, least)
		}
	}
	if duplicate, _, err := sub.Pending(); err != nil || duplicate != 0 {
		t.Fatalf("the post-kill subscriber has %d additional messages (error %v)", duplicate, err)
	}
}

// A direct post that an `api` process takes while no process holds the outbox is stored with its
// attempt pending and sent by nobody. The `worker` that then takes the outbox sends it, once and
// under the attempt's own key.
func TestADirectPostWaitsForTheWorkerThatHoldsTheOutbox(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	database := storetest.Open(t)
	_, natsURL := multiprocessNATS(t)
	listener := startFakeListener(t, resumeSession)
	options := dispatchOptions{NATSURL: natsURL, SigningKey: multiprocessSigningKey, Env: listener.processEnv()}
	serving := startTaggedRole(t, database, "direct-post-api", "api", options)
	serving.waitHealthy(t)

	var post struct {
		ID string `json:"id"`
	}
	answer := serving.call(t, http.MethodPost, "/api/v2/agents/"+resumeSession.SessionID+"/comments",
		`{"body":"Written while no worker runs.","delivery":"steer"}`, http.StatusCreated)
	if err := json.Unmarshal(answer, &post); err != nil || post.ID == "" {
		t.Fatalf("read the direct post's id: %v: %s", err, answer)
	}
	delivery := commentDelivery("the direct post",
		model.CommentMentionIdempotencyKey(post.ID, "session:"+resumeSession.SessionID, "steer", 1))
	states, sends := delivery.attempts(t, database), listener.sendsUnder(delivery.key)
	if !slices.Equal(states, []string{"1:pending"}) || len(sends) != 0 {
		t.Fatalf("with no worker, the direct post reads %v and the listener answered %+v; want attempt 1 pending and no send", states, sends)
	}

	worker := startTaggedRole(t, database, "direct-post-worker", "worker", options)
	worker.waitHealthy(t)
	holder := roleLogFields(t, worker, "dispatch outbox: took the publisher hold")["instance"]
	testwait.Eventually(t, "the worker's live outbox hold", func() bool {
		return workerHoldIs(t, database, outboxPublisherHold, holder)
	})
	requireDeliveredOnce(t, &dispatchPair{database: database, a: serving, b: worker}, listener, relayWait, delivery)
}

type splitRolePoll struct {
	target  int
	err     error
	started time.Time
	took    time.Duration
}

func pollSplitRoles(ctx context.Context, stop <-chan struct{}, period time.Duration, targets []string, results chan<- splitRolePoll) {
	defer close(results)
	client := &http.Client{Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var inFlight sync.WaitGroup
	defer inFlight.Wait()
	tick := time.NewTicker(period)
	defer tick.Stop()
	for {
		for i, target := range targets {
			inFlight.Go(func() {
				started := time.Now()
				err := splitRoleRead(ctx, client, target)
				select {
				case results <- splitRolePoll{i, err, started, time.Since(started)}:
				case <-ctx.Done():
				}
			})
		}
		select {
		case <-stop:
			return
		case <-tick.C:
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

//nolint:paralleltest // the take-over of the fill is held to keywordFillTakeOverWithin.
func TestASearchAtAPastTimeIsRefusedUntilAnotherWorkersFillCatchesUp(t *testing.T) {
	dispatchSlots.reserve(t, 3)
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	options := keywordFillFailoverOptions()
	options.Env["DISPATCH_TEXT_FILL_PAUSE_BACKENDS"] = "100"
	a := startTaggedRole(t, database, "past-a", "api,rooms", options)
	c := startTaggedRole(t, database, "past-c", "worker", options)
	a.waitHealthy(t)
	first := keywordFillHolder(t, c)
	textversionstest.AwaitRowsUntil(t, database, writeKeywordFillComments(t, database, 4), nil)
	d := startTaggedRole(t, database, "past-d", "worker", options)
	d.waitForLoggedLine(t, 30*time.Second, keywordFillStandbyLine)

	step := keywordFillStepper(t, database, "past-c")
	var comment model.Comment
	if err := json.Unmarshal(a.call(t, http.MethodPost, "/api/v1/issues/"+textversionstest.Issue+"/comments",
		`{"body":"The signing keys of region 9 rotate on Monday."}`, http.StatusCreated), &comment); err != nil {
		t.Fatalf("read the outstanding comment: %v", err)
	}
	outstanding := migrateRead[int64](t, database, `select id from events where type = 'comment.created' and payload->>'id' = $1`, comment.ID)
	written := migrateRead[time.Time](t, database, `select created_at from events where id = $1`, outstanding)
	var cursor int64
	var reached, cut time.Time
	if err := database.Pool.QueryRow(t.Context(), `
		select event_id, reach, clock_timestamp() from search_text_versions_fill where id = 1`).Scan(&cursor, &reached, &cut); err != nil {
		t.Fatalf("read how far C's fill has written: %v", err)
	}
	if cursor >= outstanding {
		t.Fatalf("C's fill is at event %d, so event %d is not outstanding", cursor, outstanding)
	}
	search := func(asOf time.Time) httpAnswer {
		query := url.Values{"q": {"region"}, "keywords_only": {"true"}}
		if !asOf.IsZero() {
			query.Set("as_of", asOf.UTC().Format(time.RFC3339Nano))
		}
		return a.send(t, http.MethodGet, "/api/v1/search?"+query.Encode(), "", asUser(dispatchTestLogin))
	}
	var answer httpAnswer
	refused := func() bool {
		if answer := search(time.Time{}); answer.status != http.StatusOK {
			t.Fatalf("a search with no as_of answered %s, want 200", answer)
		}
		if answer := search(reached); answer.status != http.StatusOK {
			t.Fatalf("a search at %v, which C's fill had reached, answered %s, want 200", reached, answer)
		}
		answer = search(cut)
		if answer.status == http.StatusOK {
			return false
		}
		if answer.status != http.StatusConflict || answer.code() != contracts.DispatchAsOfSearchNotFilled {
			t.Fatalf("a search at %v answered %s, want 200 or 409 %s", cut, answer, contracts.DispatchAsOfSearchNotFilled)
		}
		return true
	}

	requireRefused := func(when string) {
		t.Helper()
		if !refused() {
			t.Fatalf("a search at %v answered 200 %s the kill, with event %d outstanding", cut, when, outstanding)
		}
		through, err := time.Parse(time.RFC3339Nano, answer.header.Get(contracts.DispatchAsOfFilledThroughHeader))
		if err != nil || through.Before(reached) || !through.Before(written) {
			t.Fatalf("the refusal %s the kill names %v (%v) as the time that the fill has reached, want a time from %v, which its cursor row stores, to before %v, when event %d was written",
				when, through, err, reached, written, outstanding)
		}
	}
	requireRefused("before")
	if !workerHoldIs(t, database, textversions.HoldName, first) {
		t.Fatal("C does not hold the keyword fill's hold at the kill")
	}
	killed := c.signal(t, syscall.SIGKILL)
	c.WaitExit(t, "SIGKILL")
	if cursor = textversionstest.Cursor(t, database); cursor >= outstanding {
		t.Fatalf("C's fill reached event %d by its exit, so event %d was not outstanding at the kill", cursor, outstanding)
	}
	requireRefused("after")
	step.release(t)
	testwait.WithinPolling(t, time.Until(killed.Add(keywordFillTakeOverWithin)), 100*time.Millisecond,
		"the refused search to answer once another worker's fill has caught up", func() bool { return !refused() })
	answered := time.Now()
	var found displaymodel.SearchResponse
	if err := json.Unmarshal(answer.body, &found); err != nil {
		t.Fatalf("read the search's first 200: %v\n%s", err, answer)
	}
	if !slices.ContainsFunc(found.Results, func(hit displaymodel.SearchResult) bool { return hit.Kind == "comment" && hit.ID == comment.ID }) {
		t.Fatalf("the refused search's first 200 does not find comment %s, which was outstanding: %s", comment.ID, answer)
	}
	second := keywordFillHolderAfter(t, d, killed)
	if took := d.loggedLineAt(t, keywordFillTookLine); took.After(answered) {
		t.Fatalf("the refused search answered 200 at %v, before D took the fill at %v", answered, took)
	}
	if cursor = textversionstest.Cursor(t, database); cursor < outstanding {
		t.Fatalf("the refused search answered 200 with the fill at event %d, before event %d", cursor, outstanding)
	}
	next := writeKeywordFillComments(t, database, 1)[0]
	reading := testwait.ReadingContext(t)
	testwait.Until(t, fmt.Sprintf("the fill to write event %d and to store a reach of %v or later", next, cut), func() (string, bool) {
		var at int64
		var reach *time.Time
		if err := database.Pool.QueryRow(reading, `select event_id, reach from search_text_versions_fill where id = 1`).Scan(&at, &reach); err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("event %d, reach %v", at, reach), at >= next && reach != nil && !reach.Before(cut)
	})
	if refused() {
		t.Fatalf("a search at %v was refused again after it had answered 200", cut)
	}
	if !workerHoldIs(t, database, textversions.HoldName, second) {
		t.Fatal("D does not hold the keyword fill's hold after it caught up")
	}
	t.Logf("the refused search answered 200 %v after the kill", answered.Sub(killed).Round(time.Millisecond))
}

type workerTakeover struct {
	name      string
	doneSQL   string
	fill      string
	wake      string
	durable   string
	pull      string
	unitTest  string
	otherTest string
	fenced    bool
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
	takeoverPushHold      = "push-sender"
	ciRecordWatchHold     = "dispatch-ci-record-watch"
)

const bootRepairTakeoverTest = "TestEachBootRepairResumesOnTheOtherProcessAfterItsHolderIsKilled"

const (
	pullTakeoverTest   = "TestAWorkerTakesOverThePullRequestIntakeWithoutGitHub"
	pullTakeoverNumber = 91
)

var pullTakeoverDone = fmt.Sprintf(`select exists (select from pull_request_heads
	where repo = 'acme/deploy' and number = %d and pull_request_id = %d and state = 'merged')`,
	pullTakeoverNumber, pullTakeoverNumber)

var workerTakeovers = []workerTakeover{
	{name: textversions.HoldName, otherTest: "TestAWorkerTakesEachFillOfAKilledWorker/keyword"},
	{name: search.BM25CountsFillLease, otherTest: "TestAWorkerTakesEachFillOfAKilledWorker/BM25 counts"},
	{name: embedqueue.HoldName, otherTest: "TestATakeoverWhileABatchIsOutstandingStoresEachResultOnce"},
	{name: upkeep.HoldName, otherTest: "TestAStoppedWorkerResumesWithoutLossOrDouble"},
	{name: outboxPublisherHold, doneSQL: `select exists (select from events where issue_key = 'TAKE-1' and payload->>'title' = '` + takeoverOutboxTitle + `' and published_at is not null)`},
	{name: search.SearchWordCountsFillLease, fill: "search_word_projects",
		doneSQL: `select exists (select from search_word_projects where project_key = 'TAKE' and not listed)
			and exists (select from search_word_counts c where c.project_key = 'TAKE' and c.word = 'test' and c.items = (
				select count(*) from search_items s where s.project_key = 'TAKE' and s.search @@ 'test'::tsquery))`},
	{name: "key-fill", fill: "key_fills", doneSQL: `select count(*) > 0 and bool_and(done_at is not null) from key_fills`},
	{name: "meaning-vectors-fill", fill: "meaning_vectors_fill", doneSQL: `select done from meaning_vectors_fill`},
	{name: "anchor-artifact-spelling-fill", fill: "anchor_artifact_spelling_fill", doneSQL: `select done from anchor_artifact_spelling_fill`},
	{name: "settlement-resumption", doneSQL: `select not exists (select from doc_settlements_pending where artifact_id = ` + takeoverSettlementDoc + `)`},
	{name: "search-term-stats", doneSQL: `select exists (select from search_term_stats where project_key = 'TAKE' and lexeme = 'zqxpl')`},
	{name: docs.ReferenceExcerptLease, wake: docs.ExcerptsOwedChannel,
		doneSQL: `select exists (select from refs where from_kind = 'artifact' and from_id = ` + takeoverExcerptDoc + `::text and to_kind = 'issue' and to_id = 'TAKE-1' and excerpt_version is not null)`},
	{name: "document-compaction", doneSQL: `select count(*) = 1 from doc_updates where artifact_id = ` + takeoverCompactionDoc},
	{name: "text-tree-fill", fill: "text_tree_rebuild", doneSQL: fmt.Sprintf(`select done from text_tree_rebuild where version = %d`, pmdoc.DisplayTreeVersion)},
	{name: hnswfreeze.Lease},
	{name: embedqueue.ReportLease},
	{name: "edit-notices", wake: docs.EditNoticesChannel,
		doneSQL: `select not exists (select from document_edit_notices where artifact_id = ` + takeoverNoticeDoc + `) and exists (select from events where issue_key = 'TAKE-4' and type = 'artifact.human_edited' and payload->>'artifact_id' = (` + takeoverNoticeDoc + `)::text)`},
	{name: docs.BlockIndexLease, doneSQL: `select exists (select from document_block_versions where artifact_id = ` + takeoverBlockDoc + ` and version is not null and store_owed_at is null)`},
	{name: docs.MovedPostsLease},
	{name: docs.RefsFormsLease, doneSQL: `select not exists (select from refs_forms_owed where kind = 'artifact' and id = ` + takeoverFormsDoc + `)`},
	{name: "issue-ask-repair", doneSQL: `select exists (select from asks where issue_key = 'TAKE-3' and state = 'resolved')`},
	{name: "webhook-redelivery"},
	{name: cireconcile.Lease, fenced: true},
	{name: cireconcile.VerifyLease},
	{name: mergeStateHold, otherTest: "TestMergeStateHoldHasOneHolder"},
	{name: "merge-window-reconcile", unitTest: "TestARunOfAHolderThatLostItsLeaseKeepsItsSuccessorsQueue"},
	{name: "merge-window-github-readiness-repair", unitTest: "TestAReadinessRepairASiblingHoldsRunsOnceTheLeaseIsFree"},
	{name: "merge-window-github-readiness-sweep", unitTest: "TestAReadinessSweepASiblingHoldsRunsOnceTheLeaseIsFree"},
	{name: "merge-window", unitTest: "TestALostPublicationLeaseCannotOverwriteItsSuccessor"},
	{name: "architecture-import", doneSQL: `select exists (select from architecture_sources where project_key = 'TAKE' and last_commit = '` + takeoverArchitecture + `')`},
	{name: "delivery-reconcile", fenced: true, doneSQL: `select exists (select from delivery_settings where last_reconcile_at is not null and last_error is null)`},
	{name: "delivery-pull-replay", otherTest: pullTakeoverTest},
	{name: "delivery-consumer-" + consumernames.DispatchDeliveryDurable},
	{name: "delivery-intake-" + consumernames.DispatchDeliveryDurable, fenced: true, durable: consumernames.DispatchDeliveryDurable,
		doneSQL: `select exists (select from pull_request_heads where repo = 'acme/deploy' and number = 9 and state = 'merged')`},
	{name: "delivery-consumer-" + bus.DispatchPullRequestDurable, otherTest: pullTakeoverTest},
	{name: "delivery-intake-" + bus.DispatchPullRequestDurable, otherTest: pullTakeoverTest, doneSQL: pullTakeoverDone},
	{name: ciRecordWatchHold, otherTest: "TestAWorkerWithNoAppKeyTakesTheCIRecordWatchOfAKilledOne"},
	{name: "delivery-intake-" + envoybustest.DispatchCICopiesPosition, pull: envoybustest.DispatchCICopiesPosition,
		doneSQL: `select exists (select from ci_event_positions where durable = '` + envoybustest.DispatchCICopiesPosition + `' and last_applied_seq > 0)`},
	{name: "delivery-intake-" + cievidence.ReceiptsDurable, otherTest: "TestAChangeOfHolderBindsTheReceiptsDurableAndNeverDeletesIt"},
	{name: "delivery-intake-" + cievidence.NotificationsDurable, otherTest: "TestAChangeOfHolderBindsTheNotificationsDurableAndNeverDeletesIt"},
	{name: takeoverPushHold, doneSQL: duePushSent},
	{name: "delivery-consumer-" + envoybustest.DispatchLegionStateDurable},
	{name: "delivery-intake-" + envoybustest.DispatchLegionStateDurable, fenced: true, durable: envoybustest.DispatchLegionStateDurable,
		doneSQL: `select exists (select from legion_observations where project = 'TAKE' and issue_key = 'TAKE-1' and field = 'phase' and value = '"implementing"')`},
	{name: "check-states:", doneSQL: `select not exists (select from check_states_owed where issue_key in ('TAKE-2', 'TAKE-5'))`},
	{name: "suggestion-outcomes", doneSQL: `select not exists (select from request_keys where idempotency_key = 'takeover-expired') and not exists (select from dpop_proofs where jti = 'takeover-expired')`},
	{name: conversations.DeliveryResumeLease, doneSQL: `select exists (select from comment_deliveries d join comments c on c.id = d.comment_id where c.body = 'Owed at takeover' and d.state = 'failed')`},
	{name: "server-processes", doneSQL: `select not exists (select from server_processes where commit = 'takeover-stale')`},
	{name: "search-items-worker", otherTest: "TestTheSearchQueueDrainsWithinItsBoundAfterTheProcessHoldingItsBatchStops"},
	{name: "search-index-compaction", otherTest: "TestAStepFrozenBeforeItsCommitLosesItsSessionAndTheLease"},
	{name: "parent-status-repair-once-ready", otherTest: bootRepairTakeoverTest},
	{name: "retire-plain-refresh-tokens", otherTest: bootRepairTakeoverTest},
	{name: "fill-review-content-hashes", otherTest: bootRepairTakeoverTest},
	{name: "fill-task-run-starts", otherTest: bootRepairTakeoverTest},
}

func (row workerTakeover) passRan() lineWant {
	return logLine(leaseRan).where("lease beginning "+strconv.Quote(row.name), func(line dispatchlog.Line) bool {
		lease, _ := line.Field("lease")
		return strings.HasPrefix(lease, row.name)
	})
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

//nolint:paralleltest // the case cap measures the takeover, without a wait for Dispatch process slots.
func TestAWorkerTakesOverThePullRequestIntakeWithoutGitHub(t *testing.T) {
	dispatchSlots.reserve(t, 2)
	database := storetest.Open(t)
	natsServer, natsURL := multiprocessNATS(t)
	makeCIStateBucket(t, natsURL)
	nc := testnats.Connect(t, natsURL)
	t.Cleanup(nc.Close)
	js, err := nc.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	pair := &dispatchPair{database: database, natsServer: natsServer}
	rig := workerTakeoverRig{t: t, database: database, js: js}
	const durable = bus.DispatchPullRequestDurable
	const holdName = "delivery-intake-" + durable

	options := dispatchOptions{NATSURL: natsURL, SigningKey: multiprocessSigningKey,
		Env: map[string]string{"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": "2s"}}
	c := startTaggedRole(t, database, takeoverWorkerC, "worker", options)
	c.waitHealthy(t)
	reading := testwait.ReadingContext(t)
	before := testwait.Until(t, "C to bind the pull request durable", func() (durableBinding, bool) {
		binding := readDurableBinding(reading, pair, js, durable)
		return binding, binding.bound() && len(deliveryOutcomeFor(c, durable).bound) > 0
	})
	testwait.Until(t, "C to run the separate pull replay duty", func() (bool, bool) {
		ran := rig.sqlBool(`select exists (select from duty_passes where lease = 'delivery-pull-replay')`)
		return ran, ran
	})

	frozenAt := rig.freeze(c)
	publishMergedPullRequests(t, js, "pull-takeover", pullTakeoverNumber, 1, 0)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into delivery_owed_envelopes (delivery_guid, subject, payload, kind, action, next_attempt_at)
		values ('pull-replay-takeover', 'notifications.github.acme.deploy.pr.76543',
			json_build_object('kind', 'pr', 'action', 'opened', 'number', '76543', 'repo', 'acme/deploy',
				'head_repo', 'acme/deploy', 'head_sha', repeat('a', 40), 'head_ref', 'work',
				'base_ref', 'main', 'pull_request_id', '76543', 'pull_repository_id', '7100')::text,
			'pr', 'opened', now() + interval '1 hour')`); err != nil {
		t.Fatalf("keep a pull request envelope while C is frozen: %v", err)
	}
	testwait.Until(t, "C's durable to count the pending pull event", func() (*natsgo.ConsumerInfo, bool) {
		info := rig.consumer(durable)
		return info, info.NumPending+uint64(info.NumAckPending) > 0
	})
	if rig.sqlBool(pullTakeoverDone) {
		t.Fatal("C stored the pull request of the event that it has to leave pending")
	}
	rig.renewInPlaceOfC(frozenAt, map[string]string{holdName: before.hold.holder})
	c.signal(t, syscall.SIGKILL)
	c.WaitExit(t, "SIGKILL")

	d := startTaggedRole(t, database, takeoverWorkerD, "worker", options)
	d.waitHealthy(t)
	testwait.Until(t, "D to bind under a new fenced hold", func() (durableBinding, bool) {
		binding := readDurableBinding(reading, pair, js, durable)
		return binding, binding.bound() && binding.hold.holder != before.hold.holder &&
			len(deliveryOutcomeFor(d, durable).bound) > 0 &&
			rig.sqlBool(`select coalesce((select generation >= 2 from duty_lease_generations where name = $1), false)`, holdName)
	})
	testwait.Until(t, "D to acknowledge C's pending pull event", func() (*natsgo.ConsumerInfo, bool) {
		info := rig.consumer(durable)
		return info, info.NumPending == 0 && info.NumAckPending == 0
	})
	if !rig.sqlBool(pullTakeoverDone) {
		t.Fatal("D acknowledged C's pending pull event without storing the pull request")
	}
	testwait.Until(t, "D to replay the saved pull head while leaving the reader's envelope", func() (bool, bool) {
		stored := rig.sqlBool(`select exists (select from pull_request_heads where repo = 'acme/deploy' and number = 76543 and pull_request_id = 76543)
			and exists (select from delivery_owed_envelopes where delivery_guid = 'pull-replay-takeover' and attempts = 0 and next_attempt_at > now())
			and not exists (select from duty_passes where lease = 'delivery-reconcile')`)
		return stored, stored
	})
}

//nolint:paralleltest // the take-over of the hold is held to frozenHolderTakeOverWithin.
func TestAWorkerWithNoAppKeyTakesTheCIRecordWatchOfAKilledOne(t *testing.T) {
	dispatchSlots.reserve(t, 2)
	database := storetest.Open(t)
	_, natsURL := multiprocessNATS(t)
	records := makeCIStateBucket(t, natsURL)
	textversionstest.SeedIssue(t, database)
	migrateSQL(t, database, `insert into pull_request_heads (repo, number, head_sha, state, issue_key) values ($1, 7, $2, 'open', $3)`,
		ciReconcileRepository, ciReconcileHeadSHA, textversionstest.Issue)
	rig := workerTakeoverRig{t: t, database: database}
	settler := rig.begin()
	rig.exec(settler, `select pg_advisory_xact_lock($1, hashtext($2))`,
		advisorystore.LeaseNamespace, apidelivery.CheckStatesLeasePrefixForTest+textversionstest.Issue)

	took := logLine("dispatch delivery: took the CI record watch's hold")
	options := dispatchOptions{NATSURL: natsURL, SigningKey: multiprocessSigningKey}
	c := startTaggedRole(t, database, "record-watch-c", "worker", options)
	c.awaitLoggedLine(t, took)
	first := rig.holder(ciRecordWatchHold)
	d := startTaggedRole(t, database, "record-watch-d", "worker", options)
	d.awaitLoggedLine(t, logLine("dispatch delivery: the CI record watch's hold is held by another process; standing by"))
	if !workerHoldIs(t, database, ciRecordWatchHold, first) {
		t.Fatal("C does not hold the CI record watch's hold at the kill")
	}
	killed := c.signal(t, syscall.SIGKILL)
	c.WaitExit(t, "SIGKILL")
	d.waitForLoggedLine(t, time.Until(killed.Add(frozenHolderTakeOverWithin)), took)
	second := rig.holder(ciRecordWatchHold)
	if second == "" || second == first {
		t.Fatalf("D logged that it took the CI record watch's hold, whose live holder is %q; C's was %q", second, first)
	}
	d.awaitLoggedLine(t, logLine("dispatch delivery: the CI record watch attached and marked every issue with an open head"))

	const recorded = `select ci_record_expires_at is not null from pull_request_heads where repo = $1 and number = 7`
	if migrateRead[bool](t, database, recorded, ciReconcileRepository) {
		t.Fatal("the head already carries the expiry of a CI record, before one is written")
	}
	if _, err := records.Record(testnats.Context(t), contracts.CIObservation{
		Owner: ciReconcileOwner, Repo: ciReconcileName, Number: "7", SHA: ciReconcileHeadSHA, CheckName: "unit", CheckRunID: 901,
		URL: "https://github.com/Acme/Widgets/runs/901", Status: "completed", Conclusion: "success",
		ObservedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "D to mark the issue owed in the write that keeps the expiry of the CI record", func() bool {
		return rig.sqlBool(`select exists (select from pull_request_heads h join check_states_owed o on o.xmin = h.xmin
			where h.repo = $1 and h.number = 7 and h.ci_record_expires_at is not null and o.issue_key = $2)`,
			ciReconcileRepository, textversionstest.Issue)
	})
	if !workerHoldIs(t, database, ciRecordWatchHold, second) {
		t.Fatal("D does not hold the CI record watch's hold after its mark")
	}
}

const resumingSettleDelay = 500 * time.Millisecond

const shortestWorkerHold = 6 * time.Second

const unpacedWALBytesPerSecond = int64(1) << 40

// TestASurvivingWorkerTakesEveryLeaseAndHoldOfAKilledOne freezes C before the work that it has to leave
// undone is committed, and kills it once that work is in place. A frozen process renews no hold, so the
// test renews C's in its place just before the kill. D then meets what a worker killed at its work
// leaves, however long the steps between the two signals take.
//
//nolint:paralleltest // it runs before the package's parallel tests, so main's 60 s case cap measures its own processes and not its wait for the binary's Dispatch process slots.
func TestASurvivingWorkerTakesEveryLeaseAndHoldOfAKilledOne(t *testing.T) {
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
	push := webpushtest.New(t)
	rig := workerTakeoverRig{
		t: t, database: database, js: js, ci: ciStateBucket(t, natsURL),
		bindingRig: &dispatchPair{database: database, natsServer: natsServer},
		bindings:   make(map[string]durableBinding),
		pulls:      make(map[string]durableHold),
		pushDevice: push.Subscribe(t),
	}
	listener := startFakeListener(t, resumeSession)
	architecture := startArchitectureGitHub(t, takeoverArchitecture, map[string]map[string]string{
		takeoverArchitecture: {"queue.md": "---\ntitle: Queue\n---\nThe queue.\n"},
	})
	github, webhook := takeoverGitHub(t, architecture.server.URL)
	options := dispatchOptions{NATSURL: natsURL, SigningKey: multiprocessSigningKey, SettleDelay: time.Hour}
	a := startTaggedRole(t, database, "takeover-a", "api,rooms", options)
	a.waitHealthy(t)
	roleProcessID(t, a)
	rig.seed(a)
	a.Terminate(t)
	a.WaitExit(t, "seeding the worker takeover fixtures")
	gate := rig.holdFillCursors()

	options.Env = github
	maps.Copy(options.Env, listener.processEnv())
	maps.Copy(options.Env, pushSenderEnv(t, push))
	for _, name := range []string{
		"DISPATCH_TEST_LEASE_INTERVAL", "DISPATCH_TEST_CI_RECONCILE_INTERVAL",
		"DISPATCH_TEST_REDELIVERY_INTERVAL", "DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL",
		"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL", "DISPATCH_TEST_PROCESS_HEARTBEAT", "DISPATCH_TEST_HNSW_FREEZE_INTERVAL",
	} {
		options.Env[name] = "2s"
	}
	options.Env["DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE"] = clock.DeadlineAt(testwait.GiveUpAt(t)).String()
	options.Env["DISPATCH_MEANING_FILL_DUTY"] = "1"
	options.Env["DISPATCH_TEXT_FILL_PAUSE_BACKENDS"] = "100"
	options.SettleDelay = resumingSettleDelay
	options.OwnProcessGroup = true
	c := startTaggedRole(t, database, takeoverWorkerC, "worker", options)
	c.waitHealthy(t)
	roleProcessID(t, c)
	rig.outboxC = roleLogFields(t, c, "dispatch outbox: took the publisher hold")["instance"]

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
				rig.waitForFillLock(row, c, takeoverWorkerC)
			case row.durable != "":
				reading := testwait.ReadingContext(t)
				rig.bindings[row.durable] = testwait.Until(t, "C to bind "+row.durable, func() (durableBinding, bool) {
					bind := readDurableBinding(reading, rig.bindingRig, js, row.durable)
					failOnAnswer(t, bind.err)
					return bind, bind.bound() && len(deliveryOutcomeFor(c, row.durable).bound) > 0
				})
			case row.name == outboxPublisherHold:
				testwait.Eventually(t, "C's live outbox hold", func() bool {
					return workerHoldIs(t, database, row.name, rig.outboxC)
				})
			case row.wake != "":
				rig.wakeAfterPass(c, row)
			case row.name == takeoverPushHold:
				testwait.Eventually(t, "C's live push sender hold", func() bool { return rig.holder(takeoverPushHold) != "" })
			default:
				testwait.Eventually(t, "C to log a completed pass", func() bool {
					return c.loggedLine(row.passRan())
				})
				switch row.name {
				case cireconcile.Lease:
					awaitCIReconcileHeadRecord(t, rig.ci, cirecord.Key(ciReconcileOwner, ciReconcileName, "7", ciReconcileHeadSHA))
				case cireconcile.VerifyLease:
					testwait.Eventually(t, "C to answer the first verify request", func() bool { return rig.verified(firstRevision) })
				}
			}
		})
	}
	if t.Failed() {
		t.FailNow()
	}
	if rig.pushC = rig.holder(takeoverPushHold); rig.pushC == "" {
		t.Fatal("C, the one worker, holds no live push sender hold")
	}
	testwait.Eventually(t, "C's Legion intake to have read the starting state", func() bool {
		return rig.sqlBool(`select exists (select from legion_reads where project = 'TAKE' and ok)`)
	})

	seed := rig.stageOwedWork()
	frozenAt := rig.freeze(c)
	rig.cancelStagedWaiters(testwait.Context(t), seed, c, takeoverWorkerC)
	if err := seed.Commit(testwait.Context(t)); err != nil {
		t.Fatalf("commit the work C leaves behind: %v", err)
	}
	ciKey := cirecord.Key(ciReconcileOwner, ciReconcileName, "7", ciReconcileHeadSHA)
	if err := rig.ci.Purge(ciKey); err != nil {
		t.Fatalf("purge C's CI reconcile record before SIGKILL: %v", err)
	}
	fail := webhook.Record(githubtest.Attempt{GUID: "takeover-redelivery", Event: "push", Payload: []byte(`{}`)},
		"", 7, http.StatusServiceUnavailable, time.Now().Add(-time.Minute))
	revision := rig.requestVerify()
	rig.publishIntakes()
	held := make(map[string]string)
	for _, row := range workerTakeovers {
		switch {
		case row.fill != "":
			if !rig.fillHeld(row, c, takeoverWorkerC) || !rig.fillPending(row) {
				t.Fatalf("%s: C no longer holds the lock over an unfinished fill", row.name)
			}
		case row.durable != "":
			info := testwait.Until(t, row.name+"'s durable to count a pending message", func() (*natsgo.ConsumerInfo, bool) {
				info := rig.consumer(row.durable)
				return info, info.NumPending+uint64(info.NumAckPending) > 0
			})
			before := rig.bindings[row.durable]
			if info.Config.DeliverSubject != before.subject {
				t.Fatalf("%s: the durable with a pending message is no longer bound to C's subject: %+v", row.name, info)
			}
			held[row.name] = before.hold.holder
		case row.pull != "":
			testwait.Until(t, row.name+"'s durable to count an undelivered message", func() (*natsgo.ConsumerInfo, bool) {
				info := rig.ciCopyConsumer()
				return info, info.NumPending > 0
			})
			held[row.name] = rig.pulls[row.pull].holder
		case row.name == outboxPublisherHold:
			held[row.name] = rig.outboxC
		case row.name == takeoverPushHold:
			if !rig.sqlBool(duePushOwed) || len(push.Requests()) != 0 {
				t.Fatalf("%s: no due delivery is left unsent, or a push was sent before SIGKILL", row.name)
			}
			held[row.name] = rig.pushC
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
	rig.renewInPlaceOfC(frozenAt, held)

	d := startTaggedRole(t, database, takeoverWorkerD, "worker", options)
	killed := c.signal(t, syscall.SIGKILL)
	c.WaitExit(t, "SIGKILL")
	rig.requireHoldsAfterKill(d, killed)
	d.waitHealthy(t)
	roleProcessID(t, d)
	dInstance := roleRegistryInstance(t, database, d)
	rig.appendClose()
	for _, row := range workerTakeovers {
		if row.fill != "" {
			rig.waitForFillLock(row, d, takeoverWorkerD)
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
			case row.name == takeoverPushHold:
				testwait.Eventually(t, "D to send the due push delivery", func() bool { return rig.sqlBool(row.doneSQL) })
				requireOneDuePush(t, push, rig.pushDevice)
				if holder := rig.holder(takeoverPushHold); holder == "" || holder == rig.pushC {
					t.Fatalf("the live push sender hold after the send is %q, want D's and not C's %q", holder, rig.pushC)
				}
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
					info := rig.ciCopyConsumer()
					if row.durable != "" {
						info = rig.consumer(row.durable)
					}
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
					for _, line := range d.linesMatching(row.passRan()) {
						if !lineTime(t, line).Before(killed.Truncate(time.Millisecond)) {
							completed++
						}
					}
					return completed >= want
				})
			}
			if row.fenced {
				testwait.Eventually(t, "D to move the generation past C's", func() bool {
					return rig.sqlBool(`select coalesce((select generation >= 2 from duty_lease_generations where name = $1), false)`, row.name)
				})
			}
		})
	}
}

func requireMergeWindowOff(t *testing.T, p *dispatchProcess) {
	t.Helper()
	started := p.startedJobs(t)
	if name := jobs[jobMergeWindow].name; slices.Contains(started, name) {
		t.Fatalf("%s started without a merge window list", name)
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
	pushDevice     webpushtest.Subscription
	pushC          string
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

func (r *workerTakeoverRig) holder(hold string) string {
	r.t.Helper()
	var holder string
	if err := r.database.Pool.QueryRow(testwait.Context(r.t), `
		select coalesce((select holder::text from duty_holds where name = $1 and expires_at > now()), '')
	`, hold).Scan(&holder); err != nil {
		r.t.Fatalf("read the holder of %s: %v", hold, err)
	}
	return holder
}

func (r *workerTakeoverRig) fillPending(row workerTakeover) bool {
	switch row.fill {
	case "search_word_projects":
		return r.sqlBool(`select listed from search_word_projects where project_key = 'TAKE'`)
	case "text_tree_rebuild":
		return r.sqlBool(`select not done from text_tree_rebuild where version = $1`, pmdoc.DisplayTreeVersion)
	case "key_fills":
		return !r.sqlBool(row.doneSQL)
	}
	return r.sqlBool("select not done from " + row.fill)
}

func (r *workerTakeoverRig) fillHeld(row workerTakeover, p *dispatchProcess, tag string) bool {
	return r.sqlBool(`select exists (
		select from pg_locks l join pg_stat_activity a using (pid)
		where a.application_name = $1 and a.datname = current_database()
		  and l.locktype = 'advisory' and l.granted and l.objsubid = 2
		  and l.classid = $3::int::oid and l.objid = hashtext($2)::oid
	)`, sessionName(r.t, p, tag+"/dispatch-leases"), row.name, advisorystore.LeaseNamespace)
}

func (r *workerTakeoverRig) waitForFillLock(row workerTakeover, p *dispatchProcess, tag string) {
	r.t.Helper()
	testwait.Eventually(r.t, tag+" to hold "+row.name+" with its fill still owed", func() bool {
		if !r.fillPending(row) {
			r.t.Fatalf("%s finished before %s was observed holding its lock", row.name, tag)
		}
		return r.fillHeld(row, p, tag)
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

func (r *workerTakeoverRig) ciCopyConsumer() *natsgo.ConsumerInfo {
	r.t.Helper()
	info, err := r.js.ConsumerInfo(cievidence.CopiesStream, envoybustest.DispatchCIDurable)
	if err != nil {
		r.t.Fatalf("read consumer %s of %s: %v", envoybustest.DispatchCIDurable, cievidence.CopiesStream, err)
	}
	return info
}

func (r *workerTakeoverRig) consumer(name string) *natsgo.ConsumerInfo {
	r.t.Helper()
	info, err := r.js.ConsumerInfo(testnatsstream.NotificationsStream, name)
	if err != nil {
		r.t.Fatalf("read consumer %s: %v", name, err)
	}
	return info
}

func requireWorkerOutboxTakeover(t *testing.T, database *store.Store, d *dispatchProcess, previous string, killed time.Time) {
	t.Helper()
	const message = "dispatch outbox: took the publisher hold"
	deadline := killed.Add(10 * time.Second)
	testwait.WithinPolling(t, time.Until(deadline), 25*time.Millisecond, "D's live outbox hold", func() bool {
		lines := d.linesMatching(logLine(message))
		if len(lines) == 0 {
			return false
		}
		at := lineTime(t, lines[0])
		holder := roleLogFields(t, d, message)["instance"]
		return !at.Before(killed.Truncate(time.Millisecond)) && !at.After(deadline) &&
			holder != previous && workerHoldIs(t, database, outboxPublisherHold, holder)
	})
}

func (r *workerTakeoverRig) freeze(p *dispatchProcess) time.Time {
	r.t.Helper()
	var at time.Time
	if err := r.database.Pool.QueryRow(testwait.Context(r.t), `select clock_timestamp()`).Scan(&at); err != nil {
		r.t.Fatalf("read the database's time before the freeze: %v", err)
	}
	p.signal(r.t, syscall.SIGSTOP)
	r.t.Cleanup(func() { _ = p.Cmd.Process.Signal(syscall.SIGCONT) })
	waitFrozen(r.t, p, 5*time.Second)
	return at
}

func (r *workerTakeoverRig) renewInPlaceOfC(frozenAt time.Time, held map[string]string) {
	r.t.Helper()
	lost := maps.Clone(held)
	var names, holders []string
	for name, holder := range held {
		names, holders = append(names, name), append(holders, holder)
	}
	rows, err := r.database.Pool.Query(testwait.Context(r.t), `
		update duty_holds h set expires_at = greatest(h.expires_at, now() + make_interval(secs => $4))
		from unnest($1::text[], $2::text[]) as c (name, holder)
		where h.name = c.name and h.holder::text = c.holder and h.expires_at > $3
		returning h.name
	`, names, holders, frozenAt, shortestWorkerHold.Seconds())
	if err != nil {
		r.t.Fatalf("renew C's holds: %v", err)
	}
	renewed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatalf("renew C's holds: %v", err)
	}
	for _, name := range renewed {
		delete(lost, name)
	}
	if len(lost) != 0 {
		r.t.Fatalf("C did not hold these when it was frozen, or another process has taken them since (name and C's holder): %v", lost)
	}
}

func (r *workerTakeoverRig) requireHoldsAfterKill(d *dispatchProcess, killed time.Time) {
	t := r.t
	t.Helper()
	requireWorkerOutboxTakeover(t, r.database, d, r.outboxC, killed)
	remaining := maps.Clone(r.bindings)
	deadline := killed.Add(17 * time.Second)
	reading := testwait.ReadingContext(t)
	testwait.WithinPolling(t, time.Until(deadline), 25*time.Millisecond, "D's intake holds", func() bool {
		for name, before := range remaining {
			hold, err := readDurableHold(reading, r.database, name)
			if err != nil {
				t.Fatal(err)
			}
			takes := d.linesMatching(logLine("dispatch delivery: took the intake's hold", "name", name))
			if hold.live && hold.holder != before.hold.holder && len(takes) != 0 {
				at := lineTime(t, takes[0])
				if !at.Before(killed.Truncate(time.Millisecond)) && !at.After(deadline) {
					delete(remaining, name)
				}
			}
		}
		for durable, before := range r.pulls {
			hold, err := readDurableHold(reading, r.database, durable)
			if err != nil {
				t.Fatal(err)
			}
			takes := d.linesMatching(logLine("dispatch ci intake: took the hold", "durable", envoybustest.DispatchCIDurable))
			if !hold.live || hold.holder == before.holder || len(takes) == 0 {
				return false
			}
			if at := lineTime(t, takes[0]); at.Before(killed.Truncate(time.Millisecond)) || at.After(deadline) {
				return false
			}
		}
		return len(remaining) == 0
	})
}

func (r *workerTakeoverRig) awaitPullHold(p *dispatchProcess, durable string) durableHold {
	r.t.Helper()
	type holdReading struct {
		Hold durableHold
		Err  error
	}
	reading := testwait.ReadingContext(r.t)
	return testwait.Until(r.t, "the process to take "+durable+"'s hold", func() (holdReading, bool) {
		hold, err := readDurableHold(reading, r.database, durable)
		failOnAnswer(r.t, err)
		if err == nil {
			_, err = r.js.ConsumerInfo(cievidence.CopiesStream, envoybustest.DispatchCIDurable)
		}
		return holdReading{Hold: hold, Err: err}, hold.live && err == nil &&
			len(p.linesMatching(logLine("dispatch ci intake: took the hold", "durable", envoybustest.DispatchCIDurable))) > 0
	}).Hold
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
	a.call(t, http.MethodPost, "/api/v1/issues/TAKE-3/asks",
		`{"question":"What did the closer decide?","options":[{"label":"Keep"},{"label":"Drop"}]}`, http.StatusCreated)
	seedMergedPullRequestSettings(t, r.database)
	seedCIReconcileHead(t, r.database)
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
	r.exec(tx, `update meaning_vectors_fill set kind = '', id = '', done = false, paused = false, requires_backup = false`)
	r.exec(tx, `update anchor_artifact_spelling_fill set done = false, started_at = null`)
	r.exec(tx, `update key_fill_control set duty = 1, wal_bytes_per_second = $1`, unpacedWALBytesPerSecond)
	r.exec(tx, `insert into check_states_owed (issue_key) values ('TAKE-1')`)
	r.exec(tx, `insert into text_tree_rebuild (version, through, done) values ($1, now(), false)
		on conflict (version) do update set through = excluded.through, done = false`, pmdoc.DisplayTreeVersion)
	if err := tx.Commit(testwait.Context(t)); err != nil {
		t.Fatalf("commit the fill seeds: %v", err)
	}
	listSearchWordCounts(t, r.database, "TAKE")
}

func listSearchWordCounts(t *testing.T, database *store.Store, project string) {
	t.Helper()
	ctx := testwait.Context(t)
	for {
		taken, err := database.DrainSearchItemsQueue(ctx, dispatchversions.HeadForm)
		if err != nil {
			t.Fatalf("drain the search items queue: %v", err)
		}
		if taken == 0 {
			break
		}
	}
	if err := database.RecountSearchWordCounts(ctx, project); err != nil {
		t.Fatal(err)
	}
}

func (r *workerTakeoverRig) holdFillCursors() pgx.Tx {
	r.t.Helper()
	tx := r.begin()
	for _, row := range workerTakeovers {
		switch row.fill {
		case "":
		case "search_word_projects":
			r.exec(tx, `select pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0)`)
		case "text_tree_rebuild":
			r.exec(tx, `select 1 from text_tree_rebuild where version = $1 for update`, pmdoc.DisplayTreeVersion)
		case "key_fills":
			r.exec(tx, `select pg_advisory_xact_lock(8150071)`)
		default:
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
		`with stale as (
				insert into server_processes (instance, commit, heartbeat_at, signing_keys, owner_lock_protocol)
				values (gen_random_uuid(), 'takeover-stale', now() - interval '11 minutes', '{stale}', ` + strconv.Itoa(store.OwnerLockProtocol) + `)
				returning instance
			)
			insert into server_process_session_recording (instance, session_recording) select instance, 1 from stale`,
		`insert into check_states_owed (issue_key) values ('TAKE-2'), ('TAKE-5')`,
	} {
		r.exec(tx, statement)
	}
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
	r.appendEvent(tx, "TAKE-1", "issue.updated", model.IssueEventPayload{Issue: model.Issue{Key: "TAKE-1", Title: takeoverOutboxTitle}})
	seedDuePush(func(query string, args ...any) { r.exec(tx, query, args...) }, "TPUSH", r.pushDevice)
	return tx
}

func (r *workerTakeoverRig) cancelStagedWaiters(ctx context.Context, seed pgx.Tx, p *dispatchProcess, tag string) {
	r.t.Helper()
	var blocker int32
	if err := seed.QueryRow(ctx, `select pg_backend_pid()`).Scan(&blocker); err != nil {
		r.t.Fatalf("read the staged transaction's backend PID: %v", err)
	}
	process := roleProcessID(r.t, p)
	var before []string
	testwait.Until(r.t, "each backend of "+tag+" to wait for its client or to stand behind another transaction than the staged one, and to have run nothing since the reading before",
		func() ([]string, bool) {
			pending, backends := r.cancelBehind(ctx, blocker, process, tag)
			unchanged := slices.Equal(backends, before)
			before = backends
			return pending, len(pending) == 0 && unchanged
		})
}

func (r *workerTakeoverRig) awaitKilledBackendsGone(ctx context.Context, blocker int32, process, tag string) {
	r.t.Helper()
	testwait.Until(r.t, "each backend of "+tag+", which was killed, to be gone", func() ([]string, bool) {
		_, backends := r.cancelBehind(ctx, blocker, process, tag)
		return backends, len(backends) == 0
	})
}

func (r *workerTakeoverRig) cancelBehind(ctx context.Context, blocker int32, process, tag string) (pending, backends []string) {
	r.t.Helper()
	if err := r.database.Pool.QueryRow(ctx, `
		with activity as materialized (
			select pid, application_name, query, wait_event, state_change,
			       pg_blocking_pids(pid) as blockers
			from pg_stat_activity
			where datname = current_database() and right(application_name, 36) = $1
		)
		select array_agg(format('%s (pid %s, %s): %s', application_name, pid,
		                         case when $2 = any(blockers) then 'cancel sent: ' || pg_cancel_backend(pid)::text
		                              else 'waits for ' || coalesce(wait_event, 'nothing') end, query))
		         filter (where $2 = any(blockers) or (wait_event is distinct from 'ClientRead' and cardinality(blockers) = 0)),
		       array_agg(format('pid %s since %s: %s', pid, state_change, query) order by pid)
		from activity
	`, process, blocker).Scan(&pending, &backends); err != nil {
		r.t.Fatalf("read %s's statements and cancel those behind the staged work: %v", tag, err)
	}
	return pending, backends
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

func (r *workerTakeoverRig) appendEvent(tx pgx.Tx, issue, kind string, payload model.IssueEventPayload) {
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
	r.appendEvent(tx, "TAKE-3", "issue.closed", model.IssueEventPayload{Issue: model.Issue{Key: "TAKE-3", Title: "Test document 3", Status: "done"}})
	if err := tx.Commit(testwait.Context(r.t)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *workerTakeoverRig) requestVerify() uint64 {
	r.t.Helper()
	key := cirecord.Key(ciReconcileOwner, ciReconcileName, "8", ciReconcileHeadSHA)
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
	key := cirecord.Key(ciReconcileOwner, ciReconcileName, "8", ciReconcileHeadSHA)
	entry, err := r.ci.Get(key)
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return false
	}
	if err != nil {
		r.t.Fatal(err)
	}
	var state cirecord.State
	if err := json.Unmarshal(entry.Value(), &state); err != nil {
		r.t.Fatal(err)
	}
	return state.VerifiedRev >= revision
}

func (r *workerTakeoverRig) publishIntakes() {
	r.t.Helper()
	publishMergedPullRequests(r.t, r.js, "takeover", 9, 1, 0)
	publishEnvelope(r.t, r.js, "agent", contracts.LegionStateSubject("take"), "takeover-state", fmt.Sprintf(
		`{"project":"TAKE","run":%q,"stateId":%q,"firstSeq":2,"seq":2,"at":%q,"events":[
			{"seq":2,"kind":"change","issue":"TAKE-1","changes":[{"field":"phase","old":"planning","new":"implementing"}]}]}`,
		takeoverStateRun, takeoverStateID, time.Now().UTC().Format(time.RFC3339Nano)))
	testwait.Until(r.t, "C's last fetch of "+envoybustest.DispatchCIDurable+" to expire", func() (int, bool) {
		waiting := r.ciCopyConsumer().NumWaiting
		return waiting, waiting == 0
	})
	subject := contracts.GitHubCICopyReferenceStreamSubject(contracts.GithubCICopySubject("acme", "takeover", "workflow_job", "completed"))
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
	env["DISPATCH_VERDICT_APP_ID"] = ciReconcileVerdictApp
	return env, webhook
}

type workerAloneRow struct {
	job       jobID
	wait      time.Duration
	seed      func(*workerAloneRig)
	after     func(*workerAloneRig)
	check     func(*workerAloneRig)
	unitTests []string
}

var workerAloneWork = []workerAloneRow{
	{job: jobKeywordFill, seed: (*workerAloneRig).seedKeywordFill, check: workerAloneSQL(`select
		(select event_id from search_text_versions_fill where id = 1) >=
		(select max(id) from events where type = 'comment.created' and issue_key = 'ACME-1')
		and exists (select from search_text_versions where issue_key = 'ACME-1')`)},
	{job: jobOutboxPublisher, wait: 6 * time.Second, seed: (*workerAloneRig).seedOutbox, check: (*workerAloneRig).checkOutbox},
	{job: jobNATSAccess, unitTests: []string{"TestReadyzNamesARefusedRoleReply"}},
	{job: jobEmbeddingQueue, wait: 5 * time.Second, check: workerAloneSQL(`select exists (
		select from embeddings where kind = 'issue' and id = 'ACME-1' and embedding is not null and model <> '' and embedded_at is not null)`)},
	{job: jobKeyFill, wait: 5 * time.Second, seed: (*workerAloneRig).seedKeyFill, check: workerAloneSQL(
		`select count(*) > 0 and bool_and(done_at is not null) from key_fills`)},
	{job: jobSessionTuples, wait: 5 * time.Second, seed: (*workerAloneRig).seedSessionTuples, check: workerAloneSQL(
		`select not exists (select from session_tuple_marks)`)},
	{job: jobMeaningVectorsFill, seed: (*workerAloneRig).seedMeaningVectorsFill, check: workerAloneSQL(`select done from meaning_vectors_fill`)},
	{job: jobMeaningVectorIndexBuild, unitTests: []string{
		"TestMeaningVectorIndexPassBuildsAfterPartitionListFailure",
		"TestMeaningVectorIndexesWaitForFillAndRepairLeftovers",
	}},
	{job: jobMeaningVectorPrewarm, unitTests: []string{
		"TestThePrewarmStartsOnceTheFillIsDoneWithTheArmsOff",
		"TestAPrewarmReadsTheRowsAWalkReads",
	}},
	{job: jobSearchItemsWorker, wait: time.Second, after: (*workerAloneRig).seedLiveSearch, check: (*workerAloneRig).checkLiveSearch},
	{job: jobFileTextExtractor, seed: (*workerAloneRig).seedFileText, check: workerAloneSQL(`select exists (
		select from file_text f join artifacts a on a.id = f.artifact_id
		where a.slug = 'alone.txt' and f.number = 1 and f.state = 'text' and f.text = 'A file the worker reads.')`)},
	{job: jobSearchCounts, seed: (*workerAloneRig).seedSearchCounts, check: workerAloneSQL(`select
		(select done from search_items_bm25_terms_fill)
		and exists (select from search_items_bm25_terms where kind = 'comment' and id = '` + bm25OwedItem + `')
		and exists (select from search_word_projects where project_key = 'ACME' and not listed)
		and exists (select from search_word_counts where project_key = 'ACME' and word = 'zqxpl')`)},
	{job: jobAnchorArtifactSpellingFill, seed: (*workerAloneRig).seedAnchorArtifactSpellingFill, check: workerAloneSQL(`select done from anchor_artifact_spelling_fill`)},
	{job: jobSearchIndexBuild, unitTests: []string{"TestABootOnALargeSearchTableBuildsTheSearchIndexesWhileItServes"}},
	{job: jobIndexRetirement, seed: (*workerAloneRig).seedRetiredIndexes, check: workerAloneSQL(
		`select to_regclass('public.embeddings_cosine') is null`)},
	{job: jobSearchIndexCompaction, wait: 5 * time.Second, seed: (*workerAloneRig).seedSearchSegments, check: workerAloneSQL(
		`select (bm25_level_counts('search_items_bm25_ask'))[1] < 9`)},
	{job: jobMergeWindowJournalPrune, seed: (*workerAloneRig).seedMergeWindowJournal, check: workerAloneSQL(`select
		not exists (select from merge_window_events where repo = 'acme/alone')
		and not exists (select from merge_window_dispatch_changes where issue = 'ACME-1' and source_id = 'alone')`)},
	{job: jobSettlementResumption, seed: (*workerAloneRig).seedSettlement, check: (*workerAloneRig).checkSettlement},
	{job: jobTermStatisticsRefresh, check: workerAloneSQL(`select
		exists (select from search_term_totals where project_key = 'ACME' and items > 0)
		and exists (select from search_term_stats where project_key = 'ACME' and lexeme = 'zqxpl' and ndoc = 1)`)},
	{job: jobTaskProgressReconciliation, check: workerAloneSQL(`select exists (
		select from issues where key = 'ACME-2' and tasks_done = 1 and tasks_total = 2 and tasks_version = 1)`)},
	{job: jobReferenceExcerptReconciliation, seed: (*workerAloneRig).seedExcerpt, check: (*workerAloneRig).checkExcerpt},
	{job: jobCompactionSweep, seed: (*workerAloneRig).seedCompaction, check: (*workerAloneRig).checkCompaction},
	{job: jobSearchCoverageCounts, seed: (*workerAloneRig).seedCoverage, after: (*workerAloneRig).awaitCoverageRecount, check: workerAloneSQL(
		`select exists (select from search_coverage_counts where kind = 'document_block' and items > 0)`)},
	{job: jobSearchCoverageReport, check: (*workerAloneRig).checkCoverageReport},
	{job: jobSearchUpkeep, check: workerAloneSQL(`select activated_at is not null from search_upkeep_state where id`)},
	{job: jobSearchUpkeepRecount, unitTests: []string{"TestTheHeadRecountRepairsCountsAndWindowAges"}},
	{job: jobDisplayTreeFill, seed: (*workerAloneRig).seedDisplayTrees, check: (*workerAloneRig).checkDisplayTrees},
	{job: jobVersionPass, wait: 2 * time.Second, seed: (*workerAloneRig).seedVersionPass, check: workerAloneSQL(`select exists (
		select from artifact_versions v join artifacts a on a.id = v.artifact_id join artifact_version_forms f on f.version_id = v.id
		where a.slug = 'version-pass' and v.number = 1 and v.markdown is null and f.text_form = 2
			and artifact_version_text(v.artifact_id, v.number) = 'The older version.')`)},
	{job: jobHNSWFreeze, check: (*workerAloneRig).checkHNSWFreeze, unitTests: []string{
		"TestHNSWFreezeRunsOneVacuumAcrossTwoServerProcesses",
		"TestTheFirstFreezePassNamesEveryHNSWTableAndItsAge",
	}},
	{job: jobEditNotices, seed: (*workerAloneRig).seedEditNotice, check: (*workerAloneRig).checkEditNotice},
	{job: jobBlockIndexReconciliation, seed: (*workerAloneRig).seedBlockIndex, check: (*workerAloneRig).checkBlockIndex},
	{job: jobDecisionStep, wait: 2 * docs.BlockIndexReconcileInterval, seed: (*workerAloneRig).seedDecisionStep,
		check: (*workerAloneRig).checkDecisionStep, unitTests: []string{"TestACatchUpWhoseApplyFailsOnTheFinalPassIsAppliedOnTheNextTick"}},
	{job: jobRefsFormsReconciliation, seed: (*workerAloneRig).seedRefsForms, check: (*workerAloneRig).checkRefsForms},
	{job: jobKeptCounts, seed: (*workerAloneRig).seedKeptCount, check: (*workerAloneRig).checkKeptCount},
	{job: jobTableSizes, check: (*workerAloneRig).checkTableSizes},
	{job: jobAccessLosses, seed: (*workerAloneRig).seedAccessLoss, check: (*workerAloneRig).checkAccessLoss},
	{job: jobIssueAskRepair, wait: 2 * time.Second, after: (*workerAloneRig).seedAsk, check: workerAloneSQL(`select exists (
		select from asks where issue_key = 'ACME-3' and state = 'resolved' and resolution->>'kind' = 'withdrawn')`)},
	{job: jobGitHubReadsCopy, seed: (*workerAloneRig).seedGitHubReads, check: (*workerAloneRig).checkGitHubReads},
	{job: jobWebhookRedelivery, wait: 2 * time.Second, seed: (*workerAloneRig).seedRedelivery, check: (*workerAloneRig).checkRedelivery},
	{job: jobCIReconcile, wait: 2 * time.Second, seed: (*workerAloneRig).seedCI, check: (*workerAloneRig).checkCI},
	{job: jobCIVerify, unitTests: []string{
		"TestAReadyHeadIsPublishedByTheFirstVerifyPassAfterItsRequest",
		"TestTheVerifyLoopTakesItsLeaseAtEveryPassToListTheReadRequests",
	}},
	{job: jobMergeStateReads, seed: (*workerAloneRig).seedMergeState, check: (*workerAloneRig).checkMergeState},
	{job: jobMergeWindowReconcile, unitTests: []string{
		"TestWindowReconcileReadsGitHubsCapturedAnswers",
		"TestAPullRequestNoEventReachedGetsItsHeadRow",
		"TestGitHubReadinessRepairsWhileCensusWaits",
		"TestGitHubReadinessSweepScheduleKeepsOnlyCompleteCoverage",
	}},
	{job: jobMergeWindow, unitTests: []string{
		"TestEventsRecomputeTouchedVerdicts",
		"TestReconcileFindsALostEvent",
	}},
	{job: jobMergeBot, unitTests: []string{"TestMergeBotStagingRuntime"}},
	{job: jobMergeGroupCancel, unitTests: []string{"TestMergeGroupCancelInTwoDispatchProcesses"}},
	{job: jobPushSender, seed: (*workerAloneRig).seedPush, check: (*workerAloneRig).checkPush},
	{job: jobArchitectureImport, seed: (*workerAloneRig).seedArchitecture, check: (*workerAloneRig).checkArchitecture},
	{job: jobGitHubRateReading, check: (*workerAloneRig).checkRateReading},
	{job: jobHorizonObserver, check: (*workerAloneRig).checkHorizonObserver, unitTests: []string{"TestHorizonLagRisesWhileAnOlderWriterHoldsAndClears"}},
	{job: jobDeliveryReconcile, seed: (*workerAloneRig).seedDeliverySettings, check: (*workerAloneRig).checkDeliveryReconcile},
	{job: jobDeployFanOut, seed: (*workerAloneRig).seedDeployFanOut, check: workerAloneSQL(`select
		(select count(*) from events where type = 'deploy.recorded' and issue_key = 'ACME-9'
			and payload->>'repo' = 'acme/fan-out' and payload->>'program' = 'worker-alone') = 1
		and exists (select from deploys where repo = 'acme/fan-out' and program = 'worker-alone'
			and fanned_out_at is not null and fan_out_cursor is null)`)},
	{job: jobDeliveryIntakes, wait: 5 * time.Second,
		after: (*workerAloneRig).publishDelivery, check: (*workerAloneRig).checkDeliveryIntakes},
	{job: jobLegionIntake, wait: 5 * time.Second, seed: (*workerAloneRig).seedLegionIntake,
		after: (*workerAloneRig).publishLegion, check: (*workerAloneRig).checkLegionIntake},
	{job: jobSuggestionOutcomeSweep, wait: time.Minute, seed: (*workerAloneRig).seedSuggestion, check: (*workerAloneRig).checkSuggestion},
	{job: jobCheckStates, seed: (*workerAloneRig).seedCheckStates, check: workerAloneSQL(`select not exists (
		select from check_states_owed where issue_key = 'ACME-2')`), unitTests: []string{
		"TestAMarkWrittenBeforeTheSettlerStartsIsSettledByItsPassAtStart",
		"TestTwoWritersAndTheSettlerEndWithThePublishedStateDispatchComputes",
	}},
	{job: jobDeliveryChangesAge, check: (*workerAloneRig).checkDeliveryChangesAge},
	{job: jobMaintenanceSweep, wait: 2 * time.Second, seed: (*workerAloneRig).seedMaintenance, check: workerAloneSQL(`select
		not exists (select from request_keys where idempotency_key = 'worker-alone-expired')
		and not exists (select from dpop_proofs where jti = 'worker-alone-expired')`)},
	{job: jobDeliveryResume, wait: 2 * time.Second, seed: (*workerAloneRig).seedResume, check: (*workerAloneRig).checkResume},
	{job: jobRegistryPrune, wait: 2 * time.Second, seed: (*workerAloneRig).seedRegistry, check: (*workerAloneRig).checkRegistry},
	{job: jobEventStoreMigrations, unitTests: []string{
		"TestDispatchAppliesTheEventStoreAtBoot",
		"TestRunTriesAgainUntilARunAppliesEveryMigration",
		"TestAStoreWithNoSnapshotWaitsForTheMigrations",
	}},
	{job: jobOwedIndexBuild, seed: (*workerAloneRig).seedOwedIndex, check: workerAloneSQL(`select
		exists (select from schema_migrations where version = 20261222175305)
		and exists (select from pg_index where indexrelid = to_regclass('public.issue_task_progress_rules_rule')
			and indisvalid and indisready and indislive)`)},
	{job: jobBootRepairs, seed: (*workerAloneRig).seedLegacyReview, check: workerAloneSQL(`select exists (
		select from artifact_reviews r join artifacts a on a.id = r.artifact_id
		where a.slug = 'legacy-review' and r.content_sha256_source = 'backfill'
			and r.content_sha256 = artifact_version_text_sha256(r.artifact_id, r.version))`),
		unitTests: []string{"TestEachBootRepairResumesOnTheOtherProcessAfterItsHolderIsKilled"}},
	{job: jobCIIntake, after: (*workerAloneRig).publishCICopy, check: (*workerAloneRig).checkCIIntake},
	{job: jobTesterWaitNotices, seed: (*workerAloneRig).seedTesterWait, check: (*workerAloneRig).checkTesterWait, unitTests: []string{
		"TestATesterReportStillWaitingAtTenMinutesTellsTheArchitectOnce",
		"TestATesterReportWithNoCheckSetToldTheArchitectNoneNamesItsChecks",
		"TestATesterWaitPassLeavesABusyIssueAfterItsBound",
		"TestATesterReportDecidedEarlyOrNoLongerLiveGetsNoWaitNotice",
	}},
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

//nolint:paralleltest // it runs before the package's parallel tests, so main's 60 s case cap measures its own processes and not its wait for the binary's Dispatch process slots.
func TestAWorkerAloneDoesTheWorkOfEachLoop(t *testing.T) {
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
		natsServer: natsServer, webhook: webhook, pulls: pulls, push: webpushtest.New(t),
		told: new(atomic.Pointer[cipherwire.AccessLosses]),
	}
	r.seedIssues()
	for _, row := range workerAloneWork {
		if row.seed != nil {
			row.seed(&r)
		}
	}
	maps.Copy(env, devEmbedderOptions.Env)
	maps.Copy(env, listener.quickSweepEnv())
	maps.Copy(env, pushSenderEnv(t, r.push))
	maps.Copy(env, r.serveAccessLosses())
	for _, name := range []string{
		"DISPATCH_TEST_LEASE_INTERVAL", "DISPATCH_TEST_CI_RECONCILE_INTERVAL", "DISPATCH_TEST_REDELIVERY_INTERVAL",
		"DISPATCH_TEST_SUGGESTION_OUTCOME_PERIOD", "DISPATCH_TEST_DECISIONS_STEP_INTERVAL",
		"DISPATCH_TEST_INDEX_BUILD_RETRY", "DISPATCH_TEST_VERSION_PASS_INTERVAL",
	} {
		env[name] = "2s"
	}
	env["DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE"] = clock.DeadlineAt(testwait.GiveUpAt(t)).String()
	env["DISPATCH_MEANING_FILL_DUTY"] = "1"
	env["DISPATCH_TEXT_FILL_PAUSE_BACKENDS"] = "100"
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
	usesEventGap := func(job jobID) bool { return job == jobSuggestionOutcomeSweep }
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
	push       *webpushtest.Service
	pushDevice webpushtest.Subscription
	activation *duty.Hold
	told       *atomic.Pointer[cipherwire.AccessLosses]

	settlement, compaction, excerpt, editNotice, blockIndex, refsForms string
	compactionHead                                                     int64
	lowTx                                                              pgx.Tx
	low, high                                                          int64
	outboxIDs                                                          []int64
	subs                                                               []*natsgo.Subscription
	redelivery                                                         int64
	owed                                                               deliveryUnderTest
	unsendable                                                         string
	keptAsk                                                            string
}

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

func (r *workerAloneRig) seedKeywordFill() {
	writeKeywordFillComments(r.t, r.db, 2)
}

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
	if _, err := tx.Exec(r.ctx, `
		set constraints all immediate;
		alter table artifact_reviews enable trigger artifact_reviews_content_sha256_insert`); err != nil {
		r.t.Fatal(err)
	}
	if err := tx.Commit(r.ctx); err != nil {
		r.t.Fatal(err)
	}
}

func (r *workerAloneRig) checkTableSizes() {
	r.waitFor("/metrics to serve the size of a table and of an index", func() bool {
		served := scrapeSizes(r.t, r.ctx, r.p)
		return served.tables["issues"] > 0 && len(served.indexes) > 0
	})
}

func (r *workerAloneRig) serveAccessLosses() map[string]string {
	r.t.Helper()
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var losses cipherwire.AccessLosses
		if req.URL.Path != "/v1/access-losses" || json.NewDecoder(req.Body).Decode(&losses) != nil {
			http.NotFound(w, req)
			return
		}
		r.told.Store(&losses)
		w.WriteHeader(http.StatusNoContent)
	}))
	r.t.Cleanup(broker.Close)
	token := filepath.Join(r.t.TempDir(), "broker-token")
	if err := os.WriteFile(token, []byte("account-token"), 0o600); err != nil {
		r.t.Fatal(err)
	}
	return map[string]string{"DISPATCH_AGENT_SECRETS_URL": broker.URL, "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": token}
}

func (r *workerAloneRig) seedAccessLoss() {
	r.exec(`insert into access_losses (person, project) values ('lost@example.com', 'ACME')`)
}

func (r *workerAloneRig) checkAccessLoss() {
	r.waitSQL(`select not exists (select from access_losses)`)
	if told := r.told.Load(); told == nil || len(told.Losses) != 1 || told.Losses[0].Person != "lost@example.com" || told.Losses[0].Project != "ACME" {
		r.t.Errorf("the worker deleted the note of a lost project and told the broker %+v", told)
	}
}

func (r *workerAloneRig) publishCICopy() {
	r.t.Helper()
	r.waitFor("the CI intake's durable", func() bool {
		_, err := r.js.ConsumerInfo(cievidence.CopiesStream, envoybustest.DispatchCIDurable)
		return err == nil
	})
	subject := contracts.GitHubCICopyReferenceStreamSubject(contracts.GithubCICopySubject("acme", "ci-alone", "workflow_job", "completed"))
	payload, err := json.Marshal(map[string]any{
		"action": "completed", "repository": map[string]any{"full_name": "acme/ci-alone"},
		"workflow_job": map[string]any{
			"id": 701, "run_id": 70, "run_attempt": 1, "name": "unit", "head_sha": strings.Repeat("7", 40),
			"status": "completed", "conclusion": "success",
		},
	})
	if err != nil {
		r.t.Fatal(err)
	}
	data, err := json.Marshal(contracts.Envelope{
		EventID: "event-ci-alone", Source: "github", SourceEventID: "ci-alone", Topic: subject,
		DedupeKey: contracts.GithubCICopyDedupeKey("ci-alone"), IssuedAt: 1, PayloadSummary: "workflow_job", Payload: string(payload),
	})
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.js.PublishMsg(&natsgo.Msg{Subject: subject, Data: data, Header: natsgo.Header{natsgo.MsgIdHdr: []string{"ci-alone"}}}); err != nil {
		r.t.Fatalf("publish a CI copy: %v", err)
	}
}

func (r *workerAloneRig) checkCIIntake() {
	r.waitSQL(`select exists (select from ci_event_positions where durable = $1 and last_applied_seq > 0)`, envoybustest.DispatchCICopiesPosition)
	r.waitWebhookTime("ci", "check_states_owed")
}

func (r *workerAloneRig) waitWebhookTime(event, projection string) {
	r.t.Helper()
	sample := fmt.Sprintf("%s_count{event=%q,projection=%q}", delivery.WebhookProjectionMetric, event, projection)
	r.waitFor("/metrics to serve "+sample, func() bool { return metricSample(r.t, scrapeMetrics(r.t, r.p), sample) > 0 })
}

func (r *workerAloneRig) seedPush() {
	r.pushDevice = r.push.Subscribe(r.t)
	seedDuePush(r.exec, "ALONEPUSH", r.pushDevice)
}

func (r *workerAloneRig) checkPush() {
	r.waitSQL(duePushSent)
	requireOneDuePush(r.t, r.push, r.pushDevice)
}

const (
	duePushRecipient = "push-recipient@example.test"
	duePushAsk       = "50000000-0000-0000-0000-000000000001"
	duePushSent      = `select exists (select from push_deliveries where ask_id = '` + duePushAsk + `' and sent_at is not null)`
	duePushOwed      = `select exists (select from push_deliveries where ask_id = '` + duePushAsk + `' and sent_at is null and next_attempt_at <= now())`
)

func pushSenderEnv(t *testing.T, service *webpushtest.Service) map[string]string {
	t.Helper()
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		pushVAPIDSetting + "_FILE": writeFile(t, "vapid", base64.RawURLEncoding.EncodeToString(key.Bytes())),
		pushOriginsSetting:         service.URL(),
	}
}

func seedDuePush(exec func(string, ...any), project string, device webpushtest.Subscription) {
	issue := project + "-1"
	exec(`insert into people (email, last_request_at) values ($1, now())`, duePushRecipient)
	exec(`insert into projects (key, name, default_assignee) values ($1, 'Push recipient', $2)`, project, duePushRecipient)
	exec(`insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, $2, 1, 'Due push', '{"kind":"user","id":"author"}', 'U')`, issue, project)
	exec(`insert into asks (id, issue_key, author, question) values ($1, $2, '{"kind":"user","id":"author"}', 'Is the due push sent?')`, duePushAsk, issue)
	exec(`insert into push_subscriptions (endpoint, login, p256dh, auth, origin, session_generation, device_label)
		values ($1, $2, $3, $4, 'http://127.0.0.1', 0, 'multiprocess')`, device.Endpoint, duePushRecipient,
		base64.RawURLEncoding.EncodeToString(device.P256dh), base64.RawURLEncoding.EncodeToString(device.Auth))
	exec(`insert into push_waits (ask_id, login, found_at) values ($1, $2, now())`, duePushAsk, duePushRecipient)
	exec(`insert into push_deliveries (ask_id, login, endpoint, found_at, next_attempt_at) values ($1, $2, $3, now(), now())`,
		duePushAsk, duePushRecipient, device.Endpoint)
}

func requireOneDuePush(t *testing.T, service *webpushtest.Service, device webpushtest.Subscription) {
	t.Helper()
	requests := service.Requests()
	if len(requests) != 1 {
		t.Fatalf("the loopback push service received %d pushes, want one", len(requests))
	}
	if requests[0].Err != nil || requests[0].Endpoint != device.Endpoint {
		t.Fatalf("the push to %s was refused or went to another endpoint: %v", requests[0].Endpoint, requests[0].Err)
	}
	var message struct {
		Notification struct {
			Data struct {
				AskID string `json:"ask_id"`
			} `json:"data"`
		} `json:"notification"`
	}
	if err := json.Unmarshal(requests[0].Plaintext, &message); err != nil || message.Notification.Data.AskID != duePushAsk {
		t.Fatalf("the push names ask %q, want %s: %v", message.Notification.Data.AskID, duePushAsk, err)
	}
}

func (r *workerAloneRig) seedSearchCounts() {
	owesBM25Counts(r.t, r.db)
	listSearchWordCounts(r.t, r.db, "ACME")
}

func (r *workerAloneRig) seedRetiredIndexes() {
	for _, statement := range store.RetiredIndexRebuildsForTest() {
		r.exec(statement)
	}
}

func (r *workerAloneRig) seedSearchSegments() {
	r.exec(`alter index search_items_bm25_ask set (compaction = 'manual')`)
	for n := range 9 {
		r.exec(`insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
			values ('ask', $1, now(), 'ask', $1, 'a segment', to_tsvector('english', 'a segment'))`, fmt.Sprintf("segment-%d", n))
		r.exec(`select bm25_spill_index('search_items_bm25_ask')`)
	}
	if !r.sqlBool(`select (bm25_level_counts('search_items_bm25_ask'))[1] = 9`) {
		r.t.Fatal("nine spills left another number of segments than nine")
	}
	r.exec(`alter index search_items_bm25_message reset (compaction)`)
}

func (r *workerAloneRig) seedOwedIndex() {
	r.exec(`drop index issue_task_progress_rules_rule`)
}

func (r *workerAloneRig) seedMergeWindowJournal() {
	r.exec(`insert into merge_window_events (repo, number, head, kind, source, event_at)
		values ('acme/alone', 1, 'h', 'push', 'github', now() - interval '31 days')`)
	r.exec(`insert into merge_window_dispatch_changes (issue, kind, source_id, changed_at)
		values ('ACME-1', 'result', 'alone', now() - interval '2 days')`)
}

func (r *workerAloneRig) seedKeyFill() {
	r.exec(`update key_fill_control set duty = 1, paused = false`)
}

func (r *workerAloneRig) seedSessionTuples() {
	r.exec(`insert into key_fills (table_name, started_at, done_at) values ('graph_tuples', now(), now())`)
	r.exec(`insert into session_tuple_marks (session_id) values ('alone-session')`)
}

func (r *workerAloneRig) seedMeaningVectorsFill() {
	r.exec(`update meaning_vectors_fill set kind = '', id = '', done = false, paused = false, requires_backup = false`)
}

func (r *workerAloneRig) seedAnchorArtifactSpellingFill() {
	r.exec(`update anchor_artifact_spelling_fill set done = false, started_at = null`)
}

func (r *workerAloneRig) seedCheckStates() {
	r.exec(`insert into check_states_owed (issue_key) values ('ACME-2')`)
}

func (r *workerAloneRig) checkHNSWFreeze() {
	r.waitFor("the worker's leased HNSW freeze pass", func() bool { return countLease(r.p, leaseRan, hnswfreeze.Lease) > 0 })
}

func (r *workerAloneRig) seedLiveSearch() {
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

func (r *workerAloneRig) seedFileText() {
	var id string
	r.scan(`insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('ACME-1', 'ACME', 'alone.txt', 'alone.txt', 'file', `+workerAloneActor+`) returning id::text`, nil, &id)
	r.exec(`insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		values ($1, 1, $2::bytea, 'text/plain', length($2::bytea), encode(sha256($2::bytea), 'hex'), '[]')`, id, []byte("A file the worker reads."))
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
		return r.p.loggedLine(logLine("dispatch: resumed owed document settlements"))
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

func (r *workerAloneRig) seedVersionPass() {
	id := r.seedDocument("version-pass", "The older version.")
	r.exec(`insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 2, 'The newest version.', '[]')`, id)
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
	r.waitFor("a pass of the moved posts' tick", func() bool { return r.p.loggedLine(logLine(leaseRan, "lease", docs.MovedPostsLease)) })
}

func (r *workerAloneRig) seedDecisionStep() {
	const spec = "# Spec\n\nThe corpus is written once.\n"
	const block = ":::ask{#q-alone urgency=\"med\" multiple=\"false\"}\nWhich build writes the corpus?\n:::\n"
	const decisions = "# Decisions\n\n## Files stay out of the corpus\n\nWe write no file beside the database.\n"
	var issue textversionstest.WrittenIssue
	textversionstest.Commit(r.t, r.db, func(tx pgx.Tx) {
		issue = textversionstest.InsertIssue(r.t, tx, 8, "Decisions to convert", spec+"\n"+block, spec)
	})
	var document string
	r.scan(`insert into artifacts (issue_key, project_key, slug, name, kind, role, created_by)
		values ('ACME-8', 'ACME', 'decisions-md', 'decisions.md', 'doc', 'decisions', `+workerAloneActor+`)
		returning id::text`, nil, &document)
	r.exec(`insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, $2, '[]')`, document, decisions)
	r.seedUpdates(issue.Artifact, spec)
	r.seedUpdates(document, decisions)
	r.exec(`delete from doc_settlements_pending where artifact_id in ($1, $2)`, issue.Artifact, document)
	var ask string
	r.scan(`insert into asks (issue_key, author, question, block_id, block_artifact_id, created_at)
		values ('ACME-8', `+workerAloneActor+`, 'Which build writes the corpus?', 'q-alone', $1, '2026-11-01T00:00:00Z')
		returning id::text`, []any{issue.Artifact}, &ask)
	textversionstest.Commit(r.t, r.db, func(tx pgx.Tx) {
		at, words := time.Date(2026, 11, 1, 1, 0, 0, 0, time.UTC), "The base release."
		answered := asks.Answered(model.AskAnswer{User: "alice", Selected: []string{}, Text: &words, At: at})
		answered.Who, answered.At = model.Actor{Kind: "user", ID: "alice"}, at
		if _, err := asks.SettleAtOnce(r.ctx, tx, ask, answered); err != nil {
			r.t.Fatalf("answer the ask that the step restores: %v", err)
		}
	})
	if !r.sqlBool(`select exists (select from graph_tuples where from_kind = 'ask' and from_id = $1
		and kind = 'answer_state' and to_id = 'answered' and asserted)`, ask) {
		r.t.Fatal("the node of the ask that the step restores holds no answer")
	}
}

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
				Payload: model.IssueEventPayload{Issue: model.Issue{Key: issue, Status: "done", Title: "Open ask to withdraw"}}})
	})
}

const (
	workerAloneTesterWaitIssue     = "ACME-40"
	workerAloneTesterWaitAttempt   = "4a0b5c7e-1d2f-4e3a-9b8c-7d6e5f4a3b20"
	workerAloneTesterWaitReceipt   = "4a0b5c7e-1d2f-4e3a-9b8c-7d6e5f4a3b21"
	workerAloneTesterWaitArchitect = "worker-alone-architect"
)

// seedTesterWait stores a tester report that has waited eleven minutes for its decision, under a
// task plan, with a proven architect: the tester wait notices owe that architect one notice.
func (r *workerAloneRig) seedTesterWait() {
	textversionstest.Commit(r.t, r.db, func(tx pgx.Tx) {
		textversionstest.InsertIssue(r.t, tx, 40, "Tester report waits for its checks")
	})
	const daemon = `'{"kind":"session","id":"legion-daemon:ACME"}'`
	r.exec(`insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('plan', 'worker-alone-tester-wait', 'plan', 'project', 'live',
			jsonb_build_object('issue', $1::text, 'generation', 1, 'source', 'default', 'tasks', '[{"id":"test","role":"tester"}]'::jsonb),
			now(), `+daemon+`, 0)`, workerAloneTesterWaitIssue)
	r.exec(`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('plan', 'worker-alone-tester-wait', 'part_of', 'issue', $1, now(), `+daemon+`, 0, true)`, workerAloneTesterWaitIssue)
	r.exec(`insert into workflow_task_slots (issue_key, task_key, task_id) values ($1, 'default/test', 'test')`, workerAloneTesterWaitIssue)
	r.exec(`insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
		values ($1, $2, 'default/test', 'test', gen_random_uuid(), 'ACME', 'worker-alone-tester-wait', 1, '{"id":"test","role":"tester"}')`,
		workerAloneTesterWaitIssue, workerAloneTesterWaitAttempt)
	r.exec(`insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, placement)
		values ($1, $2, 1, $2::uuid::text, 'task', 0, 1, 'worker-alone-tester', gen_random_uuid(),
			jsonb_build_object('workspace', 'worktree', 'place_key', 'test', 'repository', 'acme/widgets', 'revision', repeat('a', 40)))`,
		workerAloneTesterWaitIssue, workerAloneTesterWaitAttempt)
	r.exec(`insert into workflow_run_reports (id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, task_decision, received_at)
		values ($3, $1, $2, 1, 'Test recorded', '', repeat('a', 40), '{}', 'waiting', now() - interval '11 minutes')`,
		workerAloneTesterWaitIssue, workerAloneTesterWaitAttempt, workerAloneTesterWaitReceipt)
	r.exec(`update workflow_task_slots set attempt = $2 where issue_key = $1 and task_key = 'default/test'`,
		workerAloneTesterWaitIssue, workerAloneTesterWaitAttempt)
	r.exec(`insert into issue_role_session_holders (issue_key, role, session, daemon_proven) values ($1, 'architect', $2, true)`,
		workerAloneTesterWaitIssue, workerAloneTesterWaitArchitect)
}

func (r *workerAloneRig) checkTesterWait() {
	r.waitSQL(`select exists (select from delivery_intents where dedupe_id = 'task-tester-wait:' || $1)
		and exists (select from comments c join comment_mentions m on m.comment_id = c.id
			where c.issue_key = $2 and m.target = 'session:' || $3 and c.body like '%' || $1 || '%')`,
		workerAloneTesterWaitReceipt, workerAloneTesterWaitIssue, workerAloneTesterWaitArchitect)
}

func (r *workerAloneRig) seedMaintenance() {
	r.exec(`insert into request_keys (login, idempotency_key, request_digest, method, path, created_at)
		values ('alice', 'worker-alone-expired', 'digest', 'POST', '/api/v1/issues', now() - interval '2 days')`)
	r.exec(`insert into dpop_proofs values ('worker-alone-expired', 'https://dispatch.test/', now() - interval '1 hour')`)
}

func (r *workerAloneRig) seedRegistry() {
	r.exec(`with stale as (
			insert into server_processes (instance, commit, heartbeat_at, signing_keys, owner_lock_protocol)
			values (gen_random_uuid(), 'worker-alone-stale', now() - interval '11 minutes', '{stale}', $1)
			returning instance
		), recording as (
			insert into server_process_session_recording (instance, session_recording) select instance, 1 from stale
		)
		insert into server_process_search_upkeep (instance) select instance from stale`, store.OwnerLockProtocol)
}

func (r *workerAloneRig) checkRegistry() {
	r.waitSQL(`select not exists (select from server_processes where commit = 'worker-alone-stale')`)
	r.waitFor("one pruned registry row", func() bool {
		return r.p.loggedLine(logLine("dispatch: pruned server processes gone without deregistering", "rows", "1"))
	})
}

func (r *workerAloneRig) seedResume() {
	var message string
	r.scan(`insert into messages (issue_key, author, body, target)
		values ('ACME-1', `+workerAloneActor+`, 'Owed to a session before the worker starts.', 'session:' || $1)
		returning id::text`, []any{resumeSession.SessionID}, &message)
	r.exec(`insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
		select id, 1, 'steer', $2, 'pending', author from messages where id = $1::uuid`, message, resumeSession.SessionID)
	backDatePendingAttempts(r.t, r.db)
	r.owed = commentDelivery("the worker's owed delivery", message+":steer")
	r.scan(`with comment as (
		insert into comments (issue_key, author, body)
		values ('ACME-1', `+workerAloneActor+`, 'A mention its comment no longer holds.')
		returning id
	)
	insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at)
	select id, 'session:' || $1, 1, 'steer', $1, 'pending', now() - interval '10 minutes', now() - interval '10 minutes'
	from comment returning comment_id::text`, []any{resumeSession.SessionID}, &r.unsendable)
}

func (r *workerAloneRig) checkResume() {
	r.waitSQL(`select exists (select from comment_deliveries where comment_id = $1::uuid and attempt = 1 and state = 'sent')`,
		strings.TrimSuffix(r.owed.key, ":steer"))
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

func backDatePendingAttempts(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update comment_deliveries
		set claimed_at = claimed_at - interval '2 minutes', created_at = created_at - interval '2 minutes'
		where state = 'pending'
	`); err != nil {
		t.Fatalf("back-date the pending attempts: %v", err)
	}
}

func (r *workerAloneRig) seedCoverage() {
	r.activation = takeUpkeepLaneHold(r.t, r.db)
	for _, stmt := range []string{
		`delete from search_coverage_counts`,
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

func (r *workerAloneRig) awaitCoverageRecount() {
	r.waitFor(coverageRecountedLine.String(), func() bool { return r.p.loggedLine(coverageRecountedLine) })
	if err := r.activation.Release(r.ctx); err != nil {
		r.t.Fatalf("let the search upkeep activate: %v", err)
	}
}

func (r *workerAloneRig) checkCoverageReport() {
	r.waitFor("the worker's whole search coverage report", func() bool {
		return r.p.loggedLine(logLine("dispatch embedqueue: search coverage of a kind", "kind", "document_block")) &&
			r.p.loggedLine(logLine("dispatch embedqueue: search coverage reported"))
	})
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
			"Display tree withdrawn question?", "Display tree resolution.",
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
	document := pmdoc.TextSum("Display tree document.")
	if r.sqlBool(`select exists (select from text_trees where sum = $1 and version = $2)`, document[:], pmdoc.DisplayTreeVersion) {
		r.t.Error("the fill stored a display tree of a document version")
	}
}

func (r *workerAloneRig) seedOutbox() {
	for i, issue := range []string{"ACME-1", "ACME-2"} {
		kind := []string{"issue.created", "issue.updated"}[i]
		sub, err := r.conn.SubscribeSync(contracts.DispatchIssueTopicPrefix + issue + "." + kind)
		if err != nil {
			r.t.Fatal(err)
		}
		r.subs = append(r.subs, sub)
		id := textversionstest.CommitEvents(r.t, r.db, events.NewBroker(), model.Event{
			IssueKey: &issue, Type: kind, Notify: true, Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.IssueEventPayload{Issue: model.Issue{Key: issue, Title: "The outbox's " + kind}},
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
	r.waitSQL(`select exists (select from outbox_role_undelivered_notes n join comments c on c.id = n.comment_id
		where n.event_id = $1 and n.role = 'reviewer' and n.posted_at is not null and c.issue_key = 'ACME-1'
		and c.body like '%reviewer%' and c.body like '%issue.created%')`, r.outboxIDs[0])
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
		info, err := r.js.StreamInfo(testnatsstream.NotificationsStream, &natsgo.StreamInfoRequest{SubjectsFilter: sub.Subject}, natsgo.Context(r.ctx))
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
		textversionstest.InsertIssue(r.t, tx, 5, "Suggestion source")
		textversionstest.InsertIssue(r.t, tx, 6, "Suggested issue for the lower event")
		textversionstest.InsertIssue(r.t, tx, 7, "Issue for the higher event")
	})
	r.exec(`insert into write_suggestions
		(source_kind, source_issue_key, actor_kind, actor_id, role, rank, suggested_kind, suggested_id, suggested_issue_key, created_at)
		values ('issue', 'ACME-5', 'session', 'worker-alone', 'related', 0, 'issue', 'ACME-6', 'ACME-6', now() - interval '2 minutes')`)
}

func (r *workerAloneRig) openEventGap() {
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
		event, err := events.NewBroker().Append(ctx, tx, model.PlanRecorded.New(
			model.Event{IssueKey: &issue}, model.Actor{Kind: "session", ID: "worker-alone"}, model.PlanRecordedEventPayload{}))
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
	exists (select from write_suggestions where actor_id = 'sweep-witness' and swept)`

func (r *workerAloneRig) checkHeldCursors() {
	r.waitFor("the suggestion outcome sweep to pass while the lower event is still open", func() bool {
		var suggestions int64
		var suggestionsRan bool
		r.scan(workerAloneCursorSQL, nil, &suggestions, &suggestionsRan)
		if suggestions >= r.low {
			r.t.Fatalf("the suggestion cursor passed uncommitted event %d (later event %d is committed): suggestion=%d",
				r.low, r.high, suggestions)
		}
		return suggestionsRan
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

func (r *workerAloneRig) checkSuggestion() {
	r.waitSQL(`select event_id >= $1 from suggestion_outcome_cursor`, r.high)
	r.waitSQL(`select exists (select from write_suggestions where source_issue_key = 'ACME-5' and suggested_id = 'ACME-6'
		and outcome = 'acted_on' and outcome_detail = 'the suggested issue was updated directly')`)
}

func (r *workerAloneRig) checkDeliveryChangesAge() {
	r.waitFor("/metrics to hold the age of the oldest waiting delivery change", func() bool {
		return strings.Contains(scrapeMetrics(r.t, r.p), "\nenvoy_dispatch_delivery_changes_waiting_oldest_seconds ")
	})
}

const workerAloneBuild = "a10ea10ea10ea10ea10ea10ea10ea10ea10ea10e"

func (r *workerAloneRig) seedGitHubReads() {
	dispatchgithubtest.SeedFailedRead(r.t, r.db.Pool, githubreads.ArchitectureImport, time.Minute, "the worker-alone stored failure")
}

func (r *workerAloneRig) checkGitHubReads() {
	r.waitFor("/healthz to name the failed GitHub read already in the database", func() bool {
		answer := r.p.readHealthz(r.t, r.ctx)
		read := answer.reads["architecture_import"]
		return answer.status == http.StatusOK && read.State == "failed" &&
			read.Cause != nil && *read.Cause == githubreads.PublicCause("the worker-alone stored failure")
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
		return slices.ContainsFunc(ciReconcilePasses(r.p), func(pass map[string]string) bool {
			return pass["heads_unread"] == "1" && pass["heads"] == "1" && pass["requests"] == "2" && pass["heads_failed"] == "0"
		})
	})
	r.waitSQL(`select exists (select from ci_reconcile_passes where instance = $1 and outcome = 'complete')`, r.instance)
	key := cirecord.Key(ciReconcileOwner, ciReconcileName, "7", ciReconcileHeadSHA)
	entry, err := r.ci.Get(key)
	if err != nil {
		r.t.Fatal(err)
	}
	var state cirecord.State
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

var workerAloneMergeState = mergestate.PullRequest{Owner: "acme", Repo: "merge-state", Number: "7"}

const workerAloneMergeStateHead = "7777777777777777777777777777777777777777"

func workerAloneMergeStateAnswer(body []byte) (string, bool) {
	var request struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	p := workerAloneMergeState
	query, variables := mergestate.Query([]mergestate.PullRequest{p})
	if json.Unmarshal(body, &request) != nil || request.Query != query || !maps.Equal(request.Variables, variables) {
		return "", false
	}
	return fmt.Sprintf(`{"data":{"r0":{"p%s":{"number":%s,"state":"OPEN","headRefOid":%q,"baseRefName":"main","mergeable":%q}}}}`,
		p.Number, p.Number, workerAloneMergeStateHead, mergestate.Conflicting), true
}

type natsConnection struct {
	conn *natsgo.Conn
	js   natsgo.JetStreamContext
}

func (c natsConnection) Connection() *natsgo.Conn    { return c.conn }
func (c natsConnection) JS() natsgo.JetStreamContext { return c.js }

func (r *workerAloneRig) seedMergeState() {
	if err := mergestate.Open(r.ctx, natsConnection{r.conn, r.js}, 1); err != nil {
		r.t.Fatalf("make the merge-state bucket: %v", err)
	}
	bucket, err := r.js.KeyValue(envoybustest.MergeStateBucket)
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

func (r *workerAloneRig) checkMergeState() {
	bucket, err := r.js.KeyValue(envoybustest.MergeStateBucket)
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
	reading := logLine("github_rate_reading")
	r.waitFor("the GitHub rate reading JSON line", func() bool { return r.p.loggedLine(reading) })
	lines := r.p.linesMatching(reading)
	for i, line := range lines {
		var got struct {
			ID            string `json:"installation_id"`
			Installations int    `json:"installations"`
			Error         string `json:"error"`
			BeforeReset   bool   `json:"before_reset"`
		}
		if err := json.Unmarshal([]byte(line.Raw), &got); err != nil || got.ID != "1" || got.Installations != 1 || got.Error != "" {
			r.t.Fatalf("GitHub rate reading %d = %s (%v), want one successful installation reading", i, line.Raw, err)
		}
		if got.BeforeReset != (i > 0) {
			r.t.Fatalf("GitHub rate reading %d has before_reset=%t, want the boot reading first and only pre-reset readings after it: %v", i, got.BeforeReset, rawLines(lines))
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
	if lines := r.p.linesMatching(logLineStarting("dispatch delivery:").at("ERROR")); len(lines) != 0 {
		r.t.Errorf("worker logged delivery errors:\n%s", rawLines(lines))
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
	if _, created, err := delivery.RecordDeploy(r.ctx, r.db.Pool, events.NewBroker(), model.Deploy{
		Repo: "acme/fan-out", Program: "worker-alone", Commit: strings.Repeat("5", 40),
		DeployedAt: time.Now().UTC(), Source: "route", RecordedBy: model.Actor{Kind: "user", ID: "alice"},
	}); err != nil || !created {
		r.t.Fatalf("seed the deploy whose live check needs an announcement: created %t, %v", created, err)
	}
}

func (r *workerAloneRig) publishDelivery() {
	publishMergedPullRequests(r.t, r.js, "worker-alone", 9, 1, 0)
}

func (r *workerAloneRig) checkHorizonObserver() {
	r.waitFor("/metrics to serve the lag of the event horizon", func() bool {
		return strings.Contains(scrapeMetrics(r.t, r.p), "\nenvoy_dispatch_horizon_lag_seconds ")
	})
}

func (r *workerAloneRig) checkDeliveryIntakes() {
	reading := testwait.ReadingContext(r.t)
	r.waitFor("the live delivery-intake hold and a fetch of pull request 9 by the worker", func() bool {
		return r.hasIntakeHold(reading, consumernames.DispatchDeliveryDurable) &&
			slices.ContainsFunc(r.pulls.handled()[9], func(h pullRequestHandling) bool { return h.process == "worker" })
	})
	r.waitSQL(`select exists (select from pull_request_heads where repo = 'acme/deploy' and number = 9 and state = 'merged')`)
	r.waitWebhookTime("pr", "head")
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
	reading := testwait.ReadingContext(r.t)
	r.waitFor("the Legion state intake hold", func() bool { return r.hasIntakeHold(reading, envoybustest.DispatchLegionStateDurable) })
	r.waitSQL(`select exists (select from legion_reads where project = 'ACME' and ok)
		and exists (select from legion_observations where project = 'ACME' and issue_key = 'ACME-1'
			and field = 'phase' and value = '"implementing"')`)
}

func (r *workerAloneRig) hasIntakeHold(reading context.Context, name string) bool {
	r.t.Helper()
	binding := readDurableBinding(reading, &dispatchPair{database: r.db, natsServer: r.natsServer}, r.js, name)
	if binding.err != nil {
		r.t.Fatal(binding.err)
	}
	return binding.bound() && len(deliveryOutcomeFor(r.p, name).bound) != 0
}

//nolint:paralleltest // it runs before the package's parallel tests, so main's 60 s case cap measures its own processes and not its wait for the binary's Dispatch process slots.
func TestRoomSyncAndChangesReachRoomsOfEveryRole(t *testing.T) {
	dispatchSlots.reserve(t, 3)
	pair := newPair(t)
	tap := tapRooms(t, pair)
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
		store.ListenerApplicationPrefix + aID: 1,
		store.ListenerApplicationPrefix + bID: 1,
		store.ListenerApplicationPrefix + cID: 1,
	}
	waitUntil(t, 10*time.Second, "one room-sync listener connection for each of A, B and C", func() bool {
		connections := roleConnectionCounts(t, pair.database)
		maps.DeleteFunc(connections, func(name string, _ int) bool {
			return !strings.HasPrefix(name, store.ListenerApplicationPrefix)
		})
		return maps.Equal(connections, members)
	})
	for _, p := range []*dispatchProcess{a, b, c} {
		awaitOnTheRoomBus(t, pair, p, multiprocessSigningKey)
	}

	b.createProject(t, "SYNC", "Room sync across roles")
	_, artifact := b.createIssueIn(t, "SYNC", "Editors across roles", "Before the API edit.")
	editorB := b.openEditorAs(t, dispatchTestLogin, artifact, "Before the API edit.\n")
	var fence int64
	waitUntil(t, 10*time.Second, "B to own the document that its editor opened", func() bool {
		var owner string
		owner, fence = roomProofOwner(t, pair, artifact)
		return owner == bID
	})
	watchCtx, cancel := context.WithTimeout(testwait.Context(t), 10*time.Second)
	defer cancel()
	rebuild := a.requestInBackground(http.MethodPost, rebuildPath(artifact), `{}`, asUser(dispatchTestLogin)).
		await(t, "A's rebuild query with an editor open on B", a)
	if rebuild.status != http.StatusConflict || rebuild.code() != "DOCUMENT_LIVE" ||
		!strings.Contains(string(rebuild.body), "is open in another Dispatch process") {
		t.Fatalf("rebuild on A answered %v, want 409 DOCUMENT_LIVE that says the document is open in another process, as B answers", rebuild)
	}
	requireOwnerAsked(t, tap, roombus.Query{Sender: aID, Room: artifact, Kind: roombus.QueryHolds, Owner: bID, Fence: fence})
	holds := map[string]bool{aID: false, bID: true, cID: false}
	requireRoomBusAnswers(t, watchCtx, pair, artifact, holds)
	cancel()

	edited := a.requestInBackground(http.MethodPost, editPath(artifact),
		editBody(t, "Before the API edit.", "After the API edit.", "", false), asUser(dispatchTestLogin)).
		await(t, "the API edit on A", a)
	if edited.status != http.StatusOK {
		t.Fatalf("API edit on A answered %v, want 200", edited)
	}
	if err := editorB.WaitForText(markdown, "After the API edit.\n", 10*time.Second); err != nil {
		t.Fatalf("the editor on B did not see A's API edit: %v", err)
	}
	editorA := a.openEditorAs(t, dispatchTestLogin, artifact, "After the API edit.\n")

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
	if tag, err := pair.database.Pool.Exec(ctx, `
		update doc_settlements_pending set marked_at = now() - interval '2 minutes'
		where artifact_id = $1 and (select max(version) from doc_updates where artifact_id = $1) > $2
	`, artifact, before); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("age the document's pending browser change: %s, %v", tag, err)
	}
	tap.await(t, "C's signal of the head that its settlement committed", roomSubject(t, artifact, roombus.KindSignal), func(message capturedRoomMessage) bool {
		signal := decodeRoomMessage[roombus.Signal](t, message.plain)
		return signal.Sender == cID && signal.Change == roombus.ChangeHead && int64(signal.Head) > before
	})
	waitUntil(t, 5*time.Second, "C to log the document's resumed settlement", func() bool {
		return c.loggedLine(logLine("dispatch: resumed owed document settlements", "documents", "1"))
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
	a.awaitLinesQueuedSoFar(t)
	b.awaitLinesQueuedSoFar(t)
	c.Terminate(t)
	c.WaitExit(t, "SIGTERM")
	for _, p := range []*dispatchProcess{a, b, c} {
		for _, unanswered := range []string{
			"dispatch: ask the other processes about a document's rooms; its owner alone answers",
			"dispatch: judge a lost write with the room answers received before the owner's query ended",
		} {
			if lines := p.linesMatching(logLine(unanswered).at("WARNING")); len(lines) > 0 {
				t.Errorf("process %d logged missing room query answers:\n%s", p.Cmd.Process.Pid, rawLines(lines))
			}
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

func requireOwnerAsked(t *testing.T, tap *roomTap, want roombus.Query) {
	t.Helper()
	asked := tap.await(t, "the owner's answer to a question about the document's rooms", roomSubject(t, want.Owner, roombus.KindOwner), func(message capturedRoomMessage) bool {
		query := decodeRoomMessage[roombus.Query](t, message.plain)
		return query.Room == want.Room && query.Kind == want.Kind && len(tap.sent(message.Reply)) > 0
	})
	got := decodeRoomMessage[roombus.Query](t, asked.plain)
	want.ID = got.ID
	if got != want {
		t.Fatalf("the document's owner was asked %+v, want %+v", got, want)
	}
}

func requireRoomBusAnswers(t *testing.T, ctx context.Context, pair *dispatchPair, artifact string, want map[string]bool) {
	t.Helper()
	rooms := connectRoomBus(t, pair.nats, "asker", auth.SingleSigningKey(multiprocessSigningKey))
	defer rooms.Close()
	asker := roombus.New(roombus.Over(rooms), "asker", roombus.Options{})
	answers := make(map[string]bool, len(want))
	for process := range want {
		if err := asker.Ask(ctx, process, roombus.Query{Room: artifact, Kind: roombus.QueryHolds}, func(answer roombus.Answer) {
			if answer.Process == process {
				answers[process] = answer.Holds
			}
		}); err != nil {
			t.Fatalf("ask process %s on the room bus whether it holds %s: %v", process, artifact, err)
		}
	}
	if !maps.Equal(answers, want) {
		t.Fatalf("the processes answered on the room bus that they hold %s: %v, want %v", artifact, answers, want)
	}
}

//nolint:paralleltest // it runs before the package's parallel tests, so main's 60 s case cap measures its own processes and not its wait for the binary's Dispatch process slots.
func TestAKeyedWriteWhoseCommitFailsOnARolesProcessLeavesNoWriteAndNoMark(t *testing.T) {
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
			asKeyed(dispatchTestLogin, "roles-commit")).await(t, "the keyed issue write on A", a)
	}
	if first := post(); first.status != http.StatusInternalServerError {
		t.Fatalf("A answered %v, want a 500 from the deferred constraint", first)
	}
	a.awaitLoggedLine(t, logLine("dispatch: API handler failed").at("ERROR"))
	if !a.loggedLine(logLineStarting("").at("ERROR").where("SQLSTATE RK002", func(line dispatchlog.Line) bool {
		return slices.Contains(sqlStateFields(line), "RK002")
	})) {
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

//nolint:paralleltest // it runs before the package's parallel tests, so main's 60 s case cap measures its own processes and not its wait for the binary's Dispatch process slots.
func TestTheDeliveryResumeHoldsNoOtherSweepAndEndsWithinItsBound(t *testing.T) {
	dispatchSlots.reserve(t, 3)
	pair := newPair(t)
	if _, err := pair.database.Pool.Exec(t.Context(), `update key_fill_control set paused = true`); err != nil {
		t.Fatalf("pause the key fill, whose batches read comment_deliveries too: %v", err)
	}
	listener := startFakeListener(t, resumeSession)
	held := listener.hold(listenerSend)
	type listenerArrival struct {
		key string
		at  time.Time
	}
	var arrivalsMu sync.Mutex
	var arrivals []listenerArrival
	firstArrival := make(map[string]time.Time)
	frames := make(map[string]int)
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
			arrivals = append(arrivals, listenerArrival{key: send.Key, at: at})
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
	const sendWorkers, owedQuestions, attempts = 4, 9, 300
	const backlogFloor, backlogWave = 150, 150
	const backlogQuery = `
		select count(*), count(*) filter (where d.state = 'failed')
		from comment_deliveries d join comments c on c.id = d.comment_id
		where c.issue_key = $1 and c.body like 'A mention no longer held %'`
	const passBound = interval + dispatchenvoy.CallWindow + 2*time.Second
	ctx := testwait.Context(t)
	options := dispatchOptions{NATSURL: pair.nats, SigningKey: multiprocessSigningKey}
	a := startTaggedRole(t, pair.database, "resume-a", "api,rooms", options)
	workers := options
	workers.Env = listener.quickSweepEnv()
	workers.Env["ENVOY_URL"] = front.URL
	workers.OwnProcessGroup = true
	resumeGate, err := pgx.Connect(ctx, pair.databaseURL(t))
	if err != nil {
		t.Fatalf("connect to hold %s: %v", conversations.DeliveryResumeLease, err)
	}
	t.Cleanup(func() { _ = resumeGate.Close(context.Background()) })
	var gated bool
	if err := resumeGate.QueryRow(ctx, `select pg_try_advisory_lock($1, hashtext($2))`, advisorystore.LeaseNamespace, conversations.DeliveryResumeLease).Scan(&gated); err != nil || !gated {
		t.Fatalf("hold %s until the owed work is planted: taken %v, %v", conversations.DeliveryResumeLease, gated, err)
	}
	c := startTaggedRole(t, pair.database, tagC, "worker", workers)
	d := startTaggedRole(t, pair.database, tagD, "worker", workers)
	a.waitHealthy(t)
	roleProcessID(t, a)
	a.createProject(t, "RESUME", "Delivery resume")
	issue, spec := a.createIssueIn(t, "RESUME", "The owed deliveries", "An issue for the stalled sends.")

	plantMentions := func(ctx context.Context, tx pgx.Tx, from, n int) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			with made as (
				insert into comments (issue_key, author, body)
				select $1, `+workerAloneActor+`, 'A mention no longer held ' || n from generate_series($3 + 1, $3 + $4) as n
				returning id
			)
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at)
			select id, 'session:' || $2, 1, 'steer', $2, 'pending', now() - interval '10 minutes', now() - interval '10 minutes'
			from made
		`, issue, resumeSession.SessionID, from, n); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `set local session_replication_role = origin`)
		return err
	}
	plant, err := pair.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = plant.Rollback(context.WithoutCancel(ctx)) }()
	if err := plantMentions(ctx, plant, 0, backlogFloor+backlogWave); err != nil {
		t.Fatalf("plant the backlog: %v", err)
	}
	rows, err := plant.Query(ctx, `
		insert into messages (issue_key, author, body, target)
		select $1, `+workerAloneActor+`, 'Owed delivery ' || n, 'session:' || $2
		from generate_series(1, $3) as n
		returning id::text
	`, issue, resumeSession.SessionID, attempts)
	if err != nil {
		t.Fatalf("plant the messages of the owed attempts: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) != attempts {
		t.Fatalf("planted %d messages, want %d: %v", len(ids), attempts, err)
	}
	owed, err := plant.Exec(ctx, `
		with attempts as (
			insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
			select id, 1, 'steer', $2, 'pending', now() - interval '10 minutes', now() - interval '10 minutes', author
			from messages where id = any($1::uuid[])
			returning message_id
		)
		insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, claimed_at, created_at)
		select $3, message_id, 'session:' || $2, 1, $2, $4, 'steer', message_id::text || ':steer',
		       now() - interval '10 minutes', now() - interval '10 minutes'
		from attempts
	`, ids, resumeSession.SessionID, model.IntentPostMessage, model.IntentReasonDirect)
	if err != nil || owed.RowsAffected() != attempts {
		t.Fatalf("planted %d owed attempts, want %d: %v", owed.RowsAffected(), attempts, err)
	}
	rows, err = plant.Query(ctx, `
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
	if err := plant.QueryRow(ctx, `
		insert into definitions (id, person, artifact_id, words, writer, agent_question, question_owed, created_at)
		values (gen_random_uuid(), $1, $2::uuid, array['lapsed'], $3, 'What did lapsed mean?', true, now() - interval '61 seconds')
		returning id::text
	`, dispatchTestLogin, spec, resumeSession.SessionID).Scan(&lapsed); err != nil {
		t.Fatalf("plant the lapsed side question: %v", err)
	}
	if err := plant.Commit(ctx); err != nil {
		t.Fatalf("commit the owed work: %v", err)
	}
	backlogCounts := func(ctx context.Context) (planted, settled int, err error) {
		err = pair.database.Pool.QueryRow(ctx, backlogQuery, issue).Scan(&planted, &settled)
		return planted, settled, err
	}
	errPastRefill := errors.New("the refill ended before the wave committed")
	refillCtx, stopRefill := context.WithCancel(ctx)
	refillEnd := make(chan time.Time, 1)
	refilled := make(chan struct{})
	go func() {
		defer close(refilled)
		tick := time.NewTicker(25 * time.Millisecond)
		defer tick.Stop()
		var end time.Time
		least, waves := -1, 0
		ended := func() bool { return !end.IsZero() && time.Now().After(end) }
		for {
			select {
			case <-refillCtx.Done():
				return
			case end = <-refillEnd:
				continue
			case <-tick.C:
			}
			planted, settled, err := backlogCounts(refillCtx)
			if err != nil {
				if refillCtx.Err() == nil {
					t.Errorf("read the backlog before a wave: %v", err)
				}
				return
			}
			if ended() {
				t.Logf("the refilled backlog: the refill ended at %s after %d waves, %d attempts planted; the fewest unsettled it read before its end was %d",
					end.Format("15:04:05.000"), waves, planted, least)
				return
			}
			unsettled := planted - settled
			if least < 0 || unsettled < least {
				least = unsettled
			}
			if unsettled == 0 {
				t.Errorf("the backlog emptied at %s, before the refill's end: all %d planted attempts settled", time.Now().Format("15:04:05.000"), planted)
				return
			}
			if unsettled >= backlogFloor {
				continue
			}
			err = pgx.BeginFunc(refillCtx, pair.database.Pool, func(tx pgx.Tx) error {
				if err := plantMentions(refillCtx, tx, planted, backlogWave); err != nil {
					return err
				}
				if ended() {
					return errPastRefill
				}
				return nil
			})
			switch {
			case errors.Is(err, errPastRefill):
				continue
			case err != nil:
				if refillCtx.Err() == nil {
					t.Errorf("plant a wave of the backlog: %v", err)
				}
				return
			}
			waves++
			t.Logf("the refilled backlog: a wave of %d at %s, %d unsettled before it, %d planted",
				backlogWave, time.Now().Format("15:04:05.000"), unsettled, planted+backlogWave)
		}
	}()
	t.Cleanup(func() {
		stopRefill()
		<-refilled
	})
	backlogSnapshot := func() (planted, settled int) {
		t.Helper()
		planted, settled, err := backlogCounts(ctx)
		if err != nil {
			t.Fatalf("read the backlog: %v", err)
		}
		return planted, settled
	}
	settledBacklog := func() int {
		t.Helper()
		_, settled := backlogSnapshot()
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

	for _, p := range []*dispatchProcess{c, d} {
		p.waitHealthy(t)
		roleProcessID(t, p)
	}
	if err := resumeGate.QueryRow(ctx, `select pg_advisory_unlock($1, hashtext($2))`, advisorystore.LeaseNamespace, conversations.DeliveryResumeLease).Scan(&gated); err != nil || !gated {
		t.Fatalf("release %s: held %v, %v", conversations.DeliveryResumeLease, gated, err)
	}
	pair.a, pair.b = c, d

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
	var firstClaim *time.Time
	if err := pair.database.Pool.QueryRow(ctx, `
		select min(side_question_claimed_at) from definitions where id = any($1::uuid[])
	`, questions).Scan(&firstClaim); err != nil || firstClaim == nil {
		t.Fatalf("read when the first pass claimed its first side question: %v, %v", firstClaim, err)
	}
	cutoff := firstClaim.Add(interval)
	sampledStatements := sampleRoleStatements(t, ctx, pair.database, tagC, tagD)
	tag, periodRead := roleSweepLeaseHolder(t, ctx, pair.database, conversations.DeliveryResumeLease)
	var holder, other *dispatchProcess
	var holderTag, otherTag string
	switch tag {
	case tagC + "/dispatch-leases":
		holder, holderTag, other, otherTag = c, tagC, d, tagD
	case tagD + "/dispatch-leases":
		holder, holderTag, other, otherTag = d, tagD, c, tagC
	}
	stopProbing, probeVerdicts := proveRoleSweepEachInterval(t, ctx, pair.database, interval, []roleSweeper{{tagC, c}, {tagD, d}})
	var refillUntil time.Time
	if holder != nil {
		refillUntil = periodRead.Add(3 * interval)
		refillEnd <- refillUntil
		t.Logf("the first delivery-resume pass began at %s; the backlog is refilled until %s",
			periodRead.Format("15:04:05.000"), refillUntil.Format("15:04:05.000"))
	}
	waitUntil(t, interval, tag+" to settle mention attempts while its side-question sends are held", func() bool {
		return settledBacklog() > 0
	})
	firstVerdict := testwait.Receive(t, "the verdict on the first expired key and spent proof", probeVerdicts)
	if firstVerdict.by == "" {
		t.Fatalf("no logged suggestion-outcomes pass deleted the expired key and spent proof %s, planted at %s while the side-question sends were held, within two intervals: %v",
			firstVerdict.key, firstVerdict.planted.Format("15:04:05.000"), firstVerdict.err)
	}
	if holder == nil {
		t.Fatalf("delivery-resume lease belongs to %q, want C or D", tag)
	}
	waitUntil(t, 2*time.Second, tag+" to log the start of its side-question sends", func() bool {
		return holder.loggedLine(logLine(sendsLog))
	})
	dispatching := lineTime(t, holder.linesMatching(logLine(sendsLog))[0])
	var ended time.Time
	testwait.WithinPolling(t, time.Until(periodRead.Add(passBound)), 20*time.Millisecond, tag+" to end its first delivery-resume pass within its bound", func() bool {
		ended = roleResumePassEnd(t, holder, dispatching)
		return !ended.IsZero()
	})
	statements := sampledStatements()
	if ended.Sub(periodRead) > passBound {
		t.Errorf("%s: first pass ended at %v, want by %v", tag, ended, periodRead.Add(passBound))
	}
	plantedByFirstPass, firstPassSettled := backlogSnapshot()
	if firstPassSettled == 0 || firstPassSettled >= plantedByFirstPass {
		t.Errorf("%s's first pass settled %d of the %d attempts planted, want part of them", tag, firstPassSettled, plantedByFirstPass)
	}
	var lapsedRead struct {
		Agent struct {
			State string `json:"state"`
		} `json:"agent"`
	}
	if err := json.Unmarshal(a.call(t, http.MethodGet, "/api/v2/definitions/"+lapsed, "", http.StatusOK), &lapsedRead); err != nil {
		t.Fatalf("read the definition of the side question whose wait had ended: %v", err)
	}
	if lapsedRead.Agent.State != "none" {
		t.Errorf("once %s's first pass ended, the definition of the side question whose wait had ended reads %q, want none", tag, lapsedRead.Agent.State)
	}
	arrivalsMu.Lock()
	for key, at := range firstArrival {
		if isQuestion(key) && at.After(cutoff) && at.Before(ended) {
			t.Errorf("%s started side-question send %s %v into its first pass, want none after its cutoff at %v", tag, key, at.Sub(periodRead), cutoff.Sub(periodRead))
		}
	}
	var deliveries []listenerArrival
	for _, arrival := range arrivals {
		if !isQuestion(arrival.key) && !arrival.at.Before(periodRead) && arrival.at.Before(ended) {
			deliveries = append(deliveries, arrival)
		}
	}
	arrivalsMu.Unlock()
	var passStatements int
	var late []roleStatement
	for _, statement := range statements {
		if statement.application != holderTag || !roleResumeStatement.MatchString(statement.query) || strings.Contains(statement.query, roleSideQuestionRecord) {
			continue
		}
		switch {
		case statement.started.After(cutoff) && statement.started.Before(ended):
			late = append(late, statement)
		case !statement.started.Before(periodRead) && !statement.started.After(cutoff):
			passStatements++
		}
	}
	t.Logf("%s's first pass: its sampled connections show %d of its statements on the backlog and the side questions before its cutoff at %v, and %d after it",
		tag, passStatements, cutoff.Sub(periodRead).Round(time.Millisecond), len(late))
	if passStatements == 0 {
		t.Errorf("the sampler saw no statement of %s's first pass before its cutoff, so it shows nothing of the statements after it", tag)
	}
	if len(late) > 0 {
		slices.SortFunc(late, func(x, y roleStatement) int { return x.started.Compare(y.started) })
		t.Errorf("%s's first pass started %d statements on the backlog or the side questions after its cutoff at %v, other than the record of a send that had started; the first, %v into the pass: %s",
			tag, len(late), cutoff.Sub(periodRead), late[0].started.Sub(periodRead), strings.Join(strings.Fields(late[0].query), " "))
	}
	var lateSettles int
	var firstLateSettle *time.Time
	if err := pair.database.Pool.QueryRow(ctx, `
		select count(*), min(d.claimed_at) from comment_deliveries d join comments c on c.id = d.comment_id
		where c.issue_key = $1 and c.body like 'A mention no longer held %' and d.state = 'failed'
		  and d.claimed_at > $2 and d.claimed_at < $3
	`, issue, cutoff, ended).Scan(&lateSettles, &firstLateSettle); err != nil {
		t.Fatalf("read the backlog's settles after the first pass's cutoff: %v", err)
	}
	if lateSettles > 0 {
		t.Errorf("%s's first pass began %d settles of the backlog after its cutoff at %v, the first %v into the pass",
			tag, lateSettles, cutoff.Sub(periodRead), firstLateSettle.Sub(periodRead))
	}
	keys := make([]string, 0, len(deliveries))
	for _, arrival := range deliveries {
		keys = append(keys, arrival.key)
	}
	rows, err = pair.database.Pool.Query(ctx, `
		select dedupe_id, min(first_tried_at) from delivery_intents
		where dedupe_id = any($1) and first_tried_at is not null group by dedupe_id
	`, keys)
	if err != nil {
		t.Fatalf("read when the outbox relay first tried the deliveries sent during the first pass: %v", err)
	}
	triedAt := make(map[string]time.Time)
	var triedKey string
	var tried time.Time
	if _, err := pgx.ForEachRow(rows, []any{&triedKey, &tried}, func() error {
		triedAt[triedKey] = tried
		return nil
	}); err != nil {
		t.Fatalf("read when the outbox relay first tried the deliveries sent during the first pass: %v", err)
	}
	relayTried := 0
	for _, arrival := range deliveries {
		if at, ok := triedAt[arrival.key]; !ok || at.After(arrival.at) {
			t.Errorf("%s's first pass sent delivery attempt %s %v into the pass, before the outbox relay first tried it", tag, arrival.key, arrival.at.Sub(periodRead))
			continue
		}
		relayTried++
	}
	t.Logf("%s's first pass: the listener took %d sends of delivery attempts during it, %d of them under a key the outbox relay had already tried",
		tag, len(deliveries), relayTried)
	stopProbing()

	var frozen *dispatchProcess
	testwait.WithinPolling(t, 4*interval, 20*time.Millisecond, "a worker to hold delivery-resume without suggestion-outcomes, the backlog not yet settled", func() bool {
		resumer, _ := roleSweepLeaseHolder(t, ctx, pair.database, conversations.DeliveryResumeLease)
		for _, p := range []struct {
			proc *dispatchProcess
			tag  string
		}{{c, tagC}, {d, tagD}} {
			if resumer != p.tag+"/dispatch-leases" {
				continue
			}
			p.proc.signal(t, syscall.SIGSTOP)
			waitFrozen(t, p.proc, time.Second)
			resumerNow, _ := roleSweepLeaseHolder(t, ctx, pair.database, conversations.DeliveryResumeLease)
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
	if planted, settled := backlogSnapshot(); settled >= planted {
		t.Fatalf("the backlog was settled before a later pass could hold delivery-resume (%d of %d)", settled, planted)
	}
	defer func() { _ = frozen.Cmd.Process.Signal(syscall.SIGCONT) }()
	plantFrozenProbe := func(key string) (string, time.Time) {
		t.Helper()
		planted := time.Now()
		if err := plantRoleSweepProbe(ctx, pair.database, key); err != nil {
			t.Fatalf("plant the expired key and spent proof %s: %v", key, err)
		}
		return key, planted
	}
	firstFrozen, firstFrozenAt := plantFrozenProbe("maintenance-expired-frozen-1")
	testwait.Span(t, time.Until(firstFrozenAt.Add(interval)), "a second probe one lease interval after the first, so that the passes of two periods are proved")
	secondFrozen, secondFrozenAt := plantFrozenProbe("maintenance-expired-frozen-2")
	for _, probe := range []struct {
		key      string
		planted  time.Time
		deadline time.Time
	}{
		{firstFrozen, firstFrozenAt, firstFrozenAt.Add(2 * interval)},
		{secondFrozen, secondFrozenAt, secondFrozenAt.Add(2 * interval)},
	} {
		waitRoleSweepProbe(t, ctx, pair.database, other, otherTag, probe.key, probe.planted, probe.deadline)
	}
	probed := []string{firstVerdict.key + " by " + firstVerdict.by}
	for verdict := range probeVerdicts {
		if verdict.by == "" {
			t.Errorf("no logged suggestion-outcomes pass deleted the expired key and spent proof %s, planted at %s, within two intervals: %v",
				verdict.key, verdict.planted.Format("15:04:05.000"), verdict.err)
			probed = append(probed, verdict.key+" by none")
			continue
		}
		probed = append(probed, verdict.key+" by "+verdict.by)
	}
	t.Logf("from the first pass's start until a later pass was frozen, the test planted an expired key and a spent proof each interval, deleted by: %s",
		strings.Join(probed, ", "))
	frozen.signal(t, syscall.SIGCONT)
	held.Release()
	settledAtRelease := settledBacklog()

	waitUntil(t, time.Minute, "the relays of C and D to send all 300 owed attempts", func() bool {
		var sent int
		if err := pair.database.Pool.QueryRow(ctx, `
			select count(*) from comment_deliveries where comment_id = any($1::uuid[]) and attempt = 1 and state = 'sent'
		`, ids).Scan(&sent); err != nil {
			t.Fatalf("read the sent attempts: %v", err)
		}
		return sent == attempts
	})
	rows, err = pair.database.Pool.Query(ctx, `
		select i.post_id::text, i.state, coalesce(i.receipt_event_id::text, 'none'),
		       coalesce(e.type = 'comment.delivery' and e.payload->>'comment_id' = i.post_id::text
		                and (e.payload->>'attempt')::int = 1, false)
		from delivery_intents i left join events e on e.id = i.receipt_event_id
		where i.post_kind = $2 and i.post_id = any($1::uuid[]) and i.attempt = 1
	`, ids, model.IntentPostMessage)
	if err != nil {
		t.Fatalf("read the owed deliveries' intents: %v", err)
	}
	type settledIntent struct {
		state, receipt string
		attemptReceipt bool
	}
	intents := make(map[string]settledIntent, attempts)
	var intentPost string
	var intent settledIntent
	if _, err := pgx.ForEachRow(rows, []any{&intentPost, &intent.state, &intent.receipt, &intent.attemptReceipt}, func() error {
		intents[intentPost] = intent
		return nil
	}); err != nil {
		t.Fatalf("read the owed deliveries' intents: %v", err)
	}
	var unrelayed []string
	for _, id := range ids {
		if intent, ok := intents[id]; !ok || intent.state != model.IntentSent || !intent.attemptReceipt {
			unrelayed = append(unrelayed, fmt.Sprintf("%s (intent %q, receipt event %s)", id, intent.state, intent.receipt))
		}
	}
	if len(unrelayed) > 0 {
		t.Errorf("%d of the %d owed deliveries have a sent attempt the outbox relay did not make: the relay's settle marks the intent sent under the attempt's receipt; the first: %s",
			len(unrelayed), attempts, strings.Join(unrelayed[:min(len(unrelayed), 3)], ", "))
	}
	repeats := 0
	for _, id := range ids {
		delivery := commentDelivery("owed message "+id, id+":steer")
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
	<-refilled
	var backlog int
	waitUntil(t, time.Minute, "C and D to settle the whole backlog", func() bool {
		planted, settled := backlogSnapshot()
		backlog = planted
		return settled == planted
	})
	var lastSettled time.Time
	if err := pair.database.Pool.QueryRow(ctx, `
		select max(e.created_at) from events e join comments c on e.payload->>'comment_id' = c.id::text
		where e.issue_key = $1 and e.type = 'comment.delivery' and c.body like 'A mention no longer held %'
	`, issue).Scan(&lastSettled); err != nil {
		t.Fatalf("read when the backlog's last attempt settled: %v", err)
	}
	t.Logf("the refilled backlog of %d attempts: the first pass began at %s and settled %d in its %v, the refill ended at %s, %d were settled when the listener was let go, and the last settled at %s, %v after the refill ended",
		backlog, periodRead.Format("15:04:05.000"), firstPassSettled, ended.Sub(periodRead).Round(time.Millisecond), refillUntil.Format("15:04:05.000"),
		settledAtRelease, lastSettled.Format("15:04:05.000"), lastSettled.Sub(refillUntil).Round(time.Millisecond))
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

func roleResumePassEnd(t *testing.T, p *dispatchProcess, dispatched time.Time) time.Time {
	t.Helper()
	for _, line := range p.linesMatching(logLine(leaseRan, "lease", conversations.DeliveryResumeLease)) {
		if at := lineTime(t, line); !at.Before(dispatched) {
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
		select split_part(a.application_name, ' ', 1), a.query_start from pg_locks l join pg_stat_activity a using (pid)
		where a.datname = current_database() and l.locktype = 'advisory' and l.granted and l.objsubid = 2
		  and l.classid = $2::int::oid and l.objid = hashtext($1)::oid
	`, lease, advisorystore.LeaseNamespace).Scan(&tag, &periodRead); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read the backend holding %s: %v", lease, err)
	}
	return tag, periodRead
}

func plantRoleSweepProbe(ctx context.Context, database *store.Store, key string) error {
	_, err := database.Pool.Exec(ctx, `
		with expired as (
			insert into request_keys (login, idempotency_key, request_digest, method, path, created_at)
			values ($1, $2, 'digest', 'POST', '/api/v1/issues', now() - interval '2 days')
		)
		insert into dpop_proofs (jti, htu, expires_at) values ($2, 'https://dispatch.test/', now() - interval '1 hour')
	`, dispatchTestLogin, key)
	return err
}

func roleSweepProbesGone(ctx context.Context, database *store.Store, keys []string) (map[string]bool, error) {
	rows, err := database.Pool.Query(ctx, `
		select k from unnest($2::text[]) as k
		where not exists (select from request_keys where login = $1 and idempotency_key = k)
		  and not exists (select from dpop_proofs where jti = k)
	`, dispatchTestLogin, keys)
	if err != nil {
		return nil, err
	}
	gone, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	set := make(map[string]bool, len(gone))
	for _, key := range gone {
		set[key] = true
	}
	return set, nil
}

func waitRoleSweepProbe(t *testing.T, ctx context.Context, database *store.Store, p *dispatchProcess, name, key string, planted, deadline time.Time) {
	t.Helper()
	testwait.WithinPolling(t, time.Until(deadline), 20*time.Millisecond,
		name+" to delete the expired key and proof "+key+" in a logged pass within two intervals", func() bool {
			gone, err := roleSweepProbesGone(ctx, database, []string{key})
			if err != nil {
				t.Fatalf("read expired key and spent proof %s: %v", key, err)
			}
			if !gone[key] {
				return false
			}
			by, err := roleSweepDeleter([]roleSweeper{{tag: name, proc: p}}, planted, deadline)
			if err != nil {
				t.Fatal(err)
			}
			return by != ""
		})
}

type roleSweeper struct {
	tag  string
	proc *dispatchProcess
}

type roleSweepProbe struct {
	key                         string
	planted, lastSeen, deadline time.Time
	by                          string
	err                         error
}

func roleSweepDeleter(sweepers []roleSweeper, lastSeen, deadline time.Time) (string, error) {
	var by string
	var first time.Time
	for _, sweeper := range sweepers {
		for _, line := range sweeper.proc.linesMatching(logLine(leaseRan, "lease", "suggestion-outcomes")) {
			at, err := parseLineTime(line)
			if err != nil {
				return "", err
			}
			if at.Before(lastSeen.Truncate(time.Millisecond)) || at.After(deadline) {
				continue
			}
			if by == "" || at.Before(first) {
				by, first = sweeper.tag, at
			}
		}
	}
	return by, nil
}

func proveRoleSweepEachInterval(t *testing.T, ctx context.Context, database *store.Store, interval time.Duration, sweepers []roleSweeper) (stopPlanting func(), verdicts <-chan roleSweepProbe) {
	t.Helper()
	stop := make(chan struct{})
	decided := make(chan roleSweepProbe, 64)
	go func() {
		defer close(decided)
		sow := time.NewTicker(interval)
		defer sow.Stop()
		poll := time.NewTicker(50 * time.Millisecond)
		defer poll.Stop()
		var open []roleSweepProbe
		round := 0
		plant := func() {
			round++
			probe := roleSweepProbe{key: fmt.Sprintf("maintenance-expired-%d", round), planted: time.Now()}
			probe.lastSeen, probe.deadline = probe.planted, probe.planted.Add(2*interval)
			if probe.err = plantRoleSweepProbe(ctx, database, probe.key); probe.err != nil {
				decided <- probe
				return
			}
			open = append(open, probe)
		}
		plant()
		planting := stop
		for planting != nil || len(open) > 0 {
			select {
			case <-ctx.Done():
				return
			case <-planting:
				planting = nil
			case <-sow.C:
				if planting != nil {
					plant()
				}
			case <-poll.C:
			}
			if len(open) == 0 {
				continue
			}
			keys := make([]string, 0, len(open))
			for _, probe := range open {
				keys = append(keys, probe.key)
			}
			read := time.Now()
			gone, err := roleSweepProbesGone(ctx, database, keys)
			now := time.Now()
			kept := open[:0]
			for _, probe := range open {
				if gone[probe.key] {
					probe.by, probe.err = roleSweepDeleter(sweepers, probe.lastSeen, probe.deadline)
				} else if err == nil {
					probe.lastSeen = read
				}
				switch {
				case err != nil:
					probe.err = err
					decided <- probe
				case probe.err != nil || probe.by != "" || now.After(probe.deadline):
					decided <- probe
				default:
					kept = append(kept, probe)
				}
			}
			open = kept
		}
	}()
	var once sync.Once
	stopPlanting = func() { once.Do(func() { close(stop) }) }
	t.Cleanup(func() {
		stopPlanting()
		for range decided {
		}
	})
	return stopPlanting, decided
}

type roleStatement struct {
	application, query string
	started            time.Time
}

var roleResumeStatement = regexp.MustCompile(`\b(comment_deliveries|definitions)\b`)

const roleSideQuestionRecord = "side_question_claimed_at = $2"

func sampleRoleStatements(t *testing.T, ctx context.Context, database *store.Store, applications ...string) (stop func() []roleStatement) {
	t.Helper()
	halt := make(chan struct{})
	sampled := make(chan []roleStatement, 1)
	go func() {
		type statementKey struct {
			pid     int32
			started int64
		}
		seen := make(map[statementKey]roleStatement)
		defer func() { sampled <- slices.Collect(maps.Values(seen)) }()
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-halt:
				return
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			rows, err := database.Pool.Query(ctx, `
				select pid, split_part(application_name, ' ', 1), query, query_start from pg_stat_activity
				where datname = current_database() and split_part(application_name, ' ', 1) = any($1) and query_start is not null
			`, applications)
			if err == nil {
				var pid int32
				var statement roleStatement
				_, err = pgx.ForEachRow(rows, []any{&pid, &statement.application, &statement.query, &statement.started}, func() error {
					seen[statementKey{pid, statement.started.UnixNano()}] = statement
					return nil
				})
			}
			if err != nil {
				if ctx.Err() == nil {
					t.Errorf("sample the statements of %v: %v", applications, err)
				}
				return
			}
		}
	}()
	var once sync.Once
	var statements []roleStatement
	stop = func() []roleStatement {
		once.Do(func() {
			close(halt)
			statements = <-sampled
		})
		return statements
	}
	t.Cleanup(func() { stop() })
	return stop
}

func seedWorkerFills(t *testing.T, database *store.Store) []int64 {
	t.Helper()
	textversionstest.SeedIssue(t, database)
	ids := writeKeywordFillComments(t, database, 4)
	owesBM25Counts(t, database)
	return ids
}

type workerFillProgress struct {
	keyword       int64
	kind, id      string
	done, counted bool
}

func (p workerFillProgress) complete(last int64) bool {
	return p.keyword >= last && p.id != "" && p.done && p.counted
}

func readWorkerFillProgress(t *testing.T, database *store.Store) workerFillProgress {
	t.Helper()
	var progress workerFillProgress
	err := database.Pool.QueryRow(t.Context(), `
		select coalesce((select event_id from search_text_versions_fill where id = 1), 0),
		       f.kind, f.id, f.done,
		       exists (select from search_items_bm25_terms where kind = 'comment' and id = $1)
		from search_items_bm25_terms_fill f`, bm25OwedItem).
		Scan(&progress.keyword, &progress.kind, &progress.id, &progress.done, &progress.counted)
	if err != nil {
		t.Fatalf("read both fills' committed progress: %v", err)
	}
	return progress
}

func requireWorkerFillsDone(t *testing.T, database *store.Store, last int64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the keyword cursor to reach %d and the BM25 fill to end with the owed counts", last), func() (workerFillProgress, bool) {
		progress := readWorkerFillProgress(t, database)
		return progress, progress.complete(last)
	})
}

func requireNoRoleFill(t *testing.T, database *store.Store, p *dispatchProcess, tag string) {
	t.Helper()
	if fields := roleLogFields(t, p, roleBootLog); fields["lease_callers"] != "0" {
		t.Fatalf("%s reserved fill callers: %v", tag, fields)
	}
	started := p.startedJobs(t)
	if slices.Contains(started, "keyword fill") || slices.Contains(started, "search counts") {
		t.Fatalf("%s started a fill: %v", tag, started)
	}
	var connections int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity
		where datname = current_database() and application_name = $1`, sessionName(t, p, tag+"/dispatch-leases")).Scan(&connections); err != nil {
		t.Fatal(err)
	}
	if connections != 0 {
		t.Fatalf("%s holds %d lease connections, want none", tag, connections)
	}
	for _, fill := range workerFills {
		if running := p.goroutinesIn(t, functionName(fill)); len(running) != 0 {
			t.Fatalf("%s runs %s:\n%s", tag, functionName(fill), strings.Join(running, "\n\n"))
		}
	}
}

func awaitTwoLoadReadsOfEachFill(t *testing.T, database *store.Store, p *dispatchProcess, tag string) {
	t.Helper()
	seen := map[string][]time.Time{sessionName(t, p, tag): nil, sessionName(t, p, tag+"/dispatch-leases"): nil}
	testwait.Until(t, "the keyword fill and the BM25 fill to read the database load two more times each", func() (map[string][]time.Time, bool) {
		rows, err := database.Pool.Query(t.Context(), `select application_name, max(query_start) from pg_stat_activity
			where datname = current_database() and application_name = any($1)
			  and query = left($2, (select setting::int - 1 from pg_settings where name = 'track_activity_query_size'))
			group by application_name`, slices.Collect(maps.Keys(seen)), textversions.LoadSignalStatement)
		if err != nil {
			t.Fatalf("read when the fills last read the load: %v", err)
		}
		var application string
		var started time.Time
		if _, err := pgx.ForEachRow(rows, []any{&application, &started}, func() error {
			if reads := seen[application]; len(reads) == 0 || started.After(reads[len(reads)-1]) {
				seen[application] = append(reads, started)
			}
			return nil
		}); err != nil {
			t.Fatalf("read when the fills last read the load: %v", err)
		}
		for _, reads := range seen {
			if len(reads) < 3 {
				return seen, false
			}
		}
		return seen, true
	})
}

var workerFills = []any{textversions.Run, search.RunSearchCounts}

func TestAWorkerAloneWritesBothFillsWithoutAPICallers(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 3)
	options := dispatchOptions{SigningKey: multiprocessSigningKey, Env: map[string]string{
		"DISPATCH_PARENT_STATUS_RULE_PROJECTS": "", "DISPATCH_TEXT_FILL_PAUSE_BACKENDS": "8", "DISPATCH_PPROF_PORT": "0",
	}}
	t.Run("worker alone", func(t *testing.T) {
		database := storetest.Open(t)
		ids := seedWorkerFills(t, database)
		worker := startTaggedRole(t, database, "fill-worker-alone", "worker", options)
		worker.waitHealthy(t)
		fields := roleLogFields(t, worker, roleBootLog)
		if fields["roles"] != "worker" || fields["lease_callers"] != strconv.Itoa(store.LeaseCallersFor(workerRole)) {
			t.Errorf("worker's boot inventory is %v; want worker with %d lease callers", fields, store.LeaseCallersFor(workerRole))
		}
		started := worker.startedJobs(t)
		if !slices.Contains(started, "keyword fill") || !slices.Contains(started, "search counts") {
			t.Errorf("worker started %v; want keyword fill and search counts", started)
		}
		requireWorkerFillsDone(t, database, ids[len(ids)-1])
		textversionstest.AwaitRowsUntil(t, database, ids, nil)
		for _, fill := range workerFills {
			if running := worker.goroutinesIn(t, functionName(fill)); len(running) == 0 {
				t.Errorf("the worker's goroutines name no %s, so the same read of a process without the worker role shows nothing", functionName(fill))
			}
		}
		for _, word := range []string{"api,rooms", "rooms"} {
			tag := "fill-beside-" + word
			p := startTaggedRole(t, database, tag, word, options)
			p.waitHealthy(t)
			requireNoRoleFill(t, database, p, tag)
		}
	})
	for _, word := range []string{"api,rooms", "rooms"} {
		t.Run(word+" without worker", func(t *testing.T) {
			database := storetest.Open(t)
			seedWorkerFills(t, database)
			migrateSQL(t, database, `select pg_stat_force_next_flush()`)
			progressReads := func() map[string]int64 {
				return postgresTableStats(t, database, `seq_scan + coalesce(idx_scan, 0)`, []string{"search_text_versions_fill", "search_items_bm25_terms_fill"})
			}
			before := progressReads()
			tag := "fill-before-" + word
			p := startTaggedRole(t, database, tag, word, options)
			p.waitHealthy(t)
			requireNoRoleFill(t, database, p, tag)
			stopToReportStats(t, database, p)
			assertTableStatsUnchanged(t, before, progressReads())
			if progress := readWorkerFillProgress(t, database); progress != (workerFillProgress{}) {
				t.Fatalf("%s wrote fill progress without worker: %+v", word, progress)
			}
		})
	}
}

func startFillDatabaseLoad(t *testing.T, database *store.Store) func() {
	t.Helper()
	cmd := exec.Command(dispatchCopy(t))
	cmd.Env = append(os.Environ(), fillLoadChildEnv+"="+databaseURLOf(t, database))
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = input.Close() })
	child := cmdtest.Start(t, "external database load", cmd)
	child.WaitForOutput(t, "fill database load ready")
	return sync.OnceFunc(func() {
		if _, err := input.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
		child.WaitExit(t, "the release of its transactions")
		if child.Cmd.ProcessState.ExitCode() != 0 {
			t.Fatalf("database load exited with %s:\n%s", child.Cmd.ProcessState, child.Output.String())
		}
	})
}

func requireFillSignal(t *testing.T, database *store.Store, high bool) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("database load above bound: %t", high), func() (int, bool) {
		count, _, err := textversions.ReadLoadSignal(t.Context(), database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		return count, (count >= 8) == high
	})
}

func owesLongBM25Comments(t *testing.T, database *store.Store, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if _, err := database.Pool.Exec(t.Context(), `insert into search_items
				(kind, id, written_at, node_kind, node_id, text, search)
				values ('comment', $1, now(), 'comment', $1, repeat('orchard ', 600), ''::tsvector)`, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.Pool.Exec(t.Context(), `delete from search_items_bm25_terms where kind = 'comment' and id = any($1)`, ids); err != nil {
		t.Fatal(err)
	}
}

func lockBM25Comment(t *testing.T, database *store.Store, id string) (gate pgx.Tx, blocker int32) {
	t.Helper()
	gate, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gate.Rollback(context.Background()) })
	if err := gate.QueryRow(t.Context(), `select pg_backend_pid() from search_items where kind = 'comment' and id = $1 for update`, id).Scan(&blocker); err != nil {
		t.Fatal(err)
	}
	return gate, blocker
}

func awaitBM25BatchBehind(t *testing.T, database *store.Store, blocker int32, tag, first string) {
	t.Helper()
	testwait.Until(t, tag+"'s committed BM25 batch and its next batch blocked on the locked item", func() (string, bool) {
		var id string
		var done, counted, waiting bool
		if err := database.Pool.QueryRow(t.Context(), `select f.id, f.done,
				exists (select from search_items_bm25_terms where kind = 'comment' and id = $3),
				exists (select from pg_stat_activity where datname = current_database()
					and split_part(application_name, ' ', 1) = $2 and query like '%for share of s%' and $1 = any(pg_blocking_pids(pid)))
				from search_items_bm25_terms_fill f`, blocker, tag, first).Scan(&id, &done, &counted, &waiting); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("id=%s done=%t counted=%t waiting=%t", id, done, counted, waiting),
			id == first && !done && counted && waiting
	})
}

func awaitNewLines(p *dispatchProcess, lines ...string) func(*testing.T) {
	had := make([]int, len(lines))
	for i, line := range lines {
		had[i] = len(p.linesMatching(logLine(line)))
	}
	return func(t *testing.T) {
		t.Helper()
		for i, line := range lines {
			testwait.Until(t, fmt.Sprintf("a new line %q", line), func() (int, bool) {
				count := len(p.linesMatching(logLine(line)))
				return count, count > had[i]
			})
		}
	}
}

//nolint:paralleltest // the paused phase observes a child process across the one-second pause sampler.
func TestTheWorkerFillsPauseOnExternalDatabaseLoad(t *testing.T) {
	dispatchSlots.reserve(t, 1)
	const tag = "fill-paused-worker"
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	owesBM25Counts(t, database)
	owesLongBM25Comments(t, database, "bm25-load-01", "bm25-load-02", "bm25-load-03")
	ids := writeKeywordFillComments(t, database, 2000)
	step := keywordFillStepper(t, database, tag)
	gate, blocker := lockBM25Comment(t, database, "bm25-load-02")
	p := startTaggedRole(t, database, tag, "worker", dispatchOptions{
		Env: map[string]string{"DISPATCH_TEXT_FILL_PAUSE_BACKENDS": "8"},
	})
	p.waitHealthy(t)
	left := step.through(t, ids[0])
	awaitBM25BatchBehind(t, database, blocker, tag, "bm25-load-01")
	paused := awaitNewLines(p, keywordPauseLines.Paused, bm25CountsPauseLines.Paused)
	continued := awaitNewLines(p, keywordPauseLines.Continues, bm25CountsPauseLines.Continues)
	release := startFillDatabaseLoad(t, database)
	requireFillSignal(t, database, true)
	testwait.Span(t, 1100*time.Millisecond, "Each fill waits in a batch and acts on its last load read for one second. Past that second its next batch reads the load above.")
	step.release(t)
	if err := gate.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	paused(t)
	before := readWorkerFillProgress(t, database)
	if before.keyword < ids[0] || before.keyword >= ids[len(ids)-1] || before.id == "" || before.done || before.counted {
		t.Fatalf("the fills paused at %+v; want each with a committed batch and work still owed", before)
	}
	if waiting := left + (left - ids[0] + 1); before.keyword > waiting {
		t.Fatalf("the keyword fill paused at cursor %d; want no batch after the one that waited when the load began, which ends at %d", before.keyword, waiting)
	}
	awaitTwoLoadReadsOfEachFill(t, database, p, tag)
	requireFillSignal(t, database, true)
	if after := readWorkerFillProgress(t, database); after != before {
		t.Fatalf("fill progress moved while database load stayed high: before %+v, after %+v", before, after)
	}
	release()
	requireFillSignal(t, database, false)
	continued(t)
	requireWorkerFillsDone(t, database, ids[len(ids)-1])
	textversionstest.AwaitRowsUntil(t, database, ids, nil)
}

const slowAnswersRead = 800 * time.Millisecond

//nolint:paralleltest // the answers read is held past slowAnswersRead on the wall clock while both fills commit.
func TestSlowLocalAnswersDoNotPauseEitherFill(t *testing.T) {
	dispatchSlots.reserve(t, 1)
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `update key_fill_control set paused = true`); err != nil {
		t.Fatalf("pause the key fill, whose batches read comment_deliveries too: %v", err)
	}
	textversionstest.SeedIssue(t, database)
	before := writeKeywordFillComments(t, database, 1)
	owesBM25Counts(t, database)
	leaseConn, err := pgx.Connect(t.Context(), databaseURLOf(t, database))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = leaseConn.Close(context.Background()) }()
	if _, err := leaseConn.Exec(t.Context(), `select pg_advisory_lock($1, hashtext($2))`, advisorystore.LeaseNamespace, search.BM25CountsFillLease); err != nil {
		t.Fatal(err)
	}
	p := startTaggedRole(t, database, "fill-slow-answers", "all", dispatchOptions{
		Env: map[string]string{
			"DISPATCH_TEXT_FILL_PAUSE_BACKENDS": "8",
			"DISPATCH_TEST_LEASE_INTERVAL":      "500ms",
		},
	})
	p.waitHealthy(t)
	textversionstest.AwaitRowsUntil(t, database, before, nil)
	answerGate, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = answerGate.Rollback(context.Background()) }()
	if _, err := answerGate.Exec(t.Context(), `lock table comment_deliveries in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	var blocker int32
	if err := answerGate.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&blocker); err != nil {
		t.Fatal(err)
	}
	answer := make(chan error, 1)
	go func() {
		_, err := p.tryCall(http.MethodGet, "/api/v1/agents/fill-slow-answers/answers", "", http.StatusOK)
		answer <- err
	}()
	pid := testwait.UntilBeforeAnswer(t, "the answers backend to queue on comment_deliveries", "answers read", answer, func() (int32, bool) {
		var pid int32
		if err := database.Pool.QueryRow(t.Context(), `select coalesce((select pid from pg_stat_activity
			where datname = current_database() and split_part(application_name, ' ', 1) = 'fill-slow-answers'
			  and query like '%reached_by_destination%'
			  and $1 = any(pg_blocking_pids(pid))), 0)`, blocker).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		return pid, pid != 0
	})
	testwait.Span(t, slowAnswersRead+300*time.Millisecond, "The child process's pause sampler uses wall time. The backend must have waited beyond slowAnswersRead and the one-second sample cache before new fill work is released.")
	requireFillSignal(t, database, false)
	ids := writeKeywordFillComments(t, database, 4)
	if _, err := leaseConn.Exec(t.Context(), `select pg_advisory_unlock($1, hashtext($2))`, advisorystore.LeaseNamespace, search.BM25CountsFillLease); err != nil {
		t.Fatal(err)
	}
	testwait.WithinPolling(t, 5*time.Second, 10*time.Millisecond, "both fills to write while the answers read is still slow", func() bool {
		return readWorkerFillProgress(t, database).complete(ids[len(ids)-1])
	})
	var stillHeld bool
	if err := database.Pool.QueryRow(t.Context(), `select $1 = any(pg_blocking_pids($2))`, blocker, pid).Scan(&stillHeld); err != nil || !stillHeld {
		t.Fatalf("answers backend %d no longer waits on its holder: %t, %v", pid, stillHeld, err)
	}
	requireFillSignal(t, database, false)
	if err := answerGate.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the held answers read to answer", answer); err != nil {
		t.Fatal(err)
	}
	access := logLine(accesslog.Message, "path", "/api/v1/agents/fill-slow-answers/answers")
	p.awaitLoggedLine(t, access)
	line := p.linesMatching(access)[0]
	took, _ := line.Field("elapsed_ms")
	elapsed, err := strconv.ParseInt(took, 10, 64)
	if err != nil || time.Duration(elapsed)*time.Millisecond <= slowAnswersRead {
		t.Fatalf("the answers access line's elapsed_ms is %d (%v), want more than %s:\n%s", elapsed, err, slowAnswersRead, line.Raw)
	}
}

//nolint:paralleltest // the SIGKILL takeover is held to keywordFillTakeOverWithin.
func TestAWorkerTakesEachFillOfAKilledWorker(t *testing.T) {
	dispatchSlots.reserve(t, 2)
	options := keywordFillFailoverOptions()
	options.Env["DISPATCH_TEST_LEASE_INTERVAL"] = "1s"
	options.Env["DISPATCH_TEXT_FILL_PAUSE_BACKENDS"] = "8"
	t.Run("keyword", func(t *testing.T) {
		database := storetest.Open(t)
		textversionstest.SeedIssue(t, database)
		ids := writeKeywordFillComments(t, database, 4000)
		writes := recordKeywordFillWrites(t, database)
		step := keywordFillStepper(t, database, "fill-take-c")
		c := startTaggedRole(t, database, "fill-take-c", "worker", options)
		c.waitHealthy(t)
		first := keywordFillHolder(t, c)
		left := step.through(t, ids[0])
		if left >= ids[len(ids)-1] {
			t.Fatal("C has no keyword work left at SIGKILL")
		}
		d := startTaggedRole(t, database, "fill-take-d", "worker", options)
		d.waitHealthy(t)
		d.waitForLoggedLine(t, 30*time.Second, keywordFillStandbyLine)
		kept := keywordRowsThrough(t, database, left)
		second := keywordFillHolderAfter(t, d, c.signal(t, syscall.SIGKILL))
		step.release(t)
		textversionstest.AwaitRowsUntil(t, database, ids, nil)
		requireKeywordFillContinuedFrom(t, database, writes(), first, second, left, kept)
		if cursor := textversionstest.Cursor(t, database); cursor <= left {
			t.Fatalf("D left the keyword cursor at %d, not beyond C's %d", cursor, left)
		}
		stopRepairBoot(t, d)
	})
	t.Run("BM25 counts", func(t *testing.T) {
		database := storetest.Open(t)
		seedWorkerFills(t, database)
		if _, err := database.Pool.Exec(t.Context(), `
				delete from search_items where kind = 'comment' and id = $1`, bm25OwedItem); err != nil {
			t.Fatal(err)
		}
		owesLongBM25Comments(t, database, "bm25-take-01", "bm25-take-02")
		if _, err := database.Pool.Exec(t.Context(), `update search_items_bm25_terms_fill set force = true`); err != nil {
			t.Fatal(err)
		}
		gate, blocker := lockBM25Comment(t, database, "bm25-take-02")
		c := startTaggedRole(t, database, "fill-take-c", "worker", options)
		c.waitHealthy(t)
		awaitBM25BatchBehind(t, database, blocker, "fill-take-c", "bm25-take-01")
		var kept string
		if err := database.Pool.QueryRow(t.Context(), `
			select xmin::text from search_items_bm25_terms
			where kind = 'comment' and id = 'bm25-take-01'`).Scan(&kept); err != nil {
			t.Fatalf("read C's committed BM25 count row: %v", err)
		}
		lease := workerTakeover{name: search.BM25CountsFillLease}
		rig := workerTakeoverRig{t: t, database: database}
		if !rig.fillHeld(lease, c, "fill-take-c") {
			t.Fatal("C holds no search-items-fill lease while its BM25 batch is outstanding")
		}
		d := startTaggedRole(t, database, "fill-take-d", "worker", options)
		d.waitHealthy(t)
		d.waitForLoggedLine(t, 30*time.Second, logLine(leaseSkipped, "lease", search.BM25CountsFillLease))
		if !rig.fillHeld(lease, c, "fill-take-c") {
			t.Fatal("C lost the search-items-fill lease before its SIGKILL, so D's takeover would not follow from the kill")
		}
		deadline := c.signal(t, syscall.SIGKILL).Add(keywordFillTakeOverWithin)
		takeover, cancel := context.WithDeadline(testwait.Context(t), deadline)
		defer cancel()
		rig.awaitKilledBackendsGone(takeover, blocker, roleProcessID(t, c), "fill-take-c")
		untilWithin(t, time.Until(deadline), testwait.Poll, fmt.Sprintf("D to resume the BM25 counts fill, which C left at (comment, bm25-take-01), within %v of C's SIGKILL", keywordFillTakeOverWithin), func() (workerFillProgress, bool) {
			return readWorkerFillProgress(t, database), rig.fillHeld(lease, d, "fill-take-d") && rig.sqlBool(`select exists (select from pg_stat_activity
				where datname = current_database() and split_part(application_name, ' ', 1) = 'fill-take-d'
				  and $1 = any(pg_blocking_pids(pid)))`, blocker)
		})
		if err := gate.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		testwait.Until(t, "D to advance BM25 beyond C's cursor to done", func() (workerFillProgress, bool) {
			progress := readWorkerFillProgress(t, database)
			past := progress.kind > "comment" || progress.kind == "comment" && progress.id > "bm25-take-01"
			return progress, progress.done && past
		})
		var counted bool
		if err := database.Pool.QueryRow(t.Context(), `select exists (select from search_items_bm25_terms where kind = 'comment' and id = 'bm25-take-02')`).Scan(&counted); err != nil || !counted {
			t.Fatalf("D did not count the item C left: %t, %v", counted, err)
		}
		var writer string
		if err := database.Pool.QueryRow(t.Context(), `
			select xmin::text from search_items_bm25_terms
			where kind = 'comment' and id = 'bm25-take-01'`).Scan(&writer); err != nil {
			t.Fatalf("read the BM25 count row before C's checkpoint: %v", err)
		}
		if writer != kept {
			t.Errorf("D rewrote the BM25 count row at C's checkpoint: transaction %s became %s; want continuation after (comment, bm25-take-01)",
				kept, writer)
		}
		stopRepairBoot(t, d)
	})
}
