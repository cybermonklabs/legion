package streams_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/legiontasks"
	"github.com/sjawhar/envoy/natsgrant"
)

// markerRefusalFault is why a run of update over a row of stream that sets
// subject_delete_marker_ttl, which answered report and asked for writes, is no refusal before any
// store write: a write it sent, or no failure naming stream and the setting. It is empty for a run
// that refused, naming both, and sent nothing.
func markerRefusalFault(report streams.Report, writes []string, stream string) string {
	if len(writes) > 0 {
		return fmt.Sprintf("update sent %v", writes)
	}
	for _, failure := range report.Failures {
		if failure.Stream == stream && strings.Contains(failure.What, streamset.SettingSubjectDeleteMarkerTTL) {
			return ""
		}
	}
	return fmt.Sprintf("update named no %s of %s: %v", streamset.SettingSubjectDeleteMarkerTTL, stream, report.Lines())
}

// A test-only row that sets subject_delete_marker_ttl on ENVOY_MEASURE, which the fixture leaves
// missing, makes held update refuse before any store create or update, naming the stream and the
// setting: the Legion task bucket, missing too and before ENVOY_MEASURE in the declared order, is
// not made either, so the refusal comes before the first write, not at the row's turn. The fault
// control is the same run with only that refusal removed (UpdateRowsWithoutTheMarkerRefusal): it
// sends the task bucket's create and then ENVOY_MEASURE's, which sets the marker TTL on the store,
// and the check fails on those writes.
func TestStreamsUpdateRefusesToSetASubjectDeleteMarkerTTL(t *testing.T) {
	h := startHub(t, 1, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	settings := streamset.Settings{}
	h.makeDeclared(t, settings)
	if err := h.js.DeleteKeyValue(legiontasks.Bucket); err != nil {
		require.ErrorIs(t, err, natsgo.ErrStreamNotFound)
	}
	_, err := h.js.StreamInfo(streamset.MeasureStream)
	require.ErrorIs(t, err, natsgo.ErrStreamNotFound, "the fixture made %s", streamset.MeasureStream)
	rows := streamset.Declared(settings)
	marked := false
	for index := range rows {
		if rows[index].Name == streamset.MeasureStream {
			rows[index].Config.SubjectDeleteMarkerTTL = time.Minute
			marked = true
		}
	}
	require.True(t, marked, "the declared set holds no %s row to mark", streamset.MeasureStream)
	h.writes.Take(t)
	conn := h.connect(t, operatorInbox, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()

	report, err := streams.UpdateRows(ctx, conn, rows, phase(natsgrant.OperatorPhaseHeld))
	require.NoError(t, err)
	require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
	require.Empty(t, markerRefusalFault(report, h.writes.Take(t), streamset.MeasureStream))
	requireFailureNaming(t, report, streamset.MeasureStream, "subject_delete_marker_ttl 1m0s")
	require.Empty(t, report.Changes, "the refused update changed a store")
	_, err = h.js.StreamInfo(streamset.MeasureStream)
	require.ErrorIs(t, err, natsgo.ErrStreamNotFound, "the refused update made %s", streamset.MeasureStream)

	// Fault control: only the refusal removed, the run sends its writes, and the marker TTL lands.
	report, err = streams.UpdateRowsWithoutTheMarkerRefusal(ctx, conn, rows, phase(natsgrant.OperatorPhaseHeld))
	require.NoError(t, err)
	fault := markerRefusalFault(report, h.writes.Take(t), streamset.MeasureStream)
	require.Contains(t, fault, "$JS.API.STREAM.CREATE.KV_"+legiontasks.Bucket, "fault control: %v", report.Lines())
	require.Contains(t, fault, "$JS.API.STREAM.CREATE."+streamset.MeasureStream, "fault control: %v", report.Lines())
	info, err := h.js.StreamInfo(streamset.MeasureStream)
	require.NoError(t, err, "fault control: %s was not made", streamset.MeasureStream)
	require.Equal(t, time.Minute, info.Config.SubjectDeleteMarkerTTL, "fault control: the store made carries no marker TTL")
	t.Logf("fault control, without the refusal: %s", fault)
}
