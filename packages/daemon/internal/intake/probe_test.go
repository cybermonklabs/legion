package intake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatscallout"

	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// updateProbeFixtures writes testdata/probe/ from the answers of the server the module links
// (TestTheProbeAnswersAreTheServers), in place of holding the answers to them.
var updateProbeFixtures = flag.Bool("update", false, "write the probe fixtures in testdata/probe from the in-process nats-server's answers")

// Each probe fixture's answer names what a create made of its own in place of its value, so the
// fixture holds what a server answers every create alike: the probe's description and delivery
// subject, which each try makes its own (probeFixtureConn fills them back in), and when the server
// made the consumer and wrote the answer, and the server's own name, which each run has its own of.
const (
	probeFixtureDescription = "<description>"
	probeFixtureDeliver     = "<deliver subject>"
	probeFixtureTime        = "2026-01-01T00:00:00Z"
	probeFixtureServer      = "<server>"
)

// probeShape is one answer of the server's to a probe's create the fixtures hold: the file it is
// written to, what is stored before the probe (arrange), and the reading the probe makes of it.
type probeShape struct {
	name, file string
	// arrange stores on js what the shape reads, the stream made on notifications.> alone, and
	// answers the reading the probe of the Dispatch consumer's filter makes of it: last(filter),
	// or held, the error answer of a name an earlier probe holds.
	arrange func(t *testing.T, js jetstream.JetStream, stream jetstream.Stream, row natsgrant.DaemonConsumer) (want lastStored, held bool)
}

// probeShapes is every answer the fixtures hold. A refused create has no answer and so no fixture.
var probeShapes = []probeShape{
	{name: "a filter with messages stored", file: "stored.json", arrange: func(t *testing.T, js jetstream.JetStream, _ jetstream.Stream, _ natsgrant.DaemonConsumer) (lastStored, bool) {
		publish(t, js, "notifications.dispatch.issue.CAPTURE.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
		last := publish(t, js, "notifications.dispatch.issue.CAPTURE.CAPTURE-4.issue.created", capturedIssueCreatedEnvelope(t))
		publish(t, js, "notifications.github.sjawhar.legion.pr.1", pullRequestOpenedEnvelope(t, 1))
		return lastStored{seq: last.Sequence, stored: true}, false
	}},
	{name: "a filter with none on a stream with other messages", file: "none-stored.json", arrange: func(t *testing.T, js jetstream.JetStream, _ jetstream.Stream, _ natsgrant.DaemonConsumer) (lastStored, bool) {
		publish(t, js, "notifications.github.sjawhar.legion.pr.1", pullRequestOpenedEnvelope(t, 1))
		publish(t, js, legionWakeSubject, envelopeJSON(t, "wake-1", "envoy", `{"kind":"listener_ready","at":1}`))
		return lastStored{}, false
	}},
	{name: "an empty stream", file: "empty-stream.json", arrange: func(*testing.T, jetstream.JetStream, jetstream.Stream, natsgrant.DaemonConsumer) (lastStored, bool) {
		return lastStored{}, false
	}},
	{name: "a filter whose earlier messages the stream deleted", file: "purged.json", arrange: func(t *testing.T, js jetstream.JetStream, stream jetstream.Stream, _ natsgrant.DaemonConsumer) (lastStored, bool) {
		publish(t, js, "notifications.dispatch.issue.CAPTURE.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
		publish(t, js, "notifications.github.sjawhar.legion.pr.1", pullRequestOpenedEnvelope(t, 1))
		last := publish(t, js, "notifications.dispatch.issue.CAPTURE.CAPTURE-4.issue.created", capturedIssueCreatedEnvelope(t))
		ctx, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t))
		defer cancel()
		// Every message before the filter's last one is deleted, the stream's last before it
		// among them, so the probe stands on a sequence the stream no longer holds.
		if err := stream.Purge(ctx, jetstream.WithPurgeSequence(last.Sequence)); err != nil {
			t.Fatalf("purge the stream before sequence %d: %v", last.Sequence, err)
		}
		return lastStored{seq: last.Sequence, stored: true}, false
	}},
	{name: "a name a probe still holds", file: "name-held.json", arrange: func(t *testing.T, _ jetstream.JetStream, stream jetstream.Stream, row natsgrant.DaemonConsumer) (lastStored, bool) {
		ctx, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t))
		defer cancel()
		if _, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{Name: row.Probe, Description: "a probe still standing",
			FilterSubject: row.Filter, AckPolicy: jetstream.AckNonePolicy, InactiveThreshold: time.Hour, MemoryStorage: true}); err != nil {
			t.Fatalf("create the standing probe: %v", err)
		}
		return lastStored{}, true
	}},
}

// recordingProbeConn is the probe's connection on a real server that keeps the data of each answer
// it was given, the last one last.
type recordingProbeConn struct {
	*nats.Conn

	mu      sync.Mutex
	answers [][]byte
}

func (r *recordingProbeConn) RequestMsgWithContext(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	reply, err := r.Conn.RequestMsgWithContext(ctx, msg)
	if err == nil {
		r.mu.Lock()
		r.answers = append(r.answers, reply.Data)
		r.mu.Unlock()
	}
	return reply, err
}

// lastAnswer is the data of the last answer the connection was given.
func (r *recordingProbeConn) lastAnswer(t *testing.T) []byte {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.answers) == 0 {
		t.Fatal("the probe's create was given no answer")
	}
	return r.answers[len(r.answers)-1]
}

// fixtureOf is answer as its fixture holds it: indented with its keys in order, each value a create
// makes of its own replaced by its stand-in.
func fixtureOf(t *testing.T, answer []byte) []byte {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(answer))
	decoder.UseNumber()
	var fields map[string]any
	if err := decoder.Decode(&fields); err != nil {
		t.Fatalf("decode the server's answer %s: %v", answer, err)
	}
	for _, key := range []string{"created", "ts"} {
		if _, ok := fields[key]; ok {
			fields[key] = probeFixtureTime
		}
	}
	if config, ok := fields["config"].(map[string]any); ok {
		config["description"], config["deliver_subject"] = probeFixtureDescription, probeFixtureDeliver
	}
	for _, key := range []string{"delivered", "ack_floor"} {
		if sequence, ok := fields[key].(map[string]any); ok {
			if _, ok := sequence["last_active"]; ok {
				sequence["last_active"] = probeFixtureTime
			}
		}
	}
	if cluster, ok := fields["cluster"].(map[string]any); ok {
		if _, ok := cluster["leader"]; ok {
			cluster["leader"] = probeFixtureServer
		}
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(fields); err != nil {
		t.Fatalf("encode the fixture: %v", err)
	}
	return out.Bytes()
}

// probeFixture is the fixture named file of testdata/probe.
func probeFixture(t *testing.T, file string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "probe", file))
	if err != nil {
		t.Fatalf("read the probe fixture %s: %v", file, err)
	}
	return data
}

// probeFixtureConn is the probe's connection a row stands in: it answers each create with
// answer's data for that create, and keeps each request, decoded, with its subject and how long its
// context had left when it arrived (-1 for no deadline). answerFixture fills a fixture in for the
// create it answers.
type probeFixtureConn struct {
	answer func(ctx context.Context, request probeRequest) (*nats.Msg, error)

	mu       sync.Mutex
	inboxes  int
	subjects []string
	requests []probeRequest
	left     []time.Duration
}

func (f *probeFixtureConn) NewInbox() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inboxes++
	return fmt.Sprintf("_INBOX_legion-daemon-CAPTURE.probe%d", f.inboxes)
}

func (f *probeFixtureConn) RequestMsgWithContext(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	var request probeRequest
	if err := json.Unmarshal(msg.Data, &request); err != nil {
		return nil, fmt.Errorf("the stand-in cannot read the probe's create: %w", err)
	}
	left := time.Duration(-1)
	if deadline, ok := ctx.Deadline(); ok {
		left = time.Until(deadline)
	}
	f.mu.Lock()
	f.subjects, f.requests, f.left = append(f.subjects, msg.Subject), append(f.requests, request), append(f.left, left)
	f.mu.Unlock()
	return f.answer(ctx, request)
}

// tries is how many creates the stand-in was sent.
func (f *probeFixtureConn) tries() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

// answerFixture is fixture, a probe fixture, as the server answers request: the create's own
// description and delivery subject in place of their stand-ins, with edit applied to its fields
// when it is given.
func answerFixture(t *testing.T, fixture []byte, request probeRequest, edit func(fields map[string]any)) *nats.Msg {
	t.Helper()
	filled := bytes.ReplaceAll(fixture, []byte(probeFixtureDescription), []byte(request.Config.Description))
	filled = bytes.ReplaceAll(filled, []byte(probeFixtureDeliver), []byte(request.Config.DeliverSubject))
	if edit == nil {
		return &nats.Msg{Data: filled}
	}
	var fields map[string]any
	decoder := json.NewDecoder(bytes.NewReader(filled))
	decoder.UseNumber()
	if err := decoder.Decode(&fields); err != nil {
		t.Fatalf("decode the fixture: %v", err)
	}
	edit(fields)
	data, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode the edited fixture: %v", err)
	}
	return &nats.Msg{Data: data}
}

// configOf is the config member of a fixture's fields, for an edit to change.
func configOf(fields map[string]any) map[string]any { return fields["config"].(map[string]any) }

// The probe reads nats-server's answer to a direct consumer's create, and each answer it reads is
// one the server the module links (nats-server v2.15.1, the version the hub runs) gives: a filter
// with messages stored, a filter with none on a stream with other messages, an empty stream, a
// filter whose earlier messages the stream deleted, and the error answer of a name a probe still
// holds. Each shape runs on a server of its own: the server's answer, its values a create makes of
// its own replaced, is the fixture's (written by -update, and failing the row when the server's
// answer moves), the probe's reading of it is the shape's, and the same reading comes from the
// fixture read back through a stand-in connection, which is what the parser's tests read
// (TestAProbeAnswerThatIsNotThisCreatesReadsAsUnconfirmed).
func TestTheProbeAnswersAreTheServers(t *testing.T) {
	t.Parallel()
	row := tableRow("CAPTURE", "dispatch")
	for _, shape := range probeShapes {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			_, url := testnats.StartInProcess(t)
			conn := testnats.Connect(t, url)
			t.Cleanup(conn.Close)
			js, err := jetstream.New(conn)
			if err != nil {
				t.Fatalf("open JetStream: %v", err)
			}
			stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}})
			want, held := shape.arrange(t, js, stream, row)

			recording := &recordingProbeConn{Conn: conn}
			read, cancel := rowRead(t)()
			last, err := (&probes{conn: recording}).last(read, row)
			cancel()
			if !probeReadingIs(last, err, want, held) {
				t.Fatalf("the probe of %s read %+v (%v), want %s", row.Filter, last, err, probeWant(want, held))
			}
			got := fixtureOf(t, recording.lastAnswer(t))
			path := filepath.Join("testdata", "probe", shape.file)
			if *updateProbeFixtures {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatalf("make %s: %v", filepath.Dir(path), err)
				}
				if err := os.WriteFile(path, got, 0o644); err != nil {
					t.Fatalf("write %s: %v", path, err)
				}
			}
			if fixture := probeFixture(t, shape.file); !bytes.Equal(got, fixture) {
				t.Fatalf("the server's answer moved from %s (write it again with -update):\nthe server answered\n%s\nthe fixture holds\n%s", path, got, fixture)
			}

			stand := &probeFixtureConn{answer: func(_ context.Context, request probeRequest) (*nats.Msg, error) {
				return answerFixture(t, probeFixture(t, shape.file), request, nil), nil
			}}
			read, cancel = rowRead(t)()
			last, err = (&probes{conn: stand}).last(read, row)
			cancel()
			if !probeReadingIs(last, err, want, held) {
				t.Fatalf("the probe read %+v (%v) from %s, want %s", last, err, path, probeWant(want, held))
			}
		})
	}
}

// probeReadingIs reports whether a probe's reading last, err is want, or, where held is set, the
// server's refusal of a name a probe still holds.
func probeReadingIs(last lastStored, err error, want lastStored, held bool) bool {
	var refused *jetstream.APIError
	if held {
		return errors.As(err, &refused) && refused.ErrorCode == jetstream.JSErrCodeConsumerExists
	}
	return err == nil && last == want
}

// probeWant names the reading probeReadingIs holds a probe to.
func probeWant(want lastStored, held bool) string {
	switch {
	case held:
		return "the server's refusal of a name a probe still holds (consumer already exists)"
	case want.stored:
		return fmt.Sprintf("the last stored sequence %d", want.seq)
	}
	return "nothing stored"
}

// The probe's create is one request on the subject the grant names, with the body nats-server reads
// it by, a description and a delivery subject of its own for each try, and a deadline of
// probeBound at most whatever the caller's context allows. Every answer that is not this create's
// own reading is unconfirmed: a create refused at once, one never answered, a probe of the name
// that stands past the bound (tried again, each try a create of its own, within the same bound),
// an undecodable answer, and an answer whose description, delivery subject, filter or deliver
// policy is not the create's, or that has delivered already. Controls, first: the same stand-in
// answering this create's own answer, from the fixtures the server wrote
// (TestTheProbeAnswersAreTheServers), reads the filter's last stored sequence, or nothing stored;
// and a name free again at the second try reads the filter.
func TestAProbeAnswerThatIsNotThisCreatesReadsAsUnconfirmed(t *testing.T) {
	t.Parallel()
	row := tableRow("CAPTURE", "dispatch")
	stored, none := probeFixture(t, "stored.json"), probeFixture(t, "none-stored.json")
	var storedAnswer probeAnswer
	if err := json.Unmarshal(stored, &storedAnswer); err != nil {
		t.Fatalf("read stored.json: %v", err)
	}
	storedLast := lastStored{seq: storedAnswer.Delivered.Stream + 1, stored: true}
	const subject = "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-go-CAPTURE-dispatch-probe.notifications.dispatch.issue.>"
	refused := errors.New("nats: permissions violation")
	held := probeFixture(t, "name-held.json")
	for _, row2 := range []struct {
		name   string
		answer func(t *testing.T, ctx context.Context, request probeRequest) (*nats.Msg, error)
		// want is the reading, where confirmed says the answer is this create's own.
		want      lastStored
		confirmed bool
		// retried is whether the create is tried more than once.
		retried bool
	}{
		{name: "control: this create's own answer, a message stored", want: storedLast, confirmed: true, answer: func(t *testing.T, _ context.Context, request probeRequest) (*nats.Msg, error) {
			return answerFixture(t, stored, request, nil), nil
		}},
		{name: "control: this create's own answer, nothing stored", confirmed: true, answer: func(t *testing.T, _ context.Context, request probeRequest) (*nats.Msg, error) {
			return answerFixture(t, none, request, nil), nil
		}},
		{name: "control: a name free again at the second try", want: storedLast, confirmed: true, retried: true, answer: func(t *testing.T, _ context.Context, request probeRequest) (*nats.Msg, error) {
			if request.Config.Description == "legion probe probe1" {
				return &nats.Msg{Data: held}, nil
			}
			return answerFixture(t, stored, request, nil), nil
		}},
		{name: "refused at once", answer: func(*testing.T, context.Context, probeRequest) (*nats.Msg, error) {
			return nil, refused
		}},
		{name: "never answered", answer: func(_ *testing.T, ctx context.Context, _ probeRequest) (*nats.Msg, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}},
		{name: "a probe of the name standing past the bound", retried: true, answer: func(*testing.T, context.Context, probeRequest) (*nats.Msg, error) {
			return &nats.Msg{Data: held}, nil
		}},
		{name: "an undecodable answer", answer: func(*testing.T, context.Context, probeRequest) (*nats.Msg, error) {
			return &nats.Msg{Data: []byte(`{"num_pending":`)}, nil
		}},
		{name: "another create's description", answer: func(t *testing.T, _ context.Context, request probeRequest) (*nats.Msg, error) {
			return answerFixture(t, stored, request, func(fields map[string]any) { configOf(fields)["description"] = "legion probe an-earlier-try" }), nil
		}},
		{name: "another delivery subject", answer: func(t *testing.T, _ context.Context, request probeRequest) (*nats.Msg, error) {
			return answerFixture(t, stored, request, func(fields map[string]any) {
				configOf(fields)["deliver_subject"] = "_INBOX_legion-daemon-CAPTURE.elsewhere"
			}), nil
		}},
		{name: "another filter", answer: func(t *testing.T, _ context.Context, request probeRequest) (*nats.Msg, error) {
			return answerFixture(t, stored, request, func(fields map[string]any) {
				configOf(fields)["filter_subject"] = "notifications.dispatch.document.CAPTURE.merge-holds-md.>"
			}), nil
		}},
		{name: "another deliver policy", answer: func(t *testing.T, _ context.Context, request probeRequest) (*nats.Msg, error) {
			return answerFixture(t, stored, request, func(fields map[string]any) { configOf(fields)["deliver_policy"] = "all" }), nil
		}},
		{name: "a probe that has delivered already", answer: func(t *testing.T, _ context.Context, request probeRequest) (*nats.Msg, error) {
			return answerFixture(t, stored, request, func(fields map[string]any) {
				fields["delivered"] = map[string]any{"consumer_seq": 1, "stream_seq": storedLast.seq}
			}), nil
		}},
	} {
		t.Run(row2.name, func(t *testing.T) {
			t.Parallel()
			stand := &probeFixtureConn{}
			stand.answer = func(ctx context.Context, request probeRequest) (*nats.Msg, error) {
				return row2.answer(t, ctx, request)
			}
			// The caller's context allows a minute: the probe's own bound is what ends a create
			// nobody answers.
			read, cancel := context.WithTimeout(context.Background(), testwait.Bounded(t, time.Minute, time.Second))
			last, err := (&probes{conn: stand}).last(read, row)
			cancel()
			switch {
			case row2.confirmed && (err != nil || last != row2.want):
				t.Fatalf("the probe read %+v (%v), want %s", last, err, probeWant(row2.want, false))
			case !row2.confirmed && err == nil:
				t.Fatalf("the probe read %+v from an answer that is not this create's own, want it unconfirmed", last)
			}
			if tries := stand.tries(); tries == 0 || (tries > 1) != row2.retried {
				t.Fatalf("the probe sent %d creates, want %s", tries, map[bool]string{false: "one", true: "more than one"}[row2.retried])
			}
			descriptions := map[string]bool{}
			for i, request := range stand.requests {
				if stand.subjects[i] != subject {
					t.Fatalf("create %d was sent on %s, want %s", i+1, stand.subjects[i], subject)
				}
				if descriptions[request.Config.Description] {
					t.Fatalf("create %d repeats the description %q of an earlier try, want each try its own", i+1, request.Config.Description)
				}
				descriptions[request.Config.Description] = true
				if left := stand.left[i]; left < 0 || left > probeBound {
					t.Fatalf("create %d's context had %s left, want a deadline of at most probeBound (%s) whatever the caller allows", i+1, left, probeBound)
				}
			}
			want := probeRequest{Stream: notificationStream, Action: "create", Config: probeConfig{
				Name: "legion-go-CAPTURE-dispatch-probe", Description: "legion probe probe1", DeliverPolicy: "last",
				AckPolicy: "none", FilterSubject: "notifications.dispatch.issue.>", ReplayPolicy: "instant",
				DeliverSubject: "_INBOX_legion-daemon-CAPTURE.probe1", HeadersOnly: true, InactiveThreshold: probeInactive,
				Replicas: 1, MemoryStorage: true, Direct: true,
			}}
			if stand.requests[0] != want {
				t.Fatalf("the probe's create = %+v, want %+v", stand.requests[0], want)
			}
		})
	}

	t.Run("a caller whose context ended", func(t *testing.T) {
		t.Parallel()
		stand := &probeFixtureConn{answer: func(ctx context.Context, _ probeRequest) (*nats.Msg, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if last, err := (&probes{conn: stand}).last(ctx, row); !errors.Is(err, context.Canceled) {
			t.Fatalf("the probe read %+v, %v with a canceled context, want context.Canceled", last, err)
		}
	})
}

func TestAProbeAskedForDuringACreateReadsFromTheNextCreate(t *testing.T) {
	t.Parallel()
	none, stored := probeFixture(t, "none-stored.json"), probeFixture(t, "stored.json")
	var storedAnswer probeAnswer
	if err := json.Unmarshal(stored, &storedAnswer); err != nil {
		t.Fatalf("read stored.json: %v", err)
	}
	want := lastStored{seq: storedAnswer.Delivered.Stream + 1, stored: true}

	synctest.Test(t, func(t *testing.T) {
		row := tableRow("CAPTURE", "dispatch")
		other := tableRow("CAPTURE", "merge-holds")
		otherErr := errors.New("the other probe's response")
		release := make(chan struct{})
		stand := &probeFixtureConn{answer: func(ctx context.Context, request probeRequest) (*nats.Msg, error) {
			if request.Config.Name == other.Probe {
				return nil, otherErr
			}
			if request.Config.Description == "legion probe probe1" {
				// Hold the first reply while there is no message on the filter.
				select {
				case <-release:
					return answerFixture(t, none, request, nil), nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return answerFixture(t, stored, request, nil), nil
		}}
		p := &probes{conn: stand}
		type reading struct {
			last lastStored
			err  error
		}
		startRead := func() <-chan reading {
			result := make(chan reading, 1)
			go func() {
				last, err := p.last(t.Context(), row)
				result <- reading{last, err}
			}()
			return result
		}
		first := startRead()
		synctest.Wait()
		if tries := stand.tries(); tries != 1 {
			t.Fatalf("the first probe sent %d creates, want one in flight", tries)
		}
		second := startRead()
		synctest.Wait()
		if tries := stand.tries(); tries != 1 {
			t.Fatalf("probes sent %d creates while the first reply is held, want one", tries)
		}

		at := time.Now()
		if _, err := p.last(t.Context(), other); !errors.Is(err, otherErr) || time.Since(at) != 0 {
			t.Fatalf("probe of another name answered %v after %s, want its own response without waiting", err, time.Since(at))
		}

		ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()
		if _, err := p.last(ctx, row); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("probe whose context ended waiting for its name answered %v, want DeadlineExceeded", err)
		}

		at = time.Now()
		close(release)
		if got := <-first; got.err != nil || got.last != (lastStored{}) {
			t.Fatalf("first probe read %+v (%v), want nothing stored", got.last, got.err)
		}
		if got := <-second; got.err != nil || got.last != want {
			t.Fatalf("second probe read %+v (%v), want %s from its own create", got.last, got.err, probeWant(want, false))
		}
		if elapsed := time.Since(at); elapsed != probeInactive {
			t.Fatalf("same-name probe waited %s after the first reply, want %s", elapsed, probeInactive)
		}
		if tries := stand.tries(); tries != 3 {
			t.Fatalf("probes sent %d creates, want one for each of the three reads", tries)
		}
	})
}

// streamLeader is the member of cluster that leads the notification stream, read as admin reads it.
func streamLeader(t *testing.T, cluster *testnatscallout.Cluster, admin jetstream.JetStream) int {
	t.Helper()
	read, cancel := rowRead(t)()
	defer cancel()
	stream, err := admin.Stream(read, notificationStream)
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	info := stream.CachedInfo()
	if info.Cluster == nil || info.Cluster.Leader == "" {
		t.Fatalf("the notification stream names no leader: %+v", info.Cluster)
	}
	member := cluster.Member(info.Cluster.Leader)
	if member < 0 {
		t.Fatalf("the cluster has no member named %q", info.Cluster.Leader)
	}
	return member
}

// awaitNoStreamLeader waits until member's local /jsz reports no leader for stream (an empty
// leader name), bounded by testwait.Until with a message naming the member and stream. Reading the
// surviving member's own monitoring endpoint needs no quorum and proves the member itself will not
// answer a direct consumer create as the stream's leader before its Raft group notices quorum loss.
func awaitNoStreamLeader(t *testing.T, cluster *testnatscallout.Cluster, member int, stream string) {
	t.Helper()
	url := cluster.MemberMonitorURL(member) + "/jsz?accounts=true&streams=true"
	client := &http.Client{Timeout: 5 * time.Second}
	testwait.Until(t, fmt.Sprintf("member %d (%s) to report no leader for %s after its peers stopped", member, cluster.Name(member), stream), func() (string, bool) {
		response, err := client.Get(url)
		if err != nil {
			return fmt.Sprintf("GET %s: %v", url, err), false
		}
		defer response.Body.Close()
		var info struct {
			AccountDetails []struct {
				Streams []struct {
					Name    string `json:"name"`
					Cluster *struct {
						Leader string `json:"leader"`
					} `json:"cluster"`
				} `json:"stream_detail"`
			} `json:"account_details"`
		}
		if err := json.NewDecoder(response.Body).Decode(&info); err != nil {
			return fmt.Sprintf("decode %s: %v", url, err), false
		}
		for _, account := range info.AccountDetails {
			for _, detail := range account.Streams {
				if detail.Name != stream {
					continue
				}
				if detail.Cluster == nil || detail.Cluster.Leader == "" {
					return "no leader", true
				}
				return fmt.Sprintf("leader %q", detail.Cluster.Leader), false
			}
		}
		return fmt.Sprintf("stream %s not listed in %s", stream, url), false
	})
}

// On a three-member cluster with the auth service in front of every member, the daemon connected
// by its token under the held grant reads the last stored message of a Dispatch filter from the
// stream's leader whichever member it is connected to: a stored message is counted through each
// member. A reconcile's reading taken while the stream's leader changes is never idle, its counts
// reading nothing (lagStandIn's uncounted) so the probe decides: the probe either reads the stored
// message after the consumer's delivered sequence or is unconfirmed, and a reconcile reads either
// as not idle. With no leader (two of the three members stopped), the probe is unconfirmed and the
// reconcile target is an error wrapping ErrTargetUnconfirmed. The servers refuse only the
// earlier consumer's delete (daemonGrantRefusals).
func TestTheProbeReadsTheStreamLeadersStoreOnAThreeNodeCluster(t *testing.T) {
	t.Parallel()
	cluster := testnatscallout.StartCluster(t, 3, "daemon/-/-="+daemonGrantAccount, readDaemonGrantToken,
		heldOptions()...)
	admin, err := jetstream.New(cluster.Admin(t))
	if err != nil {
		t.Fatalf("open JetStream as the cluster's admin: %v", err)
	}
	read, cancel := rowRead(t)()
	_, err = admin.CreateStream(read, jetstream.StreamConfig{Name: notificationStream, Subjects: privateFamilies, Replicas: 3})
	cancel()
	if err != nil {
		t.Fatalf("create the three-copy notification stream: %v", err)
	}
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	token := daemonGrantTokenFile(t)
	connect := func(t *testing.T, member int) *nats.Conn {
		t.Helper()
		conn, err := natsauth.ConnectService([]string{cluster.MemberURL(member)}, token, natsauth.ServiceTokenFileKey,
			fmt.Sprintf("%s member %d", t.Name(), member), nats.Timeout(10*time.Second), natsauth.LogEvents(spec.Logger))
		if err != nil {
			t.Fatalf("connect the daemon to member %d through the auth service: %v\n%s", member, err, cluster.ServiceLog())
		}
		t.Cleanup(conn.Close)
		return conn
	}
	refusals := func() string {
		serverLogs := make([]string, 0, cluster.Members())
		for i := range cluster.Members() {
			serverLogs = append(serverLogs, cluster.ServerLog(i))
		}
		return daemonGrantRefusals(logs, spec.Project, serverLogs...)
	}
	row := tableRow(spec.Project, "private-dispatch")
	stored := publish(t, admin, privateIssueSubject, envelopeWithID(t, capturedIssueUpdatedEnvelope(t), "dispatch-private-1"))

	conns := make([]*nats.Conn, cluster.Members())
	for member := range cluster.Members() {
		conns[member] = connect(t, member)
		read, cancel := rowRead(t)()
		last, err := (&probes{conn: conns[member]}).last(read, row)
		cancel()
		if err != nil || last != (lastStored{seq: stored.Sequence, stored: true}) {
			t.Fatalf("the probe through member %d read %+v (%v), want the stored message %d\n%s", member, last, err, stored.Sequence, refusals())
		}
	}

	// The daemon reads through member 0, whose connection is the one never stopped: the stream's
	// leader is moved off it, and then stopped.
	js, err := jetstream.New(conns[0])
	if err != nil {
		t.Fatalf("open JetStream on the daemon's connection: %v", err)
	}
	standIn := &lagStandIn{JetStream: js}
	read, cancel = rowRead(t)()
	consumers, err := OpenConsumers(read, standIn, migratedPool(t), spec)
	cancel()
	if err != nil {
		t.Fatalf("OpenConsumers under the held grant: %v\n%s", err, refusals())
	}
	standIn.uncounted = true
	leader := streamLeader(t, cluster, admin)
	if leader == 0 {
		cluster.MoveStreamLeader(t, notificationStream, 1)
		leader = 1
	}
	cluster.StopMember(t, leader)
	var (
		readings, errs int
		lastErr        error
	)
	wait := testwait.Bounded(t, 20*time.Second, time.Second)
	deadline := time.Now().Add(wait)
	for readings < 3 && time.Now().Before(deadline) {
		read, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		position, err := consumers.ReconcilePosition(read)
		cancel()
		if err != nil {
			errs++
			lastErr = err
			continue
		}
		readings++
		if position.Idle || position.Reached(int64(stored.Sequence)) {
			t.Fatalf("a reconcile's reading while the stream's leader (member %d) changed = %+v, want not idle: the private Dispatch event %d waits\n%s",
				leader, position, stored.Sequence, logs)
		}
	}
	if readings == 0 {
		t.Fatalf("waited %s for a reconcile reading to answer while the stream's leader (member %d) changed (%d failed, last: %v)\n%s",
			wait, leader, errs, lastErr, logs)
	}
	cluster.StartMember(t, leader)

	// The leader is moved to member 1, then follower member 2 is stopped before leader member 1 so
	// members 0 and 2 never hold a quorum to elect member 0 while member 1 shuts down. Waiting on
	// member 0's local /jsz confirms it is leaderless even if member 1 voted for it mid-shutdown.
	cluster.MoveStreamLeader(t, notificationStream, 1)
	for _, member := range []int{2, 1} {
		cluster.StopMember(t, member)
	}
	awaitNoStreamLeader(t, cluster, 0, notificationStream)
	read, cancel = context.WithTimeout(context.Background(), 2*probeBound)
	last, err := (&probes{conn: conns[0]}).last(read, row)
	cancel()
	if err == nil {
		t.Fatalf("the probe with no stream leader read %+v, want it unconfirmed", last)
	}
	read, cancel = context.WithTimeout(context.Background(), probeBound)
	target, err := consumers.DispatchTarget(read)
	cancel()
	if !errors.Is(err, ErrTargetUnconfirmed) {
		t.Fatalf("DispatchTarget with no stream leader = %d, %v; want an error wrapping ErrTargetUnconfirmed", target, err)
	}
	if lines := refusals(); lines != "" {
		t.Fatalf("the cluster refused the daemon a permission under the held grant:\n%s", lines)
	}
}
