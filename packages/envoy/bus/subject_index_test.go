package bus_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
)

func TestASubjectIndexProvesOnlyWhatTheLeaderLeavesOut(t *testing.T) {
	t.Parallel()
	const (
		follower = `{"config":{"name":"S","metadata":{"envoy_stream_id":"store-a"}},"state":{"last_seq":2},"cluster":{"leader":"n1","replicas":[{"name":"n1"}]}}`
		leader   = `{"config":{"name":"S","metadata":{"envoy_stream_id":"store-a"}},"state":{"last_seq":9,"subjects":{"s.list.a":1}},"cluster":{"leader":"n1"}}`
	)
	var told []uint64
	api := bus.JetStreamAPI{
		Requests: &streamAnswers{t: t, replies: []string{follower, leader}},
		Indexed:  func(info bus.StreamInfo) { told = append(told, info.State.LastSeq) },
	}
	index, err := bus.ReadSubjectIndex(t.Context(), api, "S", "s.*.a")
	require.NoError(t, err)
	require.Equal(t, []uint64{9}, told)
	require.True(t, index.Lacks("s.session.a"))
	require.False(t, index.Lacks("s.list.a"), "the leader names it")
	require.False(t, index.Lacks("s.list.b"), "it was not asked for")
	require.False(t, bus.SubjectIndex{}.Lacks("s.session.a"))
}
