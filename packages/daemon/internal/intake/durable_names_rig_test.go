package intake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/consumernames/pgstore"

	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const nameNotSettled = "intake: a durable consumer's physical name could not be settled"

func identifiedStream(t *testing.T, js jetstream.JetStream) (jetstream.Stream, string) {
	t.Helper()
	return identifiedStreamOf(t, js, 1)
}

func identifiedStreamOf(t *testing.T, js jetstream.JetStream, replicas int) (jetstream.Stream, string) {
	t.Helper()
	id := consumernames.FreshName("stream")
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"},
		Replicas: max(replicas, 1), Metadata: map[string]string{consumernames.StreamIdentityMetadataKey: id}})
	if replicas > 1 {
		testwait.Eventually(t, notificationStream+"'s leader and every copy current", func() bool {
			info, err := stream.Info(context.Background())
			if err != nil || info.Cluster == nil || info.Cluster.Leader == "" || len(info.Cluster.Replicas) != replicas-1 {
				return false
			}
			for _, replica := range info.Cluster.Replicas {
				if !replica.Current {
					return false
				}
			}
			return true
		})
	}
	return stream, id
}

func freshJetStream(t *testing.T) (jetstream.JetStream, jetstream.Stream, string) {
	t.Helper()
	js := testnats.JetStream(t)
	stream, id := identifiedStream(t, js)
	return js, stream, id
}

func cutoverOf(t testing.TB, pool *pgxpool.Pool, family, marker string) {
	t.Helper()
	state := consumernames.StoreState{Family: family, Cutover: marker, StreamID: sentinelStreamID, Boundary: 1}
	if _, err := storeOf(t, family, pool).WriteSentinel(context.Background(), state, 0); err != nil {
		t.Fatalf("write %s's sentinel %q: %v", family, marker, err)
	}
}

func rigFamily() string {
	family, err := consumernames.DaemonFamily(consumerSpec(&lockedBuffer{}).Project)
	if err != nil {
		panic(err)
	}
	return family
}

func familyOf(t testing.TB, project string) string {
	t.Helper()
	family, err := consumernames.DaemonFamily(project)
	if err != nil {
		t.Fatalf("the family of project %q: %v", project, err)
	}
	return family
}

func storeOf(t testing.TB, family string, pool *pgxpool.Pool) *pgstore.Store {
	t.Helper()
	store, err := pgstore.New(family, pool)
	if err != nil {
		t.Fatalf("the selection store of %s: %v", family, err)
	}
	return store
}

func plantSentinel(t testing.TB, pool *pgxpool.Pool, state consumernames.StoreState) {
	t.Helper()
	state.Key = consumernames.PGSentinelKey(rigFamily())
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("encode the sentinel %+v: %v", state, err)
	}
	if _, err := pool.Exec(context.Background(), `insert into intake_consumers (logical, record, revision) values ($1, $2, 1)`, state.Key, string(data)); err != nil {
		t.Fatalf("write the sentinel row %s naming %s: %v", state.Key, state.Family, err)
	}
}

func selectionOf(t testing.TB, pool *pgxpool.Pool, logical string) consumernames.Record {
	t.Helper()
	rec, _, err := storeOf(t, rigFamily(), pool).Read(context.Background(), logical)
	if err != nil {
		t.Fatalf("read the selection record of %s: %v", logical, err)
	}
	return rec
}

func putRecord(t testing.TB, pool *pgxpool.Pool, logical string, rec consumernames.Record) {
	t.Helper()
	store := storeOf(t, rigFamily(), pool)
	_, revision, err := store.Read(context.Background(), logical)
	if err != nil && !errors.Is(err, consumernames.ErrNoRecord) {
		t.Fatalf("read the selection record of %s: %v", logical, err)
	}
	if _, err := store.Write(context.Background(), logical, rec, revision); err != nil {
		t.Fatalf("write the selection record of %s: %v", logical, err)
	}
}

func selectionRows(t testing.TB, pool *pgxpool.Pool) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(context.Background(), `select count(*) from intake_consumers`).Scan(&rows); err != nil {
		t.Fatalf("count the selection rows: %v", err)
	}
	return rows
}

func heldInfo(t testing.TB, stream jetstream.Stream, name string) *jetstream.ConsumerInfo {
	t.Helper()
	consumer, err := stream.Consumer(context.Background(), name)
	if errors.Is(err, jetstream.ErrConsumerNotFound) {
		return nil
	}
	if err != nil {
		t.Fatalf("read consumer %s: %v", name, err)
	}
	return consumer.CachedInfo()
}

func consumerNames(t testing.TB, stream jetstream.Stream) []string {
	t.Helper()
	var names []string
	lister := stream.ConsumerNames(context.Background())
	for name := range lister.Name() {
		names = append(names, name)
	}
	if err := lister.Err(); err != nil {
		t.Fatalf("list the consumers: %v", err)
	}
	slices.Sort(names)
	return names
}

func wakeConsumerName(project string) string {
	return consumernames.DaemonConsumerName(project, consumernames.DaemonWake)
}

func keptConsumerName(project string) string {
	return consumernames.DaemonConsumerName(project, consumernames.DaemonKept)
}

func keptNoticeFilter(project string) string {
	return keptNoticePrefix + project + ".>"
}

func changingNames(project string) []string {
	return []string{dispatchConsumerName(project), wakeConsumerName(project), keptConsumerName(project)}
}

func ownWakeNames(project string) []string {
	return []string{consumernames.DaemonConsumerName(project, consumernames.DaemonPrivateWake),
		consumernames.DaemonConsumerName(project, consumernames.DaemonProjectWake)}
}

func fixedNames(project string) []string {
	return append(changingNames(project), ownWakeNames(project)...)
}

func isFresh(logical, physical string) bool {
	rest, ok := strings.CutPrefix(physical, logical+"~")
	return ok && len("~"+rest) == len(consumernames.FreshName(""))
}

type consumerCalls struct {
	conn     *nats.Conn
	received chan *nats.Msg
	mu       sync.Mutex
	creates  []string
	updates  []string
	deletes  []string
	infos    []string
}

func watchConsumerCalls(t testing.TB, conn *nats.Conn) *consumerCalls {
	t.Helper()
	calls := &consumerCalls{conn: conn, received: make(chan *nats.Msg, 1<<14)}
	sub, err := conn.ChanSubscribe("$JS.API.CONSUMER.>", calls.received)
	if err != nil {
		t.Fatalf("watch the consumer requests: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the spy's subscription: %v", err)
	}
	return calls
}

func (c *consumerCalls) read(t testing.TB) {
	t.Helper()
	if err := c.conn.Flush(); err != nil {
		t.Fatalf("flush the spy: %v", err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for {
		select {
		case msg := <-c.received:
			tokens := strings.Split(msg.Subject, ".")
			switch {
			case len(tokens) >= 6 && tokens[3] == "CREATE":
				var body struct {
					Action string `json:"action"`
				}
				_ = json.Unmarshal(msg.Data, &body)
				if body.Action == "update" {
					c.updates = append(c.updates, tokens[5])
				} else {
					c.creates = append(c.creates, tokens[5])
				}
			case len(tokens) >= 7 && tokens[3] == "DURABLE" && tokens[4] == "CREATE":
				c.creates = append(c.creates, tokens[6])
			case len(tokens) >= 6 && tokens[3] == "DELETE":
				c.deletes = append(c.deletes, tokens[5])
			case len(tokens) >= 6 && tokens[3] == "INFO":
				c.infos = append(c.infos, tokens[5])
			}
		default:
			return
		}
	}
}

func (c *consumerCalls) created(t testing.TB) []string {
	t.Helper()
	c.read(t)
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.creates)
}

func (c *consumerCalls) touched(t testing.TB) []string {
	t.Helper()
	c.read(t)
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Concat(c.creates, c.updates, c.deletes, c.infos)
}

func (c *consumerCalls) deleted(t testing.TB) []string {
	t.Helper()
	c.read(t)
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.deletes)
}

func (c *consumerCalls) deletedBeyondEarlier(t testing.TB, project string) []string {
	t.Helper()
	earlier := previousConsumerNames(project)
	return slices.DeleteFunc(c.deleted(t), func(name string) bool { return slices.Contains(earlier, name) })
}

func (c *consumerCalls) noNameCreatedTwice(t testing.TB, project string) {
	t.Helper()
	created := c.created(t)
	seen := map[string]bool{}
	for _, name := range created {
		if seen[name] && !slices.Contains(ownWakeNames(project), name) {
			t.Fatalf("%s was sent to the server's create twice: %v", name, created)
		}
		seen[name] = true
	}
	for _, name := range c.touched(t) {
		if slices.Contains(changingNames(project), name) {
			t.Fatalf("the fixed name %s was sent to the server: creates %v", name, created)
		}
	}
}

func errorLines(t testing.TB, logs *lockedBuffer) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for line := range strings.SplitSeq(logs.String(), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var fields map[string]any
		if err := json.NewDecoder(bytes.NewReader([]byte(line))).Decode(&fields); err != nil {
			t.Fatalf("a log line is no JSON: %q: %v", line, err)
		}
		if fields["msg"] == nameNotSettled {
			lines = append(lines, fields)
		}
	}
	return lines
}

func oneErrorLine(t testing.TB, logs *lockedBuffer, logical string, op consumernames.Operation) map[string]any {
	t.Helper()
	lines := errorLines(t, logs)
	if len(lines) != 1 {
		t.Fatalf("%d ERROR lines %q, want one; logs:\n%s", len(lines), nameNotSettled, logs)
	}
	line := lines[0]
	keys := make([]string, 0, len(line))
	for key := range line {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	if want := []string{"consumer", "error", "level", "msg", "op", "physical", "time"}; !slices.Equal(keys, want) {
		t.Fatalf("the ERROR line's fields = %v, want %v: %v", keys, want, line)
	}
	if line["level"] != "ERROR" || line["consumer"] != logical || line["op"] != string(op) || line["error"] == "" {
		t.Fatalf("the ERROR line = %v, want level ERROR, consumer %s, op %s and an error", line, logical, op)
	}
	return line
}

func fetchSeqs(t testing.TB, stream jetstream.Stream, name string) []uint64 {
	t.Helper()
	consumer, err := stream.Consumer(context.Background(), name)
	if err != nil {
		t.Fatalf("bind %s: %v", name, err)
	}
	var seqs []uint64
	for {
		batch, err := consumer.Fetch(10, jetstream.FetchMaxWait(time.Second))
		if err != nil {
			t.Fatalf("fetch from %s: %v", name, err)
		}
		n := 0
		for msg := range batch.Messages() {
			n++
			metadata, err := msg.Metadata()
			if err != nil {
				t.Fatalf("read a message's metadata: %v", err)
			}
			seqs = append(seqs, metadata.Sequence.Stream)
			if err := msg.DoubleAck(context.Background()); err != nil {
				t.Fatalf("ack stream sequence %d: %v", metadata.Sequence.Stream, err)
			}
		}
		if err := batch.Error(); err != nil {
			t.Fatalf("fetch from %s: %v", name, err)
		}
		if n == 0 {
			return seqs
		}
	}
}

func seqRange(from, through uint64) []uint64 {
	var seqs []uint64
	for seq := from; seq <= through; seq++ {
		seqs = append(seqs, seq)
	}
	return seqs
}

func publishWakes(t testing.TB, js jetstream.JetStream, n int) []uint64 {
	t.Helper()
	var seqs []uint64
	for i := range n {
		ack, err := js.Publish(context.Background(), legionWakeSubject, fmt.Appendf(nil, `{"kind":"message","role":"r","session":"s-%d","at":1}`, i))
		if err != nil {
			t.Fatalf("publish wake %d: %v", i, err)
		}
		seqs = append(seqs, ack.Sequence)
	}
	return seqs
}

type operatorServer struct{ stream jetstream.Stream }

func (s operatorServer) Info(ctx context.Context, name string) (*jetstream.ConsumerInfo, error) {
	consumer, err := s.stream.Consumer(ctx, name)
	if errors.Is(err, jetstream.ErrConsumerNotFound) {
		return nil, fmt.Errorf("%w: %s", consumernames.ErrNotFound, name)
	}
	if err != nil {
		return nil, err
	}
	return consumer.CachedInfo(), nil
}

func (s operatorServer) Delete(ctx context.Context, name string) (bool, error) {
	err := s.stream.DeleteConsumer(ctx, name)
	if errors.Is(err, jetstream.ErrConsumerNotFound) {
		return false, nil
	}
	return err == nil, err
}

func operatorCleanup(t testing.TB, pool *pgxpool.Pool, stream jetstream.Stream, logical string) (int, error) {
	t.Helper()
	naming, err := consumernames.FamilyNaming(rigFamily(), logical)
	if err != nil {
		t.Fatalf("the naming of %s in %s: %v", logical, rigFamily(), err)
	}
	deleted, _, err := consumernames.New(consumernames.Config{
		Store: storeOf(t, rigFamily(), pool), Server: operatorServer{stream},
		Prefix: naming.Prefix, Fixed: naming.Fixed, Metadata: naming.Metadata, CheckKey: naming.CheckKey, Owner: "the operator's cleanup",
		Floor:       func(info *jetstream.ConsumerInfo) uint64 { return info.AckFloor.Stream },
		StreamID:    func(context.Context) (string, error) { return "", nil },
		CreateBound: createBound,
	}).Cleanup(context.Background(), logical)
	return deleted, err
}
