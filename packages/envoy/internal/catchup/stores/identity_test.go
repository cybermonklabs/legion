package stores

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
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
					fanoutExchange{subject: "$JS.API.STREAM.INFO." + store.stream, answer: recoveryInfo(t, store.stream, "current", row.metadata)})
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
		fanoutExchange{subject: "$JS.API.STREAM.INFO." + bus.Stream, answer: recoveryInfo(t, bus.Stream, "current", nil)})}
	api := bus.JetStreamAPI{Requests: answers}
	got, err := (&Store{places: NewPlaces(), api: api, infoAPI: api}).ReadLogIdentity(t.Context())
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrRecoveryNotSettled)
	require.Zero(t, got)
}

type answersBySubject func(subject string) string

func (a answersBySubject) RequestWithContext(_ context.Context, subject string, _ []byte) (*nats.Msg, error) {
	return &nats.Msg{Data: bustest.NamedInfo(subject, []byte(a(subject)))}, nil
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
			return string(snapshotInfo(bus.Stream, "log-a", 6))
		}
		return string(snapshotInfo(bus.Stream, "log-a", 100))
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

func TestOnlyTheNameJustBeforeProvesThatAStoreLostNothing(t *testing.T) {
	t.Parallel()
	recovered := map[string]string{"envoy_recovery.before": "log-0", "envoy_recovery.through": "40"}
	for _, row := range []struct {
		name     string
		metadata map[string]string
		loss     native.FanoutLoss
		since    string
		want     bool
	}{
		{"fan-out drew a new value and the log stands", nil, native.FanoutLoss{Value: "v3", Before: "v2", Through: 90}, "log-a.v2", true},
		{"the log was recovered long before that", recovered, native.FanoutLoss{Value: "v3", Before: "v2", Through: 90}, "log-a.v2", true},
		{"two changes", nil, native.FanoutLoss{Value: "v3", Before: "v2", Through: 90}, "log-a.v1", false},
		{"no number is right in both", nil, native.FanoutLoss{Value: "v3", Before: "v2"}, "log-a.v2", false},
		{"the log itself was recovered", recovered, native.FanoutLoss{Value: "v3", Before: "v2", Through: 40}, "log-0.v2", false},
		{"the first value", nil, native.FanoutLoss{Value: "v1", Through: 90}, "log-a.", false},
		{"the present name", nil, native.FanoutLoss{Value: "v3", Before: "v2", Through: 90}, "log-a.v3", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			identity := Identity{Name: "log-a." + row.loss.Value, Info: bus.StreamInfo{ID: "log-a"}, Loss: row.loss}
			identity.Info.Config.Metadata = row.metadata
			require.Equal(t, row.want, identity.LostNothingSince(row.since))
		})
	}
}

func TestAStoreHasAnotherNameBeforeALoss(t *testing.T) {
	t.Parallel()
	at := time.Unix(1_798_240_800, 0)
	first := native.FanoutLoss{Value: "v1"}
	lost := func(lastEntry time.Duration) native.FanoutLoss {
		return native.FanoutLoss{Value: "v2", Before: "v1", Through: 30, At: uint64(at.Add(lastEntry).UnixMilli())}
	}
	recovered := map[string]string{"envoy_recovery.before": "log-a", "envoy_recovery.through": "40"}
	for _, row := range []struct {
		name     string
		metadata map[string]string
		loss     native.FanoutLoss
		drawn    time.Time
		id       string
		want     string
	}{
		{"no_loss_with_a_later_draw", nil, first, at.Add(time.Hour), "log-b", "log-b."},
		{"last_entry_after_it", nil, lost(5 * time.Minute), at.Add(10 * time.Minute), "log-b", "log-b.v1"},
		{"drawn_a_minute_before_it", nil, lost(-10 * time.Minute), at.Add(-time.Minute), "log-b", "log-b.v2"},
		{"last_entry_before_it_and_drawn_after_it", nil, lost(-5 * time.Minute), at.Add(5 * time.Minute), "log-b", "log-b.v1"},
		{"drawn_less_than_a_minute_before_it", nil, lost(-10 * time.Minute), at.Add(-59 * time.Second), "log-b", "log-b.v1"},
		{"drawn_at_an_unknown_time", nil, lost(-10 * time.Minute), time.Time{}, "log-b", "log-b.v1"},
		{"recovered_after_it", recovered, lost(-5 * time.Minute), at.Add(5 * time.Minute), "log-a", "log-a.v1"},
		{"recovered_after_it_by_a_clock_that_is_behind", recovered, lost(-10 * time.Minute), at.Add(-5 * time.Minute), "log-a", "log-a.v1"},
		{"recovered_before_it_and_drawn_after_it", recovered, lost(-5 * time.Minute), at.Add(5 * time.Minute), "log-b", "log-b.v1"},
		{"half_a_recovery_and_drawn_after_it", map[string]string{"envoy_recovery.before": "log-a"}, lost(-5 * time.Minute), at.Add(5 * time.Minute), "log-b", "log-b.v1"},
		{"an_id_from_before_the_previous_one", recovered, lost(-5 * time.Minute), at.Add(5 * time.Minute), "log-z", "log-z.v2"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			identity := Identity{Info: bus.StreamInfo{ID: "log-b"}, Loss: row.loss, Drawn: row.drawn}
			identity.Info.Config.Metadata = row.metadata
			require.Equal(t, row.want, identity.NameAt(row.id, at))
		})
	}
}
