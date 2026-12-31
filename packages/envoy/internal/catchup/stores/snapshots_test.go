package stores

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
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
		return &nats.Msg{Data: answer.body}, answer.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func snapshotStore(api *snapshotAPI, places *Places) *Store {
	requests := bus.JetStreamAPI{Requests: api}
	return &Store{places: places, api: requests, infoAPI: requests}
}

func snapshotInfo(identity string, last uint64) []byte {
	body, _ := json.Marshal(map[string]any{
		"config":  map[string]any{"metadata": map[string]string{bus.StreamIDMetadataKey: identity}},
		"state":   map[string]any{"first_seq": 1, "last_seq": last},
		"cluster": map[string]any{"leader": "n1"},
	})
	return body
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
		(<-api.infos).answer <- snapshotAnswer{body: snapshotInfo("mail-a", 9)}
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
			request.answer <- snapshotAnswer{body: snapshotInfo("mail-a", 9)}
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
		(<-api.infos).answer <- snapshotAnswer{body: snapshotInfo("mail-a", 9)}
		synctest.Wait()
		require.Len(t, api.gets, 100)
		for range 100 {
			(<-api.gets).answer <- snapshotAnswer{body: snapshotValue("mailbox.ses_a", 7)}
		}
		synctest.Wait()
		for len(api.infos) != 0 {
			(<-api.infos).answer <- snapshotAnswer{body: snapshotInfo("mail-b", 7)}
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
		(<-api.infos).answer <- snapshotAnswer{body: snapshotInfo("mail-a", 9)}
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
		oldInfo.answer <- snapshotAnswer{body: snapshotInfo("mail-a", 9)}
		synctest.Wait()
		require.Len(t, ended, 1)
		require.NoError(t, <-ended)
		require.Len(t, api.infos, 1)
		(<-api.infos).answer <- snapshotAnswer{body: snapshotInfo("mail-b", 8)}
		synctest.Wait()
		require.ErrorIs(t, <-ended, bus.ErrStreamIdentityChanged)
	})
}

func TestAnInfoStartedBeforeTheIndexAnswersCannotValidateAnAbsentValue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := newSnapshotAPI()
		store := snapshotStore(api, NewPlaces())
		absent, present := make(chan error, 1), make(chan error, 1)
		go func() { _, _, err := store.ReadFanoutOwner(t.Context(), 4); absent <- err }()
		synctest.Wait()
		(<-api.infos).answer <- snapshotAnswer{body: snapshotInfo("fanout-a", 9)}
		synctest.Wait()
		(<-api.gets).answer <- snapshotAnswer{body: []byte(`{"error":{"code":404,"err_code":10037,"description":"no message found"}}`)}
		synctest.Wait()
		index := <-api.infos
		require.Contains(t, string(index.body), "subjects_filter")
		go func() { _, err := store.readBucket(t.Context(), native.FanoutBucket, "sign.4"); present <- err }()
		synctest.Wait()
		(<-api.gets).answer <- snapshotAnswer{body: snapshotValue("$KV.envoy_fanout.sign.4", 7)}
		synctest.Wait()
		oldInfo := <-api.infos
		index.answer <- snapshotAnswer{body: snapshotInfo("fanout-a", 9)}
		synctest.Wait()
		oldInfo.answer <- snapshotAnswer{body: snapshotInfo("fanout-a", 9)}
		synctest.Wait()
		require.Len(t, present, 1)
		require.NoError(t, <-present)
		require.Empty(t, absent)
		require.Len(t, api.infos, 1)
		(<-api.infos).answer <- snapshotAnswer{body: snapshotInfo("fanout-b", 9)}
		synctest.Wait()
		require.ErrorIs(t, <-absent, bus.ErrStreamIdentityChanged)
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
		(<-api.infos).answer <- snapshotAnswer{body: snapshotInfo("mail-a", 9)}
		synctest.Wait()
		require.Len(t, api.gets, 2)
		for range 2 {
			(<-api.gets).answer <- snapshotAnswer{body: snapshotValue("mailbox.ses_a", 7)}
		}
		synctest.Wait()
		for len(api.infos) != 0 {
			(<-api.infos).answer <- snapshotAnswer{body: snapshotInfo("mail-a", 9)}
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
		(<-api.infos).answer <- snapshotAnswer{body: snapshotInfo("mail-a", 9)}
		synctest.Wait()
		(<-api.gets).answer <- snapshotAnswer{body: snapshotValue("mailbox.ses_a", 7)}
		synctest.Wait()
		(<-api.infos).answer <- snapshotAnswer{body: snapshotInfo("mail-a", 8)}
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
		running.answer <- snapshotAnswer{body: snapshotInfo("mail-a", 9)}
		synctest.Wait()
		require.NoError(t, <-first)
		require.Empty(t, api.infos)
	})
}

func TestAFullKindCannotFailAnotherKindsSnapshot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := newSnapshotAPI()
		places := NewPlaces()
		mail, receipt := snapshotStore(api, places), snapshotStore(api, places)
		mail.kind, receipt.kind = Mail, Receipt
		full := make(chan error, 1)
		go func() {
			_, err := mail.afterInfo(t.Context(), "ENVOY_MAILBOXES")
			full <- err
		}()
		synctest.Wait()
		joined := make(chan error, 1)
		go func() {
			_, err := receipt.beforeInfo(t.Context(), "ENVOY_MAILBOXES")
			joined <- err
		}()
		synctest.Wait()
		require.Len(t, api.infos, 1)
		(<-api.infos).answer <- snapshotAnswer{err: ErrNoPlace}
		synctest.Wait()
		require.ErrorIs(t, <-full, ErrNoPlace)
		require.Len(t, api.infos, 1)
		(<-api.infos).answer <- snapshotAnswer{body: snapshotInfo("mail-a", 9)}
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
				request.answer <- snapshotAnswer{body: snapshotInfo("mail-a", 9)}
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
				request.answer <- snapshotAnswer{body: snapshotInfo("mail-a", 9)}
				synctest.Wait()
				infos := 3
				for len(api.infos) != 0 {
					(<-api.infos).answer <- snapshotAnswer{body: snapshotInfo("mail-a", 9)}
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
		(<-api.infos).answer <- snapshotAnswer{body: snapshotInfo("mail-a", 9)}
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
		second.answer <- snapshotAnswer{body: snapshotInfo("mail-a", 9)}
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
