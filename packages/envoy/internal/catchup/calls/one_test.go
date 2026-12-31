package calls

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/lists"
)

func TestATextHasEndedOnlyAfterTwoAnswers(t *testing.T) {
	t.Parallel()
	unread := errors.New("no answer")
	for _, row := range []struct {
		name    string
		answers []error
		stands  bool
		again   bool
	}{
		{name: "the leader has it at once", answers: []error{nil}, stands: true},
		{name: "the leader has it a second later", answers: []error{bus.ErrNoMessage, nil}, stands: true},
		{name: "the leader lacks it twice", answers: []error{bus.ErrNoMessage, bus.ErrNoMessage}},
		{name: "no answer", answers: []error{unread}, again: true},
		{name: "no answer after a miss", answers: []error{bus.ErrNoMessage, unread}, again: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var asked []time.Time
			moving := clocktest.New(readStored)
			moving.MoveAtEachArm(t)
			o := &oneCall{Calls: New(Settings{Clock: moving})}
			value, stands, err := o.twice(t.Context(), "the text is unread", func() (bus.StreamValue, error) {
				asked = append(asked, moving.Now())
				return bus.StreamValue{Seq: 7}, row.answers[len(asked)-1]
			})
			require.Len(t, asked, len(row.answers))
			if len(asked) == 2 {
				require.Equal(t, time.Second, asked[1].Sub(asked[0]))
			}
			require.Equal(t, row.stands, stands)
			if row.again {
				var again *lists.TryAgain
				require.ErrorAs(t, err, &again)
				require.Equal(t, "the text is unread", again.Why)
				return
			}
			require.NoError(t, err)
			require.Equal(t, row.stands, value.Seq == 7)
		})
	}
}
