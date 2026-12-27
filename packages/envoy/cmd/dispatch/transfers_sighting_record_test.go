package main

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// transfers-sighting-record records the transfer bucket's current creation time in place of the one
// it finds, prints both and exits 0, under Dispatch's own NATS grant and with
// DISPATCH_NATIVE_REMOVAL_STEP unset. With no bucket it exits 1, and with an argument or no
// DATABASE_URL 2, and each leaves the sighting as it was.
func TestTheSightingCommandRecordsTheNewCreationTime(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	hub, seed := dispatchGrantedNATS(t)
	settings := map[string]string{"DATABASE_URL": database.Pool.Config().ConnString(), "NATS_URLS": hub.URL(), "NATS_NKEY_SEED": seed}
	for name, value := range underDispatchsPrefix {
		settings[name] = value
	}
	run := func(settings map[string]string, args ...string) (code int, stdout, stderr string) {
		t.Helper()
		var out, errOut bytes.Buffer
		code = runSubcommand(testwait.Context(t), append([]string{"transfers-sighting-record"}, args...), envGetter(settings), &out, &errOut)
		return code, out.String(), errOut.String()
	}
	sighted := func() *time.Time {
		t.Helper()
		var created time.Time
		err := database.Pool.QueryRow(t.Context(), `select created_at from envoy_transfers_sighting`).Scan(&created)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		require.NoError(t, err)
		return &created
	}
	admin := testnats.Connect(t, hub.AdminURL)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	created := func() time.Time {
		t.Helper()
		info, err := js.StreamInfo("KV_" + native.TransfersBucket)
		require.NoError(t, err)
		return info.Created.UTC().Truncate(time.Microsecond)
	}

	code, stdout, stderr := run(settings)
	require.Equal(t, 1, code, stderr)
	require.Empty(t, stdout)
	require.Contains(t, stderr, "KV_envoy_transfers")
	require.Nil(t, sighted())

	config := &nats.KeyValueConfig{Bucket: native.TransfersBucket}
	testnats.CreateKeyValueOn(t, admin, config)
	first := created()
	code, stdout, stderr = run(settings)
	require.Zero(t, code, stderr)
	require.Contains(t, stdout, "old none")
	require.Contains(t, stdout, "new "+first.Format(time.RFC3339Nano))
	require.True(t, first.Equal(*sighted()))

	require.NoError(t, js.DeleteKeyValue(native.TransfersBucket))
	testnats.RecreateKeyValue(t, js, config)
	second := created()
	require.False(t, second.Equal(first))
	code, stdout, stderr = run(settings)
	require.Zero(t, code, stderr)
	require.Contains(t, stdout, "old "+first.Format(time.RFC3339Nano))
	require.Contains(t, stdout, "new "+second.Format(time.RFC3339Nano))
	require.True(t, second.Equal(*sighted()))

	require.NoError(t, js.DeleteKeyValue(native.TransfersBucket))
	code, _, stderr = run(settings)
	require.Equal(t, 1, code, stderr)
	code, _, stderr = run(settings, "KV_envoy_transfers")
	require.Equal(t, 2, code, stderr)
	require.True(t, second.Equal(*sighted()))
	delete(settings, "DATABASE_URL")
	code, _, stderr = run(settings)
	require.Equal(t, 2, code, stderr)
	require.Contains(t, stderr, "DATABASE_URL")
}
