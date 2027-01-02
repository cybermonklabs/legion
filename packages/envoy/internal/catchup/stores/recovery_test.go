package stores

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestRecoveryNeedsAMatchingLossBeforeItsIdentityCounts(t *testing.T) {
	for _, row := range []struct {
		name       string
		recovering bool
		loss       native.FanoutLoss
		pending    bool
	}{
		{name: "normal store"},
		{name: "normal store with earlier loss", loss: native.FanoutLoss{Value: "11111111111111111111111111111111", StreamID: "before"}},
		{name: "metadata before loss", recovering: true, pending: true},
		{name: "previous store loss", recovering: true, loss: native.FanoutLoss{Value: "11111111111111111111111111111111", StreamID: "before"}, pending: true},
		{name: "matching stream without loss value", recovering: true, loss: native.FanoutLoss{StreamID: "current"}, pending: true},
		{name: "matching current loss", recovering: true, loss: native.FanoutLoss{Value: "11111111111111111111111111111111", StreamID: "current"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := recoverySettled(row.recovering, "current", row.loss)
			if row.pending {
				require.ErrorIs(t, err, ErrRecoveryNotSettled)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestRecoveryConfirmationReadsTheCanonicalLossAtTheLeader(t *testing.T) {
	for _, store := range []string{"log", "mailboxes"} {
		t.Run(store, func(t *testing.T) {
			value := `{"value":"11111111111111111111111111111111","before":"22222222222222222222222222222222","through":"6","at":"1798500000000","stream_id":"current"}`
			s, answers := fanoutStore(t, "loss."+store, value)
			require.NoError(t, s.confirmRecovery(t.Context(), "current", store))
			require.Empty(t, answers.pending)
		})
	}
}

func TestMissingOrUnmatchedRecoveryLossIsRetryable(t *testing.T) {
	for _, store := range []string{"log", "mailboxes"} {
		for _, row := range []struct {
			name   string
			value  string
			absent bool
		}{
			{name: "missing", absent: true},
			{name: "wrong stream", value: `{"value":"11111111111111111111111111111111","before":"","through":"0","at":"1798240800000","stream_id":"previous"}`},
			{name: "malformed", value: `{}`},
		} {
			t.Run(store+"/"+row.name, func(t *testing.T) {
				var s *Store
				if row.absent {
					const missing = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
					s = recordStore(t, fanoutInfo, missing, fanoutInfo, fanoutInfo)
				} else {
					s, _ = fanoutStore(t, "loss."+store, row.value)
				}
				require.ErrorIs(t, s.confirmRecovery(t.Context(), "current", store), ErrRecoveryNotSettled)
			})
		}
	}
}

func TestRecoveryConfirmationKeepsAnUnreadableLossUnknown(t *testing.T) {
	const missing = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
	listed := listedInfo("KV_"+native.FanoutBucket, "$KV."+native.FanoutBucket+".loss.log")
	s := recordStore(t, fanoutInfo, missing, listed, missing, listed, missing)
	err := s.confirmRecovery(t.Context(), "current", "log")
	require.ErrorIs(t, err, ErrRecoveryNotSettled)
	require.NotErrorIs(t, err, bus.ErrUnreadableSubject)
}

type recoveryLimitedRequests struct {
	store   *Store
	answers *fanoutAnswers
}

func (r recoveryLimitedRequests) RequestWithContext(ctx context.Context, subject string, body []byte) (*nats.Msg, error) {
	return Request(ctx, nil, r.store.places, r.store.kind, func() (*nats.Msg, error) {
		return r.answers.RequestWithContext(ctx, subject, body)
	})
}

func TestRecoveryConfirmationKeepsTheCallersRequestKind(t *testing.T) {
	for _, kind := range []Kind{Mail, Receipt} {
		t.Run(fmt.Sprint(kind), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				value := `{"value":"11111111111111111111111111111111","before":"","through":"0","at":"1798240800000","stream_id":"current"}`
				s, answers := fanoutStore(t, "loss.mailboxes", value)
				s.kind = kind
				api := bus.JetStreamAPI{Requests: recoveryLimitedRequests{store: s, answers: answers}}
				s.api, s.infoAPI = api, api
				var held []Place
				for range ReadShares()[kind] {
					place, err := s.places.Take(t.Context(), kind)
					require.NoError(t, err)
					held = append(held, place)
				}
				err := s.confirmRecovery(t.Context(), "current", "mailboxes")
				require.ErrorIs(t, err, ErrRecoveryNotSettled)
				require.NotErrorIs(t, err, ErrNoPlace)
				require.Len(t, answers.pending, 3)
				for _, place := range held {
					place.Release()
				}
				require.NoError(t, s.confirmRecovery(t.Context(), "current", "mailboxes"))
				require.Empty(t, answers.pending)
			})
		})
	}
}

func TestRecoveryLossNeedsAnInfoStartedAfterItsRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := newSnapshotAPI()
		s := snapshotStore(api, NewPlaces())
		ended := make(chan error, 1)
		go func() { ended <- s.confirmRecovery(t.Context(), "current", "log") }()
		synctest.Wait()
		(<-api.infos).answer <- snapshotAnswer{body: []byte(fanoutInfo)}
		synctest.Wait()
		loss := <-api.gets
		earlier := make(chan error, 1)
		go func() {
			_, err := s.afterInfo(t.Context(), "KV_envoy_fanout")
			earlier <- err
		}()
		synctest.Wait()
		running := <-api.infos
		loss.answer <- snapshotAnswer{body: []byte(fanoutValue(t, "loss.log", `{"value":"11111111111111111111111111111111","before":"","through":"0","at":"1798240800000","stream_id":"current"}`))}
		synctest.Wait()
		require.Empty(t, ended)
		require.Empty(t, api.infos)
		running.answer <- snapshotAnswer{body: []byte(fanoutInfo)}
		synctest.Wait()
		require.NoError(t, <-earlier)
		require.Empty(t, ended)
		require.Len(t, api.infos, 1)
		(<-api.infos).answer <- snapshotAnswer{body: []byte(fanoutInfo)}
		synctest.Wait()
		require.NoError(t, <-ended)
	})
}

func TestUnrecoveredReadsNeedNoRecoveryLoss(t *testing.T) {
	for _, method := range []string{"log", "mailboxes", "list"} {
		t.Run(method, func(t *testing.T) {
			stream, subject, request := bus.Stream, native.SessionListPrefix+"ses_a", `{"seq":7}`
			if method == "mailboxes" {
				stream, subject = native.MailboxStream, "mailbox.ses_a"
			}
			if method == "list" {
				request = `{"last_by_subj":"notifications.envoy.list.ses_a"}`
			}
			info := string(snapshotInfo(stream, "current", 9))
			answers := &fanoutAnswers{pending: []fanoutExchange{
				{subject: "$JS.API.STREAM.INFO." + stream, answer: info},
				{subject: "$JS.API.STREAM.MSG.GET." + stream, body: request, answer: string(snapshotValue(subject, 7))},
				{subject: "$JS.API.STREAM.INFO." + stream, answer: info},
			}}
			api := bus.JetStreamAPI{Requests: answers}
			s := &Store{places: NewPlaces(), api: api, infoAPI: api}
			var got bus.StreamInfo
			var err error
			switch method {
			case "log":
				var reading bus.ExactReading
				reading, err = s.ReadLog(t.Context(), 7)
				got = reading.Info
				require.Equal(t, []byte("copy"), reading.Value.Data)
			case "mailboxes":
				var reading bus.ExactReading
				reading, err = s.ReadMailbox(t.Context(), 7)
				got = reading.Info
				require.Equal(t, []byte("copy"), reading.Value.Data)
			case "list":
				var reading MessageReading
				reading, err = s.ReadList(t.Context(), "ses_a")
				got = reading.Info
				require.Equal(t, []byte("copy"), reading.Value.Data)
			}
			require.NoError(t, err)
			require.Equal(t, "current", got.ID)
			require.Empty(t, answers.pending)
		})
	}
}

func recoveryListEntry(t *testing.T) listentry.Entry {
	t.Helper()
	list, err := listentry.DecodeList([]byte(`{"context_id":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc","scope":{},"topics":["notifications.github.>"],"list_id":"list-a","rests_on":null,"taken_off":{},"left_out":0,"sign_in":true}`))
	require.NoError(t, err)
	return listentry.Entry{Write: "11111111111111111111111111111111", Count: 1, List: list}
}

func TestUnrecoveredListWritesNeedNoRecoveryLoss(t *testing.T) {
	info := string(snapshotInfo(bus.Stream, "current", 9))
	const subject = "notifications.envoy.list.ses_a"
	listed := listedInfo(bus.Stream, subject)
	message := string(snapshotValue(subject, 7))
	answers := &fanoutAnswers{pending: []fanoutExchange{
		{subject: "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", answer: info},
		{subject: "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", body: `{"subjects_filter":"notifications.envoy.list.ses_a"}`, answer: listed},
		{subject: "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS", body: `{"last_by_subj":"notifications.envoy.list.ses_a"}`, answer: message},
		{subject: "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS", body: `{"last_by_subj":"notifications.envoy.list.ses_a"}`, answer: message},
		{subject: "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", answer: info},
	}}
	api := bus.JetStreamAPI{Requests: answers}
	s := &Store{places: NewPlaces(), api: api, infoAPI: api}
	got, err := s.WriteList(t.Context(), 0, "ses_a", "current", 0, recoveryListEntry(t), false)
	require.NoError(t, err)
	require.Equal(t, NotStored, got.Attempt)
	require.Equal(t, "current", got.StoreID)
	require.Equal(t, "current", got.Current.Info.ID)
	require.ErrorIs(t, got.WriteError, bus.ErrSubjectExists)
	require.Empty(t, answers.pending)
}

func recoveryInfo(t *testing.T, stream, identity string, metadata map[string]string) string {
	t.Helper()
	all := map[string]string{bus.StreamIDMetadataKey: identity}
	for key, value := range metadata {
		all[key] = value
	}
	return string(infoAnswer(stream, all, map[string]any{"first_seq": 1, "last_seq": 9}))
}

func recoveryLossExchanges(t *testing.T, store, loss string) []fanoutExchange {
	t.Helper()
	const stream = "$JS.API.STREAM.INFO.KV_envoy_fanout"
	exchanges := []fanoutExchange{
		{subject: stream, answer: fanoutInfo},
		{subject: "$JS.API.STREAM.MSG.GET.KV_envoy_fanout", body: `{"last_by_subj":"$KV.envoy_fanout.loss.` + store + `"}`, answer: fanoutValue(t, "loss."+store, loss)},
		{subject: stream, answer: fanoutInfo},
	}
	if loss == "" {
		final := exchanges[2]
		exchanges[1].answer = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
		exchanges = append(exchanges[:2], fanoutExchange{
			subject: stream, body: `{"subjects_filter":"$KV.envoy_fanout.loss.` + store + `"}`, answer: fanoutInfo,
		}, final)
	}
	return exchanges
}

func TestRecoveredReadsWithholdAllFactsUntilLossMatches(t *testing.T) {
	for _, method := range []string{"log", "mailboxes", "list"} {
		for _, row := range []struct {
			name    string
			loss    string
			settled bool
		}{
			{name: "missing"},
			{name: "malformed", loss: `{}`},
			{name: "previous", loss: `{"value":"11111111111111111111111111111111","before":"","through":"0","at":"1798240800000","stream_id":"previous"}`},
			{name: "matching", loss: `{"value":"11111111111111111111111111111111","before":"","through":"0","at":"1798240800000","stream_id":"current"}`, settled: true},
		} {
			t.Run(method+"/"+row.name, func(t *testing.T) {
				stream, subject, request, store := bus.Stream, native.SessionListPrefix+"ses_a", `{"seq":7}`, "log"
				if method == "mailboxes" {
					stream, subject, store = native.MailboxStream, "mailbox.ses_a", "mailboxes"
				}
				if method == "list" {
					request = `{"last_by_subj":"notifications.envoy.list.ses_a"}`
				}
				info := recoveryInfo(t, stream, "current", map[string]string{"envoy_recovery.before": "previous", "envoy_recovery.through": "6"})
				exchanges := []fanoutExchange{
					{subject: "$JS.API.STREAM.INFO." + stream, answer: info},
					{subject: "$JS.API.STREAM.MSG.GET." + stream, body: request, answer: string(snapshotValue(subject, 7))},
					{subject: "$JS.API.STREAM.INFO." + stream, answer: info},
				}
				exchanges = append(exchanges, recoveryLossExchanges(t, store, row.loss)...)
				answers := &fanoutAnswers{pending: exchanges}
				api := bus.JetStreamAPI{Requests: answers}
				s := &Store{places: NewPlaces(), api: api, infoAPI: api}
				var got MessageReading
				var err error
				if method == "list" {
					got, err = s.ReadList(t.Context(), "ses_a")
				} else {
					var exact bus.ExactReading
					if method == "log" {
						exact, err = s.ReadLog(t.Context(), 7)
					} else {
						exact, err = s.ReadMailbox(t.Context(), 7)
					}
					got = MessageReading{Info: exact.Info, Value: exact.Value}
					if !row.settled {
						require.Zero(t, exact)
					}
				}
				if row.settled {
					require.NoError(t, err)
					require.Equal(t, "current", got.Info.ID)
					require.Equal(t, []byte("copy"), got.Value.Data)
				} else {
					require.ErrorIs(t, err, ErrRecoveryNotSettled)
					require.Zero(t, got)
				}
				require.Empty(t, answers.pending)
			})
		}
	}
}

func TestPendingRecoveryHidesAnIdentityChangeAndMissingNumber(t *testing.T) {
	for _, message := range []string{
		`{"message":{"subject":"mailbox.ses_a","seq":7,"data":"eA=="}}`,
		`{"error":{"code":404,"err_code":10037,"description":"no message found"}}`,
		`{"message":{"subject":"mailbox.ses_a","seq":8,"data":"eA=="}}`,
	} {
		before := string(snapshotInfo(native.MailboxStream, "previous", 9))
		after := recoveryInfo(t, native.MailboxStream, "current", map[string]string{"envoy_recovery.before": "previous", "envoy_recovery.through": "6"})
		replies := []string{before, message, after, fanoutInfo, `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`, fanoutInfo, fanoutInfo}
		s := recordStore(t, replies...)
		got, err := s.ReadMailbox(t.Context(), 7)
		require.ErrorIs(t, err, ErrRecoveryNotSettled)
		require.NotErrorIs(t, err, bus.ErrStreamIdentityChanged)
		require.False(t, MissingNumber(err))
		require.Zero(t, got)
	}
}

func TestPendingRecoveryHidesAnUnreadableList(t *testing.T) {
	const missing = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
	listed := listedInfo(bus.Stream, native.SessionListPrefix+"ses_a")
	info := recoveryInfo(t, bus.Stream, "current", map[string]string{"envoy_recovery.before": "previous", "envoy_recovery.through": "6"})
	s := recordStore(t, info, missing, listed, missing, listed, missing, info, fanoutInfo, missing, fanoutInfo, fanoutInfo)
	got, err := s.ReadList(t.Context(), "ses_a")
	require.ErrorIs(t, err, ErrRecoveryNotSettled)
	require.NotErrorIs(t, err, bus.ErrUnreadableSubject)
	require.Zero(t, got)
}

func TestPendingRecoveryHidesAnUnreadableLoss(t *testing.T) {
	const missing = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
	listed := listedInfo("KV_"+native.FanoutBucket, "$KV."+native.FanoutBucket+".loss.mailboxes")
	info := recoveryInfo(t, native.MailboxStream, "current", map[string]string{"envoy_recovery.before": "previous", "envoy_recovery.through": "6"})
	s := recordStore(t, info, string(snapshotValue("mailbox.ses_a", 7)), info, fanoutInfo, missing, listed, missing, listed, missing)
	got, err := s.ReadMailbox(t.Context(), 7)
	require.ErrorIs(t, err, ErrRecoveryNotSettled)
	require.NotErrorIs(t, err, bus.ErrUnreadableSubject)
	require.Zero(t, got)
}

func TestRecoveredListWritesSendNothingBeforeLossMatches(t *testing.T) {
	for _, loss := range []string{"", `{"value":"11111111111111111111111111111111","before":"","through":"0","at":"1798240800000","stream_id":"previous"}`} {
		info := recoveryInfo(t, bus.Stream, "current", map[string]string{"envoy_recovery.before": "previous", "envoy_recovery.through": "6"})
		exchanges := append([]fanoutExchange{{subject: "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", answer: info}}, recoveryLossExchanges(t, "log", loss)...)
		answers := &fanoutAnswers{pending: exchanges}
		api := bus.JetStreamAPI{Requests: answers}
		s := &Store{places: NewPlaces(), api: api, infoAPI: api}
		got, err := s.WriteList(t.Context(), 0, "ses_a", "previous", 0, recoveryListEntry(t), false)
		require.ErrorIs(t, err, ErrRecoveryNotSettled)
		require.NotErrorIs(t, err, bus.ErrStreamIdentityChanged)
		require.Zero(t, got)
		require.Empty(t, answers.pending)
	}
}

func TestRecoveryStartingInsideAListPublishSendsNothing(t *testing.T) {
	info := string(snapshotInfo(bus.Stream, "current", 9))
	recovered := recoveryInfo(t, bus.Stream, "current", map[string]string{"envoy_recovery.before": "previous", "envoy_recovery.through": "6"})
	exchanges := []fanoutExchange{
		{subject: "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", answer: info},
		{subject: "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", answer: recovered},
	}
	exchanges = append(exchanges, recoveryLossExchanges(t, "log", "")...)
	answers := &fanoutAnswers{pending: exchanges}
	api := bus.JetStreamAPI{Requests: answers}
	s := &Store{places: NewPlaces(), api: api, infoAPI: api}
	entry := recoveryListEntry(t)
	entry.Before, entry.WriteBefore = 7, "22222222222222222222222222222222"
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	got, err := s.WriteList(ctx, 100*time.Millisecond, "ses_a", "current", 7, entry, false)
	require.ErrorIs(t, err, ErrRecoveryNotSettled)
	require.Zero(t, got)
	require.Empty(t, answers.pending)
}

func TestAListRereadWithPendingRecoveryLeaksNoWriteFacts(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(fmt.Sprint(conflict), func(t *testing.T) {
			info := string(snapshotInfo(bus.Stream, "current", 9))
			recovered := recoveryInfo(t, bus.Stream, "restored", map[string]string{"envoy_recovery.before": "current", "envoy_recovery.through": "6"})
			exchanges := []fanoutExchange{{subject: "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", answer: info}}
			entry, after := recoveryListEntry(t), uint64(0)
			if conflict {
				exchanges = append(exchanges,
					fanoutExchange{subject: "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", body: `{"subjects_filter":"notifications.envoy.list.ses_a"}`, answer: listedInfo(bus.Stream, native.SessionListPrefix+"ses_a")},
					fanoutExchange{subject: "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS", body: `{"last_by_subj":"notifications.envoy.list.ses_a"}`, answer: string(snapshotValue(native.SessionListPrefix+"ses_a", 7))},
				)
			} else {
				after, entry.Before, entry.WriteBefore = 7, 7, "22222222222222222222222222222222"
				exchanges = append(exchanges, fanoutExchange{subject: "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", answer: string(snapshotInfo(bus.Stream, "restored", 9))})
			}
			exchanges = append(exchanges,
				fanoutExchange{subject: "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS", body: `{"last_by_subj":"notifications.envoy.list.ses_a"}`, answer: string(snapshotValue(native.SessionListPrefix+"ses_a", 7))},
				fanoutExchange{subject: "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", answer: recovered},
			)
			exchanges = append(exchanges, recoveryLossExchanges(t, "log", "")...)
			answers := &fanoutAnswers{pending: exchanges}
			api := bus.JetStreamAPI{Requests: answers}
			s := &Store{places: NewPlaces(), api: api, infoAPI: api}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			got, err := s.WriteList(ctx, 100*time.Millisecond, "ses_a", "current", after, entry, true)
			require.ErrorIs(t, err, ErrRecoveryNotSettled)
			require.NotErrorIs(t, err, bus.ErrStreamIdentityChanged)
			require.Zero(t, got)
			require.Empty(t, answers.pending)
		})
	}
}

func TestMatchingRecoveryLossKeepsRawListWriteIdentity(t *testing.T) {
	info := recoveryInfo(t, bus.Stream, "current", map[string]string{"envoy_recovery.before": "previous", "envoy_recovery.through": "6"})
	const loss = `{"value":"11111111111111111111111111111111","before":"","through":"0","at":"1798240800000","stream_id":"current"}`
	exchanges := append([]fanoutExchange{{subject: "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", answer: info}}, recoveryLossExchanges(t, "log", loss)...)
	exchanges = append(exchanges,
		fanoutExchange{subject: "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", body: `{"subjects_filter":"notifications.envoy.list.ses_a"}`, answer: listedInfo(bus.Stream, native.SessionListPrefix+"ses_a")},
		fanoutExchange{subject: "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS", body: `{"last_by_subj":"notifications.envoy.list.ses_a"}`, answer: string(snapshotValue(native.SessionListPrefix+"ses_a", 7))},
		fanoutExchange{subject: "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS", body: `{"last_by_subj":"notifications.envoy.list.ses_a"}`, answer: string(snapshotValue(native.SessionListPrefix+"ses_a", 7))},
		fanoutExchange{subject: "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", answer: info},
	)
	exchanges = append(exchanges, recoveryLossExchanges(t, "log", loss)[1:]...)
	answers := &fanoutAnswers{pending: exchanges}
	api := bus.JetStreamAPI{Requests: answers}
	s := &Store{places: NewPlaces(), api: api, infoAPI: api}
	got, err := s.WriteList(t.Context(), 0, "ses_a", "current", 0, recoveryListEntry(t), false)
	require.NoError(t, err)
	require.Equal(t, NotStored, got.Attempt)
	require.Equal(t, "current", got.StoreID)
	require.Equal(t, "current", got.Current.Info.ID)
	require.Empty(t, answers.pending)
}

func TestRecoveryMetadataOutlivesTheActiveRun(t *testing.T) {
	for _, row := range []struct {
		name     string
		metadata map[string]string
		pending  bool
	}{
		{name: "before", metadata: map[string]string{"envoy_recovery.before": "previous"}, pending: true},
		{name: "through zero", metadata: map[string]string{"envoy_recovery.through": "0"}, pending: true},
		{name: "retained without run", metadata: map[string]string{"envoy_recovery.before": "previous", "envoy_recovery.through": "6"}, pending: true},
		{name: "active run alone", metadata: map[string]string{"envoy.recovery.run": "run"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := recoveryInfo(t, native.MailboxStream, "current", row.metadata)
			replies := []string{before, string(snapshotValue("mailbox.ses_a", 7)), before}
			if row.pending {
				replies = append(replies, fanoutInfo, `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`, fanoutInfo, fanoutInfo)
			}
			s := recordStore(t, replies...)
			got, err := s.ReadMailbox(t.Context(), 7)
			if row.pending {
				require.ErrorIs(t, err, ErrRecoveryNotSettled)
				require.Zero(t, got)
			} else {
				require.NoError(t, err)
				require.Equal(t, "current", got.Info.ID)
			}
		})
	}
}

func TestRecoveryConfirmationDoesNotRecurseIntoFanout(t *testing.T) {
	info := recoveryInfo(t, native.MailboxStream, "current", map[string]string{"envoy_recovery.before": "previous", "envoy_recovery.through": "6"})
	fanout := recoveryInfo(t, "KV_"+native.FanoutBucket, "fanout-a", map[string]string{"envoy_recovery.before": "previous-fanout", "envoy_recovery.through": "9"})
	exchanges := []fanoutExchange{
		{subject: "$JS.API.STREAM.INFO.ENVOY_MAILBOXES", answer: info},
		{subject: "$JS.API.STREAM.MSG.GET.ENVOY_MAILBOXES", body: `{"seq":7}`, answer: string(snapshotValue("mailbox.ses_a", 7))},
		{subject: "$JS.API.STREAM.INFO.ENVOY_MAILBOXES", answer: info},
		{subject: "$JS.API.STREAM.INFO.KV_envoy_fanout", answer: fanout},
		{subject: "$JS.API.STREAM.MSG.GET.KV_envoy_fanout", body: `{"last_by_subj":"$KV.envoy_fanout.loss.mailboxes"}`, answer: fanoutValue(t, "loss.mailboxes", `{"value":"11111111111111111111111111111111","before":"","through":"0","at":"1798240800000","stream_id":"current"}`)},
		{subject: "$JS.API.STREAM.INFO.KV_envoy_fanout", answer: fanout},
	}
	answers := &fanoutAnswers{pending: exchanges}
	api := bus.JetStreamAPI{Requests: answers}
	s := &Store{places: NewPlaces(), api: api, infoAPI: api}
	got, err := s.ReadMailbox(t.Context(), 7)
	require.NoError(t, err)
	require.Equal(t, "current", got.Info.ID)
	require.Equal(t, []byte("copy"), got.Value.Data)
	require.Empty(t, answers.pending)
}

func TestAFirstListWriteHidesAnUnreadableSubjectDuringRecovery(t *testing.T) {
	const missing = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
	listed := listedInfo(bus.Stream, native.SessionListPrefix+"ses_a")
	info := string(snapshotInfo(bus.Stream, "current", 9))
	recovered := recoveryInfo(t, bus.Stream, "restored", map[string]string{"envoy_recovery.before": "current", "envoy_recovery.through": "6"})
	s := recordStore(t, info, listed, missing, listed, missing, recovered, fanoutInfo, missing, fanoutInfo, fanoutInfo)
	got, err := s.WriteList(t.Context(), 0, "ses_a", "current", 0, recoveryListEntry(t), false)
	require.ErrorIs(t, err, ErrRecoveryNotSettled)
	require.NotErrorIs(t, err, bus.ErrUnreadableSubject)
	require.Zero(t, got)
}

func TestARecoveryCountsOnlyWithTheStoreBeforeItAndItsTime(t *testing.T) {
	t.Parallel()
	const at = "2027-01-01T08:00:00.25Z"
	for _, row := range []struct {
		name     string
		metadata map[string]string
		want     Recovery
	}{
		{"both", map[string]string{"envoy_recovery.before": "records-a", "envoy_recovery.at": at}, Recovery{Before: "records-a", At: time.Date(2027, 1, 1, 8, 0, 0, 250_000_000, time.UTC)}},
		{"no time", map[string]string{"envoy_recovery.before": "records-a", "envoy_recovery.through": "7"}, Recovery{}},
		{"no time that can be read", map[string]string{"envoy_recovery.before": "records-a", "envoy_recovery.at": "yesterday"}, Recovery{}},
		{"no store before it", map[string]string{"envoy_recovery.at": at}, Recovery{}},
		{"none", nil, Recovery{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var info bus.StreamInfo
			info.Config.Metadata = row.metadata
			require.Equal(t, row.want, RecoveryOf(info))
		})
	}
}
