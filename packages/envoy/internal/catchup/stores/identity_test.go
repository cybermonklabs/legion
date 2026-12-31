package stores

import (
	"context"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestAnIdentityJoinsTheStoreWithFanoutsValue(t *testing.T) {
	const first = `{"value":"11111111111111111111111111111111","before":"","through":"0","at":"1798240800000","stream_id":"current"}`
	const drawnAgain = `{"value":"33333333333333333333333333333333","before":"11111111111111111111111111111111","through":"6","at":"1798500000000","stream_id":"current"}`
	const ofTheStoreBefore = `{"value":"11111111111111111111111111111111","before":"","through":"0","at":"1798240800000","stream_id":"previous"}`
	recovered := map[string]string{"envoy_recovery.before": "previous", "envoy_recovery.through": "6"}
	for _, store := range []struct {
		name, stream string
		read         func(*Store) (Identity, error)
	}{
		{"log", bus.Stream, func(s *Store) (Identity, error) { return s.ReadLogIdentity(t.Context()) }},
		{"mailboxes", native.MailboxStream, func(s *Store) (Identity, error) { return s.ReadMailboxIdentity(t.Context()) }},
	} {
		for _, row := range []struct {
			name, loss string
			metadata   map[string]string
			want       string
		}{
			{"first_value", first, nil, "current.11111111111111111111111111111111"},
			{"value_after_a_lost_end", drawnAgain, nil, "current.33333333333333333333333333333333"},
			{"value_after_a_recovery", drawnAgain, recovered, "current.33333333333333333333333333333333"},
			{"no_value", "", nil, ""},
			{"no_value_after_a_recovery", "", recovered, ""},
			{"value_of_another_store", ofTheStoreBefore, nil, ""},
			{"value_from_before_the_recovery", ofTheStoreBefore, recovered, ""},
		} {
			t.Run(store.name+"/"+row.name, func(t *testing.T) {
				exchanges := append(recoveryLossExchanges(t, store.name, row.loss),
					fanoutExchange{subject: "$JS.API.STREAM.INFO." + store.stream, answer: recoveryInfo(t, "current", row.metadata)})
				answers := &fanoutAnswers{pending: exchanges}
				api := bus.JetStreamAPI{Requests: answers}
				got, err := store.read(&Store{places: NewPlaces(), api: api, infoAPI: api})
				require.Empty(t, answers.pending)
				if row.want == "" {
					require.ErrorIs(t, err, ErrRecoveryNotSettled)
					require.Zero(t, got)
					return
				}
				require.NoError(t, err)
				require.Equal(t, row.want, got.Name)
				require.Equal(t, uint64(9), got.Info.State.LastSeq)
				require.Equal(t, "current", got.Loss.StreamID)
			})
		}
	}
}

func TestAnUnreadableValueGivesNoIdentity(t *testing.T) {
	answers := &fanoutAnswers{pending: append(recoveryLossExchanges(t, "log", `{}`),
		fanoutExchange{subject: "$JS.API.STREAM.INFO." + bus.Stream, answer: recoveryInfo(t, "current", nil)})}
	api := bus.JetStreamAPI{Requests: answers}
	got, err := (&Store{places: NewPlaces(), api: api, infoAPI: api}).ReadLogIdentity(t.Context())
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrRecoveryNotSettled)
	require.Zero(t, got)
}

type answersBySubject func(subject string) string

func (a answersBySubject) RequestWithContext(_ context.Context, subject string, _ []byte) (*nats.Msg, error) {
	return &nats.Msg{Data: []byte(a(subject))}, nil
}

func TestANewValueNeverStandsBesideTheEndThatItsLossTook(t *testing.T) {
	const before = `{"value":"11111111111111111111111111111111","before":"","through":"0","at":"1798240800000","stream_id":"log-a"}`
	const after = `{"value":"33333333333333333333333333333333","before":"11111111111111111111111111111111","through":"6","at":"1798500000000","stream_id":"log-a"}`
	reads := 0
	api := bus.JetStreamAPI{Requests: answersBySubject(func(subject string) string {
		if subject == "$JS.API.STREAM.INFO.KV_envoy_fanout" {
			return fanoutInfo
		}
		lost := reads > 0
		reads++
		switch {
		case strings.Contains(subject, ".STREAM.MSG.GET.") && lost:
			return fanoutValue(t, "loss.log", after)
		case strings.Contains(subject, ".STREAM.MSG.GET."):
			return fanoutValue(t, "loss.log", before)
		case lost:
			return string(snapshotInfo("log-a", 6))
		}
		return string(snapshotInfo("log-a", 100))
	})}
	got, err := (&Store{places: NewPlaces(), api: api, infoAPI: api}).ReadLogIdentity(t.Context())
	require.NoError(t, err)
	require.Equal(t, "log-a."+strings.Repeat("1", 32), got.Name)
	require.Equal(t, uint64(6), got.Info.State.LastSeq)
}

func TestThePreviousIdentityUsesTheLowerThrough(t *testing.T) {
	value := strings.Repeat("1", 32)
	recovery := func(through string) map[string]string {
		return map[string]string{"envoy_recovery.before": "log-a", "envoy_recovery.through": through}
	}
	for _, row := range []struct {
		name     string
		metadata map[string]string
		loss     native.FanoutLoss
		want     string
		through  uint64
	}{
		{"fanouts_value_alone", nil, native.FanoutLoss{Before: value, Through: 40}, "log-b." + value, 40},
		{"both_parts", recovery("40"), native.FanoutLoss{Before: value, Through: 30}, "log-a." + value, 30},
		{"both_parts_with_one_end", recovery("40"), native.FanoutLoss{Before: value, Through: 40}, "log-a." + value, 40},
		{"both_parts_with_nothing_right", recovery("40"), native.FanoutLoss{Before: value}, "log-a." + value, 0},
		{"a_loss_after_the_recovery", recovery("40"), native.FanoutLoss{Before: value, Through: 90}, "log-b." + value, 90},
		{"the_first_value", nil, native.FanoutLoss{}, "", 0},
		{"the_first_value_after_a_recovery", recovery("40"), native.FanoutLoss{}, "", 0},
		{"a_recovery_without_its_end", map[string]string{"envoy_recovery.before": "log-a"}, native.FanoutLoss{Before: value, Through: 30}, "", 0},
		{"a_recovery_without_the_store_before", map[string]string{"envoy_recovery.through": "40"}, native.FanoutLoss{Before: value, Through: 30}, "", 0},
		{"a_recovery_with_an_end_that_is_no_number", recovery("all"), native.FanoutLoss{Before: value, Through: 30}, "", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			identity := Identity{Info: bus.StreamInfo{ID: "log-b"}, Loss: row.loss}
			identity.Info.Config.Metadata = row.metadata
			name, through, known := identity.Previous()
			require.Equal(t, row.want, name)
			require.Equal(t, row.through, through)
			require.Equal(t, row.want != "", known)
		})
	}
}
