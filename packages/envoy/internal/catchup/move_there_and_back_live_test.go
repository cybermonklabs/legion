//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/sessionmove/sessionmovetest"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	cameOld    = "came on the old path"
	cameNew    = "came on the new path"
	leftBehind = "the record counts it as left"
	topicEnded = "the record says unread since, and the session has ended the topic"
)

const sinceTheStoresBegan = 2 * time.Minute

// TestASessionGoesThereAndBackWhileMessagesArrive moves a session to this service and back with the operator's command,
// and a message arrives at each write of the record. In the end each message came on a path, or the record tells of it.
// The service refuses the session for as long as the old path serves it. One topic is in the old path's list alone.
func TestASessionGoesThereAndBackWhileMessagesArrive(t *testing.T) {
	const session, replaced = "ses_a", "ses_b"
	brought, onBrought := contracts.DispatchIssueSubject("ALPHA", "ALPHA-7", ">"), eventOf("ALPHA", "ALPHA-7", "{}")
	h := startFullHubWith(t, []string{moveToolUser()}, session, replaced)
	h.follows(replaced)
	j := h.journeyOf(session, h.topicOf(session), brought)

	settled, handedOut, waiting, waitingOnBrought := j.mail(), j.mail(), j.mail(), j.arrives(onBrought)
	j.hearsOnOldPath(2, 1)
	want := map[uint64][]string{settled: {cameOld}, handedOut: {cameOld, cameNew}, waiting: {cameNew}, waitingOnBrought: {cameNew}}
	onTheWayThere := j.moves(native.SideNative, func(next native.Transfer) {
		if next.Step != native.TransferStepAsk {
			j.isNotServed()
		}
	})
	for _, number := range onTheWayThere {
		want[number] = []string{cameNew}
	}

	h.givesItsList(session)
	h.leaves(replaced)
	h.takesOver(session, replaced)
	want[j.arrives(onBrought)] = []string{cameNew}
	j.finishes(j.hearsOnNewPath())
	finished, unfinished := j.mail(), j.mail()
	page := j.hearsOnNewPath()
	want[finished], want[unfinished] = []string{cameNew}, []string{cameNew, cameOld}
	want[j.arrives(onBrought)] = []string{topicEnded}
	want[j.arrives(directTo(replaced))] = []string{leftBehind}
	h.session(session).insists(native.SessionListStatusStored, leaves(h.bases[session], brought), h.service)

	onTheWayBack := j.moves(native.SideLegacy, func(next native.Transfer) {
		if next.Step == native.TransferStepRead {
			j.finishes(page[:1])
		}
	})
	for _, number := range onTheWayBack {
		want[number] = []string{cameOld}
	}
	j.isNotServed()
	for unread := j.unreadOnOldPath(); unread > 0; unread = j.unreadOnOldPath() {
		j.hearsOnOldPath(unread, unread)
	}

	start := j.record().Change.Start
	missing, wentTo := start.MissingSince()
	require.Zero(t, missing, "the record names no time since when mail can be missing")
	require.Zero(t, wentTo)
	require.NotNil(t, start.Back)
	require.NotNil(t, start.Back.Left)
	require.EqualValues(t, 1, start.Back.Left.Messages)
	for number := range j.mailed {
		if j.came[number] == nil {
			j.came[number] = j.told(start, number)
		}
	}
	require.Equal(t, want, j.came)
}

type journey struct {
	*fullHub
	id       string
	consumer string
	mover    sessionmove.Mover
	atWrite  func(next native.Transfer)
	mailed   map[uint64]posted
	came     map[uint64][]string
}

func (h *fullHub) journeyOf(session string, topics ...string) *journey {
	t := h.t
	t.Helper()
	rows, err := h.log.stored.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.InterestBucket, Storage: natsgo.FileStorage, Replicas: 3})
	require.NoError(t, err)
	h.store.AwaitBucket(t, bus.InterestBucket)
	row, err := json.Marshal(store.Interest{SessionID: session, MachineID: "machine-a", UpdatedAt: 1, Topics: topics})
	require.NoError(t, err)
	_, err = rows.Put(session, row)
	require.NoError(t, err)

	name, valid := bus.SessionConsumerName(session)
	require.True(t, valid)
	j := &journey{fullHub: h, id: session, consumer: name, mailed: map[uint64]posted{}, came: map[uint64][]string{}}
	hub, commands := h.toolsHub(), commandsClock{clock.Real()}
	j.mover = sessionmove.Mover{
		Records: watchedRecords{hub.Records(), j}, OldSide: listenersActs{hub.OldSide(), j}, NewSide: hub.NewSide(hub),
		SignIn: playedSignIn{sessionmovetest.NewSignIn(commands.Now, 0)}, Clock: commands, NewID: newRequestID, Progress: t.Output(),
	}
	j.isServedOnOldPath(h.lastNumber(), topics)
	return j
}

func (j *journey) moves(to native.Side, atWrite func(next native.Transfer)) (numbers []uint64) {
	j.t.Helper()
	j.atWrite = func(next native.Transfer) {
		atWrite(next)
		numbers = append(numbers, j.mail())
	}
	result := j.mover.Run(testwait.Context(j.t), sessionmove.Command{Session: j.id, To: to})
	require.Equal(j.t, sessionmove.ExitDone, result.Code, result.Text)
	return numbers
}

func (j *journey) isNotServed() {
	j.t.Helper()
	program := j.session(j.id)
	program.waits(wholeAfter(native.SessionListResult{}, nil, j.topicOf(j.id)))
	got := program.asksForMail(native.SessionMailRequest{})()
	require.NotNil(j.t, got.Refusal, "%+v", got.Result)
	require.Equal(j.t, native.SessionCallRefusalNoList, got.Refusal.Code)
}

func (j *journey) record() native.Transfer {
	j.t.Helper()
	entry, err := j.mover.Records.Read(testwait.Context(j.t), j.id)
	require.NoError(j.t, err)
	return entry.Record
}

func (j *journey) mail() uint64 {
	j.t.Helper()
	if len(j.mailed)%2 == 0 {
		return j.arrives(directTo(j.id))
	}
	return j.arrives(eventOf("ALPHA", j.issues[j.id], "{}"))
}

func (j *journey) arrives(message posted) uint64 {
	j.t.Helper()
	number := j.logs(message)
	j.mailed[number] = message
	return number
}

func (j *journey) told(start *native.TransferStart, number uint64) []string {
	j.t.Helper()
	subject, at := j.mailed[number].subject, j.storedAt(number)
	left, unread := start.Back.Left, start.Back.UnreadSince
	if left.Known && !at.Before(left.OldestAt) && slices.ContainsFunc(left.Sessions, func(session string) bool { return subject == directTo(session).subject }) {
		return []string{leftBehind}
	}
	follows := append([]string{directTo(j.id).subject}, start.Topics...)
	if !unread.IsZero() && !at.Before(unread) && !slices.ContainsFunc(follows, func(topic string) bool { return strings.HasPrefix(subject, strings.TrimSuffix(topic, ">")) }) {
		return []string{topicEnded}
	}
	return nil
}

func (j *journey) hearsOnNewPath() []native.SessionMailCopy {
	j.t.Helper()
	j.passesAll()
	heard := j.hears(j.id)
	require.Empty(j.t, heard.gaps)
	for _, copies := range heard.copies {
		for _, number := range logNumbers(copies) {
			j.came[number] = append(j.came[number], cameNew)
		}
	}
	return heard.copies[j.id]
}

func (j *journey) finishes(copies []native.SessionMailCopy) {
	j.t.Helper()
	last := copies[len(copies)-1]
	j.handles(j.id, map[string]native.SessionMailCopy{j.id: last})
	testwait.Until(j.t, "fan-out to look again at the log up to there", func() (native.FanoutPlace, bool) {
		place, _, err := j.fanout.states.ReadPlace(testnats.Context(j.t), topology.FanoutSliceOf(j.id))
		return place, err == nil && place.LookSeq >= last.LogSeq
	})
}

func (j *journey) isServedOnOldPath(after uint64, topics []string) {
	j.t.Helper()
	_, err := j.log.stored.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: j.consumer, FilterSubjects: bus.SessionConsumerFilters(bus.SessionOwnSubjects(j.id), topics), AckPolicy: natsgo.AckExplicitPolicy,
		DeliverPolicy: natsgo.DeliverByStartSequencePolicy, OptStartSeq: after + 1, Metadata: consumernames.SessionNaming().Metadata(j.id),
	})
	require.NoError(j.t, err)
}

func (j *journey) unreadOnOldPath() int {
	j.t.Helper()
	info, err := j.log.stored.ConsumerInfo(bus.Stream, j.consumer)
	require.NoError(j.t, err)
	return int(info.NumPending)
}

func (j *journey) hearsOnOldPath(messages, finishes int) {
	t := j.t
	t.Helper()
	reader, err := j.log.stored.PullSubscribe("", j.consumer, natsgo.Bind(bus.Stream, j.consumer))
	require.NoError(t, err)
	got, err := reader.Fetch(messages, natsgo.Context(testwait.Context(t)))
	require.NoError(t, err)
	require.Len(t, got, messages)
	for i, message := range got {
		at, err := message.Metadata()
		require.NoError(t, err)
		j.came[at.Sequence.Stream] = append(j.came[at.Sequence.Stream], cameOld)
		if i < finishes {
			require.NoError(t, message.AckSync(natsgo.Context(testwait.Context(t))))
		}
	}
}

type watchedRecords struct {
	sessionmove.Records
	j *journey
}

func (r watchedRecords) Write(ctx context.Context, next native.Transfer, revision uint64) (uint64, error) {
	r.j.atWrite(next)
	return r.Records.Write(ctx, next, revision)
}

type listenersActs struct {
	sessionmove.OldSide
	j *journey
}

func (l listenersActs) Gone(ctx context.Context, session string) (bool, error) {
	gone, err := l.OldSide.Gone(ctx, session)
	if err == nil && !gone && l.j.record().Delete {
		err = l.j.log.stored.DeleteConsumer(bus.Stream, l.j.consumer)
	}
	return gone, err
}

func (l listenersActs) Look(ctx context.Context, session string) (sessionmove.OldState, error) {
	if record := l.j.record(); record.State == native.TransferClosed && record.Change.Side == native.SideLegacy {
		l.j.isServedOnOldPath(record.Change.Start.Seq, record.Change.Start.Topics)
	}
	return l.OldSide.Look(ctx, session)
}

type playedSignIn struct{ *sessionmovetest.SignIn }

func (s playedSignIn) Read(context.Context, string) (sessionmove.Path, error) { return s.State() }

func (s playedSignIn) Change(_ context.Context, _ string, request sessionmove.Request) (sessionmove.Answer, error) {
	return s.Judge(request)
}

type commandsClock struct{ clock.Clock }

func (c commandsClock) Now() time.Time { return c.Clock.Now().Add(sinceTheStoresBegan) }

func (c commandsClock) Sleep(ctx context.Context, d time.Duration) error {
	return c.Clock.Sleep(ctx, min(d, fanoutTurn))
}
