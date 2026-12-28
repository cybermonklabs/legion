package serverlevel_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/infra/serverlevel"
	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/internal/testnats"
)

// quick is the real clock with the comparison's pauses left out: each one moves it on instead, once
// the client has written, so that no two readings see the same LIVE.
type quick struct {
	clock.Clock
	ahead time.Duration
	wrote <-chan struct{}
}

func (q *quick) Now() time.Time { return q.Clock.Now().Add(q.ahead) }

func (q *quick) Sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-q.wrote:
	case <-ctx.Done():
	}
	q.ahead += d
	return ctx.Err()
}

// members is the part of a hold's Host that reaches a cluster's monitoring ports.
type members struct {
	writerhold.Host
	cluster *testnats.Cluster
}

func (m members) Reach(_ context.Context, server string, _ int) (string, func(), error) {
	return strings.TrimPrefix(m.cluster.Servers[m.cluster.Member(server)].MonitorURL(), "http://"), func() {}, nil
}

// One client writes to LIVE all the time. All three servers pass. Then one of them starts again
// without the first file of OLD's messages: its leader calls its copy current and its /healthz
// answers 200, and the comparison names it in OLD and nowhere else.
func TestThreeRealServersPassWhileAClientWritesAndOneThatLostOldMessagesIsNamed(t *testing.T) {
	cluster := testnats.StartCluster(t, 3)
	js := cluster.JetStream(t)
	for _, name := range []string{"OLD", "LIVE"} {
		// The low byte limit makes nats-server start a new file each 32,000 bytes.
		_, err := js.AddStream(&natsgo.StreamConfig{Name: name, Subjects: []string{name}, Replicas: 3, MaxBytes: 120_000})
		require.NoError(t, err)
	}
	const stored = 800
	for range stored {
		_, err := js.Publish("OLD", make([]byte, 50))
		require.NoError(t, err)
	}
	cluster.AwaitStreamStored(t, "$G", "OLD", 3, stored)

	info, err := js.StreamInfo("OLD")
	require.NoError(t, err)
	leads := cluster.Member(info.Cluster.Leader)
	lost := (leads + 1) % 3
	writing, stop := context.WithCancel(t.Context())
	wrote, writer := make(chan struct{}), make(chan struct{})
	live := cluster.MemberJetStream(t, leads)
	go func() {
		defer close(writer)
		for writing.Err() == nil {
			if _, err := live.Publish("LIVE", make([]byte, 50)); err != nil {
				continue
			}
			select {
			case wrote <- struct{}{}:
			default:
			}
		}
	}()
	t.Cleanup(func() {
		stop()
		<-writer
	})

	compare := func(limit time.Duration) serverlevel.Result {
		t.Helper()
		result, err := serverlevel.Comparison{
			Servers: []string{cluster.Name(0), cluster.Name(1), cluster.Name(2)},
			Open:    serverlevel.Through(writerhold.Hub{Host: members{cluster: cluster}}.Monitor),
			Clock:   &quick{Clock: clock.Real(), wrote: wrote},
			Limit:   limit,
		}.Run(t.Context())
		require.NoError(t, err)
		return result
	}
	before := compare(serverlevel.BeforeHold)
	require.True(t, before.Level, "%+v", before)
	require.Equal(t, []string{"LIVE", "OLD"}, names(before.Passes))

	server := cluster.Servers[lost]
	server.Stop(t)
	messages := filepath.Join(server.StoreDir(), "jetstream", "$G", "streams", "OLD", "msgs")
	require.NoError(t, os.Remove(filepath.Join(messages, "1.blk")))
	require.NoError(t, os.Remove(filepath.Join(messages, "index.db")))
	server.Start(t)
	cluster.AwaitReady(t)
	require.Equal(t, uint64(stored), cluster.AwaitAgreedStreamLeader(t, "OLD"), "every copy is current, at one last number")

	after := compare(serverlevel.UnderHold)
	require.False(t, after.Level)
	require.Empty(t, after.Unread)
	require.Equal(t, []string{"LIVE"}, names(after.Passes))
	require.Len(t, after.Left, 1)
	for _, behind := range after.Left[0].Behind {
		require.Equal(t, cluster.Name(lost), behind.Server)
		require.True(t, behind.Fewer && behind.Later, "%+v", behind)
		require.Equal(t, serverlevel.Copy{First: 1, Last: stored, Messages: stored}, behind.ThanReading)
		require.Equal(t, behind.Reading.Last-behind.Reading.First+1, behind.Reading.Messages)
	}
	require.Len(t, after.Left[0].Behind, 2)
}
