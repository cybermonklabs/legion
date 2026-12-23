//go:build unix

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
)

func TestWakeRetireOnJetStream(t *testing.T) {
	t.Parallel()
	const (
		streamName = "ENVOY_NOTIFICATIONS"
		streamID   = "restored-notifications"
		project    = "CAPTURE"
		target     = "legion-go-CAPTURE-wake-project"
		shared     = "legion-go-CAPTURE-wake"
		foreign    = "legion-go-OTHER-wake-project"
		suffixed   = "legion-go-CAPTURE-wake-project~0123456789abcdefghijkl"
		filter     = "private.CAPTURE.notifications.legion.capture.wake"
		oldStart   = 9
		newStart   = 3
	)
	ctx := testnats.Context(t)
	seed, public := testnats.User(t)
	url := testnats.StartNkeyAuthorized(t, public)
	conn := testnats.Connect(t, url, testnats.SeedOption(t, seed))
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	require.NoError(t, err)
	stream, err := js.CreateStream(ctx, jetstream.StreamConfig{
		Name: streamName, Storage: jetstream.MemoryStorage, Subjects: []string{"private.*.notifications.legion.*.wake", "notifications.>"},
		Metadata: map[string]string{"envoy_stream_id": streamID},
	})
	require.NoError(t, err)
	// The captured tail was 2, below the old boundary of 8. The stream can advance after capture.
	for range 3 {
		_, err := js.Publish(ctx, filter, []byte("retained wake"))
		require.NoError(t, err)
	}
	create := func(name, subject string, start uint64) *jetstream.ConsumerInfo {
		c, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{
			Durable: name, FilterSubject: subject, AckPolicy: jetstream.AckExplicitPolicy,
			DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: start,
		})
		require.NoError(t, err)
		return c.CachedInfo()
	}
	deletes, err := conn.SubscribeSync("$JS.API.CONSUMER.DELETE.>")
	require.NoError(t, err)
	require.NoError(t, conn.FlushWithContext(ctx))
	assertDeleteCount := func(t *testing.T, want int) {
		t.Helper()
		require.NoError(t, conn.FlushWithContext(ctx))
		got, _, err := deletes.Pending()
		require.NoError(t, err)
		require.Equal(t, want, got, "consumer DELETE requests")
	}
	assertOnlyLiteralDelete := func(t *testing.T) {
		t.Helper()
		assertDeleteCount(t, 1)
		request, err := deletes.NextMsgWithContext(ctx)
		require.NoError(t, err)
		require.Equal(t, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-go-CAPTURE-wake-project", request.Subject)
	}
	// Prove that the watcher sees a delete of the exact name in this account before
	// taking an empty count as evidence that a refusal sent no delete.
	create(target, filter, oldStart)
	require.NoError(t, stream.DeleteConsumer(ctx, target))
	assertOnlyLiteralDelete(t)

	old := create(target, filter, oldStart)
	sharedInfo := create(shared, "notifications.legion.wake", 1)
	foreignInfo := create(foreign, "private.OTHER.notifications.legion.other.wake", 1)
	suffixedInfo := create(suffixed, filter, oldStart)
	assertIdentity := func(t *testing.T, before *jetstream.ConsumerInfo) {
		t.Helper()
		c, err := stream.Consumer(ctx, before.Name)
		require.NoError(t, err)
		require.Equal(t, before.Created, c.CachedInfo().Created)
		require.Equal(t, before.Config, c.CachedInfo().Config)
	}
	assertOthers := func(t *testing.T) {
		t.Helper()
		for _, info := range []*jetstream.ConsumerInfo{sharedInfo, foreignInfo, suffixedInfo} {
			assertIdentity(t, info)
		}
	}
	capture := func(project, stream, id string, tail uint64, private bool) string {
		return fmt.Sprintf(`{"project":%q,"stream":%q,"envoy_stream_id":%q,"last_sequence":%d,"private":%t,
"record_generation":2,"supersedes":{"generation":1,"boundary_seq":8,"observed_last_seq":%d,"read_at":%q,"reason":"stream-rollback"}}`,
			project, stream, id, tail, private, tail, time.Now().UTC().Format(time.RFC3339Nano))
	}
	validRecord := capture(project, streamName, streamID, 2, true)
	const initial = `{"project":"CAPTURE","stream":"ENVOY_NOTIFICATIONS","envoy_stream_id":"restored-notifications","last_sequence":2,"private":true}`
	write := func(t *testing.T, name string, data []byte) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), name)
		require.NoError(t, os.WriteFile(path, data, 0o600))
		return path
	}
	seedFile := write(t, "operator.seed", []byte(seed+"\n"))
	binary := buildCLI(t, "local")
	invoke := func(t *testing.T, key, record string, before *jetstream.ConsumerInfo, receipt string, extra ...string) (string, error) {
		t.Helper()
		archive, err := json.Marshal(before)
		require.NoError(t, err)
		args := []string{"wake-retire", "--servers", url, "--seed-file", seedFile, "--project", key,
			"--record", write(t, "superseding.json", []byte(record)),
			"--before", write(t, "consumer-info.json", archive), "--receipt", receipt}
		cmd := exec.CommandContext(ctx, binary, append(args, extra...)...)
		cmd.Env = []string{"PATH=/usr/bin:/bin"}
		output, err := cmd.CombinedOutput()
		require.NotContains(t, string(output), seed)
		return string(output), err
	}
	assertRefused := func(t *testing.T, key, record string, before *jetstream.ConsumerInfo, receipt, why string, extra ...string) {
		t.Helper()
		output, err := invoke(t, key, record, before, receipt, extra...)
		var exited *exec.ExitError
		require.ErrorAs(t, err, &exited, "%s", output)
		require.Contains(t, output, why)
		assertDeleteCount(t, 0)
	}

	// A refusal must leave the actual old consumer and every other durable unchanged.
	stale, changed, wrongStream, wrongFilter, wrongDurable := *old, *old, *old, *old, *old
	stale.Created = time.Time{}.Add(time.Second)
	changed.Config.AckWait += time.Second
	wrongStream.Stream = "OTHER_STREAM"
	wrongFilter.Config.FilterSubject = "notifications.legion.capture.wake"
	wrongDurable.Config.Durable = foreign
	for _, row := range []struct {
		name, key, record string
		archive           *jetstream.ConsumerInfo
		why               string
	}{
		{"shared archive", project, validRecord, sharedInfo, "--before"},
		{"foreign archive", project, validRecord, foreignInfo, "--before"},
		{"suffixed archive", project, validRecord, suffixedInfo, "--before"},
		{"wrong archive stream", project, validRecord, &wrongStream, "--before"},
		{"wrong filter", project, validRecord, &wrongFilter, "--before"},
		{"wrong config durable", project, validRecord, &wrongDurable, "--before"},
		{"stale creation time", project, validRecord, &stale, "live consumer does not match"},
		{"changed configuration", project, validRecord, &changed, "live consumer does not match"},
		{"not a superseding record", project, initial, old, "does not supersede"},
		{"other record project", project, capture("OTHER", streamName, streamID, 2, true), old, "another project or stream"},
		{"other record stream", project, capture(project, "OTHER_STREAM", streamID, 2, true), old, "another project or stream"},
		{"other stream identity", project, capture(project, streamName, "other-stream-id", 2, true), old, "current stream identity"},
		{"stream below recorded tail", project, capture(project, streamName, streamID, 4, true), old, "below the rollback observation"},
		{"invalid literal name", "CAP.TURE", capture("CAP.TURE", streamName, streamID, 2, false), old, "invalid consumer name"},
	} {
		t.Run(row.name, func(t *testing.T) {
			receipt := filepath.Join(t.TempDir(), "receipt.jsonl")
			assertRefused(t, row.key, row.record, row.archive, receipt, row.why)
			_, err := os.Stat(receipt)
			require.ErrorIs(t, err, os.ErrNotExist)
			assertIdentity(t, old)
			assertOthers(t)
		})
	}
	t.Run("no name override", func(t *testing.T) {
		assertRefused(t, project, validRecord, old, filepath.Join(t.TempDir(), "receipt.jsonl"), "usage:", "--consumer", seed)
		assertIdentity(t, old)
		assertOthers(t)
	})
	t.Run("existing receipt prevents deletion", func(t *testing.T) {
		const prior = "previous receipt\n"
		receipt := write(t, "receipt.jsonl", []byte(prior))
		assertRefused(t, project, validRecord, old, receipt, "--receipt already exists")
		data, err := os.ReadFile(receipt)
		require.NoError(t, err)
		require.Equal(t, prior, string(data))
		assertIdentity(t, old)
		assertOthers(t)
	})

	receipt := filepath.Join(t.TempDir(), "retirement.jsonl")
	started := time.Now()
	output, err := invoke(t, project, validRecord, old, receipt)
	finished := time.Now()
	require.NoError(t, err, "%s", output)
	assertOnlyLiteralDelete(t)
	_, err = stream.Consumer(ctx, target)
	require.ErrorIs(t, err, jetstream.ErrConsumerNotFound)
	assertOthers(t)
	data, err := os.ReadFile(receipt)
	require.NoError(t, err)
	require.NotContains(t, string(data), seed)
	lines := bytes.Split(bytes.TrimSuffix(data, []byte("\n")), []byte("\n"))
	require.Len(t, lines, 2)
	var previous time.Time
	for i, wantEvent := range []string{"prepared", "deleted"} {
		var entry struct {
			Event            string                  `json:"event"`
			At               time.Time               `json:"at"`
			Project          string                  `json:"project"`
			Stream           string                  `json:"stream"`
			StreamID         string                  `json:"envoy_stream_id"`
			Consumer         string                  `json:"consumer"`
			RecordGeneration int64                   `json:"record_generation"`
			Boundary         uint64                  `json:"boundary_seq"`
			Before           *jetstream.ConsumerInfo `json:"before"`
		}
		require.NoError(t, json.Unmarshal(lines[i], &entry))
		require.Equal(t, wantEvent, entry.Event)
		require.Equal(t, project, entry.Project)
		require.Equal(t, streamName, entry.Stream)
		require.Equal(t, streamID, entry.StreamID)
		require.Equal(t, target, entry.Consumer)
		require.EqualValues(t, 2, entry.RecordGeneration)
		require.EqualValues(t, 2, entry.Boundary)
		require.False(t, entry.At.Before(started) || entry.At.After(finished) || entry.At.Before(previous))
		previous = entry.At
		if wantEvent == "prepared" {
			require.NotNil(t, entry.Before)
			require.Equal(t, old.Created, entry.Before.Created)
			require.Equal(t, old.Config, entry.Before.Config)
		}
	}

	t.Run("matching archive cannot delete the replacement", func(t *testing.T) {
		replacement := create(target, filter, newStart)
		receipt := filepath.Join(t.TempDir(), "receipt.jsonl")
		assertRefused(t, project, validRecord, replacement, receipt, "old start")
		_, err := os.Stat(receipt)
		require.ErrorIs(t, err, os.ErrNotExist)
		assertIdentity(t, replacement)
		assertOthers(t)

		event, actual, err := verifyWakeRetirement(ctx, stream, old, 2, newStart)
		require.ErrorContains(t, err, "unverified replacement")
		require.Equal(t, "consumer_recreated", event)
		require.Nil(t, actual)

		require.NoError(t, stream.DeleteConsumer(ctx, target))
		assertOnlyLiteralDelete(t)
		config := replacement.Config
		config.Metadata = map[string]string{"envoy.wake_record_generation": "2"}
		config.OptStartSeq = newStart + 1
		wrongStart, err := stream.CreateConsumer(ctx, config)
		require.NoError(t, err)
		event, actual, err = verifyWakeRetirement(ctx, stream, old, 2, newStart)
		require.ErrorContains(t, err, "unverified replacement", "the wrong-start replacement must be refused")
		require.Equal(t, "consumer_recreated", event)
		require.Nil(t, actual)
		assertIdentity(t, wrongStart.CachedInfo())
		assertDeleteCount(t, 0)

		require.NoError(t, stream.DeleteConsumer(ctx, target))
		assertOnlyLiteralDelete(t)
		config.OptStartSeq = newStart
		successor, err := stream.CreateConsumer(ctx, config)
		require.NoError(t, err)
		event, actual, err = verifyWakeRetirement(ctx, stream, old, 2, newStart)
		require.NoError(t, err, "the verified daemon replacement must confirm retirement")
		require.Equal(t, "deleted", event)
		require.NotNil(t, actual)
		require.Equal(t, successor.CachedInfo().Created, actual.Created)
		assertDeleteCount(t, 0)
	})
	t.Run("archive has to name the superseded generation", func(t *testing.T) {
		require.NoError(t, stream.DeleteConsumer(ctx, target))
		assertOnlyLiteralDelete(t)
		config := old.Config
		config.Metadata = map[string]string{"envoy.wake_record_generation": "2"}
		marked, err := stream.CreateConsumer(ctx, config)
		require.NoError(t, err)
		archive := marked.CachedInfo()

		receipt := filepath.Join(t.TempDir(), "retirement.jsonl")
		output, err := invoke(t, project, validRecord, archive, receipt)
		if err == nil {
			t.Fatal("a live archive from the wrong generation was not refused")
		}
		require.Contains(t, output, "superseded wake generation")
		assertIdentity(t, archive)
		assertDeleteCount(t, 0)
		_, err = os.Stat(receipt)
		require.ErrorIs(t, err, os.ErrNotExist)

		genThree := strings.NewReplacer(`"record_generation":2`, `"record_generation":3`, `"generation":1`, `"generation":2`).Replace(validRecord)
		output, err = invoke(t, project, genThree, archive, receipt)
		if err == nil {
			t.Fatal("a valid generation-3 retirement was not refused")
		}
		require.Contains(t, output, "only one supersession")
		assertDeleteCount(t, 0)
		assertIdentity(t, archive)
		_, err = os.Stat(receipt)
		require.ErrorIs(t, err, os.ErrNotExist)
		assertOthers(t)
	})
}
