//go:build twobuild && testhooks

package main

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const scratchPosts = 16

func TestScratchRevert(t *testing.T) {
	for _, c := range []struct {
		name, revert string
		ran          []string
		newWrites    bool
	}{
		{name: "none_ran", revert: "SCRATCH_REVERT_BUILD"},
		{name: "first_ran", revert: "SCRATCH_REVERT_BUILD", ran: []string{"SCRATCH_FIRST_BUILD"}},
		{name: "all_ran", revert: "SCRATCH_REVERT_BUILD", ran: []string{"current"}, newWrites: true},
		{name: "first_ran_in_production", revert: "SCRATCH_REVERT_KEEPS_FIRST_BUILD", ran: []string{"SCRATCH_FIRST_BUILD"}},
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
					first := openBuild(t, ran, "scratch")
					roll.migrateLane(t, first.executable())
				}
			}
			roll.scratchRevert(t, revert, c.newWrites)
		})
	}
}

func TestScratchRevertAfterASendThatDied(t *testing.T) {
	floor := openPreviousBuild(t)
	revert := openBuild(t, "SCRATCH_REVERT_BUILD", "scratch")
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
	roll.scratchVersions(t, revert, revert.commit != floor.commit)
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
	for _, variable := range []string{"SCRATCH_REVERT_BUILD", "SCRATCH_REVERT_KEEPS_FIRST_BUILD"} {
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

func (r *deliveryRoll) scratchRevert(t *testing.T, revert previousBuild, newWrites bool) {
	t.Helper()
	ctx := testwait.Context(t)
	conn := testnats.Connect(t, r.nats)
	defer conn.Close()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	older := r.startRollPrevious(t)
	writers := map[string]*dispatchProcess{rollPrevious: older}
	if newWrites {
		writers[rollCurrent] = r.startAsCurrent(t)
	}
	head, began := streamHead(t, js), r.databaseNow(t)
	r.load = newRollLoad(t, r.listener, older)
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
	r.load.message(server, rollPrevious)
	r.load.broadcast(server, rollPrevious)
	for range 3 {
		r.load.retryOne(server, rollPrevious)
	}
	r.scratchAwaitSent(t)
	r.scratchChecks(t)
	r.requireEventsInStreamOnce(t, js, head, r.events(t, began, r.databaseNow(t)))
	if newWrites {
		r.requireAttemptsAndQueueAlike(t)
	}
	r.scratchCount(t, "events with recipients and no mark at the end", scratchUnmarkedSQL)
	stop(t, server)
}
