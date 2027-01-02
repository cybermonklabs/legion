package logmove

import (
	"context"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"
)

type script struct {
	Asker
	answers []func() ([]byte, error)
}

func (s *script) Ask(context.Context, string, []byte) ([]byte, error) {
	answer := s.answers[0]
	s.answers = s.answers[1:]
	return answer()
}

func says(answer string) func() ([]byte, error) {
	return func() ([]byte, error) { return []byte(answer), nil }
}

// While a store has no leader, any server that has a copy answers for it, with what its own copy holds.
func TestAStoreIsReadFromItsLeader(t *testing.T) {
	t.Parallel()
	at := &script{answers: []func() ([]byte, error){
		says(`{"state": {"last_seq": 7}, "cluster": {"name": "c"}}`),
		says(`{"state": {"last_seq": 9}, "cluster": {"name": "c", "leader": "a"}}`),
	}}
	store, err := readStream(t.Context(), at, "LOG")
	require.NoError(t, err)
	require.Equal(t, uint64(9), store.State.LastSeq)
}

func TestARequestIsSentAgainOnceTheConnectionIsBack(t *testing.T) {
	t.Parallel()
	for _, lost := range []error{nats.ErrReconnectBufExceeded, nats.ErrDisconnected, nats.ErrNoResponders, context.DeadlineExceeded} {
		t.Run(lost.Error(), func(t *testing.T) {
			t.Parallel()
			at := &script{answers: []func() ([]byte, error){func() ([]byte, error) { return nil, lost }, says(`{}`)}}
			require.NoError(t, call(t.Context(), at, "STREAM.INFO.LOG", settings{}, nil))
		})
	}
}
