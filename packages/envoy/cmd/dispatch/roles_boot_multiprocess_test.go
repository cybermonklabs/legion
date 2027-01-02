//go:build multiprocess && testhooks

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/oplimit"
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
		leaseCallers := loggedCount(t, fields, "lease_callers")
		wantDemand := rolePoolDemand(t, setting.set, poolRow(t, "pool").Default, leaseCallers)
		if fields["roles"] != setting.set.String() || fields["connections"] != strconv.Itoa(wantDemand) ||
			leaseCallers != store.LeaseCallersFor(setting.set) {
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
		needed := []string{tags[i], store.ListenerApplicationPrefix + id}
		for _, field := range []string{"health", "registry", "eventWakes", "relay"} {
			if row := poolRow(t, field); row.Roles&setting.set != 0 {
				needed = append(needed, rolePoolName(row, tags[i], id))
			}
		}
		if setting.set&workerRole != 0 {
			allowed[store.IndexBuildApplication] = true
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
			jobEventStoreMigrations, jobPushSender, jobEmbedderKeepWarm, jobMeaningVectorPrewarm, jobSearchPagesWarm:
			continue
		}
		if set&job.roles != 0 {
			want = append(want, job.name)
		}
	}
	slices.Sort(want)
	return want
}

var rolePoolsOpenedOnFirstUse = []string{"githubGraphQLBulk", "githubGraphQLTargeted"}

func rolePoolNames(t *testing.T, set roles.Set, tag, id string) []string {
	t.Helper()
	var onFirstUse []string
	for _, field := range rolePoolsOpenedOnFirstUse {
		onFirstUse = append(onFirstUse, poolRow(t, field).Name)
	}
	var names []string
	for _, row := range store.PoolTable() {
		if row.Roles&set != 0 && row.DefaultFor(set) != 0 && !slices.Contains(onFirstUse, row.Name) {
			names = append(names, rolePoolName(row, tag, id))
		}
	}
	return names
}

func rolePoolName(row store.PoolRow, tag, id string) string {
	switch name := row.ApplicationName(); name {
	case "":
		return tag
	case store.ListenerApplicationPrefix:
		return name + id
	case hnswfreeze.ApplicationName:
		return name
	default:
		return tag + "/" + name
	}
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
	`, events.EventsChannel, "dispatch-event-relay")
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
		fields := roleLogFields(t, p, roleBootLog)
		leaseCallers := loggedCount(t, fields, "lease_callers")
		wantDemand := rolePoolDemand(t, workerRole, size, leaseCallers)
		requests := workerAloneRequestPool(t)
		system := size - store.IndexBuildConnections - requests
		if fields["shared"] != strconv.Itoa(size) || fields["shared_requests"] != strconv.Itoa(requests) ||
			fields["shared_system"] != strconv.Itoa(system) || fields["connections"] != strconv.Itoa(wantDemand) {
			t.Errorf("worker %s logged %v, want shared=%d shared_requests=%d shared_system=%d connections=%d", id, fields, size, requests, system, wantDemand)
		}
		var unset store.PoolSizes
		for _, setting := range unset.Settings() {
			row := poolSettingRow(t, setting.Setting)
			if row.Field == "pool" || row.Roles&workerRole == 0 {
				continue
			}
			want := row.Default
			if row.Field == "leases" {
				want = leaseCallers
			}
			if fields[setting.LogKey] != strconv.Itoa(want) {
				t.Errorf("worker %s logged %s=%q, want default %d", id, setting.LogKey, fields[setting.LogKey], want)
			}
		}
		requireWorkerPoolSizes(t, p, requests, system, leaseCallers)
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
				select (select count(*) from event_delivery where id = any($1) and published_at is not null),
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
		demand := rolePoolDemand(t, roomsRole, poolRow(t, "pool").Default, 0)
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

func requireWorkerPoolSizes(t *testing.T, p *dispatchProcess, requests, system, leaseCallers int) {
	t.Helper()
	want := make(map[string]int)
	lanes := make(map[string]int)
	for _, row := range store.PoolTable() {
		label := row.Gauge()
		if workerRole&row.Roles == 0 || label == "" {
			continue
		}
		size := row.Default
		if row.Field == "leases" {
			size = leaseCallers
		}
		switch row.Field {
		case "pool":
			want[store.RequestRolePoolName] = requests
			size = system
		case "rooms", "documentChecks", "roomAppends":
			continue
		case "githubGraphQLBulk", "githubGraphQLTargeted", "indexBuilds":
			lanes[label] = size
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

func loggedCount(t *testing.T, fields map[string]string, key string) int {
	t.Helper()
	count, err := strconv.Atoi(fields[key])
	if err != nil {
		t.Fatalf("the log line's %s=%q is no count: %v", key, fields[key], err)
	}
	return count
}

func poolSettingRow(t *testing.T, setting string) store.PoolRow {
	t.Helper()
	for _, row := range store.PoolTable() {
		if row.Setting == setting {
			return row
		}
	}
	t.Fatalf("the pool table has no row of the setting %s", setting)
	return store.PoolRow{}
}

func rolePoolDemand(t *testing.T, set roles.Set, shared, leaseCallers int) int {
	t.Helper()
	if all := rolePoolsAddUp(roles.All, poolRow(t, "pool").Default, store.LeasePoolSize); all != store.ConnectionsPerProcess {
		t.Fatalf("the pool table's defaults add up to %d connections for every role, want store.ConnectionsPerProcess, %d", all, store.ConnectionsPerProcess)
	}
	return rolePoolsAddUp(set, shared, leaseCallers)
}

func rolePoolsAddUp(set roles.Set, shared, leaseCallers int) int {
	var demand int
	for _, row := range store.PoolTable() {
		if row.Roles&set == 0 {
			continue
		}
		switch row.Field {
		case "pool":
			demand += shared
		case "leases":
			demand += leaseCallers
		case "indexBuilds":
			continue
		default:
			demand += row.Default
		}
	}
	return demand
}

func workerAloneRequestPool(t *testing.T) int {
	t.Helper()
	for _, row := range oplimit.All() {
		if row.Package == "internal/dispatch/store" && row.Name == "sharedPartFloor" {
			floor, err := strconv.Atoi(row.Value)
			if err != nil {
				t.Fatalf("read store's sharedPartFloor %q: %v", row.Value, err)
			}
			return floor
		}
	}
	t.Fatal("store declares no sharedPartFloor among its operating limits")
	return 0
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
	subject := contracts.DispatchIssueSubject(project, project+"-1", "issue.created")
	publication := make(chan *natsgo.Msg, 1)
	if _, err := nc.ChanSubscribe(subject, publication); err != nil {
		t.Fatalf("subscribe to %s: %v", subject, err)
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
