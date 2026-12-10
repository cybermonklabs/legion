package writerhold

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/operatorname"
	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/holdrecord/holdrecordtest"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/natsgrant"
)

// An operator connection names its build, then selection-ttl, after `envoy-infra hold`
// (operatorname.For): `envoy-infra hold legion@<commit> selection-ttl`, the order internal/bus's
// connectionName writes every bus client's name in, which the auth service's rule and
// selection-ttl-cutoff.sh read. A binary that holds no commit names the word alone after the name.
// It fails when the word is left out, or comes before the build, where legacy-subjects-gate.sh's
// build_token would read no build.
func TestTheOperatorNamesItsBuildThenSelectionTTL(t *testing.T) {
	build := "legion@" + strings.Repeat("0123456789", 4)
	require.True(t, buildversion.IsConnectionBuild(build), "the test's build %q is no build ConnectionBuild answers", build)
	require.Equal(t, "envoy-infra hold "+build+" selection-ttl", operatorname.For(build))
	require.Equal(t, "envoy-infra hold selection-ttl", operatorname.For(""))
}

// With BROKER_NATS_REQUIRE_SELECTION_TTL on, the operator's own connection, the one NewOperator
// opens for every command of the hold (ConnectOperator, named operatorname.Name: `envoy-infra hold`
// and then its build and selection-ttl), is admitted while the row holds released and while it
// holds held, where its held grant writes the session consumers' selection bucket. Under held it
// makes KV_envoy_session_consumers with its row's configuration, writes a record, snapshots the
// stream, deletes it and restores it from the snapshot: the restored stream holds the snapshot's
// messages and the record. Control: the same connection with selection-ttl taken off its name
// (connectOperatorNamed) is admitted while released, whose grant writes no key, and refused while
// held, so the held operator's admission rests on the word in its name. The stack's operator
// connection (holdtest's ConnectOperator), the one every other test of the hold connects as the
// operator with, presents the same name and is admitted under held too. It fails when
// ConnectOperator stops naming the word, which the hub then refuses under held, or when the stack's
// connection presents a name the hold's commands do not send.
func TestHoldTheOperatorNamedForSelectionTTLIsAdmittedAndRestoresWhileTheSettingIsOn(t *testing.T) {
	h := newHeldStackWith(t, holdtest.Options{RequireSelectionTTL: true})
	ctx := t.Context()
	tokenFile := filepath.Join(t.TempDir(), "operator-token")
	require.NoError(t, os.WriteFile(tokenFile, []byte(holdrecordtest.OperatorToken+"\n"), 0o600))
	urls := h.s.Cluster.URLs()
	operator := NewOperator(HubFlags{NATS: urls, TokenFile: tokenFile}, nil)
	name := operatorname.Name()
	unmarked, marked := strings.CutSuffix(name, " selection-ttl")
	require.True(t, marked, "the operator's name %q does not end with selection-ttl", name)

	connect := func(phase natsgrant.OperatorPhase) *nats.Conn {
		t.Helper()
		nc, err := operator.Connect(ctx)
		require.NoError(t, err, "the operator named %q while the row holds %s", name, phase)
		t.Cleanup(nc.Close)
		require.Equal(t, name, nc.Opts.Name, "the name the operator's connection presents")
		return nc
	}
	connectUnmarked := func() error {
		nc, err := connectOperatorNamed(urls, tokenFile, unmarked)
		if err == nil {
			nc.Close()
		}
		return err
	}

	// Released: the operator's grant writes no key, so it is admitted with or without the word.
	connect(natsgrant.OperatorPhaseReleased)
	require.NoError(t, connectUnmarked(), "the operator named %q while the row holds released, whose grant writes no key", unmarked)

	id := h.s.Prepare(t, holdrecord.WorkflowStreamsUpdate)
	h.s.HoldWithoutTheSteps(t, id)
	require.Equal(t, natsgrant.OperatorPhaseHeld, h.row().Phase)

	// Held: the grant writes the bucket's keys, so the name without the word is refused.
	require.ErrorIs(t, connectUnmarked(), nats.ErrAuthorization, "the operator named %q was admitted while the row holds held", unmarked)
	held := connect(natsgrant.OperatorPhaseHeld)
	stand, err := h.s.ConnectOperator(ctx)
	require.NoError(t, err, "the stack's operator connection while the row holds held")
	require.Equal(t, name, stand.Opts.Name, "the name the stack's operator connection presents")

	legacy, err := held.JetStream(nats.MaxWait(time.Minute))
	require.NoError(t, err)
	config := streamset.BucketConfig(bus.SessionConsumersBucket, streamset.Settings{Replicas: 3})
	require.NotNil(t, config, "the table declares no bucket %s", bus.SessionConsumersBucket)
	kv, err := legacy.CreateKeyValue(config)
	require.NoError(t, err, "the held operator's create of %s", bus.SessionConsumersBucket)
	_, err = kv.PutString("session.a", "v1")
	require.NoError(t, err, "the held operator's write to %s", bus.SessionConsumersBucket)

	stream := kvStreamPrefix + bus.SessionConsumersBucket
	backup := snapshotStream(t, held, stream)
	require.Equal(t, ArchiveState{LastSeq: 1, Messages: 1}, backup.ArchiveState, "the snapshot of %s", stream)
	deleteStream(t, held, stream)
	restoreStream(t, held, stream, backup)
	info, found, err := streams.StreamInfo(ctx, held, stream)
	require.NoError(t, err)
	require.True(t, found, "%s after its restore", stream)
	require.Equal(t, backup.ArchiveState, ArchiveState{LastSeq: info.State.LastSeq, Messages: info.State.Msgs}, "%s after its restore", stream)
	var record struct {
		Message struct {
			Data []byte `json:"data"`
		} `json:"message"`
	}
	require.NoError(t, streams.Request(ctx, held, fmt.Sprintf(natsserver.JSApiMsgGetT, stream),
		map[string]string{"last_by_subj": "$KV." + bus.SessionConsumersBucket + ".session.a"}, &record), "read session.a back")
	require.Equal(t, "v1", string(record.Message.Data), "session.a after the restore")
}
