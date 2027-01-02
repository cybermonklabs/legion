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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

func TestAnUpdateRefusedAsOverlappingItsOwnStreamIsSettledFromTheStream(t *testing.T) {
	t.Parallel()
	overlap := &nats.APIError{Code: 400, ErrorCode: jsStreamSubjectOverlap, Description: "subjects overlap with an existing stream"}
	otherRefusal := &nats.APIError{Code: 503, ErrorCode: 10023, Description: "insufficient resources"}
	for _, test := range []struct {
		name       string
		answers    []error
		landed     bool
		otherWrite bool
		sends      int
		reads      int
		want       error
	}{
		{name: "the other update gave the stream what this one asks", answers: []error{overlap}, landed: true, sends: 1, reads: 2},
		{name: "the stream read again does not hold it yet", answers: []error{overlap}, sends: 2, reads: 2},
		{name: "refused, then accepted on the last send", answers: slices.Repeat([]error{overlap}, overlapSends-1), sends: overlapSends, reads: overlapSends},
		{name: "refused on every send", answers: slices.Repeat([]error{overlap}, overlapSends+1), sends: overlapSends, reads: overlapSends + 1, want: overlap},
		{name: "refused while another writer changed the stream", answers: []error{overlap}, otherWrite: true, sends: 2, reads: 2},
		{name: "unanswered, and the stream does not hold it", answers: []error{nats.ErrTimeout}, sends: 2, reads: 2},
		{name: "unanswered twice, then accepted", answers: []error{nats.ErrTimeout, nats.ErrTimeout}, sends: 3, reads: 3},
		{name: "unanswered while another writer changed the stream", answers: []error{nats.ErrTimeout}, otherWrite: true, sends: 2, reads: 2},
		{name: "unanswered, and the stream holds it", answers: []error{nats.ErrTimeout}, landed: true, sends: 1, reads: 2},
		{name: "refused otherwise", answers: []error{otherRefusal}, sends: 1, reads: 1, want: otherRefusal},
		{name: "refused otherwise while the stream holds the update", answers: []error{otherRefusal}, landed: true, sends: 1, reads: 1, want: otherRefusal},
	} {
		t.Run(test.name, func(t *testing.T) {
			js := &scriptedUpdateJetStream{config: nats.StreamConfig{Name: Stream, Replicas: 1}, answers: test.answers, landed: test.landed, otherWrite: test.otherWrite}
			update := nats.StreamConfig{Name: Stream, Replicas: 3}

			_, err := updateStream(countedReads(t.Context()), slog.Default(), plainCalls{js}, &nats.StreamInfo{Config: js.config}, raisedToThree, func(again *nats.StreamInfo) bool { return again.Config.Replicas >= 3 })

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

func raisedToThree(current *nats.StreamInfo) (nats.StreamConfig, bool) {
	raised := current.Config
	raised.Replicas = 3
	return raised, true
}

const otherWriterMaxBytes = 7 << 20

func TestAnUpdateTheServerNeverAnswersIsSentAgainUntilTheWaitEnds(t *testing.T) {
	t.Parallel()
	js := &scriptedUpdateJetStream{config: nats.StreamConfig{Name: Stream, Replicas: 1}, neverAnswers: true}
	ctx, cancel := context.WithTimeout(countedReads(t.Context()), 300*time.Millisecond)
	defer cancel()

	_, err := updateStream(ctx, slog.Default(), plainCalls{js}, &nats.StreamInfo{Config: js.config}, raisedToThree, func(again *nats.StreamInfo) bool { return again.Config.Replicas >= 3 })

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("an update the server never answers = %v, want it to end with the wait's context.DeadlineExceeded", err)
	}
	if sent, _ := js.counts(); len(sent) < 2 {
		t.Fatalf("updateStream sent %d updates, want the update sent again while the server leaves it unanswered", len(sent))
	}
}

func TestAnUpdateWhoseOwnReadTheServerRefusesIsNotSent(t *testing.T) {
	t.Parallel()
	aged := *streamCfg
	aged.MaxAge = time.Minute
	js := &refusedSecondRead{streamInfoJetStream: &streamInfoJetStream{config: aged}}

	_, err := ensureStreamWithConfig(t.Context(), slog.Default(), plainCalls{js}, heldNoConsumer, streamCfg, capsAnUnsetStream, atStart)

	if want := "ENVOY_NOTIFICATIONS STREAM.INFO: nats: temporarily unavailable"; err == nil || err.Error() != want {
		t.Fatalf("a start whose update could not read the stream = %v, want %s", err, want)
	}
	if js.config.MaxAge != time.Minute {
		t.Fatalf("the stream's age is %s after a start whose update could not read it, want it left at %s", js.config.MaxAge, time.Minute)
	}
}

type refusedSecondRead struct {
	*streamInfoJetStream
	reads atomic.Int32
}

func (js *refusedSecondRead) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	if js.reads.Add(1) == 2 {
		return nil, &nats.APIError{Code: 503, ErrorCode: 10008, Description: "temporarily unavailable"}
	}
	return js.streamInfoJetStream.StreamInfo(stream, opts...)
}

func TestAnUpdateWhoseWaitEndsBeforeItIsSentAgainKeepsTheLastRefusal(t *testing.T) {
	t.Parallel()
	refusal := reconnectingSend{refusal: nats.ErrReconnectBufExceeded}
	js := &scriptedUpdateJetStream{config: nats.StreamConfig{Name: Stream, Replicas: 1}, answers: []error{refusal}}
	ctx, cancel := context.WithCancel(countedReads(t.Context()))
	defer cancel()
	var changes atomic.Int32
	endBeforeTheSecond := func(current *nats.StreamInfo) (nats.StreamConfig, bool) {
		if changes.Add(1) == 2 {
			cancel()
		}
		return raisedToThree(current)
	}

	_, err := updateStream(ctx, slog.Default(), plainCalls{js}, &nats.StreamInfo{Config: js.config}, endBeforeTheSecond, func(again *nats.StreamInfo) bool { return again.Config.Replicas >= 3 })

	if !errors.Is(err, nats.ErrReconnectBufExceeded) || !errors.Is(err, ErrReconnecting) || !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "drew no answer") {
		t.Fatalf("an update whose wait ended after nats.go refused it and before it was sent again = %v, want nats.go's refusal and the wait's end, without saying the update drew no answer: it was not sent again", err)
	}
	if sent, _ := js.counts(); len(sent) != 1 {
		t.Fatalf("updateStream sent %d updates, want 1: the wait ended before the second", len(sent))
	}
}

func TestALostUpdateIsNotSentAgainOntoANewerBuildsStream(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T, js servedJetStream, pages consumerNamesPages, cfg *nats.StreamConfig) error
	}{
		{"a start", func(t *testing.T, js servedJetStream, pages consumerNamesPages, cfg *nats.StreamConfig) error {
			_, err := ensureStreamWithConfig(countedReads(t.Context()), slog.Default(), js, pages, cfg, capsAnUnsetStream, atStart)
			return err
		}},
		{"a keeper pass", func(t *testing.T, js servedJetStream, _ consumerNamesPages, cfg *nats.StreamConfig) error {
			restored, err := keepStream(countedReads(t.Context()), slog.Default(), js, cfg, capsAnUnsetStream)
			if len(restored) != 0 {
				t.Errorf("the keeper reported %v restored, want nothing: it wrote nothing that landed", restored)
			}
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			js, pages := streamTestJetStream(t)
			own := parseConnectOptions([]ConnectOption(nil)).streamConfig()
			if _, err := ensureStreamWithConfig(t.Context(), slog.Default(), js, pages, &own, capsAnUnsetStream, atStart); err != nil {
				t.Fatalf("this build creates the stream: %v", err)
			}
			limited := parseConnectOptions([]ConnectOption{WithStreamMaxBytes(keeperByteLimit)}).streamConfig()
			lost := &newerWriteDuringLostUpdateJetStream{JetStreamContext: js}

			if err := row.run(t, plainCalls{lost}, pages, &limited); err != nil {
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

const newerBuildMaxAge = 96 * time.Hour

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

func (js *scriptedUpdateJetStream) counts() ([]nats.StreamConfig, int) {
	js.mu.Lock()
	defer js.mu.Unlock()
	return slices.Clone(js.sent), js.reads
}
