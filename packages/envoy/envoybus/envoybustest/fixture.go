package envoybustest

import (
	"errors"
	"log/slog"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus/addressedtest"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/envoy/topology"
)

type (
	UnreadableReads   = bustest.UnreadableReads
	StoredRead        = bustest.StoredRead
	StreamInfoReplies = bustest.StreamInfoReplies
	ExactAbsenceCase  = bustest.ExactAbsenceCase
)

const (
	LastRead     = bustest.LastRead
	NextRead     = bustest.NextRead
	SequenceRead = bustest.SequenceRead
)

func StartUnreadableReads(t testing.TB, target string) *UnreadableReads {
	t.Helper()
	return bustest.StartUnreadableReads(t, target)
}

func StartUnreadableKeys(t testing.TB, target, bucket string) *UnreadableReads {
	t.Helper()
	return bustest.StartUnreadableKeys(t, target, bucket)
}

func StartStreamInfoReplies(t testing.TB, target string) *StreamInfoReplies {
	t.Helper()
	return bustest.StartStreamInfoReplies(t, target)
}

func StorageMsgID(logical string) string {
	return bustest.StorageMsgID(logical)
}

func ExactAbsenceCases() []ExactAbsenceCase {
	return bustest.ExactAbsenceCases()
}

// Logger is internal/bus/bustest.Logger: a logger over a buffer the test owns, printed when the
// test fails, for a bus client the test opens.
func Logger(t testing.TB) *slog.Logger {
	t.Helper()
	return bustest.Logger(t)
}

// TestClient is internal/bus/bustest.Client: a client named for the test, connected and closed
// when the test ends.
func TestClient(t testing.TB, uri string, options ...ConnectOption) *Client {
	t.Helper()
	return bustest.Client(t, uri, options...)
}

func HeldClient(t testing.TB, uri string, options ...ConnectOption) *Client {
	t.Helper()
	return bustest.HeldClient(t, uri, options...)
}

func Answered(t testing.TB, options ...ConnectOption) []ConnectOption {
	t.Helper()
	return bustest.Answered(t, options...)
}

func Held(t testing.TB, options ...ConnectOption) []ConnectOption {
	t.Helper()
	return bustest.Held(t, options...)
}

func AnsweredOnTheWallClock(t testing.TB, options ...ConnectOption) []ConnectOption {
	t.Helper()
	return bustest.AnsweredOnTheWallClock(t, options...)
}

type NoBatches = bustest.NoBatches

func Close(t testing.TB, client *Client) {
	t.Helper()
	bustest.Close(t, client)
}

// ConnectFixture wraps internal/bus/bustest.Connect, which marks the connection so the bus can
// create a missing operator-managed bucket when it opens it.
func ConnectFixture(t testing.TB, uri string) *natsgo.Conn {
	t.Helper()
	return bustest.Connect(t, uri)
}

func Fixture(conn *natsgo.Conn) *natsgo.Conn {
	return bustest.Fixture(conn)
}

func Provision(conn *natsgo.Conn, replicas int) error {
	return bustest.Provision(conn, replicas)
}

func ProvisionURL(t testing.TB, uri string, replicas int, options ...ConnectOption) {
	t.Helper()
	bustest.ProvisionURL(t, uri, replicas, options...)
}

func ProvisionStream(t testing.TB, urls []string, s testnatsstream.Settings) natsgo.StreamConfig {
	t.Helper()
	return bustest.ProvisionStream(t, urls, s)
}

func ProvisionCIEvidence(js natsgo.JetStreamContext, replicas int) error {
	return bustest.ProvisionCIEvidence(js, replicas)
}

func ProvisionPrivateProjects(js natsgo.JetStreamContext, replicas int) error {
	return bustest.ProvisionPrivateProjects(js, replicas)
}

// ProvisionDispatchEndpoints makes the buckets that a listener's endpoints for Dispatch read, with the list of
// private projects complete and empty.
func ProvisionDispatchEndpoints(js natsgo.JetStreamContext, replicas int) error {
	return errors.Join(bustest.ProvisionDispatchEndpoints(js, replicas), bustest.MarkPrivateProjectsSynced(js))
}

type TopologyChange = reconcile.Change

// ApplyTopology makes the server's streams and consumers as stores declares them, as the topology Job does, and returns what it changed.
func ApplyTopology(t testing.TB, conn *natsgo.Conn, stores []topology.Store) []TopologyChange {
	t.Helper()
	changes, err := reconcile.Apply(testwait.Context(t), conn, stores)
	if err != nil {
		t.Fatalf("apply the topology: %v", err)
	}
	return changes
}

func FillStream(t *testing.T, client *Client) {
	t.Helper()
	bustest.FillStream(t, client)
}

func SetStreamSubjects(t testing.TB, js natsgo.JetStreamContext, subjects []string) natsgo.StreamConfig {
	t.Helper()
	return bustest.SetStreamSubjects(t, js, subjects)
}

func SetStreamDuplicateWindow(t testing.TB, js natsgo.JetStreamContext, window time.Duration) natsgo.StreamConfig {
	t.Helper()
	return bustest.SetStreamDuplicateWindow(t, js, window)
}

func TakeSubjectsInto(t testing.TB, conn *natsgo.Conn, name string, subjects []string) {
	t.Helper()
	bustest.TakeSubjectsInto(t, conn, name, subjects)
}

func RemoveStream(t testing.TB, js natsgo.JetStreamContext) {
	t.Helper()
	bustest.RemoveStream(t, js)
}

func RemoveStreamNamed(t testing.TB, js natsgo.JetStreamContext, name string) {
	t.Helper()
	bustest.RemoveStreamNamed(t, js, name)
}

func OpenTestBucket(t testing.TB, client *Client, config natsgo.KeyValueConfig) KeyValue {
	t.Helper()
	return bustest.OpenTestBucket(t, client, config)
}

func AgeRegistration(t testing.TB, js natsgo.JetStreamContext, session string, age time.Duration) {
	t.Helper()
	bustest.AgeRegistration(t, js, session, age)
}

func RemoveBucket(t testing.TB, js natsgo.JetStreamContext, name string) {
	t.Helper()
	bustest.RemoveBucket(t, js, name)
}

// AddressedReader is internal/bus/addressedtest.Reader: it proves what a reader with a delivery
// address of its own does with stored messages.
func AddressedReader(t *testing.T, grant natsgrant.Permissions, consumer string, start func(*Client, natsgo.MsgHandler) (stop func(), err error)) {
	t.Helper()
	addressedtest.Reader(t, grant, consumer, start)
}

func StartUnreadableCopies(t testing.TB, target, bucket string) *UnreadableReads {
	t.Helper()
	return bustest.StartUnreadableCopies(t, target, bucket)
}

func FanOutBatch(n int, outcome <-chan BatchOutcome) BatchSends {
	return bustest.FanOutBatch(n, outcome)
}

func SetStreamAllowsBatches(t testing.TB, conn *natsgo.Conn, allowed bool) {
	t.Helper()
	bustest.SetStreamAllowsBatches(t, conn, allowed)
}

func SetStreamMaxMsgSize(t testing.TB, conn *natsgo.Conn, size int32) {
	t.Helper()
	bustest.SetStreamMaxMsgSize(t, conn, size)
}
