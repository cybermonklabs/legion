//go:build twobuild && testhooks

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	envoystore "github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const scratchPosts = 16

type scratchState int

const (
	scratchNoneRan scratchState = iota
	scratchReadyRan
	scratchTriggersRan
	scratchAllRan
)

func TestScratchRevert(t *testing.T) {
	for _, c := range []struct {
		name, revert string
		ran          []string
		state        scratchState
	}{
		{name: "none_ran", revert: "SCRATCH_R"},
		{name: "after_101900", revert: "SCRATCH_R1", ran: []string{"SCRATCH_P1"}, state: scratchReadyRan},
		{name: "after_102010", revert: "SCRATCH_R2", ran: []string{"SCRATCH_P2"}, state: scratchTriggersRan},
		{name: "after_102010_and_all_emptied", revert: "SCRATCH_R", ran: []string{"SCRATCH_P2"}, state: scratchTriggersRan},
		{name: "all_ran", revert: "SCRATCH_R", ran: []string{"current"}, state: scratchAllRan},
	} {
		t.Run(c.name, func(t *testing.T) {
			floor := openPreviousBuild(t)
			revert := openBuild(t, c.revert, "scratch")
			roll := &deliveryRoll{twoBuilds: twoBuildsOn(t, floor, twoBuildCurrentBeside(t, floor), previousOnlyDatabase(t, floor))}
			roll.listener = startRollListener(t)
			for _, ran := range c.ran {
				if ran == "current" {
					roll.migrateLane(t, roll.executable)
				} else {
					roll.migrateLane(t, openBuild(t, ran, "scratch").executable())
				}
			}
			roll.scratchRevert(t, revert, c.state == scratchAllRan, c.state >= scratchTriggersRan)
			roll.scratchHeaders(t, os.Getenv(c.revert), c.state)
		})
	}
}

// scratchHeaders runs the statement that the header of each emptied file names, and compares its answer with what the
// header says for a database that ran the first text and for one that did not.
func (r *deliveryRoll) scratchHeaders(t *testing.T, build string, state scratchState) {
	t.Helper()
	want := map[string]struct {
		from     scratchState
		ran, not string
	}{
		"attempt_in_one_row_functions":       {scratchTriggersRan, "attempt_to_delivery_intents()", "<nil>"},
		"attempt_in_one_row":                 {scratchTriggersRan, "5", "0"},
		"event_recipients_truncate":          {scratchAllRan, "true", "false"},
		"delivery_queue_leaves_the_key_fill": {scratchAllRan, "true", "false"},
		"recipients_unmarked":                {scratchAllRan, "true", "false"},
	}
	files, err := filepath.Glob(filepath.Join(build, "migrations", "*.up.sql"))
	if err != nil || len(files) != 6 {
		t.Fatalf("the migrations of the revert: %v (%v), want six files", files, err)
	}
	asked := 0
	for _, file := range files {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(text), "-- Empty: its change was taken back.") {
			t.Logf("scratch header %s keeps its first text", filepath.Base(file))
			continue
		}
		_, name, _ := strings.Cut(strings.TrimSuffix(filepath.Base(file), ".up.sql"), "_")
		var statement strings.Builder
		for line := range strings.Lines(string(text)) {
			if part, ok := strings.CutPrefix(line, "--   "); ok {
				statement.WriteString(part)
			}
		}
		if statement.Len() == 0 {
			t.Logf("scratch header %s names no statement", filepath.Base(file))
			continue
		}
		expected := want[name].not
		if state >= want[name].from {
			expected = want[name].ran
		}
		var answer any
		if err := r.database.Pool.QueryRow(testwait.Context(t), "select (q.a)::text from ("+strings.TrimSuffix(strings.TrimSpace(statement.String()), ";")+") q(a)").Scan(&answer); err != nil {
			t.Errorf("the statement of %s fails: %v\n%s", filepath.Base(file), err, statement.String())
			continue
		}
		asked++
		t.Logf("scratch header %s answers %v", filepath.Base(file), answer)
		if fmt.Sprint(answer) != expected {
			t.Errorf("the statement of %s answers %v, want %s", filepath.Base(file), answer, expected)
		}
	}
	t.Logf("scratch headers asked=%d", asked)
}

func (r *deliveryRoll) scratchControllerRole() string {
	project, _, _ := strings.Cut(r.load.plain, "-")
	return "legion-" + strings.ToLower(project) + "-controller"
}

// scratchController makes a live session hold the controller's role of the load's project, so that a feed can be sent to it.
func (r *deliveryRoll) scratchController(t *testing.T, claims, sessions natsgo.KeyValue) {
	t.Helper()
	role, now := r.scratchControllerRole(), time.Now().UnixMilli()
	for _, entry := range []struct {
		bucket natsgo.KeyValue
		key    string
		value  any
	}{
		{claims, envoystore.RoleClaimKeyOf(role), map[string]any{"holder_session_id": rollHolderOf(role), "claimed_at": now, "renewed_at": now}},
		{sessions, rollHolderOf(role), map[string]any{"session_id": rollHolderOf(role), "machine_id": "scratch-machine", "updated_at": now, "self_subscribed": true}},
	} {
		value, err := json.Marshal(entry.value)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.bucket.Put(entry.key, value); err != nil {
			t.Fatalf("write %s: %v", entry.key, err)
		}
	}
}

// scratchFeed writes a controller.feed of the load's project and returns its event.
func (r *deliveryRoll) scratchFeed(t *testing.T) int64 {
	t.Helper()
	project, _, _ := strings.Cut(r.load.plain, "-")
	var id int64
	if _, err := r.database.Pool.Exec(testwait.Context(t), `select append_controller_feed($1, 1, 'issue.created', '{"kind":"user","id":"alice"}', '[]', 'Created')`, project); err != nil {
		t.Fatalf("write a feed: %v", err)
	}
	if err := r.database.Pool.QueryRow(testwait.Context(t), `select max(id) from events where type = 'controller.feed' and project_key = $1`, project).Scan(&id); err != nil {
		t.Fatalf("read the feed: %v", err)
	}
	return id
}

func (r *deliveryRoll) scratchFeedsInStream(t *testing.T, js natsgo.JetStreamContext, head uint64, feeds []int64) {
	t.Helper()
	holder := rollHolderOf(r.scratchControllerRole())
	for _, id := range feeds {
		copies := map[string]int{}
		for _, message := range readStreamMessagesFrom(t, js, head) {
			if message.item.SourceEventID == strconv.FormatInt(id, 10) {
				copies[message.subject]++
			}
		}
		toHolder, more := 0, false
		for subject, times := range copies {
			if session, ok := subjectnames.AgentSession(subject); ok && session == holder {
				toHolder += times
			}
			more = more || times != 1
		}
		t.Logf("scratch feed %d is in the stream on %v", id, copies)
		if toHolder != 1 || more {
			t.Errorf("feed %d is in the stream on %v, want it once for %s and on no subject twice", id, copies, holder)
		}
	}
}

func (r *deliveryRoll) scratchUnrecordedLines(server *dispatchProcess) int {
	return len(server.linesMatching(lineWant{what: "an event whose write recorded no recipients", holds: func(line dispatchlog.Line) bool {
		return strings.Contains(line.Message, "whose write recorded no recipients")
	}}))
}

func TestScratchRevertAfterASendThatDied(t *testing.T) {
	floor := openPreviousBuild(t)
	revert := openBuild(t, "SCRATCH_R", "scratch")
	roll := &deliveryRoll{twoBuilds: twoBuildsOn(t, floor, twoBuildCurrentBeside(t, floor), previousOnlyDatabase(t, floor))}
	roll.listener = startRollListener(t)
	roll.migrateLane(t, roll.executable)
	current := roll.startAsCurrent(t)
	roll.load = newRollLoad(t, roll.listener, current)
	roll.scratchAwaitSent(t)
	before := len(roll.load.posts)
	roll.listener.holdAnswersTo(rollHeldSession)
	roll.load.mention(current, rollCurrent, "session:"+rollHeldSession, rollHeldSession, false)
	if len(roll.load.posts) != before+1 {
		t.Fatalf("setup: the post was not written: %v", roll.load.faults)
	}
	untilWithin(t, rollWaitWithin, testwait.Poll, "the listener to hold back the answer to the newer build's send", func() (int, bool) {
		return len(roll.listener.held), len(roll.listener.held) == 1
	})
	roll.kill(t, current)
	<-roll.listener.held
	roll.scratchCount(t, "waiting after the kill", scratchWaitingSQL)
	roll.migrateLane(t, revert.executable())
	roll.scratchVersions(t, revert, true)
	roll.build = revert
	server := roll.startRollPrevious(t)
	roll.scratchAwaitSent(t)
	post := roll.load.posts[before]
	sends := roll.listener.sendsOf(post.id)
	t.Logf("scratch the post of the killed build was sent as %+v", sends)
	if len(sends) != 2 || sends[0].by != rollCurrent || sends[1].by != rollPrevious || sends[0].key != sends[1].key || sends[0].duplicate || !sends[1].duplicate {
		t.Errorf("want the post sent by the newer build and then once more under the same key by the revert's server")
	}
	if stored := roll.listener.storedOf(post.id); len(stored) != 1 {
		t.Errorf("the listener stored the post as %+v, want once", stored)
	}
	roll.scratchChecks(t)
	roll.requireAttemptsAndQueueAlike(t)
	stop(t, server)
}

func TestScratchRevertOnANewDatabase(t *testing.T) {
	for _, variable := range []string{"SCRATCH_R", "SCRATCH_R1", "SCRATCH_R2"} {
		t.Run(variable, func(t *testing.T) {
			revert := openBuild(t, variable, "scratch")
			roll := &deliveryRoll{twoBuilds: twoBuildsOn(t, revert, twoBuildCurrentBeside(t, revert), previousOnlyDatabase(t, revert))}
			roll.listener = startRollListener(t)
			roll.scratchVersions(t, revert, true)
			server := roll.startRollPrevious(t)
			roll.load = newRollLoad(t, roll.listener, server)
			for n := range int64(scratchPosts) {
				roll.load.writeOne(server, rollPrevious, n)
			}
			roll.scratchAwaitSent(t)
			roll.scratchChecks(t)
			stop(t, server)
		})
	}
}

func (r *deliveryRoll) scratchCount(t *testing.T, what, query string, arguments ...any) int {
	t.Helper()
	var n int
	if err := r.database.Pool.QueryRow(testwait.Context(t), query, arguments...).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", what, err)
	}
	t.Logf("scratch count %s = %d", what, n)
	return n
}

const (
	scratchWaitingSQL     = `select count(*) from delivery_intents where state = 'pending'`
	scratchUnpublishedSQL = `select count(*) from event_delivery where ` + unpublishedEventPredicate
	scratchFeedsSQL       = `select count(*) from events where type = 'controller.feed'`
	scratchUnmarkedSQL    = `select count(*) from events e where exists (select from event_recipients r where r.event_id = e.id) and not exists (select from event_recipients_written w where w.event_id = e.id)`
)

func (r *deliveryRoll) scratchAwaitSent(t *testing.T) {
	t.Helper()
	untilWithin(t, rollWaitWithin, testwait.Poll, "no event to be left unsent and no row of the queue to wait", func() (string, bool) {
		var unsent, waiting int
		if err := r.database.Pool.QueryRow(testwait.Context(t), `select (`+scratchUnpublishedSQL+`), (`+scratchWaitingSQL+`)`).Scan(&unsent, &waiting); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%d unsent, %d waiting", unsent, waiting), unsent == 0 && waiting == 0
	})
}

func (r *deliveryRoll) scratchChecks(t *testing.T) {
	t.Helper()
	if len(r.load.faults) != 0 {
		t.Errorf("writes failed: %v", r.load.faults)
	}
	repeated := r.requireEachAttemptStoredOnce(t)
	t.Logf("scratch posts=%d repeated=%d", len(r.load.posts), repeated)
}

func (r *deliveryRoll) scratchVersions(t *testing.T, build previousBuild, must bool) {
	t.Helper()
	command := dispatchCommand(t, build.executable().path, map[string]string{"DATABASE_URL": r.databaseURL(t)}, "versions")
	output, err := command.CombinedOutput()
	t.Logf("scratch versions of %s: %v\n%s", shortCommit(build.commit), err, output)
	if err != nil && must {
		t.Errorf("versions refuses the database: %v", err)
	}
}

func (r *deliveryRoll) scratchRevert(t *testing.T, revert previousBuild, newWrites, alike bool) {
	t.Helper()
	ctx := testwait.Context(t)
	conn := testnats.Connect(t, r.nats)
	defer conn.Close()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	claims := testnats.CreateKeyValueOn(t, conn, &natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket})
	sessions := testnats.CreateKeyValueOn(t, conn, &natsgo.KeyValueConfig{Bucket: bus.SessionBucket})
	older := r.startRollPrevious(t)
	writers := map[string]*dispatchProcess{rollPrevious: older}
	if newWrites {
		writers[rollCurrent] = r.startAsCurrent(t)
	}
	head, began := streamHead(t, js), r.databaseNow(t)
	r.load = newRollLoad(t, r.listener, older)
	r.scratchController(t, claims, sessions)
	r.scratchAwaitSent(t)
	sentBefore := r.listener.sentBy(rollPrevious) + r.listener.sentBy(rollCurrent)

	if _, err := r.database.Pool.Exec(ctx, `insert into duty_holds (name, holder, token, expires_at, token_write) values ($1, gen_random_uuid(), 'scratch/0', now() + interval '1 hour', gen_random_uuid())
		on conflict (name) do update set holder = excluded.holder, token = excluded.token, expires_at = excluded.expires_at, token_write = excluded.token_write`, handOverHold); err != nil {
		t.Fatalf("take the right to send: %v", err)
	}
	for name, writer := range writers {
		for n := range int64(scratchPosts) {
			r.load.writeOne(writer, name, n)
		}
		r.load.message(writer, name)
		r.load.broadcast(writer, name)
	}
	feeds := []int64{r.scratchFeed(t)}
	waited := r.scratchCount(t, "waiting before the revert", scratchWaitingSQL)
	r.scratchCount(t, "unpublished before the revert", scratchUnpublishedSQL)
	r.scratchCount(t, "controller feeds before the revert", scratchFeedsSQL)
	r.scratchCount(t, "events with recipients and no mark", scratchUnmarkedSQL)
	if sent := r.listener.sentBy(rollPrevious) + r.listener.sentBy(rollCurrent) - sentBefore; sent != 0 || waited == 0 {
		t.Fatalf("setup: %d posts were sent before the revert and %d wait, want none sent and some that wait", sent, waited)
	}
	for _, writer := range writers {
		stop(t, writer)
	}
	if left := r.scratchCount(t, "waiting after the stop", scratchWaitingSQL); left != waited {
		t.Fatalf("setup: %d posts wait after the stop, want %d", left, waited)
	}
	if _, err := r.database.Pool.Exec(ctx, `delete from duty_holds where name = $1`, handOverHold); err != nil {
		t.Fatal(err)
	}

	r.scratchVersions(t, revert, newWrites)
	r.migrateLane(t, revert.executable())
	r.scratchVersions(t, revert, true)
	r.build = revert
	server := r.startRollPrevious(t)
	r.scratchAwaitSent(t)
	t.Logf("scratch the revert's server sent what waited")
	for n := range int64(scratchPosts) {
		r.load.writeOne(server, rollPrevious, n)
	}
	feeds = append(feeds, r.scratchFeed(t))
	r.load.message(server, rollPrevious)
	r.load.broadcast(server, rollPrevious)
	for range 3 {
		r.load.retryOne(server, rollPrevious)
	}
	r.scratchAwaitSent(t)
	r.scratchChecks(t)
	r.requireEventsInStreamOnce(t, js, head, r.events(t, began, r.databaseNow(t)))
	r.scratchFeedsInStream(t, js, head, feeds)
	t.Logf("scratch the revert's server logged %d events whose write recorded no recipients", r.scratchUnrecordedLines(server))
	if alike {
		r.requireAttemptsAndQueueAlike(t)
	}
	r.scratchCount(t, "events with recipients and no mark at the end", scratchUnmarkedSQL)
	stop(t, server)
}
