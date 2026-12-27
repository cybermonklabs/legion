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
	finished := s.storeOne(t, lane)
	s.storeOtherRoles(t, "before", between)
	next := s.storeOne(t, lane)
	s.storeOtherRoles(t, "after", between)
	newest := s.storeOne(t, lane)

	before := len(s.reads.Reads())
	stored, goOn, err := s.client.NextKeptMessage(testwait.Context(t), lane, finished+1)
	if err != nil || stored.Sequence != next || stored.Subject != lane || goOn != next {
		t.Fatalf("the next message of %s after %d is %s at %d, to go on from %d (%v); want the one at %d", lane, finished, stored.Subject, stored.Sequence, goOn, err, next)
	}
	searches := searchesSince(s.reads.Reads()[before:])
	for _, search := range searches {
		if search.Subject == lane && search.Seq != next && search.Seq != newest {
			t.Errorf("a search of %s started at %d, want it only where one of the lane's messages lies (%d, %d): the server holds every publish while a search crosses blocks", lane, search.Seq, next, newest)
		}
	}
	if want := 2*between + 1; len(searches) != want {
		t.Errorf("%d searches found the message behind %d kept messages of other roles, want %d: one for each kept message crossed and one for its own", len(searches), 2*between, want)
	}
}

func TestALanesFirstOrOnlyMessageCostsNoWalk(t *testing.T) {
	t.Parallel()
	s := newUnreadableStream(t)
	first, only := bus.KeptRoleSubject("first-of-two"), bus.KeptRoleSubject("only-one")
	s.storeOtherRoles(t, "earlier", 10)
	firstAt := s.storeOne(t, first)
	s.storeOtherRoles(t, "between", 10)
	onlyAt := s.storeOne(t, only)
	s.storeOne(t, first)
	for _, row := range []struct {
		what, lane string
		from, want uint64
	}{
		{"the first message, read from the stream's first sequence", first, 1, firstAt},
		{"the only message, read from the middle of the stream", only, firstAt + 1, onlyAt},
	} {
		before := len(s.reads.Reads())
		stored, _, err := s.client.NextKeptMessage(testwait.Context(t), row.lane, row.from)
		if err != nil || stored.Sequence != row.want {
			t.Fatalf("%s: the next message of %s from %d is at %d (%v), want %d", row.what, row.lane, row.from, stored.Sequence, err, row.want)
		}
		if searches := searchesSince(s.reads.Reads()[before:]); len(searches) != 1 {
			t.Errorf("%s: the read sent the searches %+v, want one", row.what, searches)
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
			got, _, err := s.client.NextKeptMessage(ctx, subject, seq)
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
	if stored, _, err := s.client.NextKeptMessage(testwait.Context(t), lane, finished+1); !errors.Is(err, natsgo.ErrMsgNotFound) {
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
	_, goOn, err := s.client.NextKeptMessage(ctx, lane, finished+1)
	if !errors.Is(err, context.Canceled) || goOn != finished+1+crossed {
		t.Fatalf("the walk cut at %d answered %v, to go on from %d; want context.Canceled and that sequence", finished+1+crossed, err, goOn)
	}
	before := len(s.reads.Reads())
	stored, _, err := s.client.NextKeptMessage(testwait.Context(t), lane, goOn)
	if err != nil || stored.Sequence != next {
		t.Fatalf("the walk that went on from %d found the message at %d (%v), want %d", goOn, stored.Sequence, err, next)
	}
	for _, search := range searchesSince(s.reads.Reads()[before:]) {
		if search.Seq < goOn {
			t.Errorf("the walk that went on from %d read %s from %d again", goOn, search.Subject, search.Seq)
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
	if stored, _, err := s.client.NextKeptMessage(testwait.Context(t), lane, finished+1); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("the next message of %s behind one the leader does not return is at %d (%v), want bus.ErrUnreadableSubject", lane, stored.Sequence, err)
	}
}
