package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const storedBeforeTheLoss = 5

type namedSession struct {
	id, agent, consumer string
}

func sessionNamed(id string) namedSession {
	return namedSession{id: id, agent: contracts.LegacyAgentSubject(id)}
}

type twoSessions struct {
	uri          string
	mode         consumernames.Mode
	owner        *Client
	listener     *SessionConsumers
	first, other namedSession
	bystander    string
}

func startTwoSessions(t *testing.T, uri string, mode consumernames.Mode) *twoSessions {
	t.Helper()
	owner, err := ConnectOwningStream([]string{uri}, answered(t, WithReplicas(1), WithReconnectWait(cutReconnectWait))...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(func() { closeClient(t, owner) })
	if mode == consumernames.ModeFresh {
		if _, err := consumernames.CreateSessionBucket(testwait.Context(t), owner.Connection(), clientRequester{owner}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone}); err != nil {
			t.Fatalf("create the selection bucket: %v", err)
		}
	}
	r := &twoSessions{
		uri: uri, mode: mode, owner: owner,
		first: sessionNamed("ses_two_skips_first"), other: sessionNamed("ses_two_skips_other"),
		bystander: contracts.LegacyAgentSubject("ses_two_skips_bystander"),
	}
	r.listener = r.connectListener(t)
	for range storedBeforeTheLoss {
		publishStored(t, owner, r.bystander, "stored before the session")
	}
	if start := r.register(t, &r.first); !start.Created || start.StartSeq != storedBeforeTheLoss+1 {
		t.Fatalf("set-up: the first session's registration = %+v, want its consumer created at %d, after the stream's end", start, storedBeforeTheLoss+1)
	}
	return r
}

func (r *twoSessions) connectListener(t *testing.T) *SessionConsumers {
	t.Helper()
	return sessionListener(t, r.uri, nil, WithReconnectWait(cutReconnectWait), WithConsumerNames(r.mode))
}

func (r *twoSessions) register(t *testing.T, s *namedSession) SessionConsumerStart {
	t.Helper()
	ctx := testwait.Context(t)
	var start SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = r.listener.Ensure(ctx, s.id, []string{s.agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("the registration of %s: %v", s.id, err)
	}
	s.consumer = start.Name
	return start
}

func (r *twoSessions) startRelay(t *testing.T, listener *SessionConsumers) SessionConsumerStart {
	t.Helper()
	ctx := testwait.Context(t)
	var start SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = listener.RestartAtFloor(ctx, r.first.id, []string{r.first.agent})
		return err
	}); err != nil {
		t.Fatalf("the relay start of %s: %v", r.first.id, err)
	}
	return start
}

func (r *twoSessions) delete(t *testing.T, s namedSession) {
	t.Helper()
	deleted, err := deleteOnceBack(testwait.Context(t), r.listener, s.id, nil)
	if err != nil || !deleted.Deleted {
		t.Fatalf("the delete of %s = %+v, %v; want its consumer deleted", s.id, deleted, err)
	}
	t.Logf("the delete of %s answered the floor %d", s.id, deleted.Floor)
}

func (r *twoSessions) info(t *testing.T, s namedSession) *jetstream.ConsumerInfo {
	t.Helper()
	ctx := testwait.Context(t)
	var info *jetstream.ConsumerInfo
	if err := madeAgainOnceBack(ctx, func() (err error) {
		info, err = r.listener.info(ctx, s.consumer)
		return err
	}); err != nil {
		t.Fatalf("info of %s: %v", s.consumer, err)
	}
	return info
}

func (r *twoSessions) loseEveryMessage(t *testing.T, srv *testnats.Server) {
	t.Helper()
	ownerBefore, listenerBefore := reconnectsBeforeCut(r.owner, r.listener)
	srv.CutStream(t, Stream, func(int64) int64 { return 0 })
	awaitReconnectsAfterCut(t, r.owner, r.listener, ownerBefore, listenerBefore)
	testwait.Until(t, "the stream to answer after the cut", func() (string, bool) {
		_, _, err := r.owner.StreamIDAndLastSequence(testwait.Context(t))
		return fmt.Sprintf("the read answered %v", err), err == nil
	})
	if end := lastSeqRead(t, r.owner); end != 0 {
		t.Fatalf("set-up: after the cut the stream ends at %d, want 0", end)
	}
	for seq := uint64(1); seq < storedBeforeTheLoss; seq++ {
		subject := r.first.agent
		if seq%2 == 0 {
			subject = r.bystander
		}
		if stored := publishStored(t, r.owner, subject, "stored after the loss"); stored != seq {
			t.Fatalf("set-up: a message stored after the loss took the sequence %d, want %d", stored, seq)
		}
	}
}

func (r *twoSessions) standing(t *testing.T, when string) (position, end uint64, unseen []uint64) {
	t.Helper()
	position, end = ackFloor(r.info(t, r.first))+1, lastSeqRead(t, r.owner)
	for seq := uint64(1); seq < position && seq <= end; seq++ {
		msg, err := r.owner.JS().GetMsg(Stream, seq, natsgo.Context(testwait.Context(t)))
		if err != nil {
			t.Fatalf("read the message at %d: %v", seq, err)
		}
		if msg.Subject == r.first.agent {
			unseen = append(unseen, seq)
		}
	}
	t.Logf("%s: the consumer %s stands at %d, the stream ends at %d and holds the session's unseen messages %v below that position", when, r.first.consumer, position, end, unseen)
	return position, end, unseen
}

func (r *twoSessions) requirePastTheEnd(t *testing.T) (unseen []uint64) {
	t.Helper()
	position, end, unseen := r.standing(t, "before the delete")
	if position <= end+1 || len(unseen) == 0 {
		t.Fatalf("set-up: the consumer stands at %d in a stream that ends at %d with the unseen messages %v below it; want it past the end, above an unseen message", position, end, unseen)
	}
	return unseen
}

func (r *twoSessions) requireEndHidesTheLoss(t *testing.T, when string) {
	t.Helper()
	if position, end, unseen := r.standing(t, when); end+1 < position || len(unseen) == 0 {
		t.Fatalf("set-up: the consumer stands at %d in a stream that ends at %d with the unseen messages %v below it; want the end at its acknowledgement floor or later, above an unseen message", position, end, unseen)
	}
}

type firstTryFailure func(r *twoSessions, s namedSession) (lift func())

func deleteNotSent(r *twoSessions, _ namedSession) func() {
	r.listener.SetDeleteSendFault(failCall)
	return func() { r.listener.SetDeleteSendFault(nil) }
}

type floorMarkLoss struct {
	consumernames.Requester
	key, subject string
	lost         atomic.Bool
}

func (l *floorMarkLoss) Request(ctx context.Context, msg *natsgo.Msg) (*natsgo.Msg, error) {
	if msg.Subject == l.subject {
		record, err := consumernames.DecodeRecord(l.key, msg.Data)
		if err != nil {
			return nil, err
		}
		if record.Op != nil && record.Op.FloorRecorded && l.lost.CompareAndSwap(false, true) {
			return nil, errCut
		}
	}
	return l.Requester.Request(ctx, msg)
}

func floorMarkNotSent(r *twoSessions, s namedSession) func() {
	store := r.listener.fresh.store
	*store = *consumernames.NewKVStore(&floorMarkLoss{
		Requester: clientRequester{r.listener.client},
		key:       s.id,
		subject:   "$KV." + store.Bucket() + "." + s.id,
	})
	return func() {}
}

func (r *twoSessions) deleteRefused(t *testing.T, s namedSession, refuse firstTryFailure) (floor uint64) {
	t.Helper()
	lift := refuse(r, s)
	_, err := deleteOnceBack(testwait.Context(t), r.listener, s.id, nil)
	lift()
	if !errors.Is(err, errCut) {
		t.Fatalf("set-up: the first try of the delete of %s ended with %v, want %v", s.id, err, errCut)
	}
	if stored := recordsOf(t, r.owner, s.id); stored != 1 {
		t.Fatalf("set-up: the refused delete of %s stored %d resume records, want one", s.id, stored)
	}
	_, record := lastRecordAt(t, r.owner, s.id)
	recorded, ok := record["floor"].(float64)
	if !ok {
		t.Fatalf("set-up: the resume record of the refused delete of %s is %v, want a floor in it", s.id, record)
	}
	t.Logf("the first try of the delete of %s stored one resume record, with the floor %v, which moved the stream's end to %d, and returned the error %q", s.id, recorded, lastSeqRead(t, r.owner), err)
	return uint64(recorded)
}

func (r *twoSessions) deleteOther(t *testing.T, records int) {
	t.Helper()
	position, end := ackFloor(r.info(t, r.other))+1, lastSeqRead(t, r.owner)
	if position > end+1 {
		t.Fatalf("set-up: the other session's consumer stands at %d, past the stream's end %d", position, end)
	}
	if records == 2 {
		refuse := deleteNotSent
		if r.mode == consumernames.ModeFresh {
			refuse = floorMarkNotSent
		}
		r.deleteRefused(t, r.other, refuse)
	}
	r.delete(t, r.other)
	stored, moved := recordsOf(t, r.owner, r.other.id), lastSeqRead(t, r.owner)
	t.Logf("the other session, at %d, was deleted: resume records stored %d, the stream's end moved from %d to %d", position, stored, end, moved)
	if stored != records {
		t.Fatalf("set-up: the other session's deregistration stored %d resume records, want %d", stored, records)
	}
}

type sessionEnding struct {
	name         string
	otherRecords int
	run          func(t *testing.T, r *twoSessions) (*SessionConsumers, SessionConsumerStart)
}

var sessionEndings = []sessionEnding{
	{"deleted", 1, func(t *testing.T, r *twoSessions) (*SessionConsumers, SessionConsumerStart) {
		t.Helper()
		r.delete(t, r.first)
		r.register(t, &r.first)
		return r.listener, r.startRelay(t, r.listener)
	}},
	{"restarted", 1, func(t *testing.T, r *twoSessions) (*SessionConsumers, SessionConsumerStart) {
		t.Helper()
		return r.listener, r.startRelay(t, r.listener)
	}},
	{"listed", 2, func(t *testing.T, r *twoSessions) (*SessionConsumers, SessionConsumerStart) {
		t.Helper()
		starting := r.connectListener(t)
		starting.ackWait = r.listener.ackWait
		ctx, subjects := testwait.Context(t), []string{r.first.agent}
		listed, err := starting.ListSessionConsumers(ctx)
		if err != nil || listed[r.first.id] == nil {
			t.Fatalf("set-up: the starting listener's list: %v, %d listed, want %s among them", err, len(listed), r.first.id)
		}
		info := listed[r.first.id]
		if _, changed := starting.updated(info.Config, SessionConsumerFilters(SessionOwnSubjects(r.first.id), subjects)); changed || info.NumAckPending != 0 {
			t.Fatalf("set-up: the starting listener would not keep %s whatever its position: its settings differ %t, %d messages await an ack", info.Name, changed, info.NumAckPending)
		}
		start, kept, err := starting.KeepListed(ctx, r.first.id, subjects, info)
		if err != nil {
			t.Fatalf("keep %s from the list: %v", info.Name, err)
		}
		t.Logf("the starting listener kept %s from its list: %t", info.Name, kept)
		if !kept {
			start = r.startRelay(t, starting)
		}
		return starting, start
	}},
}

func forEachEnding(t *testing.T, run func(t *testing.T, mode consumernames.Mode, ending sessionEnding)) {
	t.Helper()
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		for _, ending := range sessionEndings {
			t.Run(string(mode)+"/"+ending.name, func(t *testing.T) {
				t.Parallel()
				run(t, mode, ending)
			})
		}
	}
}

func (r *twoSessions) handedOver(t *testing.T, listener *SessionConsumers, start SessionConsumerStart) map[uint64]int {
	t.Helper()
	last := publishStored(t, r.owner, r.first.agent, "stored last")
	pull := pullSessionNamed(t, listener, r.first.id, start.Name)
	times := map[uint64]int{}
	for times[last] == 0 {
		msg := next(t, pull)
		times[msg.StreamSeq]++
		if err := msg.Ack(); err != nil {
			t.Fatalf("ack %d: %v", msg.StreamSeq, err)
		}
	}
	t.Logf("the consumer %s, started at %d, handed over these sequences, each this many times, up to %d, stored last: %v", start.Name, start.StartSeq, last, times)
	return times
}

func (r *twoSessions) requireNothingSkipped(t *testing.T, listener *SessionConsumers, start SessionConsumerStart, unseen []uint64) {
	t.Helper()
	end := lastSeqRead(t, r.owner)
	times := r.handedOver(t, listener, start)
	if skipped := slices.DeleteFunc(slices.Clone(unseen), func(seq uint64) bool { return times[seq] > 0 }); len(skipped) != 0 {
		t.Errorf("the skipped message did not arrive: the session never got %v, which it had not seen and the stream holds; its consumer %s started at %d in a stream that ended at %d", skipped, start.Name, start.StartSeq, end)
	}
	for seq, count := range times {
		if count > 2 {
			t.Errorf("the message at %d arrived %d times, want at most twice", seq, count)
		}
	}
}

func TestASessionPastTheEndSkipsNothingWhenAnotherSessionIsDeletedFirst(t *testing.T) {
	t.Parallel()
	forEachEnding(t, func(t *testing.T, mode consumernames.Mode, ending sessionEnding) {
		srv, uri := testnats.Start(t)
		r := startTwoSessions(t, uri, mode)
		r.loseEveryMessage(t, srv)
		r.register(t, &r.other)
		unseen := r.requirePastTheEnd(t)
		r.deleteOther(t, ending.otherRecords)
		r.requireEndHidesTheLoss(t, "before the session is "+ending.name)
		listener, start := ending.run(t, r)
		r.requireNothingSkipped(t, listener, start, unseen)
	})
}

func TestASessionPastTheEndSkipsNothingWhenItRegistersBeforeItsDeleteIsTriedAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		mode         consumernames.Mode
		refuse       firstTryFailure
		markLanded   bool
		deletedAgain bool
	}{
		{name: "fixed/started", mode: consumernames.ModeFixed, refuse: deleteNotSent},
		{name: "fixed/deleted", mode: consumernames.ModeFixed, refuse: deleteNotSent, deletedAgain: true},
		{name: "fresh", mode: consumernames.ModeFresh, refuse: floorMarkNotSent},
		{name: "fresh-mark-landed", mode: consumernames.ModeFresh, refuse: deleteNotSent, markLanded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, uri := testnats.Start(t)
			r := startTwoSessions(t, uri, tc.mode)
			r.loseEveryMessage(t, srv)
			unseen := r.requirePastTheEnd(t)
			floor := r.deleteRefused(t, r.first, tc.refuse)
			r.requireEndHidesTheLoss(t, "after the refused delete, before the session registers")
			if tc.mode == consumernames.ModeFresh {
				op := selectionRecord(t, r.owner.SelectionStore(), r.first.id).Op
				if op == nil || op.Kind != consumernames.OpDelete || op.FloorRecorded != tc.markLanded {
					t.Fatalf("set-up: the selection record that the registration settles holds the operation %+v, want an open delete with the floor mark %t", op, tc.markLanded)
				}
				t.Logf("the selection record that the registration settles holds an open delete of %s with the floor mark %t", op.Old, op.FloorRecorded)
			}
			registered := r.register(t, &r.first)
			stored := recordsOf(t, r.owner, r.first.id)
			t.Logf("the session registered before another try of its delete: the consumer %s, created %t, starts at %d; resume records of the session %d", registered.Name, registered.Created, registered.StartSeq, stored)
			if tc.markLanded && (stored != 1 || registered.StartSeq != floor+1) {
				t.Errorf("the registration that settled the delete left %d resume records and a consumer that starts at %d; want the one record of the delete and a start at %d, its floor plus one", stored, registered.StartSeq, floor+1)
			}
			if tc.deletedAgain {
				r.delete(t, r.first)
				r.register(t, &r.first)
			}
			r.requireNothingSkipped(t, r.listener, r.startRelay(t, r.listener), unseen)
		})
	}
}

func (r *twoSessions) catchUp(t *testing.T) (acked []uint64) {
	t.Helper()
	pull := pullSessionNamed(t, r.listener, r.first.id, r.first.consumer)
	for range 2 {
		publishStored(t, r.owner, r.bystander, "another session's")
		seq := publishStored(t, r.owner, r.first.agent, "the session's own")
		if err := requireNext(t, pull, seq, "the session's own message").Ack(); err != nil {
			t.Fatalf("ack %d: %v", seq, err)
		}
		acked = append(acked, seq)
	}
	pull.Stop()
	end := lastSeqRead(t, r.owner)
	waitUntil(t, "the session to be caught up at the stream's end with no pull request waiting", func() (bool, string) {
		info := r.info(t, r.first)
		return info.AckFloor.Stream == end && info.NumAckPending == 0 && info.NumWaiting == 0,
			fmt.Sprintf("the acknowledgement floor %d of a stream that ends at %d, %d messages awaiting an ack, %d requests waiting", info.AckFloor.Stream, end, info.NumAckPending, info.NumWaiting)
	})
	t.Logf("the session has acked %v, and its acknowledgement floor is the stream's end %d", acked, end)
	return acked
}

func (r *twoSessions) requireNoneAgain(t *testing.T, listener *SessionConsumers, start SessionConsumerStart, acked []uint64) {
	t.Helper()
	times := r.handedOver(t, listener, start)
	if again := slices.DeleteFunc(slices.Clone(acked), func(seq uint64) bool { return times[seq] == 0 }); len(again) != 0 {
		t.Errorf("the session got %v again, which it had acked: its consumer %s started at %d", again, start.Name, start.StartSeq)
	}
}

func TestAHealthySessionGetsNoAckedMessageAgainWhenAnotherSessionIsDeleted(t *testing.T) {
	t.Parallel()
	forEachEnding(t, func(t *testing.T, mode consumernames.Mode, ending sessionEnding) {
		r := startTwoSessions(t, testnats.URL(t), mode)
		r.register(t, &r.other)
		acked := r.catchUp(t)
		r.deleteOther(t, ending.otherRecords)
		listener, start := ending.run(t, r)
		r.requireNoneAgain(t, listener, start, acked)
	})
	t.Run("removed", func(t *testing.T) {
		t.Parallel()
		r := startTwoSessions(t, testnats.URL(t), consumernames.ModeFixed)
		removed := publishStored(t, r.owner, r.bystander, "removed later")
		if read := r.register(t, &r.other).LastSeq; read != removed {
			t.Fatalf("set-up: the listener's latest read of the stream's end answered %d, want %d, the message to remove", read, removed)
		}
		acked := r.catchUp(t)
		if err := r.owner.JS().DeleteMsg(Stream, removed, natsgo.Context(testwait.Context(t))); err != nil {
			t.Fatalf("remove the message at %d: %v", removed, err)
		}
		if msg, err := r.owner.JS().GetMsg(Stream, removed, natsgo.Context(testwait.Context(t))); !errors.Is(err, natsgo.ErrMsgNotFound) {
			t.Fatalf("set-up: the removed message at %d reads %+v, %v; want it gone", removed, msg, err)
		}
		t.Logf("the message at %d, the stream's end at the listener's latest read, is removed", removed)
		r.deleteOther(t, 1)
		r.requireNoneAgain(t, r.listener, r.startRelay(t, r.listener), acked)
	})
}
