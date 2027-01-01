package bus_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const nextKeptRole = "next-kept"

func (s unreadableStream) storeOne(t *testing.T, subject string) uint64 {
	t.Helper()
	return s.store(t, subject, 1)[0]
}

func (s unreadableStream) storeOtherRoles(t *testing.T, name string, roles int) {
	t.Helper()
	for i := range roles {
		role := fmt.Sprintf("%s-%d", name, i)
		s.store(t, bus.KeptRoleSubject(role), 1)
		s.store(t, bus.KeptRoleCursorSubject(role), 1)
	}
}

func searchesSince(reads []bustest.StoredRead) []bustest.StoredRead {
	var searches []bustest.StoredRead
	for _, read := range reads {
		if read.Kind == bustest.NextRead && !slices.Contains(searches, read) {
			searches = append(searches, read)
		}
	}
	return searches
}

func sequencesReadSince(reads []bustest.StoredRead) []uint64 {
	var sequences []uint64
	for _, read := range reads {
		if read.Kind == bustest.SequenceRead && !slices.Contains(sequences, read.Seq) {
			sequences = append(sequences, read.Seq)
		}
	}
	return sequences
}

func TestNoSearchForALanesNextKeptMessageCrossesAnotherKeptMessage(t *testing.T) {
	t.Parallel()
	const between = 10
	s := newUnreadableStream(t)
	lane := bus.KeptRoleSubject(nextKeptRole)
	s.storeOne(t, unreadableSubject())
	ended := s.storeOne(t, lane)
	s.storeOtherRoles(t, "before", between)
	next := s.storeOne(t, lane)
	s.storeOtherRoles(t, "after", between)
	newest := s.storeOne(t, lane)
	find := func(what string, after uint64) {
		t.Helper()
		before := len(s.reads.Reads())
		stored, searched, err := s.client.NextKeptMessage(testwait.Context(t), lane, after, bus.KeptSearch{})
		if err != nil || stored.Sequence != next || stored.Subject != lane || searched.Through != next-1 {
			t.Fatalf("%s: the next message of %s after %d is %s at %d, past the kept message at %d (%v); want the one at %d", what, lane, after, stored.Subject, stored.Sequence, searched.Through, err, next)
		}
		searches := searchesSince(s.reads.Reads()[before:])
		for _, search := range searches {
			if search.Subject == lane {
				t.Errorf("%s: a search of %s started at %d, want none: the server holds every publish while a search crosses blocks", what, lane, search.Seq)
			}
		}
		if want := 2*between + 1; len(searches) != want {
			t.Errorf("%s: %d searches found the message behind %d kept messages of other roles, want %d: one for each kept message crossed and one for its own", what, len(searches), 2*between, want)
		}
		if sequences := sequencesReadSince(s.reads.Reads()[before:]); !slices.Equal(sequences, []uint64{newest}) {
			t.Errorf("%s: the read asked for the sequences %v, want the lane's newest alone, at %d", what, sequences, newest)
		}
	}
	find("past an ended message", ended)
	if err := s.js.DeleteMsg(bus.Stream, ended); err != nil {
		t.Fatalf("remove the lane's oldest message, at %d: %v", ended, err)
	}
	find("from the stream's start, once the lane's oldest message has left", 0)
}

func TestALanesOnlyMessageCostsNoWalk(t *testing.T) {
	t.Parallel()
	s := newUnreadableStream(t)
	lane := bus.KeptRoleSubject(nextKeptRole)
	s.storeOtherRoles(t, "earlier", 10)
	only := s.storeOne(t, lane)
	s.storeOtherRoles(t, "later", 5)
	for _, after := range []uint64{0, only / 2} {
		before := len(s.reads.Reads())
		stored, _, err := s.client.NextKeptMessage(testwait.Context(t), lane, after, bus.KeptSearch{})
		if err != nil || stored.Sequence != only {
			t.Fatalf("the next message of %s after %d is at %d (%v), want its only one, at %d", lane, after, stored.Sequence, err, only)
		}
		if searches := searchesSince(s.reads.Reads()[before:]); len(searches) != 0 {
			t.Errorf("the read of a lane's only message after %d sent the searches %+v, want none", after, searches)
		}
		if sequences := sequencesReadSince(s.reads.Reads()[before:]); !slices.Equal(sequences, []uint64{only}) {
			t.Errorf("the read of a lane's only message after %d asked for the sequences %v, want %d alone", after, sequences, only)
		}
	}
}

func TestTheNextKeptMessageIsTheOneASearchBySubjectAnswers(t *testing.T) {
	t.Parallel()
	s := newUnreadableStream(t)
	ctx := testwait.Context(t)
	lane, keepTime := bus.KeptRoleSubject(nextKeptRole), bus.KeptRoleForSubject(30*time.Minute, nextKeptRole)
	cursor, notices := bus.KeptRoleCursorSubject(nextKeptRole), bus.KeptExpiredSubjectPrefix+">"
	s.storeOne(t, lane)
	left := s.storeOne(t, cursor)
	if err := s.js.PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: left + 1}); err != nil {
		t.Fatalf("purge the stream up to %d: %v", left, err)
	}
	for _, subject := range []string{
		keepTime, lane, cursor, bus.KeptExpiredSubject("other"), unreadableSubject(),
		lane, keepTime, bus.KeptExpiredSubject(nextKeptRole),
	} {
		s.storeOne(t, subject)
	}
	removed := s.storeOne(t, bus.KeptRoleSubject("other"))
	if err := s.js.DeleteMsg(bus.Stream, removed); err != nil {
		t.Fatalf("remove the message at %d: %v", removed, err)
	}
	for _, subject := range []string{lane, keepTime, cursor, notices, bus.KeptRoleSubject("never-kept")} {
		for seq := left; seq <= removed+1; seq++ {
			want, wantErr := s.client.NextStoredMessage(ctx, subject, seq)
			got, _, err := s.client.NextKeptMessage(ctx, subject, seq-1, bus.KeptSearch{})
			if got.Sequence != want.Sequence || got.Subject != want.Subject || errors.Is(err, natsgo.ErrMsgNotFound) != errors.Is(wantErr, natsgo.ErrMsgNotFound) || (err == nil) != (wantErr == nil) {
				t.Errorf("the next message of %s from %d is %s at %d (%v), want what a search by the subject answers, %s at %d (%v)", subject, seq, got.Subject, got.Sequence, err, want.Subject, want.Sequence, wantErr)
			}
		}
	}
}

func TestALaneThatLeavesDuringTheWalkEndsIt(t *testing.T) {
	t.Parallel()
	s := newUnreadableStream(t)
	lane := bus.KeptRoleSubject(nextKeptRole)
	s.storeOne(t, unreadableSubject())
	finished := s.storeOne(t, lane)
	s.storeOtherRoles(t, "between", 3)
	s.storeOne(t, lane)
	walked := 0
	s.reads.Before(func(read bustest.StoredRead) {
		if read.Kind != bustest.NextRead {
			return
		}
		if walked++; walked == 2 {
			if err := s.js.PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Subject: lane}); err != nil {
				t.Errorf("remove every message of %s during the walk: %v", lane, err)
			}
		}
	})
	if stored, _, err := s.client.NextKeptMessage(testwait.Context(t), lane, finished, bus.KeptSearch{}); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatalf("the next message of a lane that left during the walk is at %d (%v), want nats.ErrMsgNotFound", stored.Sequence, err)
	}
}

func TestAWalkThatEndsEarlySaysWhereALaterOneGoesOn(t *testing.T) {
	t.Parallel()
	const crossed = 5
	s := newUnreadableStream(t)
	lane := bus.KeptRoleSubject(nextKeptRole)
	s.storeOne(t, unreadableSubject())
	finished := s.storeOne(t, lane)
	s.storeOtherRoles(t, "between", crossed)
	next := s.storeOne(t, lane)
	ctx, cut := context.WithCancel(testwait.Context(t))
	defer cut()
	s.reads.Before(func(read bustest.StoredRead) {
		if read.Kind == bustest.NextRead && read.Seq == finished+1+crossed {
			cut()
		}
	})
	_, searched, err := s.client.NextKeptMessage(ctx, lane, finished, bus.KeptSearch{})
	if !errors.Is(err, context.Canceled) || searched.Through != finished+crossed {
		t.Fatalf("the walk cut at %d answered %v, past the kept message at %d; want context.Canceled and the one at %d", finished+1+crossed, err, searched.Through, finished+crossed)
	}
	before := len(s.reads.Reads())
	stored, _, err := s.client.NextKeptMessage(testwait.Context(t), lane, finished, searched)
	if err != nil || stored.Sequence != next {
		t.Fatalf("the walk that went on past the kept message at %d found the message at %d (%v), want %d", searched.Through, stored.Sequence, err, next)
	}
	for _, search := range searchesSince(s.reads.Reads()[before:]) {
		if search.Seq <= finished+crossed {
			t.Errorf("the walk that went on past the kept message at %d read %s from %d again", finished+crossed, search.Subject, search.Seq)
		}
	}
	searched.Leader.Since = searched.Leader.Since.Add(time.Hour)
	before = len(s.reads.Reads())
	stored, _, err = s.client.NextKeptMessage(testwait.Context(t), lane, finished, searched)
	if err != nil || stored.Sequence != next {
		t.Fatalf("the walk under another leader found the message at %d (%v), want %d", stored.Sequence, err, next)
	}
	if searches := searchesSince(s.reads.Reads()[before:]); searches[0].Seq != finished+1 {
		t.Errorf("the walk under another leader began at %d, want %d: that leader may hold a message whole that the first one skipped", searches[0].Seq, finished+1)
	}
}

func TestAWalkTheLeaderCannotServeIsNotTheEndOfTheLane(t *testing.T) {
	t.Parallel()
	s := newUnreadableStream(t)
	lane := bus.KeptRoleSubject(nextKeptRole)
	s.storeOne(t, unreadableSubject())
	finished := s.storeOne(t, lane)
	s.storeOtherRoles(t, "between", 2)
	s.storeOne(t, lane)
	s.reads.Fail(bustest.NextRead, bus.KeptTopicPrefix+">", -1)
	if stored, _, err := s.client.NextKeptMessage(testwait.Context(t), lane, finished, bus.KeptSearch{}); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("the next message of %s behind one the leader does not return is at %d (%v), want bus.ErrUnreadableSubject", lane, stored.Sequence, err)
	}
}

func TestASearchGoesOnFromItsProgressOnlyWhereItsWitnessReads(t *testing.T) {
	t.Parallel()
	const crossed = 6
	for _, row := range []struct {
		name  string
		after func(t *testing.T, s unreadableStream, lane string)
		from  uint64
	}{
		{name: "the witness reads again", after: func(_ *testing.T, s unreadableStream, _ string) { s.reads.Heal() }, from: crossed},
		{name: "the witness cannot be read and a newer message stands", after: func(t *testing.T, s unreadableStream, lane string) { s.storeOne(t, lane) }},
		{name: "the witness cannot be read and is still the newest", after: func(_ *testing.T, s unreadableStream, lane string) { s.reads.Fail(bustest.LastRead, lane, -1) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newUnreadableStream(t)
			lane := bus.KeptRoleSubject(nextKeptRole)
			s.storeOne(t, unreadableSubject())
			finished := s.storeOne(t, lane)
			s.storeOtherRoles(t, "between", crossed/2)
			next := s.storeOne(t, lane)
			witness := s.storeOne(t, lane)
			s.storeOtherRoles(t, "later", 1)
			s.reads.FailAt(witness, -1)
			ctx, cut := context.WithCancel(testwait.Context(t))
			defer cut()
			walks := 0
			s.reads.Before(func(read bustest.StoredRead) {
				if read.Kind == bustest.NextRead && read.Seq == finished+1 {
					if walks++; walks > 1 {
						cut()
					}
				}
			})
			stored, searched, err := s.client.NextKeptMessage(ctx, lane, finished, bus.KeptSearch{})
			s.reads.Before(nil)
			if !errors.Is(err, bus.ErrUnreadableSubject) || searched.Through != finished+crossed {
				t.Fatalf("the search whose witness at %d the leader does not return answered the message at %d (%v) with progress to %d; want bus.ErrUnreadableSubject and progress to %d: the stream still holds the witness", witness, stored.Sequence, err, searched.Through, finished+crossed)
			}

			row.after(t, s, lane)
			before := len(s.reads.Reads())
			stored, _, err = s.client.NextKeptMessage(testwait.Context(t), lane, finished, searched)

			if err != nil || stored.Sequence != next {
				t.Fatalf("the search that goes on found the message at %d (%v), want the one at %d", stored.Sequence, err, next)
			}
			if searches, want := searchesSince(s.reads.Reads()[before:]), finished+1+row.from; len(searches) == 0 || searches[0].Seq != want {
				t.Errorf("the search that goes on read %+v, want its first from %d", searches, want)
			}
		})
	}
}

func TestAKeptMessageLeftOnlyWhereTheStreamHoldsNoneThere(t *testing.T) {
	t.Parallel()
	s := newUnreadableStream(t)
	lane := bus.KeptRoleSubject(nextKeptRole)
	positionOf := func(seq uint64) bus.KeptPosition {
		t.Helper()
		stored, err := s.client.NextStoredMessage(testwait.Context(t), lane, seq)
		if err != nil || stored.Sequence != seq {
			t.Fatalf("read the message at %d of %s: %d, %v", seq, lane, stored.Sequence, err)
		}
		return bus.KeptPosition{Sequence: seq, Stored: stored.Time}
	}
	standing, unread, removed := s.storeOne(t, lane), s.storeOne(t, lane), s.storeOne(t, lane)
	s.storeOne(t, lane)
	stands, unreadable, left := positionOf(standing), positionOf(unread), positionOf(removed)
	replaced := stands
	replaced.Stored = replaced.Stored.Add(-time.Hour)
	if err := s.js.DeleteMsg(bus.Stream, removed); err != nil {
		t.Fatalf("remove the message at %d: %v", removed, err)
	}
	s.reads.FailAt(unread, -1)
	before := len(s.reads.Reads())
	for _, row := range []struct {
		name  string
		at    bus.KeptPosition
		holds bool
		err   error
	}{
		{name: "a message the stream holds", at: stands, holds: true},
		{name: "a message the server cannot read, with a later one on its lane", at: unreadable, err: bus.ErrUnreadableSubject},
		{name: "a message the stream removed", at: left},
		{name: "another message at the sequence", at: replaced},
		{name: "no message"},
	} {
		stored, holds, err := s.client.KeptMessageAt(testwait.Context(t), row.at)
		if holds != row.holds || !errors.Is(err, row.err) || holds && stored.Sequence != row.at.Sequence {
			t.Errorf("%s: the read at %d answered the message at %d, held %t, %v; want held %t and %v", row.name, row.at.Sequence, stored.Sequence, holds, err, row.holds, row.err)
		}
	}
	if searches := searchesSince(s.reads.Reads()[before:]); len(searches) != 0 {
		t.Errorf("the reads of known positions sent the searches %+v, want none", searches)
	}
}

func TestAStreamThatLosesItsTailUnderASearchHidesNoCopy(t *testing.T) {
	t.Parallel()
	const roles = 3
	for _, row := range []struct {
		name   string
		single bool
		at     uint64
		cut    bool
	}{
		{name: "during the walk", at: 4},
		{name: "between a walk that ended early and the next", at: 4, cut: true},
		{name: "before the read of the lane's only message", single: true, at: 2*roles + 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newUnreadableStream(t, bus.WithKeepInterval(time.Hour))
			lane := bus.KeptRoleSubject(nextKeptRole)
			after := s.storeOne(t, unreadableSubject())
			if !row.single {
				after = s.storeOne(t, lane)
			}
			conn := testnats.Connect(t, testnats.URL(t))
			t.Cleanup(conn.Close)
			snap, err := testnats.SnapshotStream(testwait.Context(t), conn, bus.Stream)
			if err != nil {
				t.Fatalf("take a snapshot of the stream: %v", err)
			}
			s.storeOtherRoles(t, "lost", roles)
			s.storeOne(t, lane)
			var waiting uint64
			loseTail := func() {
				if err := s.js.DeleteStream(bus.Stream); err != nil {
					t.Errorf("delete the stream: %v", err)
				}
				if err := testnats.RestoreStream(testwait.Context(t), conn, bus.Stream, snap); err != nil {
					t.Errorf("restore the stream under its identity: %v", err)
				}
				waiting = s.storeOne(t, lane)
				s.storeOtherRoles(t, "again", roles)
				if !row.single {
					s.storeOne(t, lane)
				}
			}
			ctx, cut := context.WithCancel(testwait.Context(t))
			defer cut()
			var reached sync.Once
			s.reads.Before(func(read bustest.StoredRead) {
				if read.Seq != after+row.at {
					return
				}
				reached.Do(func() {
					if row.cut {
						cut()
					} else {
						loseTail()
					}
				})
			})

			stored, searched, err := s.client.NextKeptMessage(ctx, lane, after, bus.KeptSearch{})
			if row.cut {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("the walk cut at %d answered the message at %d (%v), want context.Canceled", after+row.at, stored.Sequence, err)
				}
				loseTail()
				stored, _, err = s.client.NextKeptMessage(testwait.Context(t), lane, after, searched)
			}
			if waiting == 0 {
				t.Fatalf("no read started at %d, so the stream lost nothing", after+row.at)
			}
			if err != nil || stored.Subject != lane || stored.Sequence != waiting {
				t.Fatalf("the next message of %s is %s at %d (%v), want the one at %d, stored after the stream lost its tail", lane, stored.Subject, stored.Sequence, err, waiting)
			}
		})
	}
}

func TestAFormerLeadersCountOfOneSkipsNoCopy(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	infos := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO."+bus.Stream)
	client, err := bus.ConnectOwningStream([]string{infos.URL()}, bus.WithKeepInterval(time.Hour))
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	lane := bus.KeptRoleSubject(nextKeptRole)
	var copies [2]uint64
	for i := range copies {
		ack, err := client.JS().Publish(lane, []byte(`{"n":1}`), natsgo.Context(testwait.Context(t)))
		if err != nil {
			t.Fatalf("store on %s: %v", lane, err)
		}
		copies[i] = ack.Sequence
	}
	former := testnats.Connect(t, url)
	t.Cleanup(former.Close)
	answered := "test.kept-count." + id.New()
	answer := fmt.Sprintf(`{"type":"io.nats.jetstream.api.v1.stream_info_response","config":{"name":%q},"total":1,"state":{"messages":1,"last_seq":%d,"subjects":{%q:1}},"cluster":{"name":"cluster","leader":"n1","replicas":[{"name":"n2","current":true}]}}`, bus.Stream, copies[0], lane)
	if _, err := former.Subscribe(answered, func(request *natsgo.Msg) {
		if err := request.Respond([]byte(answer)); err != nil {
			t.Errorf("answer the stream info as a former leader that lacks the newest copy: %v", err)
		}
	}); err != nil {
		t.Fatalf("subscribe in the former leader's place: %v", err)
	}
	if err := former.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the subscription in the former leader's place: %v", err)
	}
	infos.Misdirect(0, 1<<10, answered)

	if stored, _, err := client.NextKeptMessage(testwait.Context(t), lane, 0, bus.KeptSearch{}); err != nil || stored.Sequence != copies[0] {
		t.Errorf("with a former leader's count of one the next copy is at %d (%v), want the one at %d: a drain that takes the newer copy ends the older one unread", stored.Sequence, err, copies[0])
	}
	if infos.Sent() == 0 {
		t.Error("the read asked for no count, so the test shows nothing")
	}
}

func keepBody(t *testing.T, client *bus.Client, subject, body string) uint64 {
	t.Helper()
	ack, err := client.JS().Publish(subject, []byte(body), natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("store %s on %s: %v", body, subject, err)
	}
	return ack.Sequence
}

func TestASearchUnderTwoLeadersSkipsNoMessageEitherOfThemHolds(t *testing.T) {
	t.Parallel()
	const relayed, first, second = 0, 1, 2
	cluster := testnats.StartCluster(t, 3)
	reads := bustest.StartUnreadableReads(t, cluster.URLs()[relayed])
	client, err := bus.ConnectOwningStream([]string{reads.URL()}, bus.WithReplicas(3))
	if err != nil {
		t.Fatalf("connect to the cluster: %v", err)
	}
	t.Cleanup(client.Close)
	lane := bus.KeptRoleSubject(nextKeptRole)
	const firstCannotRead, secondCannotRead = `{"unread by":"the first leader"}`, `{"unread by":"the second leader"}`
	finished := keepBody(t, client, lane, `{"finished":true}`)
	waiting := keepBody(t, client, lane, firstCannotRead)
	between := keepBody(t, client, bus.KeptRoleSubject("other"), `{"other":true}`)
	keepBody(t, client, lane, secondCannotRead)
	last := keepBody(t, client, lane, `{"last":true}`)
	cluster.AwaitStreamStored(t, "$G", bus.Stream, 3, last)
	for _, damage := range []struct {
		member int
		body   string
	}{{first, firstCannotRead}, {second, secondCannotRead}} {
		cluster.Servers[damage.member].FlipStored(t, bus.Stream, []byte(damage.body))
		cluster.AwaitReady(t)
		cluster.AwaitStreamStored(t, "$G", bus.Stream, 3, last)
	}
	cluster.MoveStreamLeader(t, bus.Stream, first)
	var moved sync.Once
	reads.Before(func(read bustest.StoredRead) {
		if read.Kind == bustest.NextRead && read.Seq == between+1 {
			moved.Do(func() { cluster.MoveStreamLeader(t, bus.Stream, second) })
		}
	})

	stored, _, err := client.NextKeptMessage(testwait.Context(t), lane, finished, bus.KeptSearch{})

	if err != nil || stored.Sequence != waiting {
		t.Fatalf("a search that two leaders answered found the message at %d (%v), want the one at %d, which the second leader holds whole", stored.Sequence, err, waiting)
	}
}

func TestASearchTheLeaderCountsNothingForFindsTheNextMessage(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	infos := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO."+bus.Stream)
	clk := clocktest.New(time.Now())
	client, err := bus.ConnectOwningStream([]string{infos.URL()}, bus.WithClock(clk), bus.WithKeepInterval(time.Hour), bus.WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	lane := bus.KeptRoleSubject(nextKeptRole)
	finished := keepBody(t, client, lane, `{"finished":true}`)
	keepBody(t, client, bus.KeptRoleSubject("other"), `{"other":true}`)
	next := keepBody(t, client, lane, `{"next":true}`)
	keepBody(t, client, lane, `{"last":true}`)
	infos.Arm(1 << 10)
	type found struct {
		stored   bus.StoredMessage
		searched bus.KeptSearch
		err      error
	}
	searches := make(chan found, 1)
	ctx := testwait.Context(t)
	go func() {
		stored, searched, err := client.NextKeptMessage(ctx, lane, finished, bus.KeptSearch{})
		searches <- found{stored, searched, err}
	}()
	testwait.Until(t, "the search to ask the leader for the lane's count", func() (int, bool) {
		sent := infos.Sent()
		return sent, sent > 0
	})
	clk.Advance(time.Second)

	got := testwait.Receive(t, "the search to go on with no count", searches)

	if got.err != nil || got.stored.Sequence != next {
		t.Fatalf("the search found the message at %d (%v), want the one at %d", got.stored.Sequence, got.err, next)
	}
	if got.searched != (bus.KeptSearch{}) {
		t.Errorf("the search kept %+v, want no progress: no leader said that it read what the search crossed", got.searched)
	}
}

func TestADamagedNewestMessageHidesNoneBeforeIt(t *testing.T) {
	t.Parallel()
	server, url := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{url})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	const damaged = `{"notice":"damaged"}`
	notices := bus.KeptExpiredSubjectPrefix + ">"
	keepBody(t, client, bus.KeptRoleSubject("before"), `{"before":true}`)
	older := keepBody(t, client, bus.KeptExpiredSubject("older"), `{"notice":"whole"}`)
	keepBody(t, client, bus.KeptRoleSubject("between"), `{"between":true}`)
	newer := keepBody(t, client, bus.KeptExpiredSubject("newer"), damaged)
	keepBody(t, client, bus.KeptRoleSubject("after"), `{"after":true}`)
	flipAndReconnect := func() {
		t.Helper()
		previous := client.Connection()
		before := previous.Stats().Reconnects
		server.FlipStored(t, bus.Stream, []byte(damaged))
		// The server can start before the client has noticed its old socket closed.
		testwait.Until(t, "the client to reconnect after the broker restart", func() (uint64, bool) {
			connected := client.ConnectedConn()
			reconnects := previous.Stats().Reconnects
			return reconnects, connected != nil && connected.IsConnected() &&
				(connected != previous || reconnects > before)
		})
	}
	flipAndReconnect()
	ctx := testwait.Context(t)

	stored, searched, err := client.NextKeptMessage(ctx, notices, 0, bus.KeptSearch{})
	if err != nil || stored.Sequence != older {
		t.Fatalf("with the newest notice damaged the first one is at %d (%v), want the one at %d", stored.Sequence, err, older)
	}
	for range 2 {
		stored, searched, err = client.NextKeptMessage(ctx, notices, older, searched)
		if !errors.Is(err, bus.ErrUnreadableSubject) {
			t.Fatalf("past the last whole notice the next one is at %d (%v), want bus.ErrUnreadableSubject: a damaged notice is not the end", stored.Sequence, err)
		}
	}
	flipAndReconnect()
	if whole, err := client.LastStoredMessage(ctx, notices); err != nil || whole.Sequence != newer {
		t.Fatalf("with the damaged notice whole again the newest one is at %d (%v), want it, at %d", whole.Sequence, err, newer)
	}
	keepBody(t, client, bus.KeptExpiredSubject("newest"), `{"notice":"newest"}`)
	if searched.Leader, err = client.StreamLeader(ctx); err != nil {
		t.Fatalf("read who leads the stream: %v", err)
	}
	stored, _, err = client.NextKeptMessage(ctx, notices, older, searched)
	if err != nil || stored.Sequence != newer {
		t.Fatalf("with the damaged notice whole again the next one is at %d (%v), want it, at %d: the search that passed it could not read it", stored.Sequence, err, newer)
	}
}

func TestOneStaleNewestMessageEndsNoSearch(t *testing.T) {
	t.Parallel()
	const pastEverySequence = uint64(1) << 62
	for _, row := range []struct {
		name  string
		stale func(ended uint64) uint64
	}{
		{name: "it names the ended message", stale: func(ended uint64) uint64 { return ended }},
		{name: "it names no message", stale: func(uint64) uint64 { return pastEverySequence }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			lane := bus.KeptRoleSubject(nextKeptRole)
			var stale atomic.Uint64
			relay := testnats.StartPublishRewriteRelayOn(t, testnats.URL(t), "$JS.API.STREAM.MSG.GET."+bus.Stream, func(data []byte) ([]byte, error) {
				var request struct {
					LastFor string `json:"last_by_subj"`
				}
				if err := json.Unmarshal(data, &request); err != nil {
					return nil, err
				}
				if request.LastFor == lane {
					if seq := stale.Swap(0); seq != 0 {
						return json.Marshal(map[string]uint64{"seq": seq})
					}
				}
				return data, nil
			})
			client, err := bus.ConnectOwningStream([]string{relay.URL()}, bus.WithKeepInterval(time.Hour))
			if err != nil {
				t.Fatalf("connect through the relay: %v", err)
			}
			t.Cleanup(client.Close)
			ended := keepBody(t, client, lane, `{"copy":"ended"}`)
			keepBody(t, client, bus.KeptRoleSubject("another"), `{"copy":"another role's"}`)
			waiting := keepBody(t, client, lane, `{"copy":"waiting"}`)
			stale.Store(row.stale(ended))

			stored, _, err := client.NextKeptMessage(testwait.Context(t), lane, ended, bus.KeptSearch{})

			if err != nil || stored.Sequence != waiting {
				t.Errorf("after one stale answer for the lane's newest message the search found the message at %d (%v), want %d", stored.Sequence, err, waiting)
			}
			if stale.Load() != 0 {
				t.Error("the search never asked for the lane's newest message, so it met no stale answer")
			}
		})
	}
}

func TestALimitedSearchFindsWhatLiesInItsReachAndNamesTheRestFar(t *testing.T) {
	t.Parallel()
	infos := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.STREAM.INFO."+bus.Stream)
	reads := bustest.StartUnreadableReads(t, infos.URL())
	client, err := bus.ConnectOwningStream([]string{reads.URL()}, bus.WithKeepInterval(time.Hour), bus.WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatalf("connect through the relays: %v", err)
	}
	t.Cleanup(client.Close)
	const reach = 3
	lane := bus.KeptRoleSubject(nextKeptRole)
	ended := keepBody(t, client, lane, `{"copy":"ended"}`)
	for i := range 2 * reach {
		keepBody(t, client, bus.KeptRoleSubject("another"), fmt.Sprintf(`{"copy":%d}`, i))
	}
	waiting := keepBody(t, client, lane, `{"copy":"waiting"}`)
	keepBody(t, client, lane, `{"copy":"newest"}`)
	keepBody(t, client, bus.KeptRoleSubject("another"), `{"copy":"last"}`)
	ctx := testwait.Context(t)
	end, leader, err := client.NewestKeptPosition(ctx)
	if err != nil {
		t.Fatalf("read the newest kept message: %v", err)
	}
	through := func(seq uint64) bus.KeptSearch {
		return bus.KeptSearch{After: ended, Through: seq, Witness: end, Leader: leader}
	}
	recovered := through(waiting - 1)
	recovered.Leader.Stream = "before its recovery"
	for _, row := range []struct {
		name     string
		searched bus.KeptSearch
		silent   int
		far      bool
	}{
		{name: "a stretch past the limit", far: true},
		{name: "a stretch that a search of the stream before its recovery passed most of", searched: recovered, far: true},
		{name: "a stretch that an earlier search passed most of", searched: through(waiting - 1)},
		{name: "the same one behind a leader that answers the second question", searched: through(waiting - 1), silent: 1},
		{name: "an earlier search that passed the lane's newest message and did not see it", searched: through(end.Sequence)},
	} {
		infos.Arm(row.silent)
		before := len(reads.Reads())
		stored, kept, err := client.NextKeptMessageWithin(ctx, lane, ended, row.searched, reach, math.MaxUint64)
		searched := len(searchesSince(reads.Reads()[before:])) != 0
		if row.far && (!errors.Is(err, bus.ErrKeptSearchFar) || searched || kept != bus.KeptSearch{}) {
			t.Errorf("%s: the search answered the message at %d (%v), kept the progress %+v and searched the kept messages: %t; want bus.ErrKeptSearchFar, no progress and no search", row.name, stored.Sequence, err, kept, searched)
		}
		if !row.far && (err != nil || stored.Sequence != waiting) {
			t.Errorf("%s: the search answered the message at %d (%v), want the one at %d", row.name, stored.Sequence, err, waiting)
		}
	}
}

func TestALimitedSearchYieldsAfterItsKeptMessageBudgetWithoutLosingItsPlace(t *testing.T) {
	t.Parallel()
	s := newUnreadableStream(t)
	lane := bus.KeptRoleSubject(nextKeptRole)
	ended := s.storeOne(t, lane)
	for range 5 {
		s.storeOne(t, bus.KeptRoleSubject("between"))
	}
	waiting := s.storeOne(t, lane)
	s.storeOne(t, lane)
	before := len(s.reads.Reads())

	stored, searched, err := s.client.NextKeptMessageWithin(testwait.Context(t), lane, ended, bus.KeptSearch{}, 100, 3)

	if !errors.Is(err, bus.ErrKeptSearchYield) || stored.Sequence != 0 || searched.Through != ended+3 {
		t.Fatalf("the private search answered the message at %d, %+v, %v; want a yield after the three kept messages from %d to %d", stored.Sequence, searched, err, ended+1, ended+3)
	}
	if got := len(searchesSince(s.reads.Reads()[before:])); got != 3 {
		t.Fatalf("the bounded private search sent %d searches, want three", got)
	}
	before = len(s.reads.Reads())
	stored, _, err = s.client.NextKeptMessageWithin(testwait.Context(t), lane, ended, searched, 100, 3)
	if err != nil || stored.Sequence != waiting {
		t.Fatalf("the next bounded search answered the message at %d, %v; want the one at %d", stored.Sequence, err, waiting)
	}
	if got := searchesSince(s.reads.Reads()[before:]); len(got) != 3 || got[0].Seq != ended+4 {
		t.Errorf("the resumed search sent %+v; want three reads from %d, past the stretch that the first one crossed", got, ended+4)
	}
}

func TestALimitedSearchOfAStretchThatAnotherPassedGoesOnFromItsOwnPlace(t *testing.T) {
	t.Parallel()
	s := newUnreadableStream(t)
	lane, ctx := bus.KeptRoleSubject(nextKeptRole), testwait.Context(t)
	ended := s.storeOne(t, lane)
	for range 5 {
		s.storeOne(t, bus.KeptRoleSubject("between"))
	}
	waiting := s.storeOne(t, lane)
	s.storeOne(t, lane)
	end, leader, err := s.client.NewestKeptPosition(ctx)
	if err != nil {
		t.Fatalf("read the newest kept message: %v", err)
	}

	stored, searched, err := s.client.NextKeptMessageWithin(ctx, lane, ended, bus.KeptSearch{After: ended, Through: end.Sequence, Witness: end, Leader: leader}, 1, 3)
	if !errors.Is(err, bus.ErrKeptSearchYield) || searched.Through != ended+3 || !searched.Alone {
		t.Fatalf("a search behind one that passed the lane's newest message answered the message at %d, %+v, %v; want a yield after the three from %d, on its own", stored.Sequence, searched, err, ended+1)
	}
	stored, _, err = s.client.NextKeptMessageWithin(ctx, lane, ended, searched, 1, 3)

	if err != nil || stored.Sequence != waiting {
		t.Errorf("the next search answered the message at %d (%v), want the one at %d, however far it lies: no other search of the stretch sees it", stored.Sequence, err, waiting)
	}
}

func TestAFarSearchBehindALeaderThatAnswersTooLateGoesOnWithNoLimit(t *testing.T) {
	t.Parallel()
	const reach, messages, others, asksWanted, manyAsks = 1, 3, 5, 2, 10
	infos := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.STREAM.INFO."+bus.Stream)
	clk := clocktest.New(time.Now())
	client, err := bus.ConnectOwningStream([]string{infos.URL()}, bus.WithClock(clk), bus.WithKeepInterval(time.Hour), bus.WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	lane := bus.KeptRoleSubject(nextKeptRole)
	ended := keepBody(t, client, lane, `{"copy":"ended"}`)
	for i := range others {
		keepBody(t, client, bus.KeptRoleSubject("another"), fmt.Sprintf(`{"copy":%d}`, i))
	}
	waiting := keepBody(t, client, lane, `{"copy":"waiting"}`)
	keepBody(t, client, lane, `{"copy":"newest"}`)
	infos.Arm(1 << 10)
	type found struct {
		stored   bus.StoredMessage
		searched bus.KeptSearch
		err      error
	}
	searches := make(chan found, 1)
	ctx := testwait.Context(t)
	go func() {
		stored, searched, err := client.NextKeptMessageWithin(ctx, lane, ended, bus.KeptSearch{}, reach, messages)
		searches <- found{stored, searched, err}
	}()

	timedOut := 0
	asked := testwait.Until(t, "the search to end, or to ask its leader without end", func() (int, bool) {
		sent := infos.Sent()
		if sent > timedOut {
			timedOut = sent
			clk.Advance(time.Second)
		}
		return sent, len(searches) != 0 || sent > manyAsks
	})

	if len(searches) == 0 {
		t.Fatalf("the search asked a leader that answers too late %d times and went no further, want it to go on after the second", asked)
	}
	if got := <-searches; got.err != nil || got.stored.Sequence != waiting || got.searched != (bus.KeptSearch{}) {
		t.Errorf("behind a leader that answers too late the search ended at %d (%v) with the progress %+v, want the message at %d, past more than %d others, and no progress", got.stored.Sequence, got.err, got.searched, waiting, messages)
	}
	if sent := infos.Sent(); sent != asksWanted {
		t.Errorf("the far search asked a leader that answers too late %d times, want %d", sent, asksWanted)
	}
}

func TestALimitThatOneLeaderLiftedHoldsUnderTheNext(t *testing.T) {
	t.Parallel()
	const ofTheSearchItself, underTheNext = 1, 2
	url := testnats.URL(t)
	infos := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO."+bus.Stream)
	client, err := bus.ConnectOwningStream([]string{infos.URL()}, bus.WithKeepInterval(time.Hour), bus.WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	lane, ctx := bus.KeptRoleSubject(nextKeptRole), testwait.Context(t)
	ended := keepBody(t, client, lane, `{"copy":"ended"}`)
	for i := range 5 {
		keepBody(t, client, bus.KeptRoleSubject("another"), fmt.Sprintf(`{"copy":%d}`, i))
	}
	keepBody(t, client, lane, `{"copy":"waiting"}`)
	keepBody(t, client, lane, `{"copy":"newest"}`)
	end, leader, err := client.NewestKeptPosition(ctx)
	if err != nil {
		t.Fatalf("read the newest kept message: %v", err)
	}
	next := testnats.Connect(t, url)
	t.Cleanup(next.Close)
	answered := "test.next-leader." + id.New()
	testnats.RespondOn(t, next, answered, fmt.Sprintf(`{"type":"io.nats.jetstream.api.v1.stream_info_response","config":{"name":%q},"total":1,"state":{"messages":%d,"last_seq":%d,"subjects":{%q:3}},"cluster":{"name":"cluster","leader":"the next one"}}`, bus.Stream, end.Sequence, end.Sequence, lane))
	infos.Misdirect(ofTheSearchItself, underTheNext, answered)

	stored, kept, err := client.NextKeptMessageWithin(ctx, lane, ended, bus.KeptSearch{After: ended, Through: end.Sequence, Witness: end, Leader: leader}, 1, math.MaxUint64)

	if !errors.Is(err, bus.ErrKeptSearchFar) || kept != (bus.KeptSearch{}) {
		t.Errorf("a search whose leader changed after it had to go alone answered the message at %d (%v) with the progress %+v, want bus.ErrKeptSearchFar and none: a walk under the next leader can find it", stored.Sequence, err, kept)
	}
	if asked := infos.Sent(); asked != ofTheSearchItself+underTheNext {
		t.Errorf("the search asked %d times who leads the stream, want %d: once as it began, once at its find, and once as it began again", asked, ofTheSearchItself+underTheNext)
	}
}

type keptSearchHeld struct {
	client *bus.Client
	relay  *testnats.UnansweredRelay
	kept   uint64
}

func startKeptSearches(t *testing.T, options ...bus.ConnectOption) *keptSearchHeld {
	t.Helper()
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.STREAM.MSG.GET."+bus.Stream)
	client, err := bus.ConnectOwningStream([]string{relay.URL()}, append([]bus.ConnectOption{bus.WithClock(clocktest.New(time.Now())),
		bus.WithKeepInterval(time.Hour), bus.WithStreamSubjectsRefresh(time.Hour)}, options...)...)
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	return &keptSearchHeld{client: client, relay: relay, kept: keepBody(t, client, bus.KeptRoleSubject(nextKeptRole), `{"kept":true}`)}
}

func (h *keptSearchHeld) search(ctx context.Context) error {
	stored, err := h.client.NextKeptOfAnyRole(ctx, 1)
	if err == nil && stored.Sequence != h.kept {
		return fmt.Errorf("the search found the message at %d, want the one at %d", stored.Sequence, h.kept)
	}
	return err
}

func (h *keptSearchHeld) hold(t *testing.T, ctx context.Context) (answer func(), ended <-chan error) {
	t.Helper()
	held := make(chan struct{})
	answer = sync.OnceFunc(func() { close(held) })
	t.Cleanup(answer)
	h.relay.HoldNext(held)
	searched := make(chan error, 1)
	go func() { searched <- h.search(ctx) }()
	h.awaitSent(t)
	return answer, searched
}

func (h *keptSearchHeld) awaitSent(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the held search to reach the relay", func() (int, bool) {
		sent := h.relay.Sent()
		return sent, sent == 1
	})
}

func (h *keptSearchHeld) requireAnotherToWait(t *testing.T, ctx context.Context) {
	t.Helper()
	waits, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := h.search(waits); !errors.Is(err, context.DeadlineExceeded) || h.relay.Sent() != 1 {
		t.Errorf("with the first search unanswered another one ended with %v and %d were sent, want it to wait until its context ended, unsent", err, h.relay.Sent())
	}
}

func TestSearchesOfTheKeptMessagesTakeTurnsOnlyWhereTheClientSaysSo(t *testing.T) {
	t.Parallel()
	for _, inTurn := range []bool{true, false} {
		t.Run(fmt.Sprintf("in turn %t", inTurn), func(t *testing.T) {
			t.Parallel()
			var options []bus.ConnectOption
			if inTurn {
				options = append(options, bus.WithKeptSearchesInTurn())
			}
			searches := startKeptSearches(t, options...)
			ctx := testwait.Context(t)
			answer, first := searches.hold(t, ctx)

			if inTurn {
				searches.requireAnotherToWait(t, ctx)
			} else if err := searches.search(ctx); err != nil || searches.relay.Sent() != 2 {
				t.Errorf("with the first search unanswered the second one ended with %v and %d were sent, want it answered beside the first", err, searches.relay.Sent())
			}

			answer()
			if err := testwait.Receive(t, "the first search to end once it is answered", first); err != nil {
				t.Fatalf("the first search: %v", err)
			}
			if err := searches.search(ctx); err != nil {
				t.Errorf("the search after both: %v", err)
			}
		})
	}
}

func TestASearchKeepsItsTurnUntilItsAnswerThoughItsCallerHasLeft(t *testing.T) {
	t.Parallel()
	searches := startKeptSearches(t, bus.WithKeptSearchesInTurn())
	ctx := testwait.Context(t)
	leaves, leave := context.WithCancel(ctx)
	answer, first := searches.hold(t, leaves)
	leave()
	if err := testwait.Receive(t, "the first search to end with its caller", first); !errors.Is(err, context.Canceled) {
		t.Fatalf("the search whose caller left ended with %v, want context.Canceled", err)
	}

	searches.requireAnotherToWait(t, ctx)

	answer()
	if err := searches.search(ctx); err != nil {
		t.Errorf("the search after the server's answer to the first: %v", err)
	}
}

func TestASearchLostWithItsConnectionKeepsItsTurnForTheTimeOfARequest(t *testing.T) {
	t.Parallel()
	searches := startKeptSearches(t, bus.WithKeptSearchesInTurn())
	ctx := testwait.Context(t)
	_, first := searches.hold(t, ctx)
	searches.relay.Drop()
	if err := testwait.Receive(t, "the first search to end with its connection", first); !errors.Is(err, bus.ErrRequestLostWithConnection) {
		t.Fatalf("the search whose connection was lost ended with %v, want bus.ErrRequestLostWithConnection", err)
	}
	if _, err := searches.client.StreamLeader(ctx); err != nil {
		t.Fatalf("a request that takes no turn, on the next connection: %v", err)
	}

	searches.requireAnotherToWait(t, ctx)

	if err := searches.search(ctx); err != nil {
		t.Errorf("the search after the time that the lost one may take: %v", err)
	}
}

func TestASearchThatWaitsForItsTurnLetsGoWithItsConnection(t *testing.T) {
	t.Parallel()
	const turn, soon = time.Hour, 10 * time.Second
	searches := startKeptSearches(t, bus.WithRequestWait(turn), bus.WithKeptSearchesInTurn())
	ctx := testwait.Context(t)
	searches.hold(t, ctx)
	waiting := make(chan error, 1)
	go func() { waiting <- searches.search(bus.WithLockHeld(ctx)) }()
	testwait.Quiet(t, "the second search's end", waiting, 250*time.Millisecond,
		"the second search waits for the turn of the first, which no state shows, and synctest does not reach a NATS connection outside its bubble")

	searches.relay.Cut()

	err, ended := testwait.Within(waiting, soon)
	if !ended || !errors.Is(err, bus.ErrRequestLostWithConnection) || !bus.RequestUnsent(err) {
		t.Errorf("%s after its connection went, a search that waited for its turn under a lock had ended: %t, with %v; want it ended, unsent, with bus.ErrRequestLostWithConnection", soon, ended, err)
	}
}

func TestASearchInTurnIsSentOnceHoweverLongTheServerTakes(t *testing.T) {
	t.Parallel()
	const past = 5*time.Second + time.Second/2
	searches := startKeptSearches(t, bus.WithClock(clock.Real()), bus.WithKeptSearchesInTurn())
	answer, first := searches.hold(t, testwait.Context(t))

	if ended, early := testwait.Within(first, past); early {
		t.Fatalf("the unanswered search ended with %v within %s, want it to wait", ended, past)
	}
	if sent := searches.relay.Sent(); sent != 1 {
		t.Errorf("%s after a search went out %d were sent, want one: the server runs each", past, sent)
	}
	answer()
	if err := testwait.Receive(t, "the search to end once it is answered", first); err != nil {
		t.Errorf("the search answered after %s: %v", past, err)
	}
}

func TestTheWaitForATurnCountsInNoSearchsOwnLimit(t *testing.T) {
	t.Parallel()
	const limit, held = 4 * time.Second, 5 * time.Second / 2
	searches := startKeptSearches(t, bus.WithRequestWait(limit), bus.WithKeptSearchesInTurn())
	ctx := testwait.Context(t)
	answer, first := searches.hold(t, ctx)
	waiting := make(chan error, 1)
	go func() { waiting <- searches.search(context.WithoutCancel(ctx)) }()
	if err, early := testwait.Within(waiting, held); early {
		t.Fatalf("with the first search unanswered another one ended with %v, want it to wait", err)
	}
	second := make(chan struct{})
	searches.relay.HoldNext(second)
	answer()
	if err := testwait.Receive(t, "the first search to end once it is answered", first); err != nil {
		t.Fatalf("the first search: %v", err)
	}
	searches.awaitSent(t)
	if err, early := testwait.Within(waiting, held); early {
		t.Fatalf("a search with no deadline ended with %v once it had waited %s for its turn and less than its limit of %s for its answer, want it to wait on", err, held, limit)
	}
	close(second)
	if err := testwait.Receive(t, "the search with no deadline to end", waiting); err != nil {
		t.Errorf("a search with no deadline ended with %v after it waited past its limit of %s for its turn and its answer together, want it answered: the limit begins with the turn", err, limit)
	}
}

func TestASearchThatComesToAnUnreadableBlockSaysWhereItStood(t *testing.T) {
	t.Parallel()
	s := newUnreadableStream(t)
	ctx, lane := testwait.Context(t), bus.KeptRoleSubject(nextKeptRole)
	first := s.storeOne(t, lane)
	s.storeOtherRoles(t, "before", 1)
	inside := s.store(t, unreadableSubject(), 3)
	s.storeOtherRoles(t, "inside", 1)
	behind := s.storeOne(t, lane)
	crossed := inside[0] - 1
	s.reads.Block(bus.KeptGap{From: inside[0], Through: behind - 1})

	stored, searched, err := s.client.NextKeptMessage(ctx, lane, first, bus.KeptSearch{})

	var unread *bus.UnreadKeptError
	if !errors.As(err, &unread) || !errors.Is(err, bus.ErrUnreadableSubject) || unread.From != crossed+1 || searched.Through != crossed {
		t.Errorf("the search of a lane whose next message lies behind a block that the server cannot open answered the message at %d (%v), with progress to %d; want an UnreadKeptError that is bus.ErrUnreadableSubject from %d, and progress to %d", stored.Sequence, err, searched.Through, crossed+1, crossed)
	}
	if stored, _, err := s.client.NextKeptMessage(ctx, lane, behind-1, bus.KeptSearch{}); err != nil || stored.Sequence != behind {
		t.Errorf("the search from behind the block answered the message at %d (%v), want the one at %d", stored.Sequence, err, behind)
	}
	s.reads.Heal()
	s.reads.Block(bus.KeptGap{From: behind, Through: behind})
	s.storeOtherRoles(t, "after", 1)
	if stored, _, err := s.client.NextKeptMessage(ctx, lane, first, bus.KeptSearch{}); !errors.As(err, &unread) || unread.From != behind {
		t.Errorf("the search of a lane whose newest message lies in the block answered the message at %d (%v), want an UnreadKeptError from %d", stored.Sequence, err, behind)
	}
	s.reads.Heal()
	s.reads.Damage(lane, behind)
	s.reads.Fail(bustest.LastRead, lane, -1)
	unread = nil
	if stored, _, err := s.client.NextKeptMessage(ctx, lane, first, bus.KeptSearch{}); !errors.Is(err, bus.ErrUnreadableSubject) || errors.As(err, &unread) {
		t.Errorf("the search that read all but its lane's newest message answered the message at %d (%v), want bus.ErrUnreadableSubject and no UnreadKeptError", stored.Sequence, err)
	}
}

func TestTheEndOfAnUnreadableBlockIsFoundWithFewSearchesThatCountNothing(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	s := newUnreadableStream(t, bus.WithUnreadableSubjects(bus.RegisterUnreadableSubjects(registry), unreadableReadsWriter))
	ctx := testwait.Context(t)
	kept := make([]uint64, 40)
	for i := range kept {
		kept[i] = s.storeOne(t, bus.KeptRoleSubject(fmt.Sprintf("in-blocks-%d", i)))
		s.storeOne(t, unreadableSubject())
	}
	end := kept[len(kept)-1]
	for _, row := range []struct {
		name          string
		blocks        []bus.KeptGap
		from, through uint64
		unread        bool
	}{
		{name: "one message", blocks: []bus.KeptGap{{From: kept[3], Through: kept[3]}}, from: kept[3], through: kept[3]},
		{name: "a block", blocks: []bus.KeptGap{{From: kept[3], Through: kept[20]}}, from: kept[2] + 1, through: kept[20]},
		{name: "a block that ends right before the end", blocks: []bus.KeptGap{{From: kept[3], Through: end - 1}}, from: kept[3], through: end - 1},
		{name: "the end too", blocks: []bus.KeptGap{{From: kept[3], Through: end}}, from: kept[3], unread: true},
		{name: "a block that opened again", from: kept[3], through: kept[3] - 1},
		{name: "a readable block close behind it", blocks: []bus.KeptGap{{From: kept[3], Through: kept[4]}, {From: kept[30], Through: kept[31]}}, from: kept[3], through: kept[4]},
	} {
		s.reads.Heal()
		for _, block := range row.blocks {
			s.reads.Block(block)
		}
		before := len(s.reads.Reads())

		through, err := s.client.UnreadKeptThrough(ctx, row.from, end)

		if through != row.through || errors.Is(err, bus.ErrUnreadableSubject) != row.unread || err != nil && !row.unread {
			t.Errorf("%s: from %d the server answers no search through %d (%v), want through %d, unreadable to the end: %t", row.name, row.from, through, err, row.through, row.unread)
		}
		if sent := len(s.reads.Reads()) - before; sent > 14 {
			t.Errorf("%s: %d reads found the end of a stretch of %d sequences, want at most 14: two for each doubling", row.name, sent, row.through-row.from+1)
		}
	}
	if counted := bus.UnreadableCount(t, registry, bus.Stream, unreadableReadsWriter); counted != 0 {
		t.Errorf("the searches for the end counted %d unreadable subjects, want none: the caller's own search counted the block", counted)
	}
}

func TestTheStreamsCountOfTheKeptMessagesNamesEachSubjectAndItsReach(t *testing.T) {
	t.Parallel()
	s := newUnreadableStream(t)
	ctx, lane := testwait.Context(t), bus.KeptRoleSubject(nextKeptRole)
	left := s.storeOne(t, lane)
	first := s.storeOne(t, lane)
	s.storeOne(t, bus.KeptRoleCursorSubject(nextKeptRole))
	inside := s.storeOne(t, lane)
	s.storeOne(t, lane)
	last := s.storeOne(t, unreadableSubject())
	for _, seq := range []uint64{left, inside} {
		if err := s.js.DeleteMsg(bus.Stream, seq); err != nil {
			t.Fatalf("remove the message at %d: %v", seq, err)
		}
	}
	s.reads.Block(bus.KeptGap{From: first, Through: last})
	leader, err := s.client.StreamLeader(ctx)
	if err != nil {
		t.Fatal(err)
	}

	count, err := s.client.CountKept(ctx)

	want := map[string]uint64{lane: 2, bus.KeptRoleCursorSubject(nextKeptRole): 1}
	if err != nil || !maps.Equal(count.Subjects, want) || count.First != first || count.Last != last || count.Removed != 1 || !count.Leader.Is(leader) {
		t.Errorf("the stream counts %+v (%v), want %v between %d and %d with one removed inside, under %+v, the messages in the block among them", count, err, want, first, last, leader)
	}
}
