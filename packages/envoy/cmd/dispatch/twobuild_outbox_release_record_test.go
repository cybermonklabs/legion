//go:build twobuild

package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natscred"
)

const outboxHoldBuildVariable = "DISPATCH_OUTBOX_HOLD_BUILD"

// The build before the durable outbox release, the one outboxHoldBuildVariable names, serves as a
// held worker over the store this tree's migrations made, with the three release columns of
// controller_delivery_projection, and releases its outbox on its own release subject. It writes
// none of the new columns. The row runs only where the variable is set, since a release before the
// worker outbox hold has no hold to release.
func TestTheBuildBeforeTheReleaseRecordReleasesItsHeldWorkerOverThisSchema(t *testing.T) {
	t.Parallel()
	build := openBuild(t, outboxHoldBuildVariable, "--commit <a commit with the worker outbox hold and without the release record> --archive <tar>")
	if !build.executable().earlier {
		t.Fatalf("%s=%s is a build of this tree's commit %s; the row needs the build before the release record", outboxHoldBuildVariable, build.dir, build.commit)
	}
	b := newTwoBuildsOf(t, build)
	ctx := testwait.Context(t)
	var columns int
	require.NoError(t, b.database.Pool.QueryRow(ctx, `
		select count(*) from information_schema.columns
		where table_schema = 'public' and table_name = 'controller_delivery_projection'
		  and column_name in ('outbox_released_at', 'outbox_released_worker', 'outbox_released_session')
	`).Scan(&columns))
	require.Equal(t, 3, columns, "this tree's migrate added the release columns before the earlier build serves")

	conn := envoybustest.ConnectFixture(t, b.nats)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	require.NoError(t, err)
	claims, err := bus.EnsureKeyValue(ctx, conn, js, &nats.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	const holder, ordinary = "ses_twobuild_controller", "ses_twobuild_ordinary"
	_, err = claims.Put(contracts.ControllerRoleToken("twobuild"), []byte(`{"holder_session_id":"`+holder+`"}`))
	require.NoError(t, err)

	previous := b.startPrevious(t, map[string]string{
		"DISPATCH_ROLES": "worker", bus.ControllerDeliveryGateEnvVar: "on", workerOutboxHoldSetting: "on",
	})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the earlier build's output:\n%s", previous.Output.String())
		}
	})
	const held = "dispatch: worker outbox held"
	previous.awaitLoggedLine(t, logLine(held))
	process := e2eLogFields(previous.linesMatching(logLine(held))[0])["process"]
	require.NotEmpty(t, process, "the held line names no process")

	options, err := serverClient("twobuild-cutover-operator", bootEnvironment(nil).lookup, natscred.Credential{})
	require.NoError(t, err)
	client, err := bus.Connect([]string{b.nats}, options...)
	require.NoError(t, err)
	t.Cleanup(client.Close)
	readState := func(session string) listenerwire.ControllerDeliveryState {
		return testwait.Until(t, "the earlier build's worker to answer State for "+session, func() (listenerwire.ControllerDeliveryState, bool) {
			readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			state, err := client.ControllerDeliveryState(readCtx, session)
			if errors.Is(err, nats.ErrNoResponders) || errors.Is(err, context.DeadlineExceeded) {
				return state, false
			}
			require.NoError(t, err)
			return state, true
		})
	}
	require.True(t, readState(holder).Controller, "the earlier build installed the census over this schema")
	state := readState(ordinary)

	request := bus.WorkerOutboxReleaseRequest{SessionID: ordinary, Expected: state}
	receipt := testwait.Until(t, "the earlier build's worker to take the release once it serves", func() (bus.WorkerOutboxReleaseReceipt, bool) {
		got, err := bus.ControllerDeliveryRequest[bus.WorkerOutboxReleaseReceipt](ctx, client, bus.WorkerOutboxReleaseOperationPrefix+process, request)
		if err != nil && strings.Contains(err.Error(), "the worker is not serving yet") {
			return got, false
		}
		require.NoError(t, err)
		return got, true
	})
	require.Equal(t, bus.WorkerOutboxReleaseReceipt{WorkerID: process, State: state}, receipt)
	previous.awaitLoggedLine(t, logLine("dispatch: worker outbox released"))

	var recorded bool
	require.NoError(t, b.database.Pool.QueryRow(ctx, `
		select outbox_released_at is not null from public.controller_delivery_projection where singleton
	`).Scan(&recorded))
	require.False(t, recorded, "the earlier build keeps its release in process memory only")
}
