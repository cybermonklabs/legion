package cistore

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/cievidence"
)

func TestFoldHeadRecordsKeepsOverflowAndExpiryFacts(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 27, 1, 2, 3, 0, time.UTC)
	records := []cievidence.StoredRecord{
		{Key: Key("Acme", "Repo", "7", "sha"), Value: []byte(`{"owner":"Acme","repo":"Repo","number":"7","sha":"sha","overflowed":true}`), Created: at},
		{Key: Key("acme", "repo", "7", "sha"), Value: []byte(`{"owner":"acme","repo":"repo","number":"7","sha":"sha"}`), Created: at.Add(time.Minute)},
	}
	_, held, err := FoldHeadRecords("acme", "repo", "7", "sha", time.Hour, records)
	require.False(t, held)
	require.True(t, errors.Is(err, ErrRecordOverflowed))
	var overflow *OverflowError
	require.ErrorAs(t, err, &overflow)
	require.Equal(t, at.Add(time.Hour), overflow.ExpiresAt)
	require.Equal(t, at.Add(time.Hour+time.Minute), overflow.LastExpiresAt)
	require.True(t, overflow.MultiKey)
	records[0].Value = []byte(`{"owner":"Acme","repo":"Repo","number":"7","sha":"sha"}`)
	state, held, err := FoldHeadRecords("acme", "repo", "7", "sha", time.Hour, records)
	require.NoError(t, err)
	require.True(t, held)
	require.Len(t, state.HeadRecords, 2)
	require.True(t, state.MultiKey)
	records[0].Key = "wrong"
	_, held, err = FoldHeadRecords("acme", "repo", "7", "sha", time.Hour, records)
	require.False(t, held)
	require.ErrorContains(t, err, "names another head")
	require.NotErrorIs(t, err, ErrRecordOverflowed)
}
