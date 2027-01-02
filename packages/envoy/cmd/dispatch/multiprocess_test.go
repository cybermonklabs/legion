//go:build multiprocess && testhooks

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	pairApplicationA = "dispatch-pair-a"
	pairApplicationB = "dispatch-pair-b"
)

func (p *dispatchPair) startNamed(t *testing.T, env map[string]string, settleA, settleB time.Duration) {
	t.Helper()
	p.a = p.startProcessSettling(t, namedApplication(env, pairApplicationA), settleA)
	p.b = p.startProcessSettling(t, namedApplication(env, pairApplicationB), settleB)
	p.a.waitHealthy(t)
	p.b.waitHealthy(t)
}

func (p *dispatchPair) startEach(t *testing.T, envA, envB map[string]string) {
	t.Helper()
	p.a = p.startProcess(t, envA)
	p.b = p.startProcess(t, envB)
	p.a.waitHealthy(t)
	p.b.waitHealthy(t)
}

func (p *dispatchProcess) kill(t *testing.T) {
	t.Helper()
	if err := p.Cmd.Process.Kill(); err != nil {
		t.Fatalf("kill the process: %v", err)
	}
	<-p.Exited
}

func startPair(t *testing.T, env map[string]string) *dispatchPair {
	t.Helper()
	pair := newPair(t)
	pair.start(t, env)
	return pair
}

type feedEvent struct {
	eventType string
	data      string
}

func (p *dispatchProcess) openEventFeed(t *testing.T) <-chan feedEvent {
	t.Helper()
	conn := p.openLiveEvents(t)
	events := make(chan feedEvent, 256)
	go func() {
		defer close(events)
		for {
			var frame struct {
				Type  string          `json:"type"`
				Event json.RawMessage `json:"event"`
			}
			if err := conn.ReadJSON(&frame); err != nil {
				return
			}
			if frame.Type != "event" {
				continue
			}
			var event struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal(frame.Event, &event); err != nil {
				return
			}
			events <- feedEvent{eventType: event.Type, data: string(frame.Event)}
		}
	}()
	return events
}

func servingProcess(editor *docstest.Peer) string {
	return editor.UpgradeHeader.Get("X-Dispatch-Process")
}

func authenticateEditor(t *testing.T, editor *docstest.Peer) string {
	t.Helper()
	scope, err := editor.Authenticate(strconv.Itoa(pmdoc.SchemaVersion()), 10*time.Second)
	if err != nil {
		t.Fatalf("authenticate the editor: %v", err)
	}
	return scope
}

func (p *dispatchProcess) residentRooms(t *testing.T) []string {
	t.Helper()
	rooms, err := p.tryResidentRooms(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return rooms
}

func (p *dispatchProcess) tryResidentRooms(ctx context.Context) ([]string, error) {
	answer, err := p.tryCallWithin(ctx, http.MethodGet, "/api/v1/artifacts/_test/rooms", "", http.StatusOK)
	if err != nil {
		return nil, err
	}
	var listed struct {
		Rooms []string `json:"rooms"`
	}
	if err := json.Unmarshal(answer, &listed); err != nil {
		return nil, answerError{fmt.Errorf("decode the resident rooms: %w: %s", err, answer)}
	}
	return listed.Rooms, nil
}

func (p *dispatchProcess) roomCounters(t *testing.T, artifactID string) docs.RoomCounters {
	t.Helper()
	answer := p.call(t, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/_test/room-counters", "", http.StatusOK)
	var counters docs.RoomCounters
	if err := json.Unmarshal(answer, &counters); err != nil {
		t.Fatalf("decode the room counters: %v: %s", err, answer)
	}
	return counters
}

func (p *dispatchProcess) holdPersistence(t *testing.T, artifactID string, duration time.Duration) {
	t.Helper()
	p.call(t, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/_test/hold-persistence",
		fmt.Sprintf(`{"duration":%q}`, duration.String()), http.StatusNoContent)
}

func (p *dispatchProcess) holdPersistenceUntilRelease(t *testing.T, artifactID string) {
	t.Helper()
	bound := time.Duration(math.MaxInt64)
	if end, bounded := testwait.GiveUpAt(t); bounded {
		bound = time.Until(end)
	}
	p.holdPersistence(t, artifactID, bound)
}

func (p *dispatchProcess) releasePersistenceHold(t *testing.T, artifactID string) {
	t.Helper()
	p.call(t, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/_test/hold-persistence", `{"release":true}`, http.StatusNoContent)
}

func liveWritePausePath(artifactID string, point docs.LiveWritePausePoint) string {
	return "/api/v1/artifacts/" + artifactID + "/_test/live-write-pauses/" + string(point)
}

func (p *dispatchProcess) armLiveWritePause(t *testing.T, artifactID string, point docs.LiveWritePausePoint) {
	t.Helper()
	p.call(t, http.MethodPut, liveWritePausePath(artifactID, point), "", http.StatusNoContent)
}

func (p *dispatchProcess) awaitLiveWriteParked(t *testing.T, artifactID string, point docs.LiveWritePausePoint) {
	t.Helper()
	wait := testwait.UntilGiveUp(t)
	answer := p.call(t, http.MethodGet, liveWritePausePath(artifactID, point)+"?wait="+wait.String(), "", http.StatusOK)
	var parked struct {
		Parked bool `json:"parked"`
	}
	if err := json.Unmarshal(answer, &parked); err != nil {
		t.Fatalf("decode the live write pause: %v: %s", err, answer)
	}
	if !parked.Parked {
		t.Fatalf("no live write of %s parked at %s in the %v the shared wait had left:\n%s", artifactID, point, wait.Round(time.Second), p.Output.String())
	}
}

func (p *dispatchProcess) releaseLiveWritePause(t *testing.T, artifactID string, point docs.LiveWritePausePoint) bool {
	t.Helper()
	answer := p.call(t, http.MethodDelete, liveWritePausePath(artifactID, point), "", http.StatusOK)
	var released struct {
		Parked bool `json:"parked"`
	}
	if err := json.Unmarshal(answer, &released); err != nil {
		t.Fatalf("decode the live write release: %v: %s", err, answer)
	}
	return released.Parked
}

func (p *dispatchProcess) pollBehindHorizon(t *testing.T, what string, condition func() bool) {
	t.Helper()
	horizontest.NewWatch(t, p.stallWarnings(), p.database, horizontest.Dialed(p.databaseURL)).
		Poll(t, what, p.Output.String, condition)
}

func TestALiveStreamOnOneProcessCarriesTheOtherProcessesEvent(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, nil)
	project := uniqueProjectKey(t, "XPR")
	pair.a.createProject(t, project, "Cross process")

	events := pair.a.openEventFeed(t)
	key, _ := pair.b.createIssueIn(t, project, "Created on the other process", "spec")

	pair.a.pollBehindHorizon(t, "the issue B created, on the feed A holds", func() bool {
		for {
			select {
			case event, open := <-events:
				if !open {
					t.Fatalf("the feed A held closed before B's event arrived:\n%s", pair.a.Output.String())
				}
				if event.eventType == "issue.created" && strings.Contains(event.data, `"`+key+`"`) {
					return true
				}
			default:
				return false
			}
		}
	})
}

//carry:part outbox_sessions_multiprocess_test.go

const (
	outboxRoleLane   = "multiprocess-outbox"
	outboxRoleHolder = "ses_multiprocess_outbox"
)

func TestTheOutboxPublishesEachEventOnceAcrossBothProcesses(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, nil)
	rig := newSessionRig(t, pair.nats)
	conn := rig.conn
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream context: %v", err)
	}
	head := streamHead(t, js)

	forwards := make(chan contracts.Envelope, 256)
	holderSub, err := conn.Subscribe(contracts.LegacyAgentSubject(outboxRoleHolder), func(msg *natsgo.Msg) {
		var item contracts.Envelope
		if err := json.Unmarshal(msg.Data, &item); err == nil && strings.HasPrefix(item.DedupeKey, contracts.RoleForwardDedupePrefix) {
			forwards <- item
		}
	})
	if err != nil {
		t.Fatalf("subscribe the role's holder: %v", err)
	}
	t.Cleanup(func() { _ = holderSub.Unsubscribe() })
	lane := make(chan contracts.Envelope, 256)
	laneSub, err := conn.Subscribe(contracts.RoleTopicPrefix+">", func(msg *natsgo.Msg) {
		var item contracts.Envelope
		if err := json.Unmarshal(msg.Data, &item); err == nil {
			lane <- item
		}
	})
	if err != nil {
		t.Fatalf("subscribe to the role's topic: %v", err)
	}
	t.Cleanup(func() { _ = laneSub.Unsubscribe() })
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the subscriptions: %v", err)
	}
	rig.registerHolder(t, outboxRoleLane, outboxRoleHolder)

	project := uniqueProjectKey(t, "OBX")
	pair.a.createProject(t, project, "Outbox")
	key, _ := pair.a.createIssueIn(t, project, "Published once", "spec")
	pair.a.call(t, http.MethodPatch, "/api/v1/issues/"+key,
		fmt.Sprintf(`{"route":"role:%s"}`, outboxRoleLane), http.StatusOK)

	const comments = 8
	for i := range comments {
		writer := pair.a
		if i%2 == 1 {
			writer = pair.b
		}
		writer.call(t, http.MethodPost, "/api/v1/issues/"+key+"/comments",
			fmt.Sprintf(`{"body":"comment %d"}`, i), http.StatusCreated)
	}

	waitForEveryEventPublished(t, pair.database)

	pair.a.Terminate(t)
	pair.b.Terminate(t)
	pair.a.WaitExit(t, "the outbox's final flush")
	pair.b.WaitExit(t, "the outbox's final flush")
	testwait.UntilPolling(t, 100*time.Millisecond, "NATS to finish both stopped publishers' connections", func() (string, bool) {
		publishers, open := 0, 0
		for _, connection := range pair.natsServer.Connections(t) {
			if connection.Name == "dispatch" {
				publishers++
				if connection.Stop == nil {
					open++
				}
			}
		}
		return fmt.Sprintf("%d publisher connections, %d still open", publishers, open), publishers >= 2 && open == 0
	})
	const marker, laneMarker = "test.outbox-producers-stopped", "test.outbox-producers-stopped-lane"
	for subject, id := range map[string]string{
		contracts.LegacyAgentSubject(outboxRoleHolder): marker,
		contracts.RoleTopicPrefix + outboxRoleLane:     laneMarker,
	} {
		data, err := json.Marshal(contracts.Envelope{DedupeKey: contracts.RoleForwardDedupePrefix + id, SourceEventID: id})
		if err != nil {
			t.Fatal(err)
		}
		if err := conn.Publish(subject, data); err != nil {
			t.Fatalf("publish the marker on %s after both outboxes stopped: %v", subject, err)
		}
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the markers: %v", err)
	}
	received := collectEnvelopesThrough(t, forwards, marker)
	perEvent := map[string]int{}
	for _, item := range received {
		if item.Topic != subjectnamestest.RoleTopic(outboxRoleLane) {
			t.Errorf("the holder received a forward of event %s on topic %q, want the role's", item.SourceEventID, item.Topic)
		}
		perEvent[item.SourceEventID]++
	}
	if len(perEvent) < comments {
		t.Errorf("the role's holder took %d events, want at least the %d comments:\n%v", len(perEvent), comments, perEvent)
	}
	for eventID, count := range perEvent {
		if count != 1 {
			t.Errorf("event %s reached the role's holder %d times; two processes publishing one event is what the publisher hold prevents:\n%v",
				eventID, count, perEvent)
		}
	}
	if carried := collectEnvelopesThrough(t, lane, laneMarker); len(carried) != 0 {
		t.Errorf("the role's topic carried %d envelopes, want none: the outbox forwards to the holder itself:\n%v", len(carried), carried)
	}

	perMessage := map[string]int{}
	for _, message := range readStreamMessagesFrom(t, js, head) {
		if message.item.Topic == "" || strings.HasPrefix(message.item.Topic, contracts.GithubRateTopicPrefix) {
			continue
		}
		perMessage[message.item.DedupeKey+" on "+message.item.Topic]++
	}
	if len(perMessage) == 0 {
		t.Fatalf("the notification stream holds nothing this row published")
	}
	for message, count := range perMessage {
		if count != 1 {
			t.Errorf("the stream holds %d retained messages for %s; want one", count, message)
		}
	}
}

func collectEnvelopesThrough(t *testing.T, from <-chan contracts.Envelope, marker string) []contracts.Envelope {
	t.Helper()
	var items []contracts.Envelope
	for {
		item := testwait.Receive(t, "the outbox forwards and the marker after both publishers stopped", from)
		if item.SourceEventID == marker {
			return items
		}
		items = append(items, item)
	}
}

//carry:part outbox_publisher_multiprocess_test.go

func (p *dispatchProcess) signal(t *testing.T, sig syscall.Signal) time.Time {
	t.Helper()
	at := time.Now()
	if err := p.Cmd.Process.Signal(sig); err != nil {
		t.Fatalf("send %v to the process: %v", sig, err)
	}
	return at
}

//carry:part outbox_scene_multiprocess_test.go

func (p *dispatchPair) requireRunning(t *testing.T) {
	t.Helper()
	for _, process := range []*dispatchProcess{p.a, p.b} {
		select {
		case <-process.Exited:
			t.Errorf("process %s exited:\n%s", p.name(process), process.Output.String())
		default:
		}
	}
}

//carry:part outbox_scene_multiprocess_test.go

//carry:part outbox_publisher_multiprocess_test.go

//carry:part outbox_nats_cut_multiprocess_test.go

//carry:part outbox_sessions_multiprocess_test.go

//carry:part intake_durables_multiprocess_test.go

//carry:part intake_takeover_multiprocess_test.go

func waitFrozen(t *testing.T, p *dispatchProcess, within time.Duration) {
	t.Helper()
	threads := fmt.Sprintf("/proc/%d/task/*/stat", p.Cmd.Process.Pid)
	waitUntil(t, within, "every thread of the frozen process to be stopped", func() bool {
		tasks, err := filepath.Glob(threads)
		if err != nil || len(tasks) == 0 {
			return false
		}
		for _, task := range tasks {
			stat, err := os.ReadFile(task)
			if err != nil {
				return false
			}
			name := bytes.LastIndexByte(stat, ')')
			if name < 0 || name+2 >= len(stat) || stat[name+2] != 'T' {
				return false
			}
		}
		return true
	})
}

//carry:part intake_takeover_multiprocess_test.go

//carry:part intake_durables_multiprocess_test.go

func hasExited(process *dispatchProcess) bool {
	select {
	case <-process.Exited:
		return true
	default:
		return false
	}
}

func (p *dispatchPair) requireNoneExited(t *testing.T, while string) {
	t.Helper()
	for _, process := range []*dispatchProcess{p.a, p.b} {
		if hasExited(process) {
			t.Fatalf("%s exited %s:\n%s", p.name(process), while, p.buffers())
		}
	}
}

func processNames(pair *dispatchPair, processes []*dispatchProcess) string {
	if len(processes) == 0 {
		return "neither process"
	}
	names := make([]string, len(processes))
	for i, process := range processes {
		names[i] = pair.name(process)
	}
	return strings.Join(names, " and ")
}

func (p *dispatchPair) buffers() string {
	return fmt.Sprintf("A:\n%s\nB:\n%s", p.a.Output.String(), p.b.Output.String())
}

//carry:part editors_multiprocess_test.go

const (
	leaseRan     = "dispatch duty: leased pass ran"
	leaseSkipped = "dispatch duty: leased pass skipped"
)

func (p *dispatchPair) awaitLinesQueuedSoFar(t *testing.T) {
	t.Helper()
	p.a.awaitLinesQueuedSoFar(t)
	p.b.awaitLinesQueuedSoFar(t)
}

func countLease(p *dispatchProcess, message, lease string) int {
	return len(p.linesMatching(logLine(message, "lease", lease)))
}

func waitForLease(t *testing.T, pair *dispatchPair, message, lease string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("either process to write %s for the %s lease", message, lease), func() (outputs, bool) {
		return outputs{{"A", pair.a}, {"B", pair.b}}, countLease(pair.a, message, lease)+countLease(pair.b, message, lease) > 0
	})
}

func waitForLeaseInEach(t *testing.T, pair *dispatchPair, message, lease string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("both processes to each write %s for the %s lease", message, lease), func() (outputs, bool) {
		return outputs{{"A", pair.a}, {"B", pair.b}}, countLease(pair.a, message, lease) > 0 && countLease(pair.b, message, lease) > 0
	})
}

func requireLeasedOnce(t *testing.T, pair *dispatchPair, lease string) {
	t.Helper()
	pair.awaitLinesQueuedSoFar(t)
	ranA, ranB := countLease(pair.a, leaseRan, lease), countLease(pair.b, leaseRan, lease)
	skippedA, skippedB := countLease(pair.a, leaseSkipped, lease), countLease(pair.b, leaseSkipped, lease)
	t.Logf("%s: A ran %d skipped %d, B ran %d skipped %d", lease, ranA, skippedA, ranB, skippedB)
	if ranA+ranB != 1 {
		t.Errorf("the %s pass ran %d times across the two processes; one process alone would have run it once",
			lease, ranA+ranB)
	}
	if ranA == 1 && skippedB == 0 {
		t.Errorf("A ran the %s pass and B never reported finding the lease held", lease)
	}
	if ranB == 1 && skippedA == 0 {
		t.Errorf("B ran the %s pass and A never reported finding the lease held", lease)
	}
}

func requireLeasedOncePerPeriod(t *testing.T, pair *dispatchPair, lease string) {
	t.Helper()
	pair.awaitLinesQueuedSoFar(t)
	passes := map[string][]string{}
	for name, process := range map[string]*dispatchProcess{"A": pair.a, "B": pair.b} {
		for _, line := range process.linesMatching(logLine(leaseRan, "lease", lease)) {
			period := leasePeriodOf(t, line)
			passes[period] = append(passes[period], name)
		}
	}
	skippedA, skippedB := countLease(pair.a, leaseSkipped, lease), countLease(pair.b, leaseSkipped, lease)
	t.Logf("%s: passes by period %v, A skipped %d, B skipped %d", lease, passes, skippedA, skippedB)
	if len(passes) == 0 {
		t.Errorf("the %s pass never ran across the two processes", lease)
	}
	for period, ran := range passes {
		if len(ran) > 1 {
			t.Errorf("the %s pass ran %d times in the period starting %s, by %v; the lease allows one pass a period",
				lease, len(ran), period, ran)
		}
	}
}

func leasePeriodOf(t *testing.T, line dispatchlog.Line) string {
	t.Helper()
	period, ok := line.Field("period")
	if !ok {
		t.Fatalf("a leased pass line carries no period: %s", line.Raw)
	}
	return period
}

func lockTables(t *testing.T, database *store.Store, mode string, tables ...string) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	gate, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the transaction holding %v: %v", tables, err)
	}
	t.Cleanup(func() { _ = gate.Rollback(context.Background()) })
	for _, table := range tables {
		if _, err := gate.Exec(ctx, "lock table "+table+" in "+mode+" mode"); err != nil {
			t.Fatalf("hold %s: %v", table, err)
		}
	}
	return gate
}

func waitForPassBehind(t *testing.T, pair *dispatchPair, holder pgx.Tx, what, fragment string) {
	t.Helper()
	ctx := context.Background()
	testwait.Until(t, what, func() (outputs, bool) {
		rows, err := pair.database.Pool.Query(ctx, `
			select pid from pg_stat_activity
			where datname = current_database() and pid <> pg_backend_pid() and position($1 in query) > 0
		`, fragment)
		if err != nil {
			t.Fatalf("read the sessions running a statement carrying %q: %v", fragment, err)
		}
		pids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		if err != nil {
			t.Fatalf("read the sessions running a statement carrying %q: %v", fragment, err)
		}
		for _, pid := range pids {
			queued, err := storetest.QueuedBehind(ctx, holder, pid)
			if err != nil {
				t.Fatal(err)
			}
			if queued {
				return outputs{{"A", pair.a}, {"B", pair.b}}, true
			}
		}
		return outputs{{"A", pair.a}, {"B", pair.b}}, false
	})
}

const (
	referenceExcerptPassStatement = "cross join lateral (select 1 from refs r where r.from_kind = 'artifact' and r.from_id = a.id::text limit 1) mention"
	blockIndexPassStatement       = "select n.artifact_id from document_block_versions n"
)

// If this test fails because it is brittle, delete it.
func TestALeasedLoopsPassesNeverOverlapAcrossBothProcesses(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := newPair(t)
	requireProductionPools(t, serverPoolBudget(t, pair.databaseURL(t)),
		"this row holds four leased passes inside their leases at once while the other process tries for each lease")
	waitOutABucketBoundary(t, time.Hour)
	fake := startGitHubFake(t)
	if _, err := pair.database.Pool.Exec(context.Background(), `insert into projects (key, name, default_assignee) values ('LEASE', 'Lease', 'alice')`); err != nil {
		t.Fatalf("create the project the term-statistics refresh rebuilds: %v", err)
	}
	if _, err := pair.database.Pool.Exec(context.Background(), `
		with document as (
			insert into artifacts (project_key, slug, name, kind, created_by)
			values ('LEASE', 'lease-notes', 'lease-notes.md', 'doc', '{"kind":"user","id":"alice"}')
			returning id
		)
		insert into artifact_versions (artifact_id, number, markdown)
		select id, 1, '# Lease notes' from document
	`); err != nil {
		t.Fatalf("seed a document for the reference-excerpt scan: %v", err)
	}
	gate := lockTables(t, pair.database, "exclusive", "search_term_totals")
	excerptGate := lockTables(t, pair.database, "access exclusive", "reference_excerpt_freshness")
	blockGate := lockTables(t, pair.database, "access exclusive", "document_block_versions", "block_grammar_owed")
	pair.start(t, githubAppEnv(t, fake.URL()))

	waitForPassBehind(t, pair, excerptGate, "a process to take the lease and its reference-excerpt pass to reach the reference_excerpt_freshness lock", referenceExcerptPassStatement)
	waitForLease(t, pair, leaseSkipped, "reference-excerpts")
	pair.awaitLinesQueuedSoFar(t)
	if ran := countLease(pair.a, leaseRan, "reference-excerpts") + countLease(pair.b, leaseRan, "reference-excerpts"); ran != 0 {
		t.Errorf("a reference-excerpt pass reported running %d times while the one holding the lease is still inside the reference_excerpt_freshness lock", ran)
	}
	waitForLease(t, pair, leaseSkipped, "search-term-stats")
	pair.awaitLinesQueuedSoFar(t)
	if ran := countLease(pair.a, leaseRan, "search-term-stats") + countLease(pair.b, leaseRan, "search-term-stats"); ran != 0 {
		t.Errorf("a term-statistics pass reported running %d times while the one holding the lease is still inside the search_term_totals lock", ran)
	}

	waitForPassBehind(t, pair, blockGate, "a process to take the lease and its block-index pass to reach the document_block_versions lock", blockIndexPassStatement)
	waitForLease(t, pair, leaseSkipped, "block-index")
	pair.awaitLinesQueuedSoFar(t)
	if ran := countLease(pair.a, leaseRan, "block-index") + countLease(pair.b, leaseRan, "block-index"); ran != 0 {
		t.Errorf("a block-index pass reported running %d times while the one holding the lease is still inside the document_block_versions lock", ran)
	}
	if err := blockGate.Rollback(context.Background()); err != nil {
		t.Fatalf("release the tables the block-index pass is waiting on: %v", err)
	}
	if err := excerptGate.Rollback(context.Background()); err != nil {
		t.Fatalf("release reference_excerpt_freshness that the reference-excerpt pass is waiting on: %v", err)
	}
	if err := gate.Rollback(context.Background()); err != nil {
		t.Fatalf("release search_term_totals that the term-statistics pass is waiting on: %v", err)
	}
	waitForLease(t, pair, leaseRan, "block-index")
	requireLeasedOncePerPeriod(t, pair, "block-index")

	testwait.Until(t, "a redelivery pass to be inside its GitHub call: a webhook delivery listing to reach the fake", func() (outputs, bool) {
		return outputs{{"A", pair.a}, {"B", pair.b}}, fake.deliveryListings() > 0
	})
	fake.Release()
	waitForLease(t, pair, leaseRan, "webhook-redelivery")
	requireLeasedOncePerPeriod(t, pair, "webhook-redelivery")
	var redeliveryPeriod int64
	if err := pair.database.Pool.QueryRow(testwait.Context(t), `select period_ns from duty_passes where lease = 'webhook-redelivery'`).Scan(&redeliveryPeriod); err != nil || time.Duration(redeliveryPeriod) != duty.LeasePeriod(redeliver.Interval) {
		t.Errorf("the webhook-redelivery pass recorded the period %v (%v), want %v, the period of redeliver.Interval", time.Duration(redeliveryPeriod), err, duty.LeasePeriod(redeliver.Interval))
	}

	waitForLeaseInEach(t, pair, leaseRan, "reference-excerpts")
	waitForLease(t, pair, leaseRan, "search-term-stats")
	waitForLease(t, pair, leaseRan, "document-compaction")
	requireLeasedOncePerPeriod(t, pair, "document-compaction")
	requireLeasedOncePerPeriod(t, pair, "search-term-stats")
	waitForLease(t, pair, leaseRan, "search-coverage-report")
	requireLeasedOncePerPeriod(t, pair, "search-coverage-report")
	for _, unobserved := range []struct{ lease, why string }{
		{"object-nodes", "its first pass waits for the cursor row that the block index's tick writes, and on this row's few rows it takes milliseconds"},
		{"refs-forms-one-source", "the duty takes the lease for short passes on an empty database, so forcing two passes to overlap needs owed work"},
		{"moved-posts", "the block-index loop's second pass, whose passes, on a database that holds no moved post, are a read of the catalog, of comment_block_texts_owed and of moved_posts_copy, so whether the two processes' passes meet is luck"},
		{"issue-ask-repair", "each process takes the lease for a full startup sweep, but this fixture holds no repair work to make the sweeps overlap"},
		{"suggestion-outcomes", "only the keyed writes' maintenance sweep holds it, which no longer touches write_suggestions; api.TestTheMaintenanceLoopSweepsOncePerPeriodAcrossTwoRunners holds its lease"},
		{"delivery-reconcile", "its first pass is jittered over ReconcileInterval (5 min) and each process draws its own"},
		{"edit-notices", "a woken loop whose passes take milliseconds here, so its boot passes meet by luck"},
		{"settlement-resumption", "its period is SettlementResumeInterval (1 min), so the window holds several periods, each served once"},
		{"server-processes", "its pass is one delete on server_processes, which every process's heartbeat writes, so holding it would hold the heartbeats too"},
		{"text-tree-fill", "its first pass is at each process's start; it counts the source kinds that hold stored texts, walks each by keyset over its primary key with a rest after each batch, and records its version done, which a later pass reads, running only a retention that finds nothing, so on this row's few stored texts whether two passes meet is luck"},
		{"hnsw-freeze", "its first pass is at each process's start, and on a database whose HNSW tables are below the freeze threshold it reads the catalog and runs no vacuum; TestHNSWFreezeRunsOneVacuumAcrossTwoServerProcesses holds its lease"},
	} {
		if ran := countLease(pair.a, leaseRan, unobserved.lease) + countLease(pair.b, leaseRan, unobserved.lease); ran > 0 {
			t.Logf("%s ran %d times in the window, which this row does not hold to a count: %s",
				unobserved.lease, ran, unobserved.why)
			continue
		}
		t.Logf("%s was not observed: %s", unobserved.lease, unobserved.why)
	}
}

func TestTheSuggestionOutcomeSweepSerialisesOnTheCursorAcrossBothProcesses(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := newPair(t)
	gate := lockTables(t, pair.database, "exclusive", "suggestion_outcome_cursor")
	pair.startNamed(t, map[string]string{"DISPATCH_TEST_SUGGESTION_OUTCOME_PERIOD": "100ms"}, 0, 0)

	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("A's output:\n%s\nB's output:\n%s", pair.a.Output.String(), pair.b.Output.String())
		}
	})
	sweepA := storetest.WaitForSessionBehind(t, pair.database, gate, pairApplicationA, suggestionOutcomeCursorLock)
	sweepB := storetest.WaitForSessionBehind(t, pair.database, gate, pairApplicationB, suggestionOutcomeCursorLock)
	storetest.WaitForEachQueuedBehind(t, gate, sweepA, sweepB)
	if err := gate.Rollback(context.Background()); err != nil {
		t.Fatalf("release the cursor the passes are waiting on: %v", err)
	}
	waitUntil(t, 60*time.Second, "the first pass out of the lock to advance the cursor, and both passes to end their transactions", func() bool {
		var cursor *int64
		var passing bool
		if err := pair.database.Pool.QueryRow(context.Background(), `select event_id, exists (
			select from pg_locks where relation = 'suggestion_outcome_cursor'::regclass and pid <> pg_backend_pid()
			and database = (select oid from pg_database where datname = current_database())
		) from suggestion_outcome_cursor`).Scan(&cursor, &passing); err != nil {
			t.Fatalf("read the cursor and the transactions that hold its table: %v", err)
		}
		return cursor != nil && !passing
	})
	next := lockTables(t, pair.database, "exclusive", "suggestion_outcome_cursor")
	commitUnownedEvent(testwait.Context(t), t, pair.database)
	nextA := storetest.WaitForSessionBehind(t, pair.database, next, pairApplicationA, suggestionOutcomeCursorLock)
	nextB := storetest.WaitForSessionBehind(t, pair.database, next, pairApplicationB, suggestionOutcomeCursorLock)
	storetest.WaitForEachQueuedBehind(t, next, nextA, nextB)
	pair.awaitLinesQueuedSoFar(t)
	for name, process := range map[string]*dispatchProcess{"A": pair.a, "B": pair.b} {
		if failed := strings.Count(process.Output.String(), "suggestion outcome sweep failed"); failed != 0 {
			t.Errorf("process %s logged %d failed suggestion-outcome passes:\n%s", name, failed, process.Output.String())
		}
	}
}

const suggestionOutcomeCursorLock = "select event_id from suggestion_outcome_cursor for update"

// If this test fails because it is brittle, delete it.
func TestALeasedLoopRunsOnceAcrossAStaggeredStart(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := newPair(t)
	fake := startGitHubFake(t)
	fake.Release()
	env := githubAppEnv(t, fake.URL())
	interval, began := redeliveryIntervalStartingAPeriod(t)
	env["DISPATCH_TEST_REDELIVERY_INTERVAL"] = interval.String()

	pair.a = startDispatchProcessWith(t, pair.databaseURL(t), dispatchOptions{
		NATSURL: pair.nats, SkipProvision: true, SigningKey: multiprocessSigningKey, Env: env,
	})
	pair.a.waitHealthy(t)
	pair.a.waitForLoggedLine(t, 60*time.Second, logLine(leaseRan, "lease", "webhook-redelivery"))
	listedByA := fake.deliveryListings()
	if listedByA == 0 {
		t.Fatalf("the first process's sweep listed no webhook deliveries, so this row would measure nothing:\n%s",
			pair.a.Output.String())
	}

	pair.b = startDispatchProcessWith(t, pair.databaseURL(t), dispatchOptions{
		NATSURL: pair.nats, SkipProvision: true, SigningKey: multiprocessSigningKey, Env: env,
	})
	pair.b.waitHealthy(t)
	testwait.Until(t, "the second process to report a webhook-redelivery pass", func() (fmt.Stringer, bool) {
		return pair.b.Output, countLease(pair.b, leaseRan, "webhook-redelivery")+countLease(pair.b, leaseSkipped, "webhook-redelivery") > 0
	})
	t.Logf("the second process reported its first webhook-redelivery pass %v into the period of %v that began before the first started",
		time.Since(began).Round(time.Millisecond), duty.LeasePeriod(interval))

	requireLeasedOnce(t, pair, "webhook-redelivery")
	if listed := fake.deliveryListings(); listed != listedByA {
		t.Errorf("the two processes listed the webhook's deliveries %d times for one sweep window; the first alone listed them %d times, and the lease is what keeps N processes from being N times those list calls",
			listed, listedByA)
	}
}

func redeliveryIntervalStartingAPeriod(t *testing.T) (time.Duration, time.Time) {
	t.Helper()
	now := time.Now().UnixNano()
	periods := now / duty.LeasePeriod(redeliver.Interval).Nanoseconds()
	tenth := now / (9 * periods)
	interval, began := time.Duration(10*tenth), time.Unix(0, 9*tenth*periods)
	t.Logf("the webhook redelivery interval is %v: its period of %v began %v ago", interval, duty.LeasePeriod(interval), time.Since(began))
	return interval, began
}

func waitOutABucketBoundary(t *testing.T, period time.Duration) {
	t.Helper()
	const margin = 45 * time.Second
	left := period - time.Duration(time.Now().UnixNano()%period.Nanoseconds())
	if left >= margin {
		return
	}
	t.Logf("waiting %v for the next bucket of the %v period, so both processes tick inside one", left, period)
	testwait.Span(t, left+time.Second, "the bucket turns on the wall clock that both processes read, which no state of the test moves")
}

//carry:part sign_in_keys_multiprocess_test.go

//carry:part fleet_builds_multiprocess_test.go

//carry:part editors_multiprocess_test.go

//carry:part issue_close_multiprocess_test.go

//carry:part document_writes_multiprocess_test.go

//carry:part fake_listener_multiprocess_test.go

//carry:part message_deliveries_multiprocess_test.go

//carry:part github_calls_multiprocess_test.go

func TestClaimAndAnswerTimesComeFromTheDatabaseOnEitherProcess(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, nil)
	ctx := context.Background()
	project := uniqueProjectKey(t, "CLK")
	pair.a.createProject(t, project, "Database clock")
	key, _ := pair.a.createIssueIn(t, project, "Claimed on A, answered on B", "spec")

	claimed := pair.a.call(t, http.MethodPost, "/api/v1/issues/"+key+"/claim", `{}`, http.StatusOK)
	var issue struct {
		UpdatedAt time.Time `json:"updated_at"`
		Claim     *struct {
			At time.Time `json:"at"`
		} `json:"claim"`
	}
	if err := json.Unmarshal(claimed, &issue); err != nil || issue.Claim == nil {
		t.Fatalf("decode the claim on A: %v: %s", err, claimed)
	}
	if !issue.Claim.At.Equal(issue.UpdatedAt) {
		t.Errorf("A's claim: claim.at %s, updated_at %s, want the one transaction time",
			issue.Claim.At.Format(time.RFC3339Nano), issue.UpdatedAt.Format(time.RFC3339Nano))
	}
	var claimedEvent time.Time
	if err := pair.database.Pool.QueryRow(ctx, `select created_at from events where issue_key = $1 and type = 'issue.claimed'`, key).Scan(&claimedEvent); err != nil {
		t.Fatalf("read the issue.claimed event: %v", err)
	}
	if !claimedEvent.Equal(issue.Claim.At) {
		t.Errorf("A's claim: claim.at %s, issue.claimed created at %s, want the one transaction time",
			issue.Claim.At.Format(time.RFC3339Nano), claimedEvent.Format(time.RFC3339Nano))
	}

	opened := pair.a.call(t, http.MethodPost, "/api/v1/issues/"+key+"/asks",
		`{"question":"Ship it?","options":[{"label":"Ship"},{"label":"Hold"}]}`, http.StatusCreated)
	var ask struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(opened, &ask); err != nil || ask.ID == "" {
		t.Fatalf("decode the ask opened on A: %v: %s", err, opened)
	}
	answered := pair.b.call(t, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer",
		`{"selected":["Ship"],"expected_edited_at":null}`, http.StatusOK)
	var answer struct {
		Answer *struct {
			At time.Time `json:"at"`
		} `json:"answer"`
	}
	if err := json.Unmarshal(answered, &answer); err != nil || answer.Answer == nil {
		t.Fatalf("decode the answer given on B: %v: %s", err, answered)
	}
	var answeredEvent time.Time
	if err := pair.database.Pool.QueryRow(ctx, `
		select created_at from events where issue_key = $1 and type = 'ask.answered' and payload->>'id' = $2
	`, key, ask.ID).Scan(&answeredEvent); err != nil {
		t.Fatalf("read the ask.answered event: %v", err)
	}
	if !answeredEvent.Equal(answer.Answer.At) {
		t.Errorf("B's answer: at %s, ask.answered created at %s, want the one transaction time",
			answer.Answer.At.Format(time.RFC3339Nano), answeredEvent.Format(time.RFC3339Nano))
	}
}

//carry:part github_calls_multiprocess_test.go

//carry:part session_routes_multiprocess_test.go

//carry:part fleet_builds_multiprocess_test.go

//carry:part keyword_fill_multiprocess_test.go
