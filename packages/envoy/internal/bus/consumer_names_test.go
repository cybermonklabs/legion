package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	capturedServerVersion = "2.15.1"
	capturedServer        = "nats-server v" + capturedServerVersion
)

// consumerNamesFile holds the answers of nats-server v2.15.1 to the page requests of the
// stream's consumer names that consumerNamesOn sends: TestCaptureConsumerNamesPages writes it, and
// TestTheConsumerNamesPagesAreReadAsTheServerAnswersThem reads it as a start reads each page.
const consumerNamesFile = "consumer-names-v" + capturedServerVersion + ".json"

// namesPastAPage is how many consumers the stream holds in the tests of a listing longer than one
// page: more than the 1024 names nats-server v2.15.1 answers a page (JSApiNamesLimit), so the list
// takes a full page and a last page of 16.
const namesPastAPage = 1040

// namesPage is the most names nats-server v2.15.1 answers a page of the consumer names
// (server/jetstream_api.go:513, JSApiNamesLimit), where a page of the consumer list holds 256.
const namesPage = 1024

// namesConsumer is the name of the index'th consumer a test of the listing makes. The server lists
// names in name order, and these sort by index.
func namesConsumer(index int) string {
	return fmt.Sprintf("names-%04d", index)
}

// consumerNamesFixture is consumerNamesFile: the command that captures it, the server, how many
// consumers the stream held for its two full-list answers, and the server's answer to each request:
// on a stream the account does not hold, on the stream with no consumer, and at offsets 0 and 1024
// of the stream with namesPastAPage consumers.
type consumerNamesFixture struct {
	Capture       string          `json:"capture"`
	Server        string          `json:"server"`
	Consumers     int             `json:"consumers"`
	MissingStream json.RawMessage `json:"missing_stream"`
	Empty         json.RawMessage `json:"empty"`
	First         json.RawMessage `json:"first"`
	Last          json.RawMessage `json:"last"`
}

// streamWithConsumers creates the stream on conn's account, carrying notifications.>, which takes
// the role lanes, in memory, with room for n consumers, and n pull consumers named namesConsumer(0)
// to namesConsumer(n-1): each with no filter, but those whose index legacy names, which filter
// notifications.>, as a consumer of a stream an older listener made does.
func streamWithConsumers(t *testing.T, conn *nats.Conn, n int, legacy ...int) {
	t.Helper()
	ctx := testwait.Context(t)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: Stream, Subjects: []string{"notifications.>"}, Storage: jetstream.MemoryStorage, MaxConsumers: n}); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	for index := range n {
		config := jetstream.ConsumerConfig{Durable: namesConsumer(index), AckPolicy: jetstream.AckNonePolicy}
		if slices.Contains(legacy, index) {
			config.FilterSubject = "notifications.>"
		}
		if _, err := js.CreateConsumer(ctx, Stream, config); err != nil {
			t.Fatalf("create %s: %v", config.Durable, err)
		}
	}
}

// TestCaptureConsumerNamesPages writes consumerNamesFile under -capture, and skips without it: the
// answers of the module's nats-server to the page request of the stream's consumer names that a
// start's migration sends (consumerNamesOn), on an account that holds no such stream (the coded
// error), on the stream with no consumer (an empty page), and at offsets 0 and 1024 of the stream
// with namesPastAPage consumers (a full page and the last one).
func TestCaptureConsumerNamesPages(t *testing.T) {
	t.Parallel()
	if !*captureFixtures {
		t.Skip("writes testdata/" + consumerNamesFile + " under -capture")
	}
	conn := testnats.Connect(t, testnats.URL(t))
	page := func(offset int) json.RawMessage {
		t.Helper()
		answer, err := conn.RequestWithContext(rowWait(t), StreamConsumerNamesSubject, fmt.Appendf(nil, `{"offset":%d}`, offset))
		if err != nil {
			t.Fatalf("read the page at offset %d: %v", offset, err)
		}
		return answer.Data
	}
	missing := page(0)
	streamWithConsumers(t, conn, 0)
	empty := page(0)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if err := js.DeleteStream(testwait.Context(t), Stream); err != nil {
		t.Fatalf("delete the empty stream: %v", err)
	}
	streamWithConsumers(t, conn, namesPastAPage)
	writeFixture(t, conn, consumerNamesFile, consumerNamesFixture{
		Capture:       "go test -count=1 -run '^TestCaptureConsumerNamesPages$' ./internal/bus/ -capture",
		Server:        capturedServer,
		Consumers:     namesPastAPage,
		MissingStream: missing,
		Empty:         empty,
		First:         page(0),
		Last:          page(namesPage),
	})
}

// A start reads each page of the stream's consumer names as nats-server answers it
// (decodeConsumerNamesPage) and lists them all (listConsumerNames): the captured full page holds
// the first 1024 names, the last page the rest, and the list both pages make is every consumer
// once, in the server's order; the empty stream's page is an empty list. Every answer that is no
// whole page fails the listing, never an empty list: the coded error of a stream the account does
// not hold, an answer that holds no page, one that answers another offset, and a page that holds
// fewer names than the server's count says it must.
func TestTheConsumerNamesPagesAreReadAsTheServerAnswersThem(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("testdata", consumerNamesFile))
	if err != nil {
		t.Fatalf("read the fixture: %v", err)
	}
	var fixture consumerNamesFixture
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatalf("decode the fixture: %v", err)
	}
	if fixture.Consumers != namesPastAPage {
		t.Fatalf("the fixture holds %d consumers, want %d: capture it again", fixture.Consumers, namesPastAPage)
	}
	want := make([]string, namesPastAPage)
	for index := range want {
		want[index] = namesConsumer(index)
	}

	first, err := decodeConsumerNamesPage(fixture.First, 0)
	if err != nil {
		t.Fatalf("decode the full page: %v", err)
	}
	if first.Total != namesPastAPage || first.Offset != 0 || first.Limit != namesPage || !slices.Equal(first.Consumers, want[:namesPage]) {
		t.Fatalf("the full page = total %d, offset %d, limit %d, %d names; want %d, 0, %d and the first %d names", first.Total, first.Offset, first.Limit, len(first.Consumers), namesPastAPage, namesPage, namesPage)
	}
	last, err := decodeConsumerNamesPage(fixture.Last, namesPage)
	if err != nil {
		t.Fatalf("decode the last page: %v", err)
	}
	if last.Offset != namesPage || !slices.Equal(last.Consumers, want[namesPage:]) {
		t.Fatalf("the last page = offset %d, names %v; want %d and %v", last.Offset, last.Consumers, namesPage, want[namesPage:])
	}
	answers := map[int]json.RawMessage{0: fixture.First, namesPage: fixture.Last}
	var asked []int
	listed, err := listConsumerNames(t.Context(), func(_ context.Context, offset int) (consumerNamesPage, error) {
		asked = append(asked, offset)
		return decodeConsumerNamesPage(answers[offset], offset)
	})
	if err != nil || !slices.Equal(listed, want) || !slices.Equal(asked, []int{0, namesPage}) {
		t.Fatalf("the list of the two pages = %d names (%v), asked at %v; want the %d names, asked at 0 and %d", len(listed), err, asked, namesPastAPage, namesPage)
	}

	empty, err := decodeConsumerNamesPage(fixture.Empty, 0)
	if err != nil || empty.Total != 0 || len(empty.Consumers) != 0 {
		t.Fatalf("the empty stream's page = %+v (%v), want no consumer", empty, err)
	}
	listed, err = listConsumerNames(t.Context(), func(_ context.Context, offset int) (consumerNamesPage, error) {
		return decodeConsumerNamesPage(fixture.Empty, offset)
	})
	if err != nil || len(listed) != 0 {
		t.Fatalf("the empty stream's list = %v (%v), want none", listed, err)
	}

	var coded *nats.APIError
	if _, err := decodeConsumerNamesPage(fixture.MissingStream, 0); !errors.As(err, &coded) || coded.ErrorCode != nats.JSErrCodeStreamNotFound {
		t.Fatalf("the answer of a stream the account does not hold = %v, want its coded error %d", err, nats.JSErrCodeStreamNotFound)
	}
	var short consumerNamesPage
	if err := json.Unmarshal(fixture.First, &short); err != nil {
		t.Fatalf("decode the full page: %v", err)
	}
	short.Consumers = short.Consumers[:namesPage-1]
	cut, err := json.Marshal(short)
	if err != nil {
		t.Fatalf("encode the page cut short: %v", err)
	}
	for name, answer := range map[string]struct {
		data   []byte
		offset int
	}{
		"an answer that holds no page": {[]byte(`{}`), 0},
		"an answer that is no JSON":    {[]byte(`not json`), 0},
		"a page of another offset":     {fixture.Last, 0},
		"a page cut short":             {cut, 0},
	} {
		if page, err := decodeConsumerNamesPage(answer.data, answer.offset); err == nil {
			t.Errorf("%s decoded as %d names of %d, want an error", name, len(page.Consumers), page.Total)
		}
	}
}

// namesClient connects a client to the server at uri for a test of the migration's listing, with
// options besides its name.
func namesClient(t *testing.T, uri string, options ...ConnectOption) *Client {
	t.Helper()
	client, err := Connect([]string{uri}, answered(t, append([]ConnectOption{WithName(t.Name())}, options...)...)...)
	if err != nil {
		t.Fatalf("connect the client: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	return client
}

// The migration of the role lanes off a stream lists the stream's consumers through the pages of
// their names sent on the client's connection, and a page that fails reaches the migration's
// caller: no failed page is read as a list with no consumer. A stream of more than a page of
// consumers is listed in two pages, and its legacy filter on the second page is rewritten as on the
// first. A page the server answers with a coded error, one the grant refuses and one no answer
// reaches within its wait each fail the start that migrates the stream, with that page's error,
// before it purges or updates the stream.
func TestTheMigrationListsEveryPageOfNamesAndAFailedPageFailsTheStart(t *testing.T) {
	t.Parallel()
	ctx := testnats.Context(t)
	t.Run("more than a page of names", func(t *testing.T) {
		t.Parallel()
		uri := testnats.URL(t)
		client := namesClient(t, uri)
		legacy := []int{0, namesPastAPage - 1}
		streamWithConsumers(t, testnats.Connect(t, uri), namesPastAPage, legacy...)
		subjects := StreamCarriedSubjects()
		if err := migrateLegacyConsumerFilters(ctx, client.JS(), consumerNamesOn(client, client.Connection()), subjects); err != nil {
			t.Fatalf("migrate the legacy filters: %v", err)
		}
		for _, index := range legacy {
			info, err := client.JS().ConsumerInfo(Stream, namesConsumer(index))
			if err != nil {
				t.Fatalf("read %s: %v", namesConsumer(index), err)
			}
			if info.Config.FilterSubject != "" || !slices.Equal(info.Config.FilterSubjects, consumerFilterSubjects(subjects)) {
				t.Fatalf("%s filters %q and %v after the migration, want no filter subject and %v", namesConsumer(index), info.Config.FilterSubject, info.Config.FilterSubjects, consumerFilterSubjects(subjects))
			}
			for _, filter := range info.Config.FilterSubjects {
				if !SubjectContains("notifications.>", filter) {
					t.Errorf("%s filters %s after the migration, which its filter notifications.> did not take", namesConsumer(index), filter)
				}
			}
		}
	})

	// legacyStart runs a start within ctx of the stream as a stream an older listener made holds
	// it, its one subject notifications.> taking the role lanes, read through a fake JetStream
	// context, with pages, a client's page sender: a start whose migration lists the consumers
	// first.
	legacyStart := func(ctx context.Context, pages consumerNamesPages) (*streamInfoJetStream, error) {
		legacy := *streamCfg
		legacy.Subjects = []string{"notifications.>"}
		js := &streamInfoJetStream{config: legacy}
		_, err := ensureStreamWithConfig(ctx, slog.Default(), plainCalls{js}, pages, streamCfg, capsAnUnsetStream, atStart)
		return js, err
	}
	// wentNoFurther fails the test unless the start whose fake js is left the stream as it found
	// it: it purged nothing and updated nothing after its failed page.
	wentNoFurther := func(t *testing.T, js *streamInfoJetStream) {
		t.Helper()
		if len(js.purgedSubjects) != 0 || !slices.Equal(js.config.Subjects, []string{"notifications.>"}) {
			t.Fatalf("the start purged %v and left the subjects %v after its failed page, want nothing purged and notifications.> alone", js.purgedSubjects, js.config.Subjects)
		}
	}

	t.Run("a coded page", func(t *testing.T) {
		t.Parallel()
		client := namesClient(t, testnats.URL(t))
		js, err := legacyStart(ctx, consumerNamesOn(client, client.Connection()))
		var coded *nats.APIError
		if !errors.As(err, &coded) || coded.ErrorCode != nats.JSErrCodeStreamNotFound {
			t.Fatalf("a start whose page the server refused = %v, want the page's coded error %d", err, nats.JSErrCodeStreamNotFound)
		}
		wentNoFurther(t, js)
	})

	t.Run("a denied page", func(t *testing.T) {
		t.Parallel()
		seed, public := testnats.User(t)
		client := namesClient(t, testnats.StartNkeyDenied(t, public, StreamConsumerNamesSubject), WithEnvironment(testnats.SeedOnly(seed)))
		js, err := legacyStart(ctx, consumerNamesOn(client, client.Connection()))
		if !errors.Is(err, ErrPublishDenied) || !strings.Contains(err.Error(), StreamConsumerNamesSubject) {
			t.Fatalf("a start whose page the grant refused = %v, want the refusal of %s", err, StreamConsumerNamesSubject)
		}
		wentNoFurther(t, js)
	})

	t.Run("a held page", func(t *testing.T) {
		t.Parallel()
		relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), StreamConsumerNamesSubject)
		// The client's request wait runs on the wall clock from before the page is sent, and the
		// relay counts the page only once it has read it whole, so that wait is left at the give-up
		// and the page waits a second of fake in its place, which passes only once the relay holds
		// the page. The start's wait runs on fake too and never passes, so the error the start
		// returns is the page's.
		client := namesClient(t, relay.URL(), WithRequestWait(untilGiveUp(t)))
		pages := consumerNamesOn(client, client.Connection())
		start := time.Now()
		fake := clocktest.New(start)
		const pageWait = time.Second
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		relay.HoldNext(release)
		started := runCall(func() (*streamInfoJetStream, error) {
			return legacyStart(withWaitClock(ctx, fake), func(ctx context.Context, offset int) (consumerNamesPage, error) {
				ctx, cancel := fake.WithTimeout(ctx, pageWait)
				defer cancel()
				return pages(ctx, offset)
			})
		})
		awaitSent(t, relay, 1, "the start's page of the stream's consumer names, which the relay holds")
		moveTo(t, fake, start.Add(pageWait), "the page's wait")
		js, err := started.await(t, "the start once its page's wait passed")
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("a start whose page drew no answer = %v, want the page's %v", err, context.DeadlineExceeded)
		}
		if sent := relay.Sent(); sent != 1 {
			t.Fatalf("the start sent %d pages, want the one held", sent)
		}
		wentNoFurther(t, js)
	})
}

// A start of a client that owns the stream lists the consumers of a stream it migrates on the
// connection it is installing: the page reaches the server while the constructor has yet to
// return, and once it is answered the start goes on and rewrites the legacy filter of the consumer
// the page named.
func TestAnOwningStartListsTheConsumersOnTheConnectionItIsInstalling(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	legacyJS, err := testnats.Connect(t, uri).JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if _, err := legacyJS.AddStream(&nats.StreamConfig{Name: Stream, Subjects: []string{"notifications.>"}, Retention: nats.LimitsPolicy, MaxAge: 72 * time.Hour, Storage: nats.FileStorage, Replicas: 1}); err != nil {
		t.Fatalf("create the stream an older listener made: %v", err)
	}
	const legacyDurable = "legacy-filter"
	if _, err := legacyJS.AddConsumer(Stream, &nats.ConsumerConfig{Durable: legacyDurable, FilterSubject: "notifications.>", AckPolicy: nats.AckExplicitPolicy}); err != nil {
		t.Fatalf("create the consumer with the legacy filter: %v", err)
	}

	relay := testnats.StartUnansweredRelayOn(t, uri, StreamConsumerNamesSubject)
	release := make(chan struct{})
	var released sync.Once
	releasePage := func() { released.Do(func() { close(release) }) }
	relay.HoldNext(release)
	type started struct {
		client *Client
		err    error
	}
	start := make(chan started, 1)
	options := answered(t, WithName(t.Name()))
	go func() {
		client, err := ConnectOwningStream([]string{relay.URL()}, options...)
		start <- started{client, err}
	}()
	// The row's end releases the page and closes the client the start returns, whenever the row
	// ends: a start whose page stays held never returns.
	var got started
	taken := false
	t.Cleanup(func() {
		releasePage()
		if !taken {
			got = <-start
		}
		if got.client != nil {
			closeClient(t, got.client)
		}
	})
	testwait.Eventually(t, "the start's page of the stream's consumer names to reach the relay", func() bool { return relay.Sent() == 1 })
	select {
	case got = <-start:
		taken = true
		t.Fatalf("the start returned (%v) while its page was held", got.err)
	default:
	}
	releasePage()
	got, taken = testwait.Receive(t, "the start once its page was answered", start), true
	if got.err != nil {
		t.Fatalf("the start: %v", got.err)
	}
	info, err := got.client.JS().ConsumerInfo(Stream, legacyDurable)
	if err != nil {
		t.Fatalf("read %s: %v", legacyDurable, err)
	}
	if info.Config.FilterSubject != "" || len(info.Config.FilterSubjects) == 0 {
		t.Fatalf("%s filters %q and %v after the start, want its legacy filter rewritten", legacyDurable, info.Config.FilterSubject, info.Config.FilterSubjects)
	}
}

func writeFixture(t *testing.T, conn *nats.Conn, name string, fixture any) {
	t.Helper()
	if version := conn.ConnectedServerVersion(); version != capturedServerVersion {
		t.Fatalf("the server answering is nats-server %q, want %s, the version %s names", version, capturedServerVersion, name)
	}
	data, err := json.MarshalIndent(fixture, "", "  ")
	if err != nil {
		t.Fatalf("encode %s: %v", name, err)
	}
	if err := os.WriteFile(filepath.Join("testdata", name), append(data, '\n'), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	t.Logf("wrote testdata/%s", name)
}
