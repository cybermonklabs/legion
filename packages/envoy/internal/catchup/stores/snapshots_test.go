package stores

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type snapshotRequest struct {
	body   []byte
	answer chan snapshotAnswer
}

type snapshotAnswer struct {
	body []byte
	err  error
}

type snapshotAPI struct {
	infos chan snapshotRequest
	gets  chan snapshotRequest
}

func newSnapshotAPI() *snapshotAPI {
	return &snapshotAPI{infos: make(chan snapshotRequest, 1000), gets: make(chan snapshotRequest, 1000)}
}

func (a *snapshotAPI) RequestWithContext(ctx context.Context, subject string, body []byte) (*nats.Msg, error) {
	request := snapshotRequest{body: body, answer: make(chan snapshotAnswer, 1)}
	var requests chan snapshotRequest
	switch {
	case strings.Contains(subject, ".STREAM.INFO."):
		requests = a.infos
	case strings.Contains(subject, ".STREAM.MSG.GET."):
		requests = a.gets
	default:
		return nil, errors.New("unexpected snapshot test request")
	}
	select {
	case requests <- request:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case answer := <-request.answer:
		return &nats.Msg{Data: bustest.NamedInfo(subject, answer.body)}, answer.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func snapshotStore(api *snapshotAPI, places *Places) *Store {
	requests := bus.JetStreamAPI{Requests: api}
	return &Store{places: places, api: requests, infoAPI: requests}
}

func infoAnswer(stream string, metadata map[string]string, state map[string]any) []byte {
	body, _ := json.Marshal(map[string]any{
		"config":  map[string]any{"name": stream, "metadata": metadata},
		"state":   state,
		"cluster": map[string]any{"leader": "n1"},
	})
	return body
}

func snapshotInfo(stream, identity string, last uint64) []byte {
	return infoAnswer(stream, map[string]string{bus.StreamIDMetadataKey: identity}, map[string]any{"first_seq": 1, "last_seq": last})
}

func listedInfo(stream, subject string) string {
	return string(infoAnswer(stream, nil, map[string]any{"subjects": map[string]uint64{subject: 1}}))
}

func snapshotValue(subject string, seq uint64) []byte {
	body, _ := json.Marshal(map[string]any{"message": map[string]any{"subject": subject, "seq": seq, "data": []byte("copy")}})
	return body
}

func TestOneHundredReadsShareTheirLeaderSnapshots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := newSnapshotAPI()
		store := snapshotStore(api, NewPlaces())
		results := make(chan error, 100)
		for range 100 {
			go func() { _, err := store.ReadMailbox(t.Context(), 7); results <- err }()
		}
		synctest.Wait()
		require.Len(t, api.infos, 1)
		(<-api.infos).answer <- snapshotAnswer{body: snapshotInfo(native.MailboxStream, "mail-a", 9)}
		synctest.Wait()
		require.Len(t, api.gets, 100)
		for range 100 {
			request := <-api.gets
			require.JSONEq(t, `{"seq":7}`, string(request.body))
			request.answer <- snapshotAnswer{body: snapshotValue("mailbox.ses_a", 7)}
		}
		synctest.Wait()
		infos := 1
		for {
			if len(api.infos) == 0 {
				break
			}
			request := <-api.infos
			request.answer <- snapshotAnswer{body: snapshotInfo(native.MailboxStream, "mail-a", 9)}
			infos++
			synctest.Wait()
		}
		require.Len(t, results, 100)
		for range 100 {
			require.NoError(t, <-results)
		}
		require.LessOrEqual(t, infos, 3)
		require.Empty(t, api.infos)
		require.Empty(t, api.gets)
	})
}

func TestCallsShareAReadingOfAFanoutValueThatBeganAfterTheyAsked(t *testing.T) {
	t.Parallel()
	const loss = `{"value":"11111111111111111111111111111111","before":"","through":"0","at":"1798240800000","stream_id":"log-a"}`
	const place = `{"log_id":"log-a","log_seq":"10","log_at":"12","mailbox_id":"mail-a","mailbox_seq":"91","named_seq":"81","named_log_id":"log-a","named_at":"13","empty_at":"14"}`
	for _, shared := range []struct {
		key, body string
		read      func(ctx context.Context, s *Store) (BucketReading, error)
	}{
		{"loss.log", loss, func(ctx context.Context, s *Store) (BucketReading, error) {
			reading, _, err := s.ReadFanoutLoss(ctx, "log")
			return reading, err
		}},
		{"place.4", place, func(ctx context.Context, s *Store) (BucketReading, error) {
			reading, _, err := s.ReadFanoutPlace(ctx, 4)
			return reading, err
		}},
	} {
		synctest.Test(t, func(t *testing.T) {
			api, places := newSnapshotAPI(), NewPlaces()
			asks := func() (seq <-chan uint64) {
				got := make(chan uint64, 1)
				go func() {
					reading, err := shared.read(t.Context(), snapshotStore(api, places))
					assert.NoError(t, err)
					got <- reading.Value.Seq
				}()
				synctest.Wait()
				return got
			}
			tellsStates := func() {
				for synctest.Wait(); len(api.infos) != 0; synctest.Wait() {
					(<-api.infos).answer <- snapshotAnswer{body: []byte(fanoutInfo)}
				}
			}
			value := func(seq uint64) snapshotAnswer {
				body, err := json.Marshal(map[string]any{"message": map[string]any{"subject": "$KV.envoy_fanout." + shared.key, "seq": seq, "data": []byte(shared.body)}})
				require.NoError(t, err)
				return snapshotAnswer{body: body}
			}
			gone, leaves := context.WithCancel(t.Context())
			go func() { _, _ = shared.read(gone, snapshotStore(api, places)) }()
			tellsStates()
			require.Len(t, api.gets, 1)
			<-api.gets
			leaves()
			first := asks()
			require.Len(t, api.gets, 1, "the reading of a call that has gone holds up the next one")
			running := <-api.gets
			second, third := asks(), asks()
			require.Empty(t, api.gets, "a second reading beside the one under way")
			running.answer <- value(7)
			tellsStates()
			require.Len(t, api.gets, 1)
			(<-api.gets).answer <- value(8)
			tellsStates()
			require.Equal(t, []uint64{7, 8, 8}, []uint64{<-first, <-second, <-third}, shared.key)
		})
	}
}

func TestEveryOldReadDetectsAStoreRemadeDuringTheBatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := newSnapshotAPI()
		store := snapshotStore(api, NewPlaces())
		results := make(chan error, 100)
		for range 100 {
			go func() { _, err := store.ReadMailbox(t.Context(), 7); results <- err }()
		}
		synctest.Wait()
		(<-api.infos).answer <- snapshotAnswer{body: snapshotInfo(native.MailboxStream, "mail-a", 9)}
		synctest.Wait()
		require.Len(t, api.gets, 100)
		for range 100 {
			(<-api.gets).answer <- snapshotAnswer{body: snapshotValue("mailbox.ses_a", 7)}
		}
		synctest.Wait()
		for len(api.infos) != 0 {
			(<-api.infos).answer <- snapshotAnswer{body: snapshotInfo(native.MailboxStream, "mail-b", 7)}
			synctest.Wait()
		}
		require.Len(t, results, 100)
		for range 100 {
			require.ErrorIs(t, <-results, bus.ErrStreamIdentityChanged)
		}
	})
}

func TestAnInfoStartedBeforeAReadEndsCannotValidateIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := newSnapshotAPI()
		store := snapshotStore(api, NewPlaces())
		ended := make(chan error, 2)
		go func() { _, err := store.ReadMailbox(t.Context(), 7); ended <- err }()
		synctest.Wait()
		(<-api.infos).answer <- snapshotAnswer{body: snapshotInfo(native.MailboxStream, "mail-a", 9)}
		synctest.Wait()
		first := <-api.gets
		go func() { _, err := store.ReadMailbox(t.Context(), 8); ended <- err }()
		synctest.Wait()
		second := <-api.gets
		first.answer <- snapshotAnswer{body: snapshotValue("mailbox.ses_a", 7)}
		synctest.Wait()
		oldInfo := <-api.infos
		second.answer <- snapshotAnswer{body: snapshotValue("mailbox.ses_a", 8)}
		synctest.Wait()
		oldInfo.answer <- snapshotAnswer{body: snapshotInfo(native.MailboxStream, "mail-a", 9)}
		synctest.Wait()
		require.Len(t, ended, 1)
		require.NoError(t, <-ended)
		require.Len(t, api.infos, 1)
		(<-api.infos).answer <- snapshotAnswer{body: snapshotInfo(native.MailboxStream, "mail-b", 8)}
		synctest.Wait()
		require.ErrorIs(t, <-ended, bus.ErrStreamIdentityChanged)
	})
}

func TestSuccessiveConnectionsShareOneSnapshotFlight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := newSnapshotAPI()
		places := NewPlaces()
		first := snapshotStore(api, places)
		second := snapshotStore(api, places)
		var workers sync.WaitGroup
		workers.Add(2)
		for _, store := range []*Store{first, second} {
			go func() { defer workers.Done(); _, _ = store.ReadMailbox(t.Context(), 7) }()
		}
		synctest.Wait()
		require.Len(t, api.infos, 1)
		(<-api.infos).answer <- snapshotAnswer{body: snapshotInfo(native.MailboxStream, "mail-a", 9)}
		synctest.Wait()
		require.Len(t, api.gets, 2)
		for range 2 {
			(<-api.gets).answer <- snapshotAnswer{body: snapshotValue("mailbox.ses_a", 7)}
		}
		synctest.Wait()
		for len(api.infos) != 0 {
			(<-api.infos).answer <- snapshotAnswer{body: snapshotInfo(native.MailboxStream, "mail-a", 9)}
			synctest.Wait()
		}
		workers.Wait()
	})
}

func TestSharedSnapshotsKeepRollbackUnknown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := newSnapshotAPI()
		store := snapshotStore(api, NewPlaces())
		ended := make(chan error, 1)
		go func() { _, err := store.ReadMailbox(t.Context(), 7); ended <- err }()
		synctest.Wait()
		(<-api.infos).answer <- snapshotAnswer{body: snapshotInfo(native.MailboxStream, "mail-a", 9)}
		synctest.Wait()
		(<-api.gets).answer <- snapshotAnswer{body: snapshotValue("mailbox.ses_a", 7)}
		synctest.Wait()
		(<-api.infos).answer <- snapshotAnswer{body: snapshotInfo(native.MailboxStream, "mail-a", 8)}
		synctest.Wait()
		require.ErrorIs(t, <-ended, bus.ErrStreamWentBack)
		require.Empty(t, api.infos)
	})
}

func TestACancelledWaiterStartsNoExtraSnapshot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := newSnapshotAPI()
		store := snapshotStore(api, NewPlaces())
		first := make(chan error, 1)
		go func() {
			_, err := store.afterInfo(t.Context(), "ENVOY_MAILBOXES")
			first <- err
		}()
		synctest.Wait()
		running := <-api.infos
		queued := make(chan error, 1)
		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			_, err := store.afterInfo(ctx, "ENVOY_MAILBOXES")
			queued <- err
		}()
		synctest.Wait()
		cancel()
		synctest.Wait()
		require.ErrorIs(t, <-queued, context.Canceled)
		running.answer <- snapshotAnswer{body: snapshotInfo(native.MailboxStream, "mail-a", 9)}
		synctest.Wait()
		require.NoError(t, <-first)
		require.Empty(t, api.infos)
	})
}

func TestALookThatFailsOnOneConnectionIsTakenAgainOnAnother(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		api := newSnapshotAPI()
		places := NewPlaces()
		lost, stands := snapshotStore(api, places), snapshotStore(api, places)
		lost.conns, stands.conns = oneSet(new(nats.Conn)), oneSet(new(nats.Conn))
		failed := make(chan error, 1)
		go func() {
			_, err := lost.afterInfo(t.Context(), "ENVOY_MAILBOXES")
			failed <- err
		}()
		synctest.Wait()
		joined := make(chan error, 1)
		go func() {
			_, err := stands.beforeInfo(t.Context(), "ENVOY_MAILBOXES")
			joined <- err
		}()
		synctest.Wait()
		require.Len(t, api.infos, 1)
		(<-api.infos).answer <- snapshotAnswer{err: nats.ErrConnectionClosed}
		synctest.Wait()
		require.ErrorIs(t, <-failed, nats.ErrConnectionClosed)
		require.Len(t, api.infos, 1)
		(<-api.infos).answer <- snapshotAnswer{body: snapshotInfo(native.MailboxStream, "mail-a", 9)}
		synctest.Wait()
		require.NoError(t, <-joined)
	})
}

func TestOneDroppedInfoAnswerStillFinishesAReadWithinFiveSeconds(t *testing.T) {
	for _, dropped := range []string{"before", "after"} {
		t.Run(dropped, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				api := newSnapshotAPI()
				store := snapshotStore(api, NewPlaces())
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				type result struct {
					reading bus.ExactReading
					err     error
				}
				results := make(chan result, 100)
				for range 100 {
					go func() {
						reading, err := store.ReadMailbox(ctx, 7)
						results <- result{reading, err}
					}()
				}
				synctest.Wait()
				require.Len(t, api.infos, 1)
				request := <-api.infos
				if dropped == "before" {
					time.Sleep(time.Second)
					synctest.Wait()
					require.Empty(t, results)
					require.Len(t, api.infos, 1)
					request = <-api.infos
				}
				request.answer <- snapshotAnswer{body: snapshotInfo(native.MailboxStream, "mail-a", 9)}
				synctest.Wait()
				require.Len(t, api.gets, 100)
				for range 100 {
					(<-api.gets).answer <- snapshotAnswer{body: snapshotValue("mailbox.ses_a", 7)}
				}
				synctest.Wait()
				require.Len(t, api.infos, 1)
				request = <-api.infos
				if dropped == "after" {
					time.Sleep(time.Second)
					synctest.Wait()
					require.Empty(t, results)
					require.Len(t, api.infos, 1)
					request = <-api.infos
				}
				request.answer <- snapshotAnswer{body: snapshotInfo(native.MailboxStream, "mail-a", 9)}
				synctest.Wait()
				infos := 3
				for len(api.infos) != 0 {
					(<-api.infos).answer <- snapshotAnswer{body: snapshotInfo(native.MailboxStream, "mail-a", 9)}
					infos++
					synctest.Wait()
				}
				require.LessOrEqual(t, infos, 4)
				require.Len(t, results, 100)
				for range 100 {
					got := <-results
					require.NoError(t, got.err)
					require.Equal(t, "mail-a", got.reading.Info.ID)
					require.Equal(t, uint64(7), got.reading.Value.Seq)
				}
				require.Empty(t, api.infos)
				require.Empty(t, api.gets)
			})
		})
	}
}

func TestSharedSnapshotWaitersKeepTheirOwnDeadlines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := newSnapshotAPI()
		store := snapshotStore(api, NewPlaces())
		short, cancelShort := context.WithTimeout(t.Context(), time.Second)
		defer cancelShort()
		long, cancelLong := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancelLong()
		shortResult, longResult := make(chan error, 1), make(chan error, 1)
		go func() { _, err := store.beforeInfo(short, "ENVOY_MAILBOXES"); shortResult <- err }()
		synctest.Wait()
		<-api.infos
		go func() { _, err := store.beforeInfo(long, "ENVOY_MAILBOXES"); longResult <- err }()
		synctest.Wait()
		time.Sleep(time.Second)
		synctest.Wait()
		require.ErrorIs(t, <-shortResult, context.DeadlineExceeded)
		require.Empty(t, longResult)
		require.Len(t, api.infos, 1)
		(<-api.infos).answer <- snapshotAnswer{body: snapshotInfo(native.MailboxStream, "mail-a", 9)}
		synctest.Wait()
		require.NoError(t, <-longResult)
		require.Empty(t, api.infos)
	})
}

func TestASlowLeaderStillAnswersTheFirstQuestion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := newSnapshotAPI()
		store := snapshotStore(api, NewPlaces())
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		result := make(chan error, 1)
		go func() { _, err := store.afterInfo(ctx, "ENVOY_MAILBOXES"); result <- err }()
		synctest.Wait()
		first := <-api.infos
		time.Sleep(3500 * time.Millisecond)
		synctest.Wait()
		require.Len(t, api.infos, 3, "one more question each second")
		require.Empty(t, result)
		first.answer <- snapshotAnswer{body: snapshotInfo(native.MailboxStream, "mail-a", 9)}
		synctest.Wait()
		require.NoError(t, <-result)
	})
}

func TestAnUnansweredSnapshotStopsAfterItsLastWaiterLeaves(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := newSnapshotAPI()
		store := snapshotStore(api, NewPlaces())
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		result := make(chan error, 1)
		go func() { _, err := store.afterInfo(ctx, "ENVOY_MAILBOXES"); result <- err }()
		synctest.Wait()
		time.Sleep(5 * time.Second)
		synctest.Wait()
		require.ErrorIs(t, <-result, context.DeadlineExceeded)
		asked := len(api.infos)
		require.GreaterOrEqual(t, asked, 2)
		require.LessOrEqual(t, asked, 6)
		time.Sleep(2 * bus.RequestTimeout)
		synctest.Wait()
		require.Len(t, api.infos, asked)
	})
}

type infoAsk func(context.Context) (*nats.Msg, error)

func (a infoAsk) RequestWithContext(ctx context.Context, subject string, _ []byte) (*nats.Msg, error) {
	reply, err := a(ctx)
	if err != nil {
		return nil, err
	}
	return &nats.Msg{Data: bustest.NamedInfo(subject, reply.Data)}, nil
}

func TestAnInfoWhoseTimeIsUpIsAskedAgain(t *testing.T) {
	timeIsUp := errors.New("the window elapsed")
	synctest.Test(t, func(t *testing.T) {
		var asked, beforeItsContext atomic.Int32
		read := func(unheard int32, early time.Duration) (int32, time.Duration, error) {
			asked.Store(0)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			began := time.Now()
			_, err := askInfo(ctx, func(question context.Context) (*nats.Msg, error) {
				if asked.Add(1) > unheard {
					return &nats.Msg{Data: snapshotInfo(native.MailboxStream, "mail-a", 9)}, nil
				}
				deadline, _ := question.Deadline()
				time.Sleep(time.Until(deadline) - early)
				if question.Err() == nil {
					beforeItsContext.Add(1)
				}
				return nil, timeIsUp
			})
			return asked.Load(), time.Since(began), err
		}
		times, took, err := read(1, time.Nanosecond)
		require.ErrorIs(t, err, timeIsUp)
		require.Equal(t, int32(1), times)
		require.Equal(t, infoWait-time.Nanosecond, took)
		beforeItsContext.Store(0)
		for range 100 {
			times, took, err := read(1, 0)
			require.NoError(t, err)
			require.Equal(t, int32(2), times)
			require.Equal(t, infoWait, took)
		}
		require.NotZero(t, beforeItsContext.Load(), "no question ended before its context had an error")
	})
}

func TestASharedQuestionWhoseTimeIsUpEndsNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var asked atomic.Int32
		store := &Store{places: NewPlaces(), infoAPI: bus.JetStreamAPI{Requests: infoAsk(func(question context.Context) (*nats.Msg, error) {
			if asked.Add(1) > 6 {
				return &nats.Msg{Data: snapshotInfo(native.MailboxStream, "mail-a", 9)}, nil
			}
			<-question.Done()
			return nil, errors.New("the window elapsed")
		})}}
		ctx, cancel := context.WithTimeout(t.Context(), 9*time.Second)
		defer cancel()
		began := time.Now()
		_, err := store.afterInfo(ctx, native.MailboxStream)
		require.NoError(t, err)
		require.Equal(t, 6*time.Second, time.Since(began))
	})
}

func TestTheQuestionThatTheCallersLimitCutsIsTheLast(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		timeIsUp := errors.New("the window elapsed")
		beforeItsContext := 0
		for range 100 {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			began, asked := time.Now(), 0
			_, err := askInfo(ctx, func(question context.Context) (*nats.Msg, error) {
				asked++
				deadline, _ := question.Deadline()
				time.Sleep(time.Until(deadline))
				if asked == 2 && ctx.Err() == nil {
					beforeItsContext++
				}
				return nil, timeIsUp
			})
			cancel()
			require.ErrorIs(t, err, timeIsUp)
			require.Equal(t, 2, asked)
			require.Equal(t, 5*time.Second, time.Since(began))
		}
		require.NotZero(t, beforeItsContext, "no question ended before the caller's context had an error")
	})
}

func TestALookWaitsForNoOtherKind(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const each = 5
		api, places := newSnapshotAPI(), NewPlaces()
		ended := make(chan error, 4*each)
		ctx, stop := context.WithCancel(t.Context())
		defer func() {
			stop()
			time.Sleep(time.Minute)
			synctest.Wait()
		}()
		look := func(kind Kind) {
			store := snapshotStore(api, places)
			store.kind = kind
			for range each {
				go func() { _, err := store.afterInfo(ctx, recordsStream); ended <- err }()
			}
			synctest.Wait()
		}
		answer := func(request snapshotRequest) {
			request.answer <- snapshotAnswer{body: snapshotInfo(recordsStream, "records-a", 9)}
			synctest.Wait()
		}
		finish := func(kind Kind) {
			for range each {
				for len(ended) == 0 {
					require.Len(t, api.infos, 1, "the questions of kind %d that are open at one time", kind)
					answer(<-api.infos)
				}
				require.NoError(t, <-ended)
			}
			require.Empty(t, api.infos)
		}
		look(SignIn)
		require.Len(t, api.infos, 1)
		signIns := <-api.infos
		for _, kind := range []Kind{Change, HeartbeatMail, Receipt} {
			look(kind)
			finish(kind)
		}
		answer(signIns)
		finish(SignIn)
	})
}

func TestAnIndexIsAskedForBesideTheQuestionsOfAnotherKind(t *testing.T) {
	t.Parallel()
	const (
		signIns   = indexQuestions
		moves     = "KV_" + native.TransfersBucket
		ofSignIns = "$KV." + native.TransfersBucket + ".ses_in"
		ofAChange = "$KV." + native.TransfersBucket + ".ses_a"
	)
	member := playStream(t)
	ofSignIn := make(chan struct{}, 64)
	answers := dial(t, member)
	_, err := answers.Subscribe("$JS.API.STREAM.INFO."+moves, func(msg *nats.Msg) {
		if !strings.Contains(string(msg.Data), ofAChange) {
			ofSignIn <- struct{}{}
			return
		}
		_ = msg.Respond(bustest.NamedInfo(msg.Subject, snapshotInfo(moves, "moves-a", 9)))
	})
	require.NoError(t, err)
	require.NoError(t, answers.FlushTimeout(5*time.Second))

	conn, places := dial(t, member), NewPlaces()
	index := func(ctx context.Context, store *Store, subject string) error {
		_, _, err := bus.ListSubjectsInfo(ctx, store.api, moves, subject)
		return err
	}
	ctx, cancel := context.WithCancel(testnats.Context(t))
	var waiting sync.WaitGroup
	defer waiting.Wait()
	defer cancel()
	for range signIns {
		store := newCall(t, conn, places, SignIn)
		waiting.Go(func() { _ = index(ctx, store, ofSignIns) })
	}
	testwait.Until(t, "each sign-in to hold its read", func() (int, bool) {
		held := len(places.kinds[SignIn])
		return held, held == signIns
	})
	testwait.Receive(t, "the first question of the sign-ins", ofSignIn)
	began := time.Now()
	require.NoError(t, index(testnats.Context(t), newCall(t, conn, places, Change), ofAChange))
	require.Less(t, time.Since(began), infoWait/2, "a change waited for the question of a sign-in")
}
