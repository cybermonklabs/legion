package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Every nats-server before v2.12.5 can refuse the later of two updates of one stream as
// overlapping an existing stream, the stream itself, when the other update lands while the server
// checks this one (updateStream); that is how TestTwoStartsRaisingOneStreamAtOnceBothSucceed
// failed on v2.10.29. Such an update is settled from the stream: one that, read again, holds what
// the caller asked for is done, one that does not is sent again, and one refused on every send, as
// a stream another stream really does overlap is, returns the refusal after overlapSends sends. An
// unanswered update is settled from the stream the same way and sent again while the stream does
// not hold it, each update sent again built from the read before it, so it carries what another
// writer changed since; any other refusal is returned at once.
func TestAnUpdateRefusedAsOverlappingItsOwnStreamIsSettledFromTheStream(t *testing.T) {
	t.Parallel()
	overlap := &nats.APIError{Code: 400, ErrorCode: jsStreamSubjectOverlap, Description: "subjects overlap with an existing stream"}
	otherRefusal := &nats.APIError{Code: 503, ErrorCode: 10023, Description: "insufficient resources"}
	for _, test := range []struct {
		name string
		// the server's answer to each send in turn, nil once the answers run out
		answers []error
		// the other program's update lands with the first answer that is not nil, giving the
		// stream what this update asks for
		landed bool
		// another writer sets the stream's byte limit with the first answer that is not nil, so
		// every send after it must carry that limit
		otherWrite bool
		sends      int
		reads      int
		want       error
	}{
		{name: "the other update gave the stream what this one asks", answers: []error{overlap}, landed: true, sends: 1, reads: 1},
		{name: "the stream read again does not hold it yet", answers: []error{overlap}, sends: 2, reads: 1},
		{name: "refused, then accepted on the last send", answers: slices.Repeat([]error{overlap}, overlapSends-1), sends: overlapSends, reads: overlapSends - 1},
		{name: "refused on every send", answers: slices.Repeat([]error{overlap}, overlapSends+1), sends: overlapSends, reads: overlapSends, want: overlap},
		{name: "refused while another writer changed the stream", answers: []error{overlap}, otherWrite: true, sends: 2, reads: 1},
		{name: "unanswered, and the stream does not hold it", answers: []error{nats.ErrTimeout}, sends: 2, reads: 1},
		{name: "unanswered twice, then accepted", answers: []error{nats.ErrTimeout, nats.ErrTimeout}, sends: 3, reads: 2},
		{name: "unanswered while another writer changed the stream", answers: []error{nats.ErrTimeout}, otherWrite: true, sends: 2, reads: 1},
		{name: "unanswered, and the stream holds it", answers: []error{nats.ErrTimeout}, landed: true, sends: 1, reads: 1},
		{name: "refused otherwise", answers: []error{otherRefusal}, sends: 1, want: otherRefusal},
		{name: "refused otherwise while the stream holds the update", answers: []error{otherRefusal}, landed: true, sends: 1, want: otherRefusal},
	} {
		t.Run(test.name, func(t *testing.T) {
			js := &scriptedUpdateJetStream{config: nats.StreamConfig{Name: Stream, Replicas: 1}, answers: test.answers, landed: test.landed, otherWrite: test.otherWrite}
			update := nats.StreamConfig{Name: Stream, Replicas: 3}

			_, err := updateStream(countedReads(t.Context()), slog.Default(), js, &nats.StreamInfo{Config: js.config}, raisedToThree, func(again *nats.StreamInfo) bool { return again.Config.Replicas >= 3 })

			if !errors.Is(err, test.want) {
				t.Fatalf("updateStream = %v, want %v", err, test.want)
			}
			sent, reads := js.counts()
			if len(sent) != test.sends || reads != test.reads {
				t.Fatalf("updateStream sent %d updates and read the stream %d times, want %d and %d", len(sent), reads, test.sends, test.reads)
			}
			for i, got := range sent {
				want := update
				if test.otherWrite && i > 0 {
					want.MaxBytes = otherWriterMaxBytes
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("update %d = %+v, want %+v: the caller's change of the stream as the read before it found it", i+1, got, want)
				}
			}
		})
	}
}

// raisedToThree is the change of the rows above: the stream as a read found it, at three copies.
func raisedToThree(current *nats.StreamInfo) (nats.StreamConfig, bool) {
	raised := current.Config
	raised.Replicas = 3
	return raised, true
}

// otherWriterMaxBytes is the byte limit another writer gives the stream in a row of the table
// above, between this update's sends.
const otherWriterMaxBytes = 7 << 20

// An update the server never answers is sent again, each send waiting the caller's JetStream wait,
// until ctx ends, and the step then ends naming the update and ctx's cause: only the caller's
// context, which every caller bounds by a hang guard, ends it, and no send's own wait does. The
// caller's context here is a deadline on a clocktest.Fake that the row moves past once the update
// has been sent a third time and the step is still running, so nothing but that move can end the
// step: a step that went on sending past the end of its context never returns, and the row's
// receive of its error gives up naming that. A step that gives up by itself after its second send
// is caught: the row waits for a third send, which a step that sends again makes without the fake
// moving, one pause (bucketAppliedInterval) of the wall clock after the second, and the row fails
// when it then finds the step ended. The row looks for that end at each poll of its wait for the
// third send and once more just before it moves the fake; a step that ends after that last look is
// judged only by the check of the error it returns. The pause between two sends runs on the real
// clock at its production value, bucketAppliedInterval, which no test sets or shortens, and it
// decides no verdict, since the row waits for each send through testwait and only its own move of
// the fake, after the third send, ends the request.
func TestAnUpdateTheServerNeverAnswersIsSentAgainUntilTheWaitEnds(t *testing.T) {
	t.Parallel()
	js := &scriptedUpdateJetStream{config: nats.StreamConfig{Name: Stream, Replicas: 1}, neverAnswers: true}
	info := &nats.StreamInfo{Config: js.config}
	const wait = 300 * time.Millisecond
	fake := clocktest.New(time.Now())
	ctx, cancel := fake.WithTimeout(countedReads(t.Context()), wait)
	defer cancel()
	updated := runCall(func() (streamUpdate, error) {
		return updateStream(ctx, slog.Default(), js, info, raisedToThree, func(again *nats.StreamInfo) bool { return again.Config.Replicas >= 3 })
	})

	testwait.Until(t, "the update to be sent a third time while its wait lasts (the last read is the updates sent)", func() (int, bool) {
		sent, _ := js.counts()
		return len(sent), len(sent) >= 3 || updated.ended()
	})
	if updated.ended() {
		_, err := updated.await(t, "the update that ended before the fake moved")
		sent, _ := js.counts()
		t.Fatalf("an update the server never answers = %v after %d sends, before its wait ended: want it sent again for as long as the wait lasts", err, len(sent))
	}
	fake.Advance(wait)
	_, err := updated.await(t, "the update to end once the fake passed its wait's deadline")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("an update the server never answers = %v, want it to end with the wait's context.DeadlineExceeded", err)
	}
}

// An update that drew no answer is not sent again onto a stream a newer build stamped in the
// meantime: the start and the keeper leave a newer build's stream exactly as they find it on a
// first read (ensureStreamWithConfig, keepStream), and so on every read after a lost update. The
// row plays a rolling release: this build's first update is lost, and while it is in flight a
// newer build writes the stream, stamped with a higher generation and a 96 h age. Had this build
// sent its update again from that read, the stream would carry this build's generation and its
// 72 h age again.
func TestALostUpdateIsNotSentAgainOntoANewerBuildsStream(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T, js nats.JetStreamContext, cfg *nats.StreamConfig) error
	}{
		{"a start", func(t *testing.T, js nats.JetStreamContext, cfg *nats.StreamConfig) error {
			_, err := ensureStreamWithConfig(countedReads(t.Context()), slog.Default(), js, cfg, capsAnUnsetStream, atStart)
			return err
		}},
		{"a keeper pass", func(t *testing.T, js nats.JetStreamContext, cfg *nats.StreamConfig) error {
			restored, err := keepStream(countedReads(t.Context()), slog.Default(), js, cfg, capsAnUnsetStream)
			if len(restored) != 0 {
				t.Errorf("the keeper reported %v restored, want nothing: it wrote nothing that landed", restored)
			}
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			js := streamTestJetStream(t)
			own := parseConnectOptions([]ConnectOption(nil)).streamConfig()
			if _, err := ensureStreamWithConfig(t.Context(), slog.Default(), js, &own, capsAnUnsetStream, atStart); err != nil {
				t.Fatalf("this build creates the stream: %v", err)
			}
			// A byte limit the stream lacks, so this build's start and keeper each have an update to
			// make.
			limited := parseConnectOptions([]ConnectOption{WithStreamMaxBytes(keeperByteLimit)}).streamConfig()
			lost := &newerWriteDuringLostUpdateJetStream{JetStreamContext: js}

			if err := row.run(t, lost, &limited); err != nil {
				t.Fatalf("%s whose update was lost while a newer build wrote the stream = %v, want nil", row.name, err)
			}
			got := deployedStream(t, js).Config
			if want := strconv.Itoa(streamConfigGeneration + 1); got.Metadata[streamGenerationKey] != want || got.MaxAge != newerBuildMaxAge {
				t.Fatalf("the stream carries generation %q and age %s, want the newer build's %s and %s", got.Metadata[streamGenerationKey], got.MaxAge, want, newerBuildMaxAge)
			}
			if updates := lost.updates.Load(); updates != 1 {
				t.Fatalf("%s sent %d updates, want 1: the lost one, and none onto the newer build's stream", row.name, updates)
			}
		})
	}
}

// newerBuildMaxAge is the age the newer build of TestALostUpdateIsNotSentAgainOntoANewerBuildsStream
// writes, one this build never sets.
const newerBuildMaxAge = 96 * time.Hour

// newerWriteDuringLostUpdateJetStream loses the answer to the first update sent through it, and
// while that update is in flight a newer build writes the stream: its generation above this
// build's and its own age. Every update is counted, the lost one included.
type newerWriteDuringLostUpdateJetStream struct {
	nats.JetStreamContext
	updates atomic.Int32
}

func (js *newerWriteDuringLostUpdateJetStream) UpdateStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	if js.updates.Add(1) > 1 {
		return js.JetStreamContext.UpdateStream(cfg, opts...)
	}
	info, err := js.JetStreamContext.StreamInfo(cfg.Name)
	if err != nil {
		return nil, err
	}
	newer := info.Config
	newer.MaxAge, newer.Duplicates = newerBuildMaxAge, time.Minute
	newer.Metadata = maps.Clone(info.Config.Metadata)
	newer.Metadata[streamGenerationKey] = strconv.Itoa(streamConfigGeneration + 1)
	if _, err := js.JetStreamContext.UpdateStream(&newer); err != nil {
		return nil, fmt.Errorf("the newer build's write: %w", err)
	}
	return nil, nats.ErrTimeout
}

// scriptedUpdateJetStream answers each stream update with the next of answers, applying the update
// when that answer is nil, and every read with the stream as it holds it, counting the reads. With
// landed, the other program's update lands with the first answer that is not nil, and it is this
// update itself: the stream then holds what the caller asked for without the caller's own send
// having been applied. With otherWrite, another writer sets the stream's byte limit with the first
// answer that is not nil. With neverAnswers, every update is unanswered. Its state is under mu,
// since an update a wait abandons (Bounded) runs on beside the test.
type scriptedUpdateJetStream struct {
	nats.JetStreamContext
	mu           sync.Mutex
	config       nats.StreamConfig
	answers      []error
	landed       bool
	otherWrite   bool
	neverAnswers bool
	sent         []nats.StreamConfig
	reads        int
}

func (js *scriptedUpdateJetStream) UpdateStream(cfg *nats.StreamConfig, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	js.mu.Lock()
	defer js.mu.Unlock()
	js.sent = append(js.sent, *cfg)
	if js.neverAnswers {
		return nil, nats.ErrTimeout
	}
	var answer error
	if len(js.answers) > 0 {
		answer = js.answers[0]
		js.answers = js.answers[1:]
	}
	if answer == nil {
		js.config = *cfg
		return &nats.StreamInfo{Config: js.config}, nil
	}
	if js.landed {
		js.config = *cfg
		js.landed = false
	}
	if js.otherWrite {
		js.config.MaxBytes = otherWriterMaxBytes
		js.otherWrite = false
	}
	return nil, answer
}

func (js *scriptedUpdateJetStream) StreamInfo(string, ...nats.JSOpt) (*nats.StreamInfo, error) {
	js.mu.Lock()
	defer js.mu.Unlock()
	js.reads++
	return &nats.StreamInfo{Config: js.config}, nil
}

// counts is the updates js was sent and the reads it answered so far.
func (js *scriptedUpdateJetStream) counts() ([]nats.StreamConfig, int) {
	js.mu.Lock()
	defer js.mu.Unlock()
	return slices.Clone(js.sent), js.reads
}

// On a real three-server cluster, concurrent reconciles of one stream all end with the stream
// holding what each asked for. Three clients, one per member, send the same update at once, round
// after round: on nats-server v2.10.29 a run of these rounds meets the overlap refusal above (one
// in a few hundred sends), and with it settled from the stream no round fails and the stream holds
// every round's byte limit. The rounds are the measurement, so they are many and each is cheap: no
// round restarts the cluster.
func TestConcurrentUpdatesOfOneStreamEndWithTheStreamHoldingThem(t *testing.T) {
	t.Parallel()
	const rounds = 300
	cluster, js := startClusterJetStream(t)
	startOnCluster(t, cluster, WithReplicas(3))
	deployed := testnats.AwaitStreamCopies(t, js, Stream, 3).Config

	members := make([]nats.JetStreamContext, 0, len(cluster.URLs()))
	for i, url := range cluster.URLs() {
		// Each member's update waits the bus's RequestTimeout per send. The rounds run updateStream
		// under a context with no deadline and no hang guard (countedReads of t.Context()), so each
		// send's wait is the only bound on that send. nats-server can leave an update unanswered
		// while the stream's group elects a leader (UpdateStream's comment,
		// internal/testnats/streams.go:243-246), and updateStream sends the update again only after
		// a send that drew no answer, and only when the read after it does not hold the round's
		// byte limit.
		memberJS, err := testnats.Connect(t, url).JetStream(nats.MaxWait(RequestTimeout))
		if err != nil {
			t.Fatalf("member %d JetStream: %v", i, err)
		}
		members = append(members, memberJS)
	}

	for round := range rounds {
		update := deployed
		update.MaxBytes = testStreamMaxBytes + int64(round+1)
		errs := make([]error, len(members))
		var wg sync.WaitGroup
		for i, member := range members {
			wg.Add(1)
			go func() {
				defer wg.Done()
				sent := update
				_, errs[i] = updateStream(countedReads(t.Context()), slog.Default(), member, &nats.StreamInfo{Config: deployed}, func(current *nats.StreamInfo) (nats.StreamConfig, bool) {
					changed := current.Config
					changed.MaxBytes = sent.MaxBytes
					return changed, true
				}, func(again *nats.StreamInfo) bool {
					return again.Config.MaxBytes >= update.MaxBytes
				})
			}()
		}
		testwait.Returns(t, fmt.Sprintf("round %d's updates to return", round), wg.Wait)
		for i, err := range errs {
			if err != nil {
				t.Fatalf("round %d, the update of member %d: %v", round, i, err)
			}
		}
		if got := deployedStream(t, js).Config.MaxBytes; got != update.MaxBytes {
			t.Fatalf("round %d left the stream's byte limit at %d, want the %d every update asked for", round, got, update.MaxBytes)
		}
	}
}
