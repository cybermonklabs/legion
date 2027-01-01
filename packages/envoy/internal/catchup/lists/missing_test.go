package lists

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
)

func TestANumberIsLostTenMinutesAfterTheFirstEmptyLook(t *testing.T) {
	at := mailrules.LogPosition{LogID: "log-a", LogSeq: 7}
	start := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	t.Run("after_ten_minutes_and_at_once_from_then_on", func(t *testing.T) {
		c := clocktest.New(start)
		m := newMissing(c)
		require.False(t, m.looked(at, bus.ErrNoMessage))
		c.Advance(10*time.Minute - time.Second)
		require.False(t, m.looked(at, bus.ErrNoMessage))
		c.Advance(time.Second)
		require.True(t, m.looked(at, bus.ErrNoMessage))
		require.True(t, m.looked(at, bus.ErrNoMessage))
	})
	t.Run("a_found_entry_ends_the_count", func(t *testing.T) {
		c := clocktest.New(start)
		m := newMissing(c)
		require.False(t, m.looked(at, bus.ErrNoMessage))
		c.Advance(9 * time.Minute)
		require.False(t, m.looked(at, nil))
		c.Advance(time.Minute)
		require.False(t, m.looked(at, bus.ErrNoMessage))
		c.Advance(10*time.Minute - time.Second)
		require.False(t, m.looked(at, bus.ErrNoMessage))
		c.Advance(time.Second)
		require.True(t, m.looked(at, bus.ErrNoMessage))
	})
	for name, err := range map[string]error{"no_answer": errors.New("no answer"), "another_number": bus.ErrWrongSequence} {
		t.Run(name+"_starts_no_count_and_ends_none", func(t *testing.T) {
			c := clocktest.New(start)
			m := newMissing(c)
			require.False(t, m.looked(at, err))
			c.Advance(10 * time.Minute)
			require.False(t, m.looked(at, bus.ErrNoMessage))
			c.Advance(9 * time.Minute)
			require.False(t, m.looked(at, err))
			c.Advance(time.Minute)
			require.False(t, m.looked(at, err))
			require.True(t, m.looked(at, bus.ErrNoMessage))
		})
	}
	t.Run("another_identity_counts_by_itself", func(t *testing.T) {
		c := clocktest.New(start)
		m := newMissing(c)
		require.False(t, m.looked(at, bus.ErrNoMessage))
		c.Advance(10 * time.Minute)
		require.False(t, m.looked(mailrules.LogPosition{LogID: "log-b", LogSeq: at.LogSeq}, bus.ErrNoMessage))
		require.True(t, m.looked(at, bus.ErrNoMessage))
	})
}

func TestOnlyTheOldestEmptyNumberIsForgotten(t *testing.T) {
	c := clocktest.New(time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC))
	m := newMissing(c)
	number := func(n int) mailrules.LogPosition { return mailrules.LogPosition{LogID: "log-a", LogSeq: uint64(n)} }
	for n := range missingMax + 1 {
		require.False(t, m.looked(number(n+1), bus.ErrNoMessage))
		c.Advance(time.Millisecond)
	}
	require.Len(t, m.since, missingMax)
	require.Len(t, m.order, missingMax)
	c.Advance(10 * time.Minute)
	require.True(t, m.looked(number(2), bus.ErrNoMessage))
	require.False(t, m.looked(number(1), bus.ErrNoMessage))
	require.True(t, m.looked(number(3), bus.ErrNoMessage))
	require.False(t, m.looked(number(2), bus.ErrNoMessage))
}
