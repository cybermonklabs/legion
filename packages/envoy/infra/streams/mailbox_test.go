package streams_test

import (
	"context"
	"slices"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// mailboxRow uses the production fixed settings with only fixture capacity and copies.
func mailboxRow() streamset.Stream {
	store := topology.MailboxFixedSettings()
	store.Stream.MaxBytes = 1 << 20
	return streamset.Row(store, streamset.Settings{Replicas: 1})
}

func mailboxGrant() natsgrant.Permissions {
	grant := natsgrant.Operator(natsgrant.OperatorPhaseHeld)
	grant.Publish = append(grant.Publish, "$JS.API.STREAM.CREATE."+streamset.MailboxStream,
		"$JS.API.STREAM.UPDATE."+streamset.MailboxStream, "$JS.API.STREAM.INFO."+streamset.MailboxStream)
	return grant
}

func requireMailboxConfig(t *testing.T, ctx context.Context, nc *nats.Conn, bytes int64) streamset.Info {
	t.Helper()
	info, found, err := streams.StreamInfo(ctx, nc, streamset.MailboxStream)
	require.NoError(t, err)
	require.True(t, found)
	want := topology.MailboxFixedSettings().CreateConfig()
	require.Equal(t, want.Subjects, info.Config.Subjects)
	require.Equal(t, want.Retention, info.Config.Retention)
	require.Equal(t, want.Discard, info.Config.Discard)
	require.Equal(t, want.Storage, info.Config.Storage)
	require.Equal(t, 1, info.Config.Replicas)
	require.Equal(t, want.RePublish, info.Config.RePublish)
	require.Equal(t, want.AllowMsgTTL, info.Config.AllowMsgTTL)
	require.Equal(t, want.AllowAtomicPublish, info.AllowAtomicPublish)
	require.Equal(t, want.MaxAge, info.Config.MaxAge)
	require.Equal(t, want.Duplicates, info.Config.Duplicates)
	require.Equal(t, want.AllowRollup, info.Config.AllowRollup)
	require.Equal(t, want.AllowDirect, info.Config.AllowDirect)
	require.Equal(t, want.DenyPurge, info.Config.DenyPurge)
	require.Equal(t, want.DenyDelete, info.Config.DenyDelete)
	require.Equal(t, want.SubjectDeleteMarkerTTL, info.Config.SubjectDeleteMarkerTTL)
	require.Equal(t, bytes, info.Config.MaxBytes)
	return info
}

func TestStreamsMailboxMakeRaiseLowerPreserveDeclaredSettings(t *testing.T) {
	t.Parallel()
	h := startHub(t, 1, mailboxGrant())
	ctx := t.Context()
	nc := h.connect(t, operatorInbox, nil)
	row := mailboxRow()
	row.Config.Metadata = map[string]string{topology.VersionMetadataKey: "test-mailbox-profile"}
	held := phase(natsgrant.OperatorPhaseHeld)
	report, err := streams.UpdateRows(ctx, nc, []streamset.Stream{row}, held)
	require.NoError(t, err)
	require.Zero(t, report.ExitCode(), "%v", report.Lines())
	made := requireMailboxConfig(t, ctx, nc, row.Config.MaxBytes)
	require.Equal(t, row.Config.Metadata[topology.VersionMetadataKey], made.Config.Metadata[topology.VersionMetadataKey])
	made.Config.MaxBytes /= 2
	made.Config.Metadata = map[string]string{"fixture": "kept"}
	require.NoError(t, streams.Request(ctx, h.admin, "$JS.API.STREAM.UPDATE."+row.Name, made.UpdateConfig(made.Config), nil))
	report, err = streams.UpdateRows(ctx, nc, []streamset.Stream{row}, held)
	require.NoError(t, err)
	require.Zero(t, report.ExitCode(), "%v", report.Lines())
	raised := requireMailboxConfig(t, ctx, nc, row.Config.MaxBytes)
	require.Equal(t, "kept", raised.Config.Metadata["fixture"])
	require.Equal(t, row.Config.Metadata[topology.VersionMetadataKey], raised.Config.Metadata[topology.VersionMetadataKey])
	row.Config.MaxBytes /= 2
	lowered, err := streams.LowerRows(ctx, nc, []streamset.Stream{row}, held)
	require.NoError(t, err)
	require.Len(t, lowered.Readings, 1)
	require.True(t, lowered.Readings[0].Changed)
	after := requireMailboxConfig(t, ctx, nc, row.Config.MaxBytes)
	require.Equal(t, raised.Config.Metadata, after.Config.Metadata)
	require.Equal(t, row.Config.Metadata[topology.VersionMetadataKey], after.Config.Metadata[topology.VersionMetadataKey])
	report, err = streams.UpdateRows(ctx, nc, []streamset.Stream{row}, held)
	require.NoError(t, err)
	require.Zero(t, report.ExitCode(), "%v", report.Lines())
	require.Empty(t, report.Changes)
	final := requireMailboxConfig(t, ctx, nc, row.Config.MaxBytes)
	require.Equal(t, after.Config.Metadata, final.Config.Metadata)
	require.Equal(t, row.Config.Metadata[topology.VersionMetadataKey], final.Config.Metadata[topology.VersionMetadataKey])
}

func TestStreamsMailboxCensusPreservesDeclaredRepublishAndTTL(t *testing.T) {
	t.Parallel()
	c := startCensus(t, mailboxGrant())
	row := mailboxRow()
	require.NoError(t, streams.Request(t.Context(), c.admin, "$JS.API.STREAM.CREATE."+row.Name, row.CreateConfig(), nil))
	declared := append(streamset.Declared(streamset.Settings{}), row)
	nc := c.connect(t, operatorInbox, nil)
	report, err := streams.CensusWithDeclared(t.Context(), nc, c.input(), declared)
	require.NoError(t, err)
	require.Zero(t, report.ExitCode(), "%v", report.Lines())
	require.Empty(t, report.Changes)
	requireMailboxConfig(t, t.Context(), nc, row.Config.MaxBytes)
}

// A mailbox whose destination language meets a protected stream's subject or another listed
// stream's subject stops the census, update and lower before any change: the census removes no
// undeclared stream and updates nothing, update makes no earlier missing row, and lower lowers
// nothing. A collision with the mailbox's own subjects nats-server refuses itself ("forms a
// cycle"), so writerhold's TestMailboxRepublishHoldContract and streamset's
// TestTheMailboxDestinationMustBeDisjointFromEverySubject plant that one as a reading.
func TestStreamsMailboxCollisionsRefuseBeforeAnyReconcile(t *testing.T) {
	t.Parallel()
	for _, collision := range []string{"protected", "other"} {
		t.Run(collision, func(t *testing.T) {
			t.Parallel()
			c := startCensus(t, mailboxGrant())
			ctx := t.Context()
			row := mailboxRow()
			require.NoError(t, streams.Request(ctx, c.admin, "$JS.API.STREAM.CREATE."+row.Name, row.CreateConfig(), nil))
			subject := "envoy.live.session.*.deep.>"
			if collision == "other" {
				_, err := c.js.AddStream(&nats.StreamConfig{Name: "COLLISION", Subjects: []string{subject}, Storage: nats.MemoryStorage})
				require.NoError(t, err)
			} else {
				info, found, err := streams.StreamInfo(ctx, c.admin, bus.Stream)
				require.NoError(t, err)
				require.True(t, found)
				info.Config.Subjects = append(slices.Clone(info.Config.Subjects), subject)
				require.NoError(t, streams.Request(ctx, c.admin, "$JS.API.STREAM.UPDATE."+bus.Stream, info.Config, nil))
			}
			_, err := c.js.AddStream(&nats.StreamConfig{Name: "ORPHAN", Subjects: []string{"orphan.>"}, Storage: nats.MemoryStorage})
			require.NoError(t, err)
			declared := append(streamset.Declared(streamset.Settings{}), row)
			nc := c.connect(t, operatorInbox, nil)
			report, err := streams.CensusWithDeclared(ctx, nc, c.input(), declared)
			require.NoError(t, err)
			require.Equal(t, 1, report.ExitCode())
			require.Empty(t, report.Changes, "the census normalized an unsafe mailbox before proving disjointness")
			requireFailureNaming(t, report, row.Name, "overlaps")
			_, err = c.js.StreamInfo("ORPHAN")
			require.NoError(t, err, "an incomplete safety proof deleted an earlier undeclared stream")
			// An unrelated missing row must not be made before the same refusal.
			missing := streamset.Stream{Name: "BEFORE_MAILBOX", Config: nats.StreamConfig{Name: "BEFORE_MAILBOX", Subjects: []string{"before.mailbox.>"}, Storage: nats.MemoryStorage}}
			report, err = streams.UpdateRows(ctx, nc, []streamset.Stream{missing, row}, phase(natsgrant.OperatorPhaseHeld))
			require.NoError(t, err)
			requireFailureNaming(t, report, row.Name, "overlaps")
			require.Empty(t, report.Changes)
			_, err = c.js.StreamInfo(missing.Name)
			require.ErrorIs(t, err, nats.ErrStreamNotFound)
			row.Config.MaxBytes /= 2
			_, err = streams.LowerRows(ctx, nc, []streamset.Stream{row}, phase(natsgrant.OperatorPhaseHeld))
			require.ErrorIs(t, err, streams.ErrLowerRefused)
			requireMailboxConfig(t, ctx, nc, mailboxRow().Config.MaxBytes)
		})
	}
}
