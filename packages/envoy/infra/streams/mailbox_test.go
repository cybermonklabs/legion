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

// mailboxRow is an explicit test profile, not a production store or sizing row.
func mailboxRow() streamset.Stream {
	return streamset.Stream{Name: streamset.MailboxStream, AllowAtomicPublish: true, Config: nats.StreamConfig{
		Name: streamset.MailboxStream, Subjects: []string{"notifications.envoy.mailbox.session.>"},
		Storage: nats.FileStorage, Retention: nats.LimitsPolicy, Discard: nats.DiscardNew,
		MaxBytes: 1 << 20, Replicas: 1, AllowMsgTTL: true,
		RePublish: &nats.RePublish{Source: "notifications.envoy.mailbox.session.>", Destination: "envoy.live.session.>"},
		Metadata:  map[string]string{topology.VersionMetadataKey: "test-mailbox-profile"},
	}}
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
	require.Equal(t, mailboxRow().Config.RePublish, info.Config.RePublish)
	require.True(t, info.Config.AllowMsgTTL)
	require.True(t, info.AllowAtomicPublish)
	require.Zero(t, info.Config.MaxAge)
	require.Zero(t, info.Config.SubjectDeleteMarkerTTL)
	require.Equal(t, bytes, info.Config.MaxBytes)
	return info
}

func TestStreamsMailboxMakeRaiseLowerPreserveDeclaredSettings(t *testing.T) {
	t.Parallel()
	h := startHub(t, 1, mailboxGrant())
	ctx := t.Context()
	nc := h.connect(t, operatorInbox, nil)
	row := mailboxRow()
	held := phase(natsgrant.OperatorPhaseHeld)
	report, err := streams.UpdateRows(ctx, nc, []streamset.Stream{row}, held)
	require.NoError(t, err)
	require.Zero(t, report.ExitCode(), "%v", report.Lines())
	made := requireMailboxConfig(t, ctx, nc, row.Config.MaxBytes)
	made.Config.MaxBytes /= 2
	made.Config.Metadata = map[string]string{"fixture": "kept"}
	require.NoError(t, streams.Request(ctx, h.admin, "$JS.API.STREAM.UPDATE."+row.Name,
		streamset.MailboxConfig{StreamConfig: made.Config, AllowAtomicPublish: made.AllowAtomicPublish}, nil))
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
	report, err = streams.UpdateRows(ctx, nc, []streamset.Stream{row}, held)
	require.NoError(t, err)
	require.Zero(t, report.ExitCode(), "%v", report.Lines())
	require.Empty(t, report.Changes)
}

func TestStreamsMailboxCensusPreservesDeclaredRepublishAndTTL(t *testing.T) {
	t.Parallel()
	c := startCensus(t, mailboxGrant())
	row := mailboxRow()
	require.NoError(t, streams.Request(t.Context(), c.admin, "$JS.API.STREAM.CREATE."+row.Name,
		streamset.MailboxConfig{StreamConfig: row.Config, AllowAtomicPublish: true}, nil))
	declared := append(streamset.Declared(streamset.Settings{}), row)
	nc := c.connect(t, operatorInbox, nil)
	report, err := streams.CensusDeclared(t.Context(), nc, c.input(), declared)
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
			require.NoError(t, streams.Request(ctx, c.admin, "$JS.API.STREAM.CREATE."+row.Name,
				streamset.MailboxConfig{StreamConfig: row.Config, AllowAtomicPublish: true}, nil))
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
			report, err := streams.CensusDeclared(ctx, nc, c.input(), declared)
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
