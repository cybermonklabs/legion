package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/readiness"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/envoy/topology"
)

const (
	privateStartOwner  = "olga@example.com"
	privateStartAdmin  = "ada@example.com"
	privateStartMember = "mia@example.com"
)

var (
	comparedLine    = logLine("dispatch: compared the list of private projects with the database before serving")
	notComparedLine = logLine("dispatch: serving without having compared the list of private projects with the database").at("WARNING")
)

type restoredStart struct {
	database *store.Store
	nats     string
	admin    string
	roles    string
	env      map[string]string
}

func newRestoredStart(t *testing.T, keys ...string) restoredStart {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `insert into people (email, member_kind) values ($1, 'full'), ($2, 'full'), ($3, 'full')`,
		privateStartOwner, privateStartAdmin, privateStartMember); err != nil {
		t.Fatalf("seed the people: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee) values ('ONE', 'One', $1)`, privateStartOwner); err != nil {
		t.Fatalf("seed the project: %v", err)
	}
	grant := natsgrant.Dispatch("example-dispatch", natslayout.StoreAccountWords())
	server := testnats.StartGrantedAnonymously(t, testnats.Grant{
		Publish:   testnats.GrantRules{Allow: append(grant.Publish, natsgrant.PrivateProjectsWrite()...), Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	})
	envoybustest.ProvisionStream(t, []string{server.AdminURL}, testnatsstream.Settings{})
	_, js := streamCheckBus(t, server.AdminURL)
	if err := envoybustest.ProvisionPrivateProjects(js, 1); err != nil {
		t.Fatalf("provision the private-projects bucket: %v", err)
	}
	bucket, err := js.KeyValue(topology.PrivateProjectsBucket)
	if err != nil {
		t.Fatalf("open the private-projects bucket: %v", err)
	}
	for _, key := range keys {
		if _, err := bucket.Put(key, fmt.Appendf(nil, "%d committed", time.Now().UnixMicro())); err != nil {
			t.Fatalf("put the key of %s: %v", key, err)
		}
	}
	return restoredStart{database: database, nats: server.URL(), admin: server.AdminURL, roles: roles.All.String()}
}

type firstRequest struct {
	answered chan httpAnswer
	failed   chan error
}

func (s restoredStart) start(t *testing.T, natsURL string) (process *dispatchProcess, first firstRequest) {
	t.Helper()
	env := map[string]string{"DISPATCH_ADMINS": privateStartAdmin, "DISPATCH_ROLES": s.roles}
	maps.Copy(env, s.env)
	process = startDispatchProcessWith(t, databaseURLOf(t, s.database), dispatchOptions{NATSURL: natsURL, SkipProvision: true, Env: env})
	first = firstRequest{answered: make(chan httpAnswer, 1), failed: make(chan error, 1)}
	go func() {
		answer, err := process.trySend(http.MethodGet, "/api/v2/projects/ONE/access", "", asUser(privateStartMember))
		if err != nil {
			first.failed <- err
			return
		}
		first.answered <- answer
	}()
	return process, first
}

func (first firstRequest) require(t *testing.T, process *dispatchProcess, status int) {
	t.Helper()
	select {
	case answer := <-first.answered:
		if answer.status != status {
			t.Fatalf("the first answer to a full member is %d %s, want %d:\n%s", answer.status, answer.body, status, process.Output.String())
		}
		var record struct {
			Project    string `json:"project"`
			Visibility string `json:"visibility"`
		}
		if status == http.StatusNotFound {
			process.requireMissingAnswer(t, "ONE", answer)
		} else if err := json.Unmarshal(answer.body, &record); err != nil || record.Project != "ONE" || record.Visibility != "public" {
			t.Fatalf("the first answer to a full member is %s, want ONE as a public project (%v)", answer.body, err)
		}
		t.Log("Dispatch logged:\n" + strings.Join(process.logLines("private project"), "\n"))
	case err := <-first.failed:
		t.Fatalf("the first request: %v:\n%s", err, process.Output.String())
	case <-process.Exited:
		t.Fatalf("Dispatch exited before it answered:\n%s", process.Output.String())
	}
}

func (p *dispatchProcess) requireReadsAsMissing(t *testing.T, key string) {
	t.Helper()
	p.requireMissingAnswer(t, key, p.send(t, http.MethodGet, "/api/v2/projects/"+key+"/access", "", asUser(privateStartMember)))
}

func (p *dispatchProcess) requireMissingAnswer(t *testing.T, key string, answer httpAnswer) {
	t.Helper()
	missing := p.send(t, http.MethodGet, "/api/v2/projects/NOSUCH/access", "", asUser(privateStartMember))
	if answer.status != missing.status || answer.status != http.StatusNotFound || string(answer.body) != string(missing.body) {
		t.Fatalf("%s reads as %d %s, want the answer for a project that does not exist, %d %s", key, answer.status, answer.body, missing.status, missing.body)
	}
}

func (p *dispatchProcess) waited(t *testing.T, want lineWant) time.Duration {
	t.Helper()
	p.awaitLoggedLine(t, want)
	lines := p.linesMatching(want)
	if len(lines) != 1 {
		t.Fatalf("the process logged %d lines of %s, want one:\n%s", len(lines), want, p.Output.String())
	}
	value, found := lines[0].Field("waited_ms")
	if !found {
		t.Fatalf("no waited_ms on %q", lines[0].Raw)
	}
	waited, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		t.Fatalf("read %q: %v", lines[0].Raw, err)
	}
	return time.Duration(waited) * time.Millisecond
}

func (s restoredStart) awaitRegistered(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "Dispatch to register", func() bool {
		var registered int
		if err := s.database.Pool.QueryRow(t.Context(), `select count(*) from server_processes`).Scan(&registered); err != nil {
			t.Fatalf("read the registry: %v", err)
		}
		return registered == 1
	})
}

func TestAStartComparesThePrivateProjectsFirst(t *testing.T) {
	t.Parallel()
	t.Run("a project made private since the backup", func(t *testing.T) {
		t.Parallel()
		restored := newRestoredStart(t, "ONE")
		process, first := restored.start(t, restored.nats)
		first.require(t, process, http.StatusNotFound)
		process.requireReadsAsMissing(t, "ONE")
		process.waited(t, comparedLine)
		process.awaitLoggedLine(t, process.listeningWant())
		if compared, listening := process.logIndex(comparedLine), process.logIndex(process.listeningWant()); listening < compared {
			t.Errorf("Dispatch logged that it listens at line %d, before the comparison's line %d:\n%s", listening, compared, process.Output.String())
		}
	})
	t.Run("a process of the api role alone", func(t *testing.T) {
		t.Parallel()
		restored := newRestoredStart(t, "ONE")
		restored.roles = apiRole.String()
		process, first := restored.start(t, restored.nats)
		first.require(t, process, http.StatusNotFound)
		process.waited(t, comparedLine)
	})
	t.Run("the list's connection comes up after the rest of the start", func(t *testing.T) {
		t.Parallel()
		restored := newRestoredStart(t, "ONE")
		relay := holdConnectionNamed(t, restored.nats, "dispatch-private-projects")
		process, first := restored.start(t, relay.url)
		restored.awaitRegistered(t)
		testwait.Receive(t, "the list's connection to come up", relay.reached)
		select {
		case <-time.After(2 * time.Second):
		case early := <-first.answered:
			t.Fatalf("Dispatch answered %d %s before the list's connection came up", early.status, early.body)
		}
		relay.release()
		first.require(t, process, http.StatusNotFound)
		process.waited(t, comparedLine)
	})
	t.Run("a project created since the backup", func(t *testing.T) {
		t.Parallel()
		restored := newRestoredStart(t, "LOST")
		process, first := restored.start(t, restored.nats)
		first.require(t, process, http.StatusOK)
		process.requireReadsAsMissing(t, "LOST")
		created := process.send(t, http.MethodPost, "/api/v1/projects", `{"key":"LOST","name":"Mine now"}`, asUser(privateStartMember))
		var refusal struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(created.body, &refusal); err != nil || created.status != http.StatusConflict || refusal.Code != "PROJECT_EXISTS" {
			t.Errorf("a full member's create of LOST = %d %s, want 409 PROJECT_EXISTS", created.status, created.body)
		}
		if answer := process.send(t, http.MethodGet, "/api/v2/projects/LOST/access", "", asUser(privateStartAdmin)); answer.status != http.StatusOK {
			t.Errorf("the administrator who owns LOST reads %d %s, want 200", answer.status, answer.body)
		}
	})
}

func TestAStartThatCannotCompareThePrivateProjectsServes(t *testing.T) {
	t.Parallel()
	const limit = privateProjectsWait
	t.Run("the project's lock is held", func(t *testing.T) {
		t.Parallel()
		restored := newRestoredStart(t, "ONE")
		tx, err := restored.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) })
		if err := store.LockOwner(t.Context(), tx, store.ProjectOwner("ONE")); err != nil {
			t.Fatalf("hold the project's lock: %v", err)
		}
		process, first := restored.start(t, restored.nats)
		first.require(t, process, http.StatusOK)
		if waited := process.waited(t, notComparedLine); waited < limit {
			t.Errorf("Dispatch waited %s for a repair that could not be stored, want %s", waited, limit)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatalf("let the lock go: %v", err)
		}
		testwait.Eventually(t, "the project to turn private once its lock is free", func() bool {
			return process.send(t, http.MethodGet, "/api/v2/projects/ONE/access", "", asUser(privateStartMember)).status == http.StatusNotFound
		})
	})
	t.Run("the preparation of another project fails", func(t *testing.T) {
		t.Parallel()
		restored := newRestoredStart(t, "ONE")
		migrateSQL(t, restored.database, `insert into projects (key, name, default_assignee, visibility) values ('TWO', 'Two', $1, 'private')`, privateStartOwner)
		migrateSQL(t, restored.database, `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
			values ('TWO', $1, 'committed', $2, now())`, time.Now().UnixMicro(), privateStartOwner)
		migrateRefuseWrite(t, restored.database, "project_privacy_preparations", "insert", "new.project_key = 'TWO'")
		process, first := restored.start(t, restored.nats)
		first.require(t, process, http.StatusNotFound)
		if waited := process.waited(t, notComparedLine); waited < limit {
			t.Errorf("Dispatch waited %s for a preparation that could not be stored, want %s", waited, limit)
		}
		process.awaitLinesQueuedSoFar(t)
		if lines := process.linesMatching(comparedLine); len(lines) != 0 {
			t.Errorf("Dispatch says that it compared the list without TWO's preparation:\n%s", rawLines(lines))
		}
		waitsFor := func() []string {
			answer := process.send(t, http.MethodGet, "/api/v2/projects/TWO/access", "", asUser(privateStartOwner))
			var record struct {
				Closing *struct {
					Missing []string `json:"missing"`
				} `json:"closing"`
			}
			if err := json.Unmarshal(answer.body, &record); err != nil || answer.status != http.StatusOK || record.Closing == nil {
				t.Fatalf("the owner of TWO reads %d %s, want a project that is going private (%v)", answer.status, answer.body, err)
			}
			return record.Closing.Missing
		}
		if missing := waitsFor(); !slices.Equal(missing, []string{"Envoy"}) {
			t.Errorf("TWO, whose key is lost, waits for %v, want Envoy", missing)
		}
		migrateSQL(t, restored.database, `drop trigger refuse_migrate_write on project_privacy_preparations`)
		testwait.Eventually(t, "TWO's new preparation once the database takes it", func() bool { return len(waitsFor()) == 0 })
		if newest := migrateRead[string](t, restored.database, `select state from project_privacy_preparations
			where project_key = 'TWO' order by revision desc limit 1`); newest != "preparing" {
			t.Errorf("TWO's newest switch is %s, want preparing", newest)
		}
	})
	for _, row := range []struct{ name, operatorMade string }{
		{"NATS has no list", ""},
		{"NATS has no list, and Dispatch makes no store", "1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			restored := newRestoredStart(t)
			restored.env = map[string]string{envoybus.StreamsOperatorMadeEnvVar: row.operatorMade}
			_, js := streamCheckBus(t, restored.admin)
			if err := js.DeleteKeyValue(topology.PrivateProjectsBucket); err != nil {
				t.Fatalf("delete the bucket: %v", err)
			}
			process, first := restored.start(t, restored.nats)
			first.require(t, process, http.StatusOK)
			if waited := process.waited(t, notComparedLine); waited >= limit {
				t.Errorf("Dispatch waited %s for a list NATS does not have, want less than %s", waited, limit)
			}
		})
	}
	t.Run("NATS falls silent as the list's connection comes up", func(t *testing.T) {
		t.Parallel()
		restored := newRestoredStart(t, "ONE")
		proxy := testnats.StartProxy(t, restored.nats)
		asked := proxy.Withhold("$JS.API.STREAM.INFO.KV_"+topology.PrivateProjectsBucket, "")
		process, first := restored.start(t, proxy.URL())
		testwait.Receive(t, "the list's connection to ask for its bucket", asked.Held())
		proxy.Freeze()
		restored.awaitRegistered(t)
		first.require(t, process, http.StatusOK)
		if waited := process.waited(t, notComparedLine); waited < limit || waited > limit+time.Second {
			t.Errorf("Dispatch waited %s for a silent NATS, want %s", waited, limit)
		}
	})
}

func TestTheWaitForTheComparisonIsTheShorterOfTheTwoBounds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		bound, want time.Duration
	}{
		{"no test bound", 0, 5 * time.Second},
		{"a shorter test bound", time.Second, time.Second},
		{"a longer test bound", time.Minute, 5 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				state := &startupState{
					boot: bootConfig{NATSConnectTimeout: row.bound}, ctx: t.Context(),
					privateProjectsCompared: make(chan error),
				}
				started := time.Now()
				state.awaitPrivateProjects()
				if waited := time.Since(started); waited != row.want {
					t.Errorf("the start waited %s, want %s", waited, row.want)
				}
			})
		})
	}
}

func TestAStartStoppedDuringTheComparisonServesNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		migrateStep bool
		serving     string
	}{
		{"without the migrate step", false, "dispatch: listening"},
		{"with it", true, "dispatch: readiness gate opened"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			restored := newRestoredStart(t, "ONE")
			if row.migrateStep {
				restored.env = stepEnvironment(t, restored.database)
				releaseResult(t, restored.env, 0, "", "migrate")
			}
			relay := holdConnectionNamed(t, restored.nats, "dispatch-private-projects")
			process, first := restored.start(t, relay.url)
			testwait.Receive(t, "the list's connection to come up", relay.reached)
			restored.awaitRegistered(t)
			time.Sleep(500 * time.Millisecond)
			if err := process.Cmd.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatalf("stop Dispatch: %v", err)
			}
			<-process.Exited
			for _, want := range []lineWant{comparedLine, notComparedLine} {
				if lines := process.linesMatching(want); len(lines) != 0 {
					t.Fatalf("control: the stop came after the wait:\n%s", rawLines(lines))
				}
			}
			if lines := process.linesMatching(logLine(row.serving)); len(lines) != 0 {
				t.Errorf("Dispatch served without the comparison and without its line:\n%s", rawLines(lines))
			}
			select {
			case answer := <-first.answered:
				if answer.status == http.StatusOK {
					t.Errorf("a full member reads %s", answer.body)
				}
			case <-first.failed:
			}
		})
	}
}

func TestAStopAfterTheComparisonServesNothing(t *testing.T) {
	t.Parallel()
	t.Run("without the migrate step", func(t *testing.T) {
		t.Parallel()
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		waiting, err := net.Dial("tcp", listener.Addr().String())
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		t.Cleanup(func() { _ = waiting.Close() })
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		server := &http.Server{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("Dispatch served a request") })}
		t.Cleanup(func() { _ = server.Close() })
		_, _ = io.WriteString(waiting, "GET / HTTP/1.1\r\nHost: dispatch\r\n\r\n")
		startServing(ctx, cancel, server, listener)
		turnedAway := make(chan error, 1)
		go func() {
			_, err := waiting.Read(make([]byte, 1))
			turnedAway <- err
		}()
		if err := testwait.Receive(t, "the client that waits at the port to be turned away", turnedAway); err == nil {
			t.Error("Dispatch answered the client")
		}
	})
	for _, row := range []struct {
		name string
		stop bool
	}{
		{"with it", true},
		{"with it, and no stop", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			build := readiness.Build{ReleaseBuild: "startup-gate"}
			release := releasePassEnv{
				Database: database, Build: build.ReleaseBuild, WebDistDir: t.TempDir(), DashboardTimeout: dashboardPublishTimeout,
				DecisionStep: docs.NewDecisionStep(database, build.ReleaseBuild, nil),
			}
			for _, pass := range releasePasses {
				if err := pass.run(t.Context(), release); err != nil {
					t.Fatalf("run the release pass %s: %v", pass.Name, err)
				}
			}
			report, err := readiness.Check(t.Context(), database.Pool, build)
			if err != nil {
				t.Fatal(err)
			}
			if !report.Ready() {
				t.Fatalf("the release's prerequisites are missing: %v", report.Missing)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			gate := newReadinessGate(http.NotFoundHandler())
			go gate.poll(ctx, database.Pool, build)
			testwait.Receive(t, "the release's prerequisites", gate.prerequisites)
			if row.stop {
				cancel()
			}
			opened := gate.openAfterRegistration(ctx, http.NotFoundHandler())
			testwait.Receive(t, "the readiness poll to end", gate.pollDone)
			if served := gate.served.Load() != nil; opened == row.stop || served == row.stop {
				t.Errorf("the readiness gate opened: %t, and it serves: %t, want %t", opened, served, !row.stop)
			}
		})
	}
}

type namedConnectionHold struct {
	url     string
	reached <-chan struct{}
	release func()
}

func holdConnectionNamed(t *testing.T, target, name string) namedConnectionHold {
	t.Helper()
	server, err := url.Parse(target)
	if err != nil {
		t.Fatalf("read the NATS URL %s: %v", target, err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	reached, released := make(chan struct{}), make(chan struct{})
	reach, release := sync.OnceFunc(func() { close(reached) }), sync.OnceFunc(func() { close(released) })
	t.Cleanup(func() {
		reach()
		release()
		_ = listener.Close()
	})
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go relayHeld(client, server.Host, name, reach, released)
		}
	}()
	relayed := *server
	relayed.Host = listener.Addr().String()
	return namedConnectionHold{url: relayed.String(), reached: reached, release: release}
}

func relayHeld(client net.Conn, target, name string, reach func(), released <-chan struct{}) {
	defer client.Close()
	upstream, err := net.Dial("tcp", target)
	if err != nil {
		return
	}
	defer upstream.Close()
	go func() {
		_, _ = io.Copy(client, upstream)
		_ = client.Close()
	}()
	reader := bufio.NewReader(client)
	connect, err := reader.ReadString('\n')
	if err != nil {
		return
	}
	if strings.Contains(connect, name) {
		reach()
		<-released
	}
	if _, err := io.WriteString(upstream, connect); err == nil {
		_, _ = io.Copy(upstream, reader)
	}
}
