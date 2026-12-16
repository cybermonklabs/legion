//go:build eventstorelive

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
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

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
)

// creditView answers repo (the repository in lower case), number, issue_key and decided_by
// (pull_request_heads, delivery_pull_requests, event or branch, which this seed has no case of). A
// copied row that credits nobody is no move, so a pull request whose copied rows credit nobody and
// that no event moved has no row (acme/widgets#2).
//
// creditView is the store's rule for the issue a pull request belongs to, over the copied credit
// rows and the attribution events after them (the deployment repository's
// transcript-store-infra/events_0002_timeline.sql at commit
// f3e3805b46c17424ad973612dc9026bf1d3bda2e). It is the only such rule: this command copies
// Dispatch's rows and states none of its own, and the acceptance runs the view the store ships,
// which testdata/history_schema.sql copies from that file.
const creditView = "events.pull_request_issue"

// attributionChanged is the type of Dispatch's event of a pull request's move
// (delivery.AttributionEventType).
const attributionChanged = "issue.pull_request_attribution_changed"

// The history copy against Dispatch's migrated schema in PostgreSQL, read through a login that
// holds the read-only login's settings, and the replicated store behind the stand-in door, signed
// in as the history login with the history profile's fixed limits and its grants. Each phase is a
// method of the fixture, in the order the test runs them.
func TestHistoryAcceptance(t *testing.T) {
	f := newHistoryFixture(t)
	f.refusesUntilEveryCutSourceIsStored()
	f.refusesOnClockSkew()
	f.refusesOnAMissingGrant()
	f.leavesTheStepsUntilABuildPublishesThem()
	f.survivesKillsAndAnExpiredToken()
	f.storesEveryRowBeforeItsCut("after the kills and the expiry", 0)
	f.seesADoubledRow()
	f.decidesEachCutRowByName()
	f.marksEachWholeReadsRows()
	f.walksTheObservationsInAnyPageSize()
	f.creditsEachPullRequest()
	f.stopsOnAnAttributeTextThatIsNotJSON()
	f.rereadsAMovedCredit()
	f.reachesTheSecondReplica()
	f.holdsTheHistoryProfile()
	f.copiesARollbackWindowAlone()
	f.storesEveryRowUnderASmallerLimitAndAnIdleTimeout()
	t.Logf("history acceptance took %s", time.Since(f.start).Round(time.Second))
}

// historyTimes are the seed's times. The Dispatch lanes' cut is the publish time of the oldest
// stored message on them, plus the 10-minute margin: that message carries HIST-1 999, written at
// t0, 25 days and 0.654321 s into the seed's 30, and published 90 s later. The first plan.recorded
// is published 25 days 12 hours in and the first step.recorded 27 days in; neither cuts anything.
// legion_observations is cut per project: HIST 10 minutes after its first good whole read after its
// oldest stored state message, HOLD, which has no such read, at the copy's start.
type historyTimes struct {
	base, t0, dispatchPublished, planPublished, stepPublished time.Time
	// Dispatch's announcements of the build its fleet serves, each found at that time by its
	// database clock: a build before emits on day 15; an old build at noon on day 26, whose row
	// also lists no event; at six that evening a build whose emits lists step.recorded alone; the
	// build whose emits lists both at noon on day 27, which cuts the step, run and plan tables
	// (buildPublished); a next build whose emits lists both at eight that evening; the old build
	// again at midnight on day 28, a rollback below that release, whose window opens at the next
	// build's announcement less the margin; and another build whose emits lists both at noon that
	// day, which closes the window 10 minutes later. Between the cut and the window, the copy's
	// cut alone decides a step's row.
	olderAnnounced, oldAnnounced, halfAnnounced, buildAnnounced, nextAnnounced, rollbackAnnounced, rolledForwardAnnounced time.Time
	// buildPublished is when Dispatch published the build's announcement, an hour after it found
	// the fleet serving the build, as a NATS outage would delay it.
	buildPublished time.Time
	// HIST's oldest state message commits at stateCommit and is published 30 s later; one commits
	// 20 minutes in and is published 15 minutes after its commit.
	stateCommit, lateCommit time.Time
	// HIST's whole reads: one on day 19, before every stored state message, which writes a row
	// (wholeRead19); one that fails; one that writes nothing while Dispatch's clock is behind the
	// project's newest observation (emptyRead), HIST's first good whole read after its oldest state
	// message; and one right after, which writes a row 1 µs past that newest observation
	// (behindRead, its row at behindStamp). HOLD's one whole read is on day 21.
	wholeRead19, failedRead, emptyRead, behindRead, behindStamp, daemonAhead, holdRead time.Time
}

const historyMargin = 10 * time.Minute

// The commits Dispatch's announcements name in this test: two builds that publish neither event, a
// build that publishes step.recorded alone, the build that publishes both, the next one after it,
// and the one the fleet rolls forward to after the rollback.
const (
	olderBuildCommit   = "0000000000000000000000000000000000000000"
	oldBuildCommit     = "0000000000000000000000000000000000000001"
	halfBuildCommit    = "0000000000000000000000000000000000000004"
	stepEventsBuild    = "0000000000000000000000000000000000000002"
	nextBuildCommit    = "0000000000000000000000000000000000000005"
	rolledForwardBuild = "0000000000000000000000000000000000000003"
)

func newHistoryTimes() historyTimes {
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	days := func(n int) time.Duration { return time.Duration(n) * 24 * time.Hour }
	t0 := base.Add(days(25) + 654321*time.Microsecond)
	stateCommit := base.Add(days(20))
	daemonAhead := stateCommit.Add(31 * time.Minute)
	return historyTimes{
		base: base, t0: t0, dispatchPublished: t0.Add(90 * time.Second),
		planPublished: base.Add(days(25) + 12*time.Hour), stepPublished: base.Add(days(27)),
		olderAnnounced: base.Add(days(15) + time.Hour), oldAnnounced: base.Add(days(26) + 12*time.Hour),
		halfAnnounced: base.Add(days(26) + 18*time.Hour), buildAnnounced: base.Add(days(27) + 12*time.Hour),
		buildPublished: base.Add(days(27) + 13*time.Hour), nextAnnounced: base.Add(days(27) + 20*time.Hour),
		rollbackAnnounced: base.Add(days(28)), rolledForwardAnnounced: base.Add(days(28) + 12*time.Hour),
		stateCommit: stateCommit, lateCommit: stateCommit.Add(20 * time.Minute),
		wholeRead19: base.Add(days(19)), failedRead: stateCommit.Add(5 * time.Minute),
		emptyRead: stateCommit.Add(29*time.Minute + 30*time.Second), behindRead: stateCommit.Add(30 * time.Minute),
		daemonAhead: daemonAhead, behindStamp: daemonAhead.Add(time.Microsecond),
		holdRead: base.Add(days(21)),
	}
}

type historyFixture struct {
	t         *testing.T
	ctx       context.Context
	start     time.Time
	logDir    string
	first     string
	second    string
	client    *http.Client
	times     historyTimes
	dispatch  *pgx.Conn
	reader    string
	readerURL string

	// rowCuts are the cuts by the name historyTablesCopied gives each row; want and scoped the rows
	// the copy must and must not store, by table, read before the copy runs; physical the count of
	// the rows of the tables copied once; marks the whole-read fields each marked observation's row
	// carries, by its id.
	rowCuts  map[string]time.Time
	want     map[string][]string
	scoped   map[string][]string
	physical int
	marks    map[string]map[string]any
	// nodeMade is when each step, run and plan node was made, by its source_id.
	nodeMade map[string]time.Time
	// oldestID and marginID are the events whose stored messages are the oldest on Dispatch's lanes
	// and one inside the margin.
	oldestID, marginID int64
	// announced is each row of server_build_announcements the seed writes, by its started_at.
	announced map[time.Time]seededAnnouncement

	door       *standInDoor
	tokens     *kubelet
	doorServer *httptest.Server
	binary     string
	// fresh precedes each run by a listener's wake report published now, as a live stream holds
	// one every few minutes, so the copy's clocks agree.
	fresh  bool
	mu     sync.Mutex
	child  *exec.Cmd
	exited chan struct{}
}

// startDoor starts the door, and builds the command behind it: `event-store history`, built from
// this package, so the child is the binary a deployment runs.
func (f *historyFixture) startDoor() {
	f.door = newStandInDoor(f.t, f.proxy(f.first), "events_history", "history")
	f.door.step = 250 * time.Second
	f.tokens = newKubelet(f.t, f.door)
	// The kubelet refreshes the token from the first request on; the expiry case turns that off.
	f.door.setHooks(nil, f.tokens.refresh)
	f.doorServer = httptest.NewServer(f.door)
	f.t.Cleanup(f.doorServer.Close)
	f.binary = cmdtest.Build(f.t, "event-store")
}

func (f *historyFixture) proxy(endpoint string) http.Handler {
	target, err := url.Parse(endpoint)
	if err != nil {
		f.t.Fatal(err)
	}
	return httputil.NewSingleHostReverseProxy(target)
}

// insertRaw stores a message as the writer stores it: raw is the message, an envelope whose
// payload is a JSON string where its lane has one.
func (f *historyFixture) insertRaw(subject string, published time.Time, raw map[string]any) {
	f.t.Helper()
	text, err := json.Marshal(raw)
	if err != nil {
		f.t.Fatal(err)
	}
	f.admin(f.first, fmt.Sprintf("INSERT INTO events.bus (stream, stream_seq, subject, published_at, written_at, raw) VALUES "+
		"('%s', 1, '%s', fromUnixTimestamp64Nano(%d, 'UTC'), now64(3), '%s')", streamName, subject, published.UnixNano(),
		strings.ReplaceAll(strings.ReplaceAll(string(text), `\`, `\\`), "'", `\'`)))
}

func (f *historyFixture) insertBus(subject string, published time.Time, payload map[string]any) {
	f.t.Helper()
	inner, err := json.Marshal(payload)
	if err != nil {
		f.t.Fatal(err)
	}
	f.insertRaw(subject, published, map[string]any{"payload": string(inner)})
}

func wakeReport(at time.Time) map[string]any {
	return map[string]any{"type": "listener_ready", "at": at.UnixMilli(), "host": "listener-1"}
}

// runCopy runs `event-store history`, with subcommand's arguments after it, behind server and keeps
// its output as name's log.
func (f *historyFixture) runCopy(name string, server *httptest.Server, tokenFile string, subcommand ...string) (string, error) {
	f.t.Helper()
	if f.fresh {
		f.insertBus("notifications.legion.wake", time.Now(), wakeReport(time.Now()))
	}
	var output bytes.Buffer
	cmd := exec.Command(f.binary, append([]string{"history"}, subcommand...)...)
	cmd.Env = append(os.Environ(), "DISPATCH_DATABASE_URL="+f.readerURL, "HISTORY_URL="+server.URL+"/history/", "HISTORY_TOKEN_FILE="+tokenFile)
	cmd.Stdout, cmd.Stderr = &output, &output
	done := make(chan struct{})
	f.mu.Lock()
	f.child, f.exited = cmd, done
	f.mu.Unlock()
	if err := cmd.Start(); err != nil {
		f.t.Fatal(err)
	}
	err := cmd.Wait()
	close(done)
	if werr := os.WriteFile(filepath.Join(f.logDir, "history-"+name+".log"), output.Bytes(), 0o644); werr != nil {
		f.t.Error(werr)
	}
	return output.String(), err
}

// run is runCopy through the door the fixture started.
func (f *historyFixture) run(name string) (string, error) {
	f.t.Helper()
	return f.runCopy(name, f.doorServer, f.tokens.path)
}

// runWindows runs `event-store history windows`, the daily run of the rollback windows alone, with
// flags after it.
func (f *historyFixture) runWindows(name string, flags ...string) (string, error) {
	f.t.Helper()
	return f.runCopy(name, f.doorServer, f.tokens.path, append([]string{"windows"}, flags...)...)
}

func (f *historyFixture) kill() {
	f.mu.Lock()
	cmd, done := f.child, f.exited
	f.mu.Unlock()
	_ = cmd.Process.Kill()
	<-done
}

// killAt kills the copy at its n-th insert: after ClickHouse stored it, or before it reached
// ClickHouse.
func (f *historyFixture) killAt(n int, afterStore bool) {
	inserts := 0
	f.door.setHooks(func(w http.ResponseWriter, forward *http.Request) bool {
		if !strings.HasPrefix(forward.URL.Query().Get("query"), "INSERT") {
			return false
		}
		inserts++
		if inserts != n {
			return false
		}
		if afterStore {
			recorder := httptest.NewRecorder()
			f.door.next.ServeHTTP(recorder, forward)
			if recorder.Code != http.StatusOK {
				f.t.Errorf("the insert the copy is killed after was refused: %d %s", recorder.Code, recorder.Body)
			}
		}
		f.kill()
		return true
	}, f.tokens.refresh)
}

func (f *historyFixture) stored(endpoint string) map[string][]string {
	f.t.Helper()
	out := f.admin(endpoint, "SELECT source_table, source_id FROM "+historyTarget+" FINAL ORDER BY source_table, source_id FORMAT TSV")
	got := map[string][]string{}
	for line := range strings.SplitSeq(out, "\n") {
		if table, id, ok := strings.Cut(line, "\t"); ok {
			got[table] = append(got[table], id)
		}
	}
	return got
}

// storedCount counts the rows of the tables copied once, as they are stored, every duplicate
// included: loadStore stops the table's merges, so ClickHouse collapses no double before this count.
func (f *historyFixture) storedCount() int {
	n, _ := strconv.Atoi(f.admin(f.first, "SELECT count() FROM "+historyTarget+
		" WHERE source_table NOT IN ('pull_request_heads', 'delivery_pull_requests')"))
	return n
}

func (f *historyFixture) anyStored() int {
	n, _ := strconv.Atoi(f.admin(f.first, "SELECT count() FROM "+historyTarget))
	return n
}

// refuses runs the copy and wants a refusal naming exactly the cut sources lacking holds no
// message of.
func (f *historyFixture) refuses(name string, lacking ...string) {
	f.t.Helper()
	out, err := f.run(name)
	if err == nil {
		f.t.Fatalf("%s: the copy ran, want a refusal naming %q:\n%s", name, lacking, out)
	}
	for _, source := range cutSources {
		if named := strings.Contains(out, "no "+source.lacking); named != slices.Contains(lacking, source.name) {
			f.t.Fatalf("%s: the refusal names %s %t, want %t:\n%s", name, source.name, named, !named, out)
		}
	}
}

// dispatchEvent is a Dispatch event as its outbox publishes it: the event log's row, with its id
// and created_at.
func dispatchEvent(id int64, issue, eventType string, written time.Time, payload map[string]any) map[string]any {
	return map[string]any{"id": id, "issue_key": issue, "project": strings.Split(issue, "-")[0], "type": eventType,
		"actor": map[string]string{"kind": "system", "id": "test"}, "created_at": written.Format(time.RFC3339Nano), "payload": payload, "quiet": false}
}

func (f *historyFixture) eventID(issue string, seq int) int64 {
	f.t.Helper()
	var id int64
	if err := f.dispatch.QueryRow(f.ctx, "SELECT id FROM events WHERE issue_key = $1 AND seq = $2", issue, seq).Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	return id
}

// refusesUntilEveryCutSourceIsStored stores the stream's messages a source at a time, and the copy
// refuses until each source holds one, naming exactly those that hold none, except the sources
// only the step, run and plan tables wait for, which no refusal names
// (leavesTheStepsUntilABuildPublishesThem). Messages on lanes that carry no write come first: a
// listener's wake report, whose `at` is a number; a hand-off to a session, which has no payload;
// and Dispatch's start, whose payload is no event.
func (f *historyFixture) refusesUntilEveryCutSourceIsStored() {
	at := f.times
	days := func(n int) time.Duration { return time.Duration(n) * 24 * time.Hour }
	var every []string
	for _, source := range cutSources {
		if !source.nodes {
			every = append(every, source.name)
		}
	}
	f.refuses("refusal-empty", every...)
	f.insertBus("notifications.legion.wake", at.base.Add(days(15)), wakeReport(at.base.Add(days(15))))
	f.insertRaw("notifications.legion.HIST.agents.session-1", at.base.Add(days(15)+time.Hour), map[string]any{
		"original_topic": "notifications.role.HIST.reviewer", "target_session": "session-1", "role_token": "legion-HIST-reviewer",
		"project": "HIST", "envelope": map[string]any{"event_id": "handoff-1"}})
	f.announce(at.olderAnnounced)
	f.insertBus("notifications.github.acme.widgets.pull_request", at.base.Add(days(26)), map[string]any{"kind": "review", "action": "submitted",
		"repo": "acme/widgets", "number": "7", "head_ref": "legion/HIST-3"})
	f.refuses("refusal-no-carrying-lane", "state_lane", dispatchLanesCut)
	// The daemons' state lanes (packages/contracts' legionStateMessage), each message's `at` its
	// commit time: HIST's oldest, published 30 s after its commit; one published 15 minutes after
	// its commit; and HOLD's.
	change := func(issue, field, value string) map[string]any {
		return map[string]any{"seq": 1, "kind": "change", "issue": issue, "changes": []map[string]any{{"field": field, "new": value}}}
	}
	state := func(project string, seq int, commit time.Time, events ...map[string]any) map[string]any {
		return map[string]any{"project": project, "run": "r1", "stateId": "s1", "firstSeq": seq, "seq": seq,
			"at": commit.Format(time.RFC3339Nano), "events": events}
	}
	f.insertBus("notifications.legion.legion-hist.state", at.stateCommit.Add(30*time.Second), state("HIST", 1, at.stateCommit, change("HIST-1", "phase", "implement")))
	f.insertBus("notifications.legion.legion-hist.state", at.lateCommit.Add(15*time.Minute), state("HIST", 2, at.lateCommit, change("HIST-2", "phase", "review")))
	f.insertBus("notifications.legion.legion-hold.state", at.base.Add(days(22)+time.Minute), state("HOLD", 1, at.base.Add(days(22)), change("HOLD-1", "phase", "planning")))
	// The oldest message on Dispatch's lanes, HIST-1 999's, published 90 s after its write; and
	// HIST-3 2000's, written inside the margin and stored too. HIST-2 2000's message expired.
	f.oldestID, f.marginID = f.eventID("HIST-1", 999), f.eventID("HIST-3", 2000)
	f.insertBus("notifications.dispatch.issue.HIST-1.comment.created", at.dispatchPublished, dispatchEvent(f.oldestID, "HIST-1", "comment.created", at.t0, nil))
	f.insertBus("notifications.dispatch.issue.HIST.HIST-3.comment.created", at.dispatchPublished.Add(6*time.Minute),
		dispatchEvent(f.marginID, "HIST-3", "comment.created", at.dispatchPublished.Add(5*time.Minute), nil))
}

// publishStepEvents stores what the release that adds the step events starts publishing: Dispatch's events of a step's and a
// plan's write, and the announcements Dispatch made before the build that publishes both.
func (f *historyFixture) publishStepEvents() {
	at := f.times
	// Dispatch's event of a step's write, carrying the step's record and its id.
	f.insertBus("notifications.dispatch.issue.HIST-4.step.recorded", at.stepPublished,
		dispatchEvent(1_000_001, "HIST-4", stepRecorded, at.stepPublished.Add(-time.Second), map[string]any{"id": "HIST-4/overlap", "issue": "HIST-4"}))
	// Dispatch's event of a plan's write, in the other subject form of an issue's lane, with the
	// project before the key, its payload the record the plan route answers.
	f.insertBus("notifications.dispatch.issue.HIST.HIST-5.plan.recorded", at.planPublished,
		dispatchEvent(1_000_002, "HIST-5", planRecorded, at.planPublished.Add(-time.Second), map[string]any{"id": "HIST-5/plan", "issue": "HIST-5", "generation": 1,
			"source": "owner", "artifact_id": nil, "version": 1, "tasks": []string{}, "changed": true}))
	f.announce(at.oldAnnounced)
	f.announce(at.halfAnnounced)
}

// announce stores the message of the seeded announcement made at announced, as Dispatch builds it
// (startup's Envelope), published a second after Dispatch published it.
func (f *historyFixture) announce(announced time.Time) {
	f.t.Helper()
	a, held := f.announced[announced]
	if !held {
		f.t.Fatalf("the seed made no announcement at %s", announced)
	}
	item, err := startup.Envelope(a.commit, a.seq, a.at)
	if err != nil {
		f.t.Fatal(err)
	}
	text, err := json.Marshal(item)
	if err != nil {
		f.t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(text, &raw); err != nil {
		f.t.Fatal(err)
	}
	f.insertRaw(startup.Subject, a.published.Add(time.Second), raw)
}

// leavesTheStepsUntilABuildPublishesThem runs the copy as production can before the release whose
// builds first publish step.recorded and plan.recorded: it copies every table whose cut is a stored
// message, leaves the step, run and plan tables, names them and why, and exits 0. It does so while
// the stream holds no step.recorded; then, with those events stored, while no row of
// server_build_announcements lists both in emits; then while the stream holds no announcement of a
// build that does. Once that announcement is stored, with the rollback below it and the roll
// forward after it, the daily windows run stores the rollback window's rows, and then a second run
// copies the step, run and plan tables from the rows before the cut, so the store then holds every
// row before its cut, each once. The store is emptied after, so the kills start from nothing.
func (f *historyFixture) leavesTheStepsUntilABuildPublishesThem() {
	t, at := f.t, f.times
	leaves := func(name, why string) {
		t.Helper()
		out, err := f.run(name)
		if err != nil {
			t.Fatalf("%s: the copy failed, want it to leave the step, run and plan tables and exit 0: %v\n%s", name, err, out)
		}
		for _, want := range []string{"history left the step, run and plan tables for a later run", "tables=workflow_nodes,workflow_tuples", why} {
			if !strings.Contains(out, want) {
				t.Fatalf("%s: the copy's log lacks %q:\n%s", name, want, out)
			}
		}
		got := f.stored(f.first)
		for _, table := range historyTablesCopied {
			if table.name == "workflow_nodes" || table.name == "workflow_tuples" {
				if n := len(got[table.name]); n != 0 {
					t.Fatalf("%s: %s holds %d rows, want none while the step, run and plan tables have no cut", name, table.name, n)
				}
				continue
			}
			if !slices.Equal(got[table.name], f.want[table.name]) {
				t.Fatalf("%s: %s holds %d rows, want the %d written before its cut%s", name, table.name,
					len(got[table.name]), len(f.want[table.name]), firstKeyDifference(got[table.name], f.want[table.name]))
			}
		}
	}
	leaves("before-step-events", "events.bus holds no "+stepRecorded)
	f.publishStepEvents()
	f.exec(`ALTER TABLE server_build_announcements RENAME COLUMN emits TO emits_held`)
	f.exec(`ALTER TABLE server_build_announcements ADD COLUMN emits text[]`)
	leaves("before-emits", "Dispatch has announced no build whose emits lists "+stepRecorded+" and "+planRecorded)
	f.exec(`ALTER TABLE server_build_announcements DROP COLUMN emits`)
	f.exec(`ALTER TABLE server_build_announcements RENAME COLUMN emits_held TO emits`)
	built := f.announced[at.buildAnnounced]
	leaves("before-announcement", fmt.Sprintf("events.bus holds no %s of a build whose emits lists %s and %s: Dispatch first announced one, %s, as announcement %d at %s",
		startup.Subject, stepRecorded, planRecorded, built.commit, built.seq, built.at.UTC().Format(time.RFC3339)))
	f.announce(at.buildAnnounced)
	f.announce(at.nextAnnounced)
	f.announce(at.rollbackAnnounced)
	f.announce(at.rolledForwardAnnounced)
	// The daily windows run comes first, as a deployment can run it before the one-time copy runs
	// again: it stores the rollback window's rows, whose keys lie above nearly every row before the
	// cut, and the one-time copy must still resume from the rows before the cut alone.
	if out, err := f.runWindows("windows-before-steps"); err != nil {
		t.Fatalf("the windows run before the step tables were copied: %v\n%s", err, out)
	}
	got := f.stored(f.first)
	if len(got["workflow_nodes"]) == 0 || len(got["workflow_tuples"]) == 0 {
		t.Fatalf("the windows run before the step tables were copied stored %d nodes and %d tuples, so the case tests nothing",
			len(got["workflow_nodes"]), len(got["workflow_tuples"]))
	}
	windowRows := len(got["workflow_nodes"]) + len(got["workflow_tuples"])
	out, err := f.run("after-announcement")
	if err != nil || strings.Contains(out, "history left") {
		t.Fatalf("the run after the announcement of a build that publishes both events = %v, want it to copy every table:\n%s", err, out)
	}
	// The windows run and this run each stored the window's rows, which collapse on their keys, so
	// each of those is stored twice and every other row once.
	f.storesEveryRowBeforeItsCut("after a windows run and a second run, once an announcement holds both events", windowRows)
	f.admin(f.first, "TRUNCATE TABLE "+historyTarget+" SYNC")
}

// refusesOnClockSkew: the newest stored message was published weeks before Dispatch's clock, so
// the copy refuses; from then on each run is preceded by a fresh wake report.
func (f *historyFixture) refusesOnClockSkew() {
	out, err := f.run("refusal-skew")
	if err == nil || !strings.Contains(out, "more than half the 10m0s margin") {
		f.t.Fatalf("copy whose newest stored message is weeks old = %v, want the refusal for the clocks' skew:\n%s", err, out)
	}
	f.fresh = true
}

// refusesOnAMissingGrant: a Dispatch login that cannot read the table a pull request's credit
// comes from is refused before the copy copies anything, naming the table and asking for the
// reader role.
func (f *historyFixture) refusesOnAMissingGrant() {
	t := f.t
	f.exec("REVOKE SELECT ON pull_request_heads FROM " + f.reader)
	out, err := f.run("refusal-grant")
	if err == nil || !strings.Contains(out, "cannot read pull_request_heads") || !strings.Contains(out, "ask for the reader role") {
		t.Fatalf("copy whose login cannot read pull_request_heads = %v, want the refusal naming it and the reader role:\n%s", err, out)
	}
	if n := f.anyStored(); n != 0 {
		t.Fatalf("the refused copies stored %d rows", n)
	}
	f.exec("GRANT SELECT ON pull_request_heads TO " + f.reader)
}

// survivesKillsAndAnExpiredToken kills the copy after its second insert was stored and before it
// heard back, and again as its third insert reached the door and before it reached ClickHouse;
// then the token held at the start expires with no refresh and the door refuses it; then the
// kubelet refreshes it, and the copy finishes, spanning several token lifetimes.
func (f *historyFixture) survivesKillsAndAnExpiredToken() {
	t := f.t
	f.killAt(2, true)
	if _, err := f.run("killed-after-store"); err == nil {
		t.Fatal("the copy killed after an insert was stored exited cleanly")
	}
	afterFirstKill := f.storedCount()
	f.killAt(3, false)
	if _, err := f.run("killed-before-store"); err == nil {
		t.Fatal("the copy killed before an insert was stored exited cleanly")
	}
	afterSecondKill := f.storedCount()
	if afterFirstKill == 0 || afterSecondKill <= afterFirstKill || afterSecondKill >= f.physical {
		t.Fatalf("stored %d rows after the first kill and %d after the second, of %d: want each kill mid-copy", afterFirstKill, afterSecondKill, f.physical)
	}
	f.door.setHooks(nil, nil)
	f.door.step = 120 * time.Second
	f.tokens.write(f.door.clock())
	refusedBefore := len(f.door.refused())
	out, err := f.run("expired-token")
	if err == nil || !strings.Contains(out, "HTTP 403") {
		t.Fatalf("copy with a token never refreshed = %v, want the door's refusal:\n%s", err, out)
	}
	if refusals := f.door.refused()[refusedBefore:]; len(refusals) != 1 || refusals[0] != "the token's time does not cover now" {
		t.Fatalf("door refusals %q, want one for the expired token", refusals)
	}
	if afterExpiry := f.storedCount(); afterExpiry < afterSecondKill || afterExpiry >= f.physical {
		t.Fatalf("stored %d rows when the token expired, after %d: want it mid-copy", afterExpiry, afterSecondKill)
	}
	f.door.step = 250 * time.Second
	f.door.setHooks(nil, f.tokens.refresh)
	f.tokens.write(f.door.clock())
	writesBefore := f.tokens.written()
	if out, err := f.run("finished"); err != nil {
		t.Fatalf("copy: %v\n%s", err, out)
	}
	if rotations := f.tokens.written() - writesBefore; rotations < 2 {
		t.Fatalf("the kubelet replaced the token %d times during the last copy, want it to outlive at least two tokens", rotations)
	} else {
		t.Logf("the last copy outlived %d tokens", rotations)
	}
}

// firstKeyDifference names the first key the store and the source disagree on, since two lists of
// one length can still hold different keys, as a copy that keys a row by another name does.
func firstKeyDifference(got, want []string) string {
	for i := 0; i < max(len(got), len(want)); i++ {
		g, w := "none", "none"
		if i < len(got) {
			g = got[i]
		}
		if i < len(want) {
			w = want[i]
		}
		if g != w {
			return fmt.Sprintf("; the first key they differ on is %q, want %q", g, w)
		}
	}
	return ""
}

// seesADoubledRow is the control of the physical count: it stores one stored row a second time
// and holds the count to seeing it, since the table merges nothing while the test runs.
func (f *historyFixture) seesADoubledRow() {
	before := f.storedCount()
	f.admin(f.first, "INSERT INTO "+historyTarget+" SELECT * FROM "+historyTarget+" WHERE source_table = 'events' LIMIT 1 "+
		"SETTINGS insert_deduplicate = 0")
	if after := f.storedCount(); after != before+1 {
		f.t.Fatalf("a row stored a second time leaves %d physical rows, want %d: the count cannot see a doubled row", after, before+1)
	}
}

// storesEveryRowBeforeItsCut holds the store to the rows read before the copy ran: each table holds
// exactly the rows written before its cut that its parties do not alone read, each once under FINAL
// and doubled physically by exactly doubled rows, and each stored row equals its source
// (checkRows).
func (f *historyFixture) storesEveryRowBeforeItsCut(label string, doubled int) {
	t := f.t
	t.Helper()
	got := f.stored(f.first)
	for _, table := range historyTablesCopied {
		if !slices.Equal(got[table.name], f.want[table.name]) {
			t.Errorf("%s: %s holds %d rows, want the %d written before its cut that its parties do not alone read%s",
				label, table.name, len(got[table.name]), len(f.want[table.name]), firstKeyDifference(got[table.name], f.want[table.name]))
		}
		for _, key := range f.scoped[table.name] {
			if _, found := slices.BinarySearch(got[table.name], key); found {
				t.Errorf("%s: %s %s is its parties' alone and is stored", label, table.name, key)
			}
		}
	}
	if n := f.storedCount(); n != f.physical+doubled {
		t.Errorf("%s: %d physical rows of the tables copied once, want %d: none lost, and %d doubled", label, n, f.physical+doubled, doubled)
	}
	checkRows(t, f.dispatch, f.rowCuts, f.nodeCutOf, f.marks, func(sql string) string { return f.admin(f.first, sql) })
}

func (f *historyFixture) storedOne(sql string) string {
	f.t.Helper()
	return f.admin(f.first, sql+" FORMAT TSVRaw")
}

// decidesEachCutRowByName checks, by name, the rows each cut and a string attribute's text decide:
// the run whose end was written after the Dispatch lanes' cut and before the steps' holds its end;
// the plan written as version 2 after the Dispatch lanes' cut and before the plans' is stored as
// version 2, its summary's text with its quotes; of the two events with no owner after the dispatch
// cut, the one before the copy's start is stored and the one after it is not; the row written after
// the oldest Dispatch message's write, whose own message expired before the writer started, is
// stored; and a write both the copy and the bus hold carries the id a reader takes it once by.
func (f *historyFixture) decidesEachCutRowByName() {
	t := f.t
	attribute := func(node, name string) string {
		t.Helper()
		return f.storedOne("SELECT JSONExtractRaw(row, 'attributes', '" + name + "') FROM " + historyTarget +
			" FINAL WHERE source_table = 'workflow_nodes' AND source_id = '" + node + "'")
	}
	if got := attribute("step/HIST-2/late-end", "ended_at"); got != `"2026-11-27T00:00:00Z"` {
		t.Errorf("the run that ended before the steps' cut holds ended_at %s, want \"2026-11-27T00:00:00Z\"", got)
	}
	if got := attribute("plan/HIST-1/plan", "version"); got != "2" {
		t.Errorf("the plan written as version 2 before the plans' cut is stored as version %q, want 2", got)
	}
	if got := attribute("plan/HIST-1/plan", "summary"); got != `"\"draft\""` {
		t.Errorf("the plan's summary as it stood at the cut is %s, want the text \"draft\" with its quotes", got)
	}
	ownerless := f.storedOne("SELECT arrayStringConcat(arraySort(groupArray(JSONExtractString(row, 'type') || ':' || " +
		"JSONExtractString(row, 'payload', 'id') || JSONExtractString(row, 'payload', 'name'))), ',') FROM " + historyTarget +
		" FINAL WHERE source_table = 'events' AND JSONExtractString(row, 'type') IN ('priority.updated', 'access_group.changed') " +
		"AND JSONExtractString(row, 'actor', 'kind') = 'person'")
	if ownerless != "priority.updated:priority-2" {
		t.Errorf("the events with no owner a person wrote after the dispatch cut stored as %q, want priority.updated:priority-2 alone", ownerless)
	}
	if got := f.storedOne("SELECT count() FROM " + historyTarget + " FINAL WHERE source_table = 'events' AND JSONExtractString(row, 'payload', 'message') = 'expired'"); got != "1" {
		t.Errorf("the row whose message expired before the writer started is stored %s times, want once", got)
	}
	if got := f.storedOne("SELECT arrayStringConcat(arraySort(groupArray(source_id)), ',') FROM " + historyTarget + " FINAL WHERE source_table = 'events' AND source_id IN (" +
		"SELECT toString(JSONExtractUInt(JSONExtractString(raw, 'payload'), 'id')) FROM events.bus WHERE startsWith(subject, 'notifications.dispatch.issue.') " +
		"AND NOT endsWith(subject, '.recorded'))"); got != strings.Join(slices.Sorted(slices.Values([]string{fmt.Sprint(f.oldestID), fmt.Sprint(f.marginID)})), ",") {
		t.Errorf("the events both the copy and the bus hold are stored under %q, want the ids %d and %d their messages carry", got, f.oldestID, f.marginID)
	}
	if got := f.storedOne("SELECT JSONExtractString(row, 'id') FROM " + historyTarget + " FINAL WHERE source_table = 'workflow_nodes' AND source_id = 'step/HIST-4/overlap'"); got != "HIST-4/overlap" {
		t.Errorf("the step whose step.recorded is stored carries id %q, want HIST-4/overlap, the record's", got)
	}
	// The step an old process wrote during the roll, after the first step.recorded and before the
	// announcement that every live process serves the build that publishes it; the one written
	// after that announcement and before Dispatch published it, an hour later; the one an old
	// process wrote during the roll back, after the build cut and before the rollback's own
	// announcement; and the one written after that announcement, inside the window. No event
	// carries any of them, so all four are the copy's.
	for _, node := range []string{"step/HIST-6/rolling", "step/HIST-9/published-late", "step/HIST-8/rolling-back", "step/HIST-7/rolled-back"} {
		if got := f.storedOne("SELECT count() FROM " + historyTarget + " FINAL WHERE source_table = 'workflow_nodes' AND source_id = '" + node + "'"); got != "1" {
			t.Errorf("%s, which no event carries, is stored %s times, want once", node, got)
		}
	}
	// HIST's observations are cut 10 minutes after its first good whole read after its oldest
	// stored state message, the read that wrote nothing: the intake's rows of kind 'events' before
	// it are no whole read, so the row the daemon committed a minute ahead is stored.
	if got := f.storedOne("SELECT count() FROM " + historyTarget + " FINAL WHERE source_table = 'legion_observations' AND issue_key = 'HIST-3' " +
		"AND JSONExtractString(row, 'value') = 'review'"); got != "1" {
		t.Errorf("HIST-3's phase the daemon committed ahead of Dispatch's clock, before HIST's cut, is stored %s times, want once", got)
	}
}

// marksEachWholeReadsRows checks, by name, the marks on the copied observations: each row a whole
// read wrote carries the read's time and the time of the project's good whole read before it, null
// for its project's first; the read behind the daemon's clock, whose row is stamped 1 µs past the
// project's newest observation, names the read before it that wrote nothing; and no other row is
// marked, not the intake's rows at a time an 'events' row of legion_reads names, nor the intake's
// row after a read that carries that read's stamp from another transaction.
func (f *historyFixture) marksEachWholeReadsRows() {
	t := f.t
	got := map[string]map[string]any{}
	out := f.admin(f.first, "SELECT source_id, row FROM "+historyTarget+" FINAL WHERE source_table = 'legion_observations' "+
		"AND JSONHas(row, 'whole_read_at') FORMAT JSONEachRow")
	decoder := json.NewDecoder(strings.NewReader(out))
	for decoder.More() {
		var marked struct {
			SourceID string `json:"source_id"`
			Row      string `json:"row"`
		}
		if err := decoder.Decode(&marked); err != nil {
			t.Fatal(err)
		}
		var row map[string]any
		if err := json.Unmarshal([]byte(marked.Row), &row); err != nil {
			t.Fatal(err)
		}
		got[marked.SourceID] = map[string]any{"whole_read_at": row["whole_read_at"], "previous_whole_read_at": row["previous_whole_read_at"]}
	}
	if !reflect.DeepEqual(got, f.marks) {
		t.Errorf("the marked observations are %v, want %v", got, f.marks)
	}
}

// walksTheObservationsInAnyPageSize walks the observations for the whole reads' rows in pages of
// one row and of seven, as the read-only login, and holds each to the walk the copy makes, in one
// page: each page carries the project's newest observation and last transaction to the next, so a
// read whose two rows a page's edge splits (HOLD's), and a read stamped behind the daemon's clock
// whose run starts a page (HIST's), are found as in one page.
func (f *historyFixture) walksTheObservationsInAnyPageSize() {
	t := f.t
	config, err := pgx.ParseConfig(f.readerURL)
	if err != nil {
		t.Fatal(err)
	}
	config.RuntimeParams["timezone"] = "UTC"
	db, err := connectDispatch(f.ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.conn.Close(context.Background()) }()
	var observations int
	if err := db.conn.QueryRow(f.ctx, "SELECT count(*) FROM legion_observations").Scan(&observations); err != nil {
		t.Fatal(err)
	}
	whole, err := walkWholeReads(f.ctx, db, wholeReadPageRows)
	if err != nil {
		t.Fatal(err)
	}
	pages := map[int]map[string]any{}
	for _, size := range []int{1, 7} {
		if pages[size], err = walkWholeReads(f.ctx, db, size); err != nil {
			t.Fatal(err)
		}
	}
	// HIST's day-19 read, HOLD's day-21 read and HIST's read behind the daemon's clock wrote rows.
	if marked := len(whole[wholeReadProjects].([]string)); marked != 3 {
		t.Errorf("the walk in one page marks %d reads, want the 3 whole reads that wrote rows", marked)
	}
	for size, paged := range pages {
		if !reflect.DeepEqual(paged, whole) {
			t.Errorf("the walk over %d observations in pages of %d rows marks %v, want what one page marks, %v", observations, size, paged, whole)
		}
	}
}

// creditsEachPullRequest checks the copy of Dispatch's credit rows and the rule that reads them.
// The copy stores one row a source row, under the repository GitHub spelled, so an attribution
// event names one stored row: both head rows of acme/tools#5, acme/parts#7 and acme/gears#9 are
// stored, and the population rows beside them. The store's view events.pull_request_issue then
// answers one row a pull request, and these rows hold a case of each part of its rule: a head row
// before a population row (acme/widgets#1 is HIST-1 though its population row was written later),
// the newest move among the head rows (acme/tools#5 is HIST-4, of the row Dispatch does not
// follow), the population row's spelling on a tie (acme/parts#7 is HIST-13) and byte order where
// no population row holds one (acme/gears#9 is HIST-10), and an attribution event published after
// the copy over all of them (acme/widgets#4 moves to HIST-7).
func (f *historyFixture) creditsEachPullRequest() {
	at := f.rowCuts["start"].UTC().Truncate(time.Millisecond).Format("2006-01-02 15:04:05.000")
	stored := f.storedOne("SELECT source_table, source_id, issue_key, project, at >= toDateTime64('" + at + "', 3, 'UTC') FROM " +
		historyTarget + " FINAL WHERE source_table IN ('pull_request_heads', 'delivery_pull_requests') ORDER BY source_table, source_id")
	if want := "delivery_pull_requests\tacme/parts#7\tHIST-14\tHIST\t1\n" +
		"delivery_pull_requests\tacme/tools#5\tHIST-8\tHIST\t1\n" +
		"delivery_pull_requests\tacme/widgets#1\tHIST-9\tHIST\t1\n" +
		"delivery_pull_requests\tacme/widgets#4\tHIST-3\tHIST\t1\n" +
		"pull_request_heads\tAcme/Gears#9\tHIST-10\tHIST\t1\n" +
		"pull_request_heads\tAcme/Parts#7\tHIST-12\tHIST\t1\n" +
		"pull_request_heads\tAcme/Tools#5\tHIST-4\tHIST\t1\n" +
		"pull_request_heads\tAcme/Widgets#1\tHIST-1\tHIST\t1\n" +
		"pull_request_heads\tacme/gadgets#3\tHIST-2\tHIST\t1\n" +
		"pull_request_heads\tacme/gears#9\tHIST-11\tHIST\t1\n" +
		"pull_request_heads\tacme/parts#7\tHIST-13\tHIST\t1\n" +
		"pull_request_heads\tacme/tools#5\tHIST-5\tHIST\t1\n" +
		"pull_request_heads\tacme/widgets#2\t\t\t1"; stored != want {
		f.t.Errorf("credit rows stored as\n%s\nwant\n%s", stored, want)
	}
	// Dispatch's event of a move after the copy, on the issue the pull request reached.
	f.insertBus("notifications.dispatch.issue.HIST.HIST-7.issue.pull_request_attribution_changed", time.Now(),
		dispatchEvent(1_000_003, "HIST-7", attributionChanged, time.Now(), map[string]any{
			"repo": "acme/widgets", "number": 4, "url": "https://github.com/acme/widgets/pull/4",
			"from": "HIST-3", "to": "HIST-7", "source": "link", "reason": "the issue names it"}))
	if f.storedOne("SELECT count() FROM system.tables WHERE database = 'events' AND name = 'pull_request_issue'") != "1" {
		f.t.Errorf("the store's schema holds no %s: testdata/history_schema.sql copies it from the "+
			"deployment repository's transcript-store-infra/events_0002_timeline.sql", creditView)
		return
	}
	// The view reads the links its refresh appends every two minutes; this refresh reads them now.
	f.admin(f.first, "SYSTEM REFRESH VIEW events.pull_request_links_mv")
	f.admin(f.first, "SYSTEM WAIT VIEW events.pull_request_links_mv")
	credits := f.storedOne("SELECT repo, number, issue_key, decided_by FROM " + creditView + " ORDER BY repo, number")
	if want := "acme/gadgets\t3\tHIST-2\tpull_request_heads\n" +
		"acme/gears\t9\tHIST-10\tpull_request_heads\n" +
		"acme/parts\t7\tHIST-13\tpull_request_heads\n" +
		"acme/tools\t5\tHIST-4\tpull_request_heads\n" +
		"acme/widgets\t1\tHIST-1\tpull_request_heads\n" +
		"acme/widgets\t4\tHIST-7\tevent"; credits != want {
		f.t.Errorf("%s answers\n%s\nwant\n%s", creditView, credits, want)
	}
}

// stopsOnAnAttributeTextThatIsNotJSON writes a step whose number attribute was set again after the
// steps' cut over a text that is not JSON before it, a value Dispatch's writer never makes: the
// copy stops on that node, naming it, the attribute and the text, and stores nothing of it. The
// step goes again after.
func (f *historyFixture) stopsOnAnAttributeTextThatIsNotJSON() {
	t, at := f.t, f.times
	f.exec(`INSERT INTO workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		VALUES ('step', 'zz-not-json', 'step', 'public', 'live', '{"issue":"HIST-9","project":"HIST","generation":3}', $1, '{"kind":"session","id":"daemon"}', 0)`,
		at.base.Add(2*24*time.Hour))
	f.exec(`INSERT INTO workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) VALUES
		('step', 'zz-not-json', 'generation', 'value', 'three', $1, '{"kind":"session","id":"daemon"}', 0),
		('step', 'zz-not-json', 'generation', 'value', '3', $2, '{"kind":"session","id":"daemon"}', 0)`,
		at.base.Add(3*24*time.Hour), f.buildCut().Add(time.Hour))
	out, err := f.run("refusal-not-json")
	if want := "workflow_nodes step/zz-not-json cannot be copied: its attribute generation, which is no string, holds the text 'three' before its cut, which is not JSON"; err == nil || !strings.Contains(out, want) {
		t.Errorf("copy of a node whose number attribute's text is not JSON = %v, want it to stop with %q:\n%s", err, want, out)
	}
	if got := f.storedOne("SELECT count() FROM " + historyTarget + " WHERE source_id = 'step/zz-not-json'"); got != "0" {
		t.Errorf("the node the copy stopped on is stored %s times, want none", got)
	}
	f.exec("DELETE FROM workflow_tuples WHERE from_kind = 'step' AND from_id = 'zz-not-json'")
	f.exec("DELETE FROM workflow_nodes WHERE kind = 'step' AND id = 'zz-not-json'")
}

// rereadsAMovedCredit moves a credit before the copy runs again: the new run writes the pull
// request again, dated with its own start, and the newest row names the issue it moved to.
func (f *historyFixture) rereadsAMovedCredit() {
	f.exec("UPDATE pull_request_heads SET issue_key = 'HIST-6' WHERE repo = 'acme/gadgets' AND number = 3")
	if out, err := f.run("credit-moved"); err != nil {
		f.t.Fatalf("copy after a credit moved: %v\n%s", err, out)
	}
	if got := f.storedOne("SELECT argMax(issue_key, at), count() FROM " + historyTarget +
		" FINAL WHERE source_table = 'pull_request_heads' AND source_id = 'acme/gadgets#3'"); got != "HIST-6\t2" {
		f.t.Errorf("the pull request whose credit moved reads, newest first, %q, want HIST-6 over two rows", got)
	}
}

// reachesTheSecondReplica waits for every stored row to reach the other replica.
func (f *historyFixture) reachesTheSecondReplica() {
	deadline := time.Now().Add(2 * time.Minute)
	for !reflect.DeepEqual(f.stored(f.second), f.stored(f.first)) {
		if time.Now().After(deadline) {
			f.t.Fatal("the second replica does not hold the rows the first holds")
		}
		time.Sleep(time.Second)
	}
}

// holdsTheHistoryProfile: the history profile is the one in force, so a setting it fixes is
// refused through the door, and the login reads no other table.
func (f *historyFixture) holdsTheHistoryProfile() {
	for _, sql := range []string{"SELECT 1 SETTINGS log_comment = 'other'", "SELECT 1 SETTINGS max_execution_time = 301", "SELECT count() FROM events.gaps"} {
		h := newHistory(f.doorServer.URL+"/history/", f.tokens.path)
		if _, err := h.door.query(f.ctx, sql); err == nil {
			f.t.Errorf("%s through the door: answered, want refused", sql)
		}
	}
}

// copiesARollbackWindowAlone runs `event-store history windows`, which the deployment runs daily:
// over an empty table it stores the step, run and plan rows of the rollback's window and nothing
// else, by the same keys, so a day's run stores no row the one-time copy stored twice.
func (f *historyFixture) copiesARollbackWindowAlone() {
	t := f.t
	f.admin(f.first, "TRUNCATE TABLE "+historyTarget+" SYNC")
	// The dry run prints each kind's window count, the seed's one rollback, and copies nothing.
	out, err := f.runWindows("windows-dry-run", "--dry-run")
	if err != nil || !strings.Contains(out, eventsKind+"\t1\n") {
		t.Fatalf("the windows dry run = %v, want it to print %q:\n%s", err, eventsKind+"\t1", out)
	}
	if n := f.anyStored(); n != 0 {
		t.Fatalf("the windows dry run stored %d rows, want none", n)
	}
	out, err = f.runWindows("windows")
	if err != nil {
		t.Fatalf("copy of the rollback windows alone: %v\n%s", err, out)
	}
	want := map[string][]string{}
	for _, table := range []string{"workflow_nodes", "workflow_tuples"} {
		for _, key := range f.want[table] {
			at, held := f.windowRow(table, key)
			if held && f.inWindow(at) {
				want[table] = append(want[table], key)
			}
		}
	}
	if len(want["workflow_nodes"]) == 0 || len(want["workflow_tuples"]) == 0 {
		t.Fatalf("the seed holds %d nodes and %d tuples inside the rollback's window: want some of each",
			len(want["workflow_nodes"]), len(want["workflow_tuples"]))
	}
	if got := f.stored(f.first); !reflect.DeepEqual(got, want) {
		for table, keys := range got {
			if !slices.Equal(keys, want[table]) {
				t.Errorf("the windows run stored %d rows of %s, want the %d inside the rollback's window", len(keys), table, len(want[table]))
			}
		}
		for table, keys := range want {
			if _, stored := got[table]; !stored {
				t.Errorf("the windows run stored no row of %s, want %d", table, len(keys))
			}
		}
	}
	t.Logf("the windows run stored %d nodes and %d tuples", len(want["workflow_nodes"]), len(want["workflow_tuples"]))
}

// windowRow is when the row of table source_id names was written.
func (f *historyFixture) windowRow(table, key string) (time.Time, bool) {
	f.t.Helper()
	if table == "workflow_nodes" {
		at, held := f.nodeMade[key]
		return at, held
	}
	var at time.Time
	if err := f.dispatch.QueryRow(f.ctx, "SELECT at FROM workflow_tuples WHERE seq = $1::bigint", key).Scan(&at); err != nil {
		f.t.Fatalf("the tuple %s: %v", key, err)
	}
	return at, true
}

// storesEveryRowUnderASmallerLimitAndAnIdleTimeout copies everything again through a login whose
// profile holds a smaller memory limit: ClickHouse stops the inserts over it, and the copy sends
// each again as halves until every row is stored. The Postgres login's idle timeout is a second
// here and each insert takes longer, so the server ends the copy's session while a page's inserts
// run, and the copy connects again and loses nothing.
func (f *historyFixture) storesEveryRowUnderASmallerLimitAndAnIdleTimeout() {
	t := f.t
	tightMemory := os.Getenv("EVENTSTORE_HISTORY_TIGHT_MEMORY")
	if tightMemory == "" {
		tightMemory = "12000000"
	}
	f.historyLogin("events_history_tight", tightMemory)
	f.admin(f.first, "TRUNCATE TABLE "+historyTarget+" SYNC")
	f.exec("ALTER ROLE " + f.reader + " SET idle_session_timeout = '1s'")
	tight := newStandInDoor(t, f.proxy(f.first), "events_history_tight", "history")
	tightTokens := newKubelet(t, tight)
	tight.setHooks(func(http.ResponseWriter, *http.Request) bool {
		time.Sleep(1500 * time.Millisecond)
		return false
	}, tightTokens.refresh)
	tightServer := httptest.NewServer(tight)
	defer tightServer.Close()
	out, err := f.runCopy("bounded-idle", tightServer, tightTokens.path)
	if err != nil {
		t.Fatalf("copy under the smaller limit and the idle timeout: %v\n%s", err, out)
	}
	if codes := tight.exceptionCodes(); !slices.Contains(codes, "241") {
		t.Fatalf("ClickHouse answered codes %q under the smaller limit, want 241 (MEMORY_LIMIT_EXCEEDED) for an insert over it", codes)
	}
	if !strings.Contains(out, "Dispatch's database ended the session; connecting again") {
		t.Fatalf("the server never ended the copy's idle session, so the case tested nothing:\n%s", out)
	}
	f.storesEveryRowBeforeItsCut("under the smaller limit and the idle timeout", 0)
}
