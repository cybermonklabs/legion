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
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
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
					time.Sleep(2 * time.Second)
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
					time.Sleep(2 * time.Second)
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
		time.Sleep(2 * time.Second)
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

func TestALeaderSlowerThanTheFirstWaitAnswersTheSecondQuestion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := newSnapshotAPI()
		store := snapshotStore(api, NewPlaces())
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		result := make(chan error, 1)
		go func() { _, err := store.afterInfo(ctx, "ENVOY_MAILBOXES"); result <- err }()
		synctest.Wait()
		<-api.infos
		time.Sleep(2 * time.Second)
		synctest.Wait()
		require.Len(t, api.infos, 1)
		second := <-api.infos
		time.Sleep(3 * time.Second)
		synctest.Wait()
		require.Empty(t, api.infos)
		require.Empty(t, result)
		second.answer <- snapshotAnswer{body: snapshotInfo(native.MailboxStream, "mail-a", 9)}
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
		require.LessOrEqual(t, asked, 5)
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
	for _, row := range []struct {
		name string
		read func(context.Context, infoAsk) error
	}{
		{"in the shared reading", func(ctx context.Context, ask infoAsk) error {
			store := &Store{places: NewPlaces(), infoAPI: bus.JetStreamAPI{Requests: ask}}
			_, err := store.afterInfo(ctx, "ENVOY_MAILBOXES")
			return err
		}},
		{"in a request of its own", func(ctx context.Context, ask infoAsk) error {
			_, err := askInfo(ctx, ask)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var asked, beforeItsContext atomic.Int32
				read := func(unheard int32, early time.Duration) (int32, time.Duration, error) {
					asked.Store(0)
					ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
					defer cancel()
					began := time.Now()
					err := row.read(ctx, func(question context.Context) (*nats.Msg, error) {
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
		})
	}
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
		signIns   = 5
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
