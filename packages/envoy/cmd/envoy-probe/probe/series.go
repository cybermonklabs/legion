package probe

import (
	"slices"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The series the probe serves on /metrics, each by path (pathLabel) and, for the sends, by result
// (resultLabel). Every series of the fixed lists is written from the probe's start, at 0 but for
// LastSendMetric of PathNativeSession, so the overdue counter is an increase from its first overdue
// message on and the rules read a path that never sent as 0 rather than as absent. PathNativeSession,
// and the three series of that session's heartbeats, which take no path, are served only by a probe
// with that session. The two of the test logins are served only by a probe that makes them.
const (
	// LastSendMetric is the probe-clock time of the path's last send the listener accepted, in
	// Unix seconds. Before the first it is 0, and for PathNativeSession the time at which the probe
	// started, so that a probe that gets that session has time for its first send.
	LastSendMetric = "envoy_probe_last_send_timestamp_seconds"
	// OldestUnreceivedMetric is the send time of the path's oldest accepted message with no
	// receipt, in Unix seconds, 0 when every accepted message has its receipt.
	OldestUnreceivedMetric = "envoy_probe_oldest_unreceived_send_timestamp_seconds"
	// OverdueTotalMetric counts each of the path's accepted messages once, when it has had no
	// receipt for the receipt bound after its send, on the probe's clock. A late receipt does not
	// take the count back.
	OverdueTotalMetric = "envoy_probe_overdue_messages_total"
	// OverdueMetric is how many of the path's accepted messages are overdue now: a late receipt
	// lowers it.
	OverdueMetric = "envoy_probe_overdue_messages"
	// SendToReceiptMetric is the time from each accepted message's send to its receipt on the
	// probe's clock, beside its maximum gauge SendToReceiptMetric + "_max". For PathNativeSession it
	// holds the messages alone that came over the native path.
	SendToReceiptMetric = "envoy_probe_send_to_receipt_seconds"
	// SendsMetric counts each send by its path and what the listener answered (results).
	SendsMetric = "envoy_probe_sends_total"
	// DuplicatesMetric counts each copy of a message the probe had already received.
	DuplicatesMetric = "envoy_probe_duplicate_receipts_total"
	// NativeMissingSinceMetric is the probe-clock time since which the session on the native path has
	// no standing heartbeat, in whole Unix seconds: the send time of its first heartbeat with no
	// answer that its presence stands, or the moment from which it could send none. It is 0 while the
	// last heartbeat stands, and has no sample while the broker does not offer the session the path.
	NativeMissingSinceMetric = "envoy_probe_native_heartbeat_missing_since_timestamp_seconds"
	// NativeHeartbeatsMetric counts each heartbeat of that session by what became of it.
	NativeHeartbeatsMetric = "envoy_probe_native_heartbeats_total"
	// NativeChangesMetric counts each change of that session's state, as its standard output says it.
	NativeChangesMetric = "envoy_probe_native_changes_total"
	// LoginsMetric counts each test login by its server, its kind and its result.
	LoginsMetric = "envoy_probe_logins_total"
	// LoginRepeatedFailuresMetric counts each test login that failed right after another failure of
	// the same kind at the same server, by its reason. So its first count is the second failure in a
	// row, and one failure between two admitted logins counts none. A login that got no connection is
	// a failure here only in a round in which no server of the same setting took a connection, and the
	// first login after one that got none is no failure: a server that restarts takes no connection for
	// a while, and then refuses each login until it has found the auth service through another server.
	LoginRepeatedFailuresMetric = "envoy_probe_login_repeated_failures_total"
)

// The probe's paths, as its series' path label and its standard output name them: a direct message to
// its own session, a role message to its own role, and a direct message to the session of
// NativeSessionSetting, whichever mail path that session is on.
const (
	PathDirect        = "direct"
	PathRole          = "role"
	PathNativeSession = "native_session"
)

var paths = [...]string{PathDirect, PathRole, PathNativeSession}

// The kinds of a test login: as a session, with a broker credential, and as a service, with the
// platform's identity token.
const (
	LoginSession = "session"
	LoginService = "service"
)

// The results of a test login: the server admitted it, or why it failed. The server took the connection
// and refused the credential, gave no answer in time or failed the login otherwise; or it took no
// connection; or there was no token to present.
const (
	LoginAdmitted     = "admitted"
	LoginRefused      = "refused"
	LoginTimedOut     = "timed_out"
	LoginFailed       = "failed"
	LoginNotConnected = "not_connected"
	LoginNoToken      = "no_token"
)

// The mail paths, as the broker names them and as the probe's standard output says over which one a
// message came: the listener's, and the one of the read service.
const (
	MailPathLegacy = "legacy"
	MailPathNative = "native"
)

// The results of a send, SendsMetric's result label: the listener answered it with success
// (2xx), refused it (4xx), or the send failed (a 5xx, or no answer at all).
const (
	ResultAccepted = "accepted"
	ResultRefused  = "refused"
	ResultFailed   = "failed"
)

// The results of a heartbeat, NativeHeartbeatsMetric's result label, and the states of the session on
// the native path, NativeChangesMetric's state label. The read service answered that the presence
// stands, refused the heartbeat, or gave no answer in time. The session stands, is lost (no
// connection, no sign-in, no answer or none that can be read), is refused (by the broker, the hub or
// the read service), or is not offered the path.
const (
	NativeStands     = "stands"
	NativeRefused    = "refused"
	NativeUnanswered = "unanswered"
	NativeLost       = "lost"
	NativeNotOffered = "not_offered"
)

var (
	resultLabel       = metrics.Label{Name: "result", Values: []string{ResultAccepted, ResultRefused, ResultFailed}}
	nativeResultLabel = metrics.Label{Name: "result", Values: []string{NativeStands, NativeRefused, NativeUnanswered}}
	nativeStateLabel  = metrics.Label{Name: "state", Values: []string{NativeStands, NativeLost, NativeRefused, NativeNotOffered}}
)

var receiptBuckets = []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 2.5, 5, 10, 15, 30, 45, 60, 90, 120, 300, 600}

type series struct {
	lastSend         *metrics.FixedGauge
	oldestUnreceived *metrics.FixedGauge
	overdueTotal     *metrics.FixedCounter
	overdue          *metrics.FixedGauge
	sendToReceipt    *metrics.FixedHistogram
	sends            *metrics.FixedCounter
	duplicates       *metrics.FixedCounter
}

func newSeries(registry *metrics.Registry, clk clock.Clock, served []string) *series {
	pathLabel := metrics.Label{Name: "path", Values: served}
	s := &series{
		lastSend: registry.NewFixedGauge(LastSendMetric,
			"The probe-clock time of the path's last send the listener accepted, in Unix seconds", pathLabel),
		oldestUnreceived: registry.NewFixedGauge(OldestUnreceivedMetric,
			"The send time of the path's oldest accepted message with no receipt, in Unix seconds, 0 for none", pathLabel),
		overdueTotal: registry.NewFixedCounter(OverdueTotalMetric,
			"The path's accepted messages with no receipt the receipt bound after their send, on the probe's clock, each counted once", pathLabel),
		overdue: registry.NewFixedGauge(OverdueMetric,
			"The path's accepted messages overdue now", pathLabel),
		sendToReceipt: registry.NewFixedHistogramWithMax(SendToReceiptMetric,
			"The time from an accepted message's send to its receipt, on the probe's clock", receiptBuckets, clk, pathLabel),
		sends: registry.NewFixedCounter(SendsMetric,
			"The probe's sends, by path and by what the listener answered", pathLabel, resultLabel),
		duplicates: registry.NewFixedCounter(DuplicatesMetric,
			"Copies of a message the probe had already received", pathLabel),
	}
	if slices.Contains(served, PathNativeSession) {
		s.lastSend.Set(unixSeconds(clk.Now()), PathNativeSession)
	}
	return s
}

type nativeSeries struct{ heartbeats, changes *metrics.FixedCounter }

func newNativeSeries(registry *metrics.Registry, missingSince func() (int64, bool)) *nativeSeries {
	registry.NewOptionalGaugeFunc(NativeMissingSinceMetric,
		"The probe-clock time since which the session on the native path has no standing heartbeat, in Unix seconds, 0 for none", missingSince)
	return &nativeSeries{
		heartbeats: registry.NewFixedCounter(NativeHeartbeatsMetric,
			"The heartbeats of the session on the native path, by result", nativeResultLabel),
		changes: registry.NewFixedCounter(NativeChangesMetric,
			"The changes of the state of the session on the native path, by the state it changed to", nativeStateLabel),
	}
}
