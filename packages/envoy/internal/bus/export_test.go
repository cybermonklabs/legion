package bus

import (
	"reflect"
	"runtime"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	ReconnectRecheck       = reconnectRecheck
	StreamConfigGeneration = streamConfigGeneration
)

const LeaderReadTry = leaderReadTry

func AsPublished(items []contracts.Envelope) []BatchItem {
	batch := make([]BatchItem, len(items))
	for i, item := range items {
		batch[i] = BatchItem{Subject: item.Topic, Item: item, MsgID: StoredMsgID(item)}
	}
	return batch
}

func WithTestMessageIDKey(t *testing.T) ConnectOption {
	return WithEnvironment(messageIDKeyTestLookup(messageIDKeyTestFile(t, messageIDKeyTestHex)))
}

const PublishAcknowledgementTimeout = publishAcknowledgementTimeout

const (
	ConnectRetryWait     = connectRetryWait
	RecoveryFirstBackoff = recoveryFirstBackoff
	RecoveryMaxBackoff   = recoveryMaxBackoff
)

// InfoOf is a server's answer about stream, with fields besides its type and the stream's name.
func InfoOf(stream, fields string) string {
	return `{"type":"io.nats.jetstream.api.v1.stream_info_response","config":{"name":"` + stream + `"},` + fields + `}`
}

var RunEventWorkName = runtime.FuncForPC(reflect.ValueOf((*Client).runEventWork).Pointer()).Name()

var CallbackLinesWriterName = runtime.FuncForPC(reflect.ValueOf((*callbackLines).writeHeld).Pointer()).Name()

func StandJustBefore(t *testing.T, fake *clocktest.Fake, end time.Time, what string) {
	t.Helper()
	standJustBefore(t, fake, end, what)
}

func RequireArmed(t *testing.T, fake *clocktest.Fake, end time.Time, what string) {
	t.Helper()
	requireArmed(t, fake, end, what)
}

func RequireNothingYet[T any](t *testing.T, ch <-chan T, what string) {
	t.Helper()
	requireNothingYet(t, ch, what)
}

func EndsOnlyAt[T any](t *testing.T, fake *clocktest.Fake, end time.Time, what string, ended <-chan T) T {
	t.Helper()
	return endsOnlyAt(t, fake, end, what, ended)
}

func CallOnDialClock[T any](t *testing.T, dialClock *clocktest.Fake, what string, call func() (T, error)) (T, error) {
	t.Helper()
	return callOnDialClock(t, dialClock, what, call)
}

func Answered(t *testing.T, options ...ConnectOption) []ConnectOption {
	return answered(t, options...)
}

func MovedAtTheGiveUp(t testing.TB, fake *clocktest.Fake) *clocktest.Fake {
	return movedAtTheGiveUp(t, fake)
}

func (c *Client) ReconnectWorkDone() bool {
	c.reconnectQueueMu.Lock()
	defer c.reconnectQueueMu.Unlock()
	return !c.reconnectRunning && len(c.reconnectQueue) == 0
}

var RequestOutcomeForTest = requestOutcome

var ExpectedStreamMismatch = expectedStreamMismatch

var UnreadableCount = unreadableCount

const UnreadableSubjectLine = unreadableSubjectLine

const ListedDeletedMax = listedDeletedMax

func BeforeReportEndsLife(conn *nats.Conn, before func()) {
	lifeOf(conn).reportTaken.Store(&before)
}

var (
	SkipAsRoot         = skipAsRoot
	GuardBucket        = guardBucket
	RollPastFirstBlock = rollPastFirstBlock
	FirstBlock         = firstBlock
	MakeUnopenable     = makeUnopenable
	RestorePermissions = restorePermissions
)

func WithCloseSettleBound(bound time.Duration) ConnectOption {
	return clientOption(func(o *connectOpts) { o.closeSettleBound = bound })
}

func HookCoverage(c *Client) (events, covered uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connEvents, c.hookedEvents
}

// AwaitClientTimers waits until the client's connection-life timer is part of the fake clock's idle snapshot.
func AwaitClientTimers(t testing.TB, client *Client, fake *clocktest.Fake) {
	t.Helper()
	lifeOf(client.Connection())
	fake.AwaitArmedAt(t, "the connection's life check", fake.Now().Add(lifeCheckEvery))
}
func SealRoomForTest(rooms *Rooms, subject string, data []byte) []byte {
	return rooms.seal.seal(subject, data, time.Now())
}

func OpenRoomForTest(rooms *Rooms, subject string, data []byte) ([]byte, bool) {
	opened, _, ok := rooms.seal.open(subject, data, time.Now())
	return opened, ok
}
