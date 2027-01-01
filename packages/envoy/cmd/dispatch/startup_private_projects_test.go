package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	env := map[string]string{"DISPATCH_ADMINS": privateStartAdmin, "DISPATCH_PPROF_PORT": "0", "DISPATCH_ROLES": s.roles}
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

func (p *dispatchProcess) awaitTheWaitForTheComparison(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the start to wait for the comparison of the private projects", func() (*cmdtest.LockedBuffer, bool) {
		return p.Output, len(p.goroutinesIn(t, functionName((*startupState).awaitPrivateProjects))) != 0
	})
}

func (p *dispatchProcess) requireComparedBeforeItListens(t *testing.T) {
	t.Helper()
	p.awaitLoggedLine(t, p.listeningWant())
	if compared, listening := p.logIndex(comparedLine), p.logIndex(p.listeningWant()); listening < compared {
		t.Errorf("Dispatch logged that it listens at line %d, before the comparison's line %d:\n%s", listening, compared, p.Output.String())
	}
}

func (first firstRequest) require(t *testing.T, process *dispatchProcess, status int) {
	t.Helper()
	select {
	case answer := <-first.answered:
		if answer.status != status {
			t.Fatalf("the first answer to a full member is %d %s, want %d:\n%s", answer.status, answer.body, status, process.Output.String())
		}
		t.Log("Dispatch logged:\n" + process.Output.Lines("private project"))
	case err := <-first.failed:
		t.Fatalf("the first request: %v:\n%s", err, process.Output.String())
	case <-process.Exited:
		t.Fatalf("Dispatch exited before it answered:\n%s", process.Output.String())
	}
}

func (p *dispatchProcess) requireReadsAsMissing(t *testing.T, key string) {
	t.Helper()
	path := func(key string) string { return "/api/v2/projects/" + key + "/access" }
	missing := p.send(t, http.MethodGet, path("NOSUCH"), "", asUser(privateStartMember))
	answer := p.send(t, http.MethodGet, path(key), "", asUser(privateStartMember))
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

func TestASwitchToPrivateAnswersOnceEnvoysListHoldsTheProject(t *testing.T) {
	t.Parallel()
	restored := newRestoredStart(t)
	restored.env = map[string]string{"DISPATCH_PRIVATE_SWITCH": "ONE"}
	process, first := restored.start(t, restored.nats)
	first.require(t, process, http.StatusOK)
	answer := process.send(t, http.MethodPut, "/api/v2/projects/ONE/access", `{"visibility":"private"}`, asUser(privateStartAdmin))
	answered := time.Now()
	if answer.status != http.StatusOK {
		t.Fatalf("the switch answers %d %s, want 200:\n%s", answer.status, answer.body, process.Output.String())
	}
	process.requireReadsAsMissing(t, "ONE")
	_, js := streamCheckBus(t, restored.admin)
	bucket, err := js.KeyValue(topology.PrivateProjectsBucket)
	if err != nil {
		t.Fatalf("open the private-projects bucket: %v", err)
	}
	key, err := bucket.Get("ONE")
	if err != nil {
		t.Fatalf("the switch answered 200, and the bucket holds no key of ONE: %v", err)
	}
	if stood := answered.Sub(key.Created()); stood < 3*time.Second {
		t.Errorf("the switch answered %s after its key was written, want 3s, in which each listener reads it", stood)
	}
}

func TestASwitchToPrivateIsAnsweredWithoutTheList(t *testing.T) {
	t.Parallel()
	switchTo := func(t *testing.T, process *dispatchProcess) (httpAnswer, time.Duration) {
		t.Helper()
		sent := time.Now()
		answer := process.send(t, http.MethodPut, "/api/v2/projects/ONE/access", `{"visibility":"private"}`, asUser(privateStartOwner))
		return answer, time.Since(sent)
	}
	t.Run("Dispatch runs without NATS", func(t *testing.T) {
		t.Parallel()
		restored := newRestoredStart(t)
		restored.env = map[string]string{"DISPATCH_PRIVATE_SWITCH": "ONE"}
		process, first := restored.start(t, "")
		first.require(t, process, http.StatusOK)
		if answer, _ := switchTo(t, process); answer.status != http.StatusOK {
			t.Errorf("the switch answers %d %s, want 200", answer.status, answer.body)
		}
		process.requireReadsAsMissing(t, "ONE")
	})
	t.Run("NATS is silent", func(t *testing.T) {
		t.Parallel()
		restored := newRestoredStart(t)
		restored.env = map[string]string{"DISPATCH_PRIVATE_SWITCH": "ONE"}
		proxy := testnats.StartProxy(t, restored.nats)
		process, first := restored.start(t, proxy.URL())
		first.require(t, process, http.StatusOK)
		proxy.Freeze()
		answer, took := switchTo(t, process)
		if answer.status != http.StatusConflict || answer.code() != "PRIVATE_LIST_BEHIND" || took < 10*time.Second {
			t.Errorf("the switch answers %d %s after %s, want 409 PRIVATE_LIST_BEHIND after 10s", answer.status, answer.body, took)
		}
		process.requireReadsAsMissing(t, "ONE")
		proxy.Restore()
		_, js := streamCheckBus(t, restored.admin)
		bucket, err := js.KeyValue(topology.PrivateProjectsBucket)
		if err != nil {
			t.Fatalf("open the private-projects bucket: %v", err)
		}
		testwait.Eventually(t, "the bucket to hold ONE with no further switch", func() bool {
			_, err := bucket.Get("ONE")
			return err == nil
		})
		if answer, _ := switchTo(t, process); answer.status != http.StatusOK {
			t.Errorf("the switch sent once more answers %d %s, want 200", answer.status, answer.body)
		}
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
		process.requireComparedBeforeItListens(t)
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
		process.awaitTheWaitForTheComparison(t)
		if lines := process.linesMatching(process.listeningWant()); len(lines) != 0 {
			t.Fatalf("Dispatch listens before the list's connection came up:\n%s", rawLines(lines))
		}
		relay.release()
		first.require(t, process, http.StatusNotFound)
		process.waited(t, comparedLine)
		process.requireComparedBeforeItListens(t)
	})
	t.Run("the change planner starts once the comparison ended", func(t *testing.T) {
		t.Parallel()
		plannerLine := logLine("dispatch: the agent process started")
		restored := newRestoredStart(t, "ONE")
		restored.env = decisionEnvironment(anthropicGroup(commandBarModel, nil))
		relay := holdConnectionNamed(t, restored.nats, "dispatch-private-projects")
		process, first := restored.start(t, relay.url)
		restored.awaitRegistered(t)
		select {
		case <-time.After(500 * time.Millisecond):
		case early := <-first.answered:
			t.Fatalf("Dispatch answered %d %s before the list's connection came up", early.status, early.body)
		}
		if early := process.linesMatching(plannerLine); len(early) != 0 {
			t.Fatalf("the change planner started before the list of private projects was compared: %s", rawLines(early))
		}
		relay.release()
		first.require(t, process, http.StatusNotFound)
		testwait.Eventually(t, "the change planner to start", func() bool { return process.loggedLine(plannerLine) })
		if planner, compared := process.loggedLineAt(t, plannerLine), process.loggedLineAt(t, comparedLine); planner.Before(compared) {
			t.Errorf("the change planner started at %s, before the comparison ended at %s", planner, compared)
		}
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

func TestARoomsProcessFollowsPrivateProjectsWithoutNotifications(t *testing.T) {
	t.Parallel()
	restored := newRestoredStart(t)
	if _, err := restored.database.Pool.Exec(t.Context(), `update projects set owner = $1 where key = 'ONE'`, privateStartOwner); err != nil {
		t.Fatal(err)
	}
	if _, err := restored.database.Pool.Exec(t.Context(), `drop trigger events_notify on events; drop trigger search_items_queue_notify on search_items_queue`); err != nil {
		t.Fatal(err)
	}
	process := startDispatchProcessWith(t, databaseURLOf(t, restored.database), dispatchOptions{
		NATSURL: restored.nats, SkipProvision: true,
		Env: map[string]string{"DISPATCH_ADMINS": privateStartAdmin, "DISPATCH_ROLES": roomsRole.String()},
	})
	process.WaitForOutput(t, "dispatch: the private-projects bucket holds the private projects")
	_, js := streamCheckBus(t, restored.admin)
	list, err := js.KeyValue(topology.PrivateProjectsBucket)
	if err != nil {
		t.Fatal(err)
	}
	for n := range 6 {
		visibility := model.ProjectPrivate
		if n%2 == 1 {
			visibility = model.ProjectPublic
		}
		tx, err := restored.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := access.SetVisibility(t.Context(), tx, events.NewBroker(), "ONE", visibility, model.Actor{Kind: "user", ID: privateStartOwner}); err != nil {
			_ = tx.Rollback(t.Context())
			t.Fatal(err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		at := time.Now()
		testwait.Until(t, fmt.Sprintf("switch %d to %s to reach the private-projects list", n+1, visibility), func() (string, bool) {
			_, err := list.Get("ONE")
			if err != nil && !errors.Is(err, natsgo.ErrKeyNotFound) {
				t.Fatal(err)
			}
			return fmt.Sprintf("the list holds ONE = %t", err == nil), (err == nil) == (visibility == model.ProjectPrivate)
		})
		if took := time.Since(at); took > 3*time.Second {
			t.Fatalf("switch %d to %s reached the private-projects list after %v, want at most 3s", n+1, visibility, took)
		}
	}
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
		relay := holdConnectionNamed(t, proxy.URL(), "dispatch-private-projects")
		go func() {
			<-relay.reached
			proxy.Freeze()
		}()
		process, first := restored.start(t, relay.url)
		first.require(t, process, http.StatusOK)
		if waited := process.waited(t, notComparedLine); waited < limit || waited > limit+time.Second {
			t.Errorf("Dispatch waited %s for a silent NATS, want %s", waited, limit)
		}
	})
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
			process.awaitTheWaitForTheComparison(t)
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
	t.Run("with it", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		gate := newReadinessGate(http.NotFoundHandler())
		gate.poll(ctx, nil, readiness.Build{})
		if gate.openAfterRegistration(ctx, http.NotFoundHandler()) || gate.served.Load() != nil {
			t.Error("the readiness gate opened")
		}
	})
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
