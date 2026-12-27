package bus

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testwait"
)

// askedRequests answers each request by the next of its answers, or by last once they are spent.
type askedRequests struct {
	answers []func(ctx context.Context) (*nats.Msg, error)
	last    func(ctx context.Context) (*nats.Msg, error)
	sent    []string
}

func (a *askedRequests) RequestWithContext(ctx context.Context, subject string, _ []byte) (*nats.Msg, error) {
	a.sent = append(a.sent, subject)
	answer := a.last
	if len(a.answers) > 0 {
		answer, a.answers = a.answers[0], a.answers[1:]
	}
	if answer == nil {
		return nil, errors.New("no answer scripted for the request to " + subject)
	}
	return answer(ctx)
}

func answering(data string) func(context.Context) (*nats.Msg, error) {
	return func(context.Context) (*nats.Msg, error) { return &nats.Msg{Data: []byte(data)}, nil }
}

func noResponder(context.Context) (*nats.Msg, error) { return nil, nats.ErrNoResponders }

func unansweredUntilItsBound(ctx context.Context) (*nats.Msg, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

const noClusterLeader = `{"error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`

// Under AskAgain a read that no leader answered, whichever way it shows, is asked again until one
// does, and is that answer; under any other ctx it is asked once and fails. The stream's index and
// its message are two reads, each asked again apart.
func TestAskAgainAsksAReadAgainWhileNoLeaderAnswersIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		info, get func(context.Context) (*nats.Msg, error)
	}{
		{"its wait passes", unansweredUntilItsBound, unansweredUntilItsBound},
		{"no responder takes it", noResponder, noResponder},
		{"the server names no leader for it", answering(noClusterLeader), answering(noClusterLeader)},
		{"a copy that does not lead the stream answers",
			answering(`{"total":0,"state":{"messages":0},"cluster":{"leader":"n2","replicas":[{"name":"n2"}]}}`), noResponder},
	} {
		t.Run(row.name, func(t *testing.T) {
			requests := &askedRequests{answers: []func(context.Context) (*nats.Msg, error){
				row.info, row.info, answering(refusedListed), row.get, row.get, answering(refusedValue),
			}}
			ctx := AskAgain(testwait.Context(t), 20*time.Millisecond, time.Millisecond)
			read, err := ReadSubject(ctx, JetStreamAPI{Requests: requests}, refusedStream, refusedSubject, guardWriter)
			if want := (SubjectRead{Listed: true, Seq: 9}); err != nil || read.Listed != want.Listed || read.Seq != want.Seq || read.Marker != want.Marker || len(read.Data) != 0 {
				t.Fatalf("ReadSubject = %+v, %v; want %+v, the leader's answer", read, err, want)
			}
			if want := []string{refusedInfo, refusedInfo, refusedInfo, refusedGet, refusedGet, refusedGet}; !slices.Equal(requests.sent, want) {
				t.Fatalf("ReadSubject sent %v, want %v", requests.sent, want)
			}

			once := &askedRequests{answers: []func(context.Context) (*nats.Msg, error){row.info, answering(refusedListed)}}
			bounded, cancel := context.WithTimeout(testwait.Context(t), 20*time.Millisecond)
			defer cancel()
			if read, err := ReadSubject(bounded, JetStreamAPI{Requests: once}, refusedStream, refusedSubject, guardWriter); err == nil || len(once.sent) != 1 {
				t.Fatalf("without AskAgain, ReadSubject = %+v, %v after %d requests; want an error after one", read, err, len(once.sent))
			}
		})
	}
}

// A definite answer is the read's under AskAgain as under any other ctx: a refusal ends it at once,
// and a listed subject whose message is not found is read again once, as the guard reads it, and is
// unreadable.
func TestAskAgainAsksNothingAgainThatALeaderAnswered(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		answers []func(context.Context) (*nats.Msg, error)
		sent    []string
		is      func(error) bool
	}{
		{"a refusal", []func(context.Context) (*nats.Msg, error){answering(`{"error":{"code":404,"err_code":10059,"description":"stream not found"}}`)},
			[]string{refusedInfo}, func(err error) bool { return errors.Is(err, nats.ErrStreamNotFound) }},
		{"no message found", []func(context.Context) (*nats.Msg, error){answering(refusedListed), answering(refusedNoMessage), answering(refusedListed), answering(refusedNoMessage)},
			[]string{refusedInfo, refusedGet, refusedInfo, refusedGet}, func(err error) bool { return errors.Is(err, ErrUnreadableSubject) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			requests := &askedRequests{answers: row.answers}
			ctx, cancel := context.WithTimeout(testwait.Context(t), time.Second)
			defer cancel()
			_, err := ReadSubject(AskAgain(ctx, time.Minute, 50*time.Millisecond), JetStreamAPI{Requests: requests}, refusedStream, refusedSubject, guardWriter)
			if !row.is(err) || !slices.Equal(requests.sent, row.sent) {
				t.Fatalf("ReadSubject = %v after %v, want the answer's own error after %v", err, requests.sent, row.sent)
			}
		})
	}
}

// The write a guarded create makes between its reads is sent once under AskAgain, though it draws no
// answer in either way a read would be asked again for.
func TestAskAgainSendsNoWriteAgain(t *testing.T) {
	t.Parallel()
	for _, lost := range []error{nats.ErrNoResponders, &jetstream.APIError{Code: 503, ErrorCode: clusterNotAvailable}} {
		requests := &askedRequests{answers: []func(context.Context) (*nats.Msg, error){noResponder, answering(refusedNotListed)}}
		writes := 0
		ctx, cancel := context.WithTimeout(testwait.Context(t), time.Second)
		_, err := CreateIfAbsent(AskAgain(ctx, time.Minute, 50*time.Millisecond), JetStreamAPI{Requests: requests}, refusedStream, refusedSubject, guardWriter,
			func(context.Context, uint64) (struct{}, error) {
				writes++
				return struct{}{}, lost
			})
		cancel()
		if !errors.Is(err, lost) || writes != 1 {
			t.Errorf("a create whose write ends with %v = %v after %d writes, want that error after one", lost, err, writes)
		}
		if want := []string{refusedInfo, refusedInfo}; !slices.Equal(requests.sent, want) {
			t.Errorf("the create's reads sent %v, want %v", requests.sent, want)
		}
	}
}

// Only the caller's ctx ends the asking, with its own error, and a read refused at once is asked no
// more often than AskAgain's pause allows.
func TestAskAgainEndsWithItsContextAndPausesBetweenTries(t *testing.T) {
	t.Parallel()
	const bound, pause = 200 * time.Millisecond, 50 * time.Millisecond
	requests := &askedRequests{last: noResponder}
	ctx, cancel := context.WithTimeout(testwait.Context(t), bound)
	defer cancel()
	_, err := ReadSubject(AskAgain(ctx, time.Minute, pause), JetStreamAPI{Requests: requests}, refusedStream, refusedSubject, guardWriter)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the read no leader answered ended with %v, want its context's end", err)
	}
	late := &askedRequests{last: func(ctx context.Context) (*nats.Msg, error) {
		<-ctx.Done()
		return nil, nats.ErrNoResponders
	}}
	if _, err := ReadSubject(AskAgain(ctx, time.Minute, pause), JetStreamAPI{Requests: late}, refusedStream, refusedSubject, guardWriter); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the read whose last try found no responder as its context ended = %v, want its context's end", err)
	}
	if most := int(bound/pause) + 1; len(requests.sent) > most {
		t.Errorf("the read was asked %d times in %s, want at most %d with %s between tries", len(requests.sent), bound, most, pause)
	}
}
