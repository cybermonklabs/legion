package bus_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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

// searchesSince leaves out a search sent again, which one that a loaded machine answers late is.
func searchesSince(reads []bustest.StoredRead) []bustest.StoredRead {
	var searches []bustest.StoredRead
	for _, read := range reads {
		if read.Kind == bustest.NextRead && !slices.Contains(searches, read) {
			searches = append(searches, read)
		}
	}
	return searches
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
	s.storeOne(t, lane)
	find := func(what string, after uint64) {
		t.Helper()
		before := len(s.reads.Reads())
		stored, searched, err := s.client.NextKeptMessage(testwait.Context(t), lane, bus.KeptSearch{After: after})
		if err != nil || stored.Sequence != next || stored.Subject != lane || searched.Last.Sequence != next-1 {
			t.Fatalf("%s: the next message of %s after %d is %s at %d, past the kept message at %d (%v); want the one at %d", what, lane, after, stored.Subject, stored.Sequence, searched.Last.Sequence, err, next)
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
		stored, _, err := s.client.NextKeptMessage(testwait.Context(t), lane, bus.KeptSearch{After: after})
		if err != nil || stored.Sequence != only {
			t.Fatalf("the next message of %s after %d is at %d (%v), want its only one, at %d", lane, after, stored.Sequence, err, only)
		}
		if searches := searchesSince(s.reads.Reads()[before:]); len(searches) != 1 {
			t.Errorf("the read of a lane's only message after %d sent the searches %+v, want one", after, searches)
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
			got, _, err := s.client.NextKeptMessage(ctx, subject, bus.KeptSearch{After: seq - 1})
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
	if stored, _, err := s.client.NextKeptMessage(testwait.Context(t), lane, bus.KeptSearch{After: finished}); !errors.Is(err, natsgo.ErrMsgNotFound) {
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
	_, searched, err := s.client.NextKeptMessage(ctx, lane, bus.KeptSearch{After: finished})
	if !errors.Is(err, context.Canceled) || searched.Last.Sequence != finished+crossed {
		t.Fatalf("the walk cut at %d answered %v, past the kept message at %d; want context.Canceled and the one at %d", finished+1+crossed, err, searched.Last.Sequence, finished+crossed)
	}
	before := len(s.reads.Reads())
	stored, _, err := s.client.NextKeptMessage(testwait.Context(t), lane, searched)
	if err != nil || stored.Sequence != next {
		t.Fatalf("the walk that went on from %d found the message at %d (%v), want %d", searched.Next(), stored.Sequence, err, next)
	}
	for _, search := range searchesSince(s.reads.Reads()[before:]) {
		if search.Seq <= finished+crossed {
			t.Errorf("the walk that went on past the kept message at %d read %s from %d again", finished+crossed, search.Subject, search.Seq)
		}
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
	if stored, _, err := s.client.NextKeptMessage(testwait.Context(t), lane, bus.KeptSearch{After: finished}); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("the next message of %s behind one the leader does not return is at %d (%v), want bus.ErrUnreadableSubject", lane, stored.Sequence, err)
	}
}

func TestACountFromAServerThatIsNotTheLeaderSkipsNoCopy(t *testing.T) {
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
	behind := testnats.Connect(t, url)
	t.Cleanup(behind.Close)
	answered := "test.kept-count." + id.New()
	if _, err := behind.Subscribe(answered, func(request *natsgo.Msg) {
		if err := request.Respond([]byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response","total":1,` +
			`"state":{"messages":1,"subjects":{"` + lane + `":1}},` +
			`"cluster":{"name":"cluster","replicas":[{"name":"n1","current":true},{"name":"n2","current":true}]}}`)); err != nil {
			t.Errorf("answer the stream info as a server that has not applied the newest copy: %v", err)
		}
	}); err != nil {
		t.Fatalf("subscribe in the server's place: %v", err)
	}
	if err := behind.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the subscription in the server's place: %v", err)
	}

	infos.Misdirect(0, 1<<10, answered)
	if stored, _, err := client.NextKeptMessage(testwait.Context(t), lane, bus.KeptSearch{}); err == nil && stored.Sequence != copies[0] {
		t.Errorf("with a count of one from a server that names no leader the next copy is at %d, want the one at %d or an error: a drain that takes the newer copy ends the older one unread", stored.Sequence, copies[0])
	} else if errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Errorf("with a count from a server that names no leader the lane reads as ended (%v), want it unfinished", err)
	}
	if infos.Sent() == 0 {
		t.Error("the read asked for no count, so the row tests nothing")
	}
	infos.Misdirect(0, 0, "")
	if stored, _, err := client.NextKeptMessage(testwait.Context(t), lane, bus.KeptSearch{}); err != nil || stored.Sequence != copies[0] {
		t.Errorf("once the leader answers the next copy is at %d (%v), want the one at %d", stored.Sequence, err, copies[0])
	}
}
