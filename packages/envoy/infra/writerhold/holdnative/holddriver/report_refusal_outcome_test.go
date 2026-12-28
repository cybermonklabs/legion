//go:build linux

package holddriver

import (
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/infra/writerhold/holdnative"
	"github.com/sjawhar/envoy/infra/writerhold/internal/dialobserve"
)

const boundReportFinding = refusalPrefix + `report: a connection other than the caller's and the auth service's stayed listed across two readings: server nats-0 (pod nats-0, id N123) cid 7 name "envoy-auth v1" user "U123" account ""`

// These are recorded inputs to the harness verdict, not a socket reader or proof
// that a live process owns a socket. Each row gets independent observations.
func boundReportObservation() unenforcingReplicaDetectionObservation {
	aware := holdnative.Identity{Name: "broker-0", PID: 301, StartTicks: 501, Generation: 1}
	unaware := holdnative.Identity{Name: "broker-1", PID: 302, StartTicks: 502, Generation: 1}
	server := netip.MustParseAddrPort("127.0.0.1:14222")
	return unenforcingReplicaDetectionObservation{
		Windows: []authorizationWindow{
			attributedWindow(dialobserve.OperatorInitial, 1, "broker-0"),
			attributedWindow(dialobserve.OperatorReconnect, 1, "broker-0"),
			{
				Attempt:  dialobserve.Attempt{Connection: 2, Dial: 1, Kind: dialobserve.Probe},
				RowPhase: "held",
				Complete: true, Replica: "broker-0", Deltas: refusals("held", 1, 0),
				Result: dialobserve.Result{Answer: dialobserve.AnswerError, Error: "server refused CONNECT"},
			},
		},
		Supplied: map[uint64]bool{1: true},
		Phase:    "held",
		Exit:     1,
		Stderr:   boundReportFinding,
		Report: &reportRefusalObservation{
			ExpectedUser: "U123", ExpectedAccount: "", ExpectedName: "envoy-auth v1",
			ConnzPhase: "held",
			Connz: writerhold.Connz{
				ServerID: "N123", Total: 1, Limit: 1024,
				Connections: []writerhold.ConnInfo{{
					CID: 7, Name: "envoy-auth v1", AuthorizedUser: "U123", Account: "",
					IP: "127.0.0.1", Port: 42001,
				}},
			},
			Server: server,
			Unaware: reportSocketOwnership{
				Expected: unaware, Before: unaware, After: unaware,
				Sockets: []reportSocketObservation{{
					Local: netip.MustParseAddrPort("127.0.0.1:42001"), Remote: server,
					Inode: 7001, State: "01",
				}},
			},
			Aware: reportSocketOwnership{
				Expected: aware, Before: aware, After: aware,
				Sockets: []reportSocketObservation{{
					Local: netip.MustParseAddrPort("127.0.0.1:42002"), Remote: server,
					Inode: 7002, State: "01",
				}},
			},
		},
	}
}

func admittedReportProbe(phase string, connection uint64) authorizationWindow {
	w := attributedWindow(dialobserve.Probe, connection, "broker-1")
	w.RowPhase = phase
	return w
}

func TestUnenforcingReplicaReportRefusalRequiresPhysicalBinding(t *testing.T) {
	t.Parallel()
	for _, row := range []verdictRow[unenforcingReplicaDetectionObservation]{
		{"fully bound report refusal", nil, statusPass},
		{"every observed probe dial was refused", func(o *unenforcingReplicaDetectionObservation) {
			refused := o.Windows[2]
			refused.Attempt.Connection = 3
			o.Windows = append(o.Windows, refused)
		}, statusPass},
		{"prepare admission succeeds and held probes refuse", func(o *unenforcingReplicaDetectionObservation) {
			o.Windows = []authorizationWindow{
				o.Windows[0], admittedReportProbe("prepare", 3), o.Windows[1], o.Windows[2],
			}
		}, statusPass},
		{"no report observations", func(o *unenforcingReplicaDetectionObservation) { o.Report = nil }, statusUnknown},
		{"no command finding", func(o *unenforcingReplicaDetectionObservation) { o.Stderr = "" }, statusUnknown},
		{"finding lacks command prefix", func(o *unenforcingReplicaDetectionObservation) {
			o.Stderr = strings.TrimPrefix(o.Stderr, refusalPrefix)
		}, statusUnknown},
		{"another command step", func(o *unenforcingReplicaDetectionObservation) {
			o.Stderr = strings.Replace(o.Stderr, "report:", "proof:", 1)
		}, statusUnknown},
		{"UNKNOWN quoting report refusal", func(o *unenforcingReplicaDetectionObservation) {
			o.Stderr = strings.Replace(o.Stderr, "report:", "UNKNOWN report:", 1)
		}, statusUnknown},
		{"multiple command findings", func(o *unenforcingReplicaDetectionObservation) {
			o.Stderr += "\n" + refusalPrefix + "UNKNOWN report: unread"
		}, statusUnknown},
		{"multiple blocked connections", func(o *unenforcingReplicaDetectionObservation) {
			o.Stderr += `; server nats-1 (pod nats-1, id N456) cid 8 name "other" user "U456" account ""`
		}, statusUnknown},
		{"missing server ID in finding", func(o *unenforcingReplicaDetectionObservation) {
			o.Stderr = strings.Replace(o.Stderr, "id N123", "id ", 1)
		}, statusUnknown},
		{"mismatched server ID in finding", func(o *unenforcingReplicaDetectionObservation) {
			o.Stderr = strings.Replace(o.Stderr, "id N123", "id N456", 1)
		}, statusUnknown},
		{"missing CID in finding", func(o *unenforcingReplicaDetectionObservation) {
			o.Stderr = strings.Replace(o.Stderr, " cid 7", "", 1)
		}, statusUnknown},
		{"mismatched CID in finding", func(o *unenforcingReplicaDetectionObservation) {
			o.Stderr = strings.Replace(o.Stderr, "cid 7", "cid 8", 1)
		}, statusUnknown},
		{"missing client name in finding", func(o *unenforcingReplicaDetectionObservation) {
			o.Stderr = strings.Replace(o.Stderr, ` name "envoy-auth v1"`, "", 1)
		}, statusUnknown},
		{"empty client name in finding", func(o *unenforcingReplicaDetectionObservation) {
			o.Stderr = strings.Replace(o.Stderr, `name "envoy-auth v1"`, `name ""`, 1)
		}, statusUnknown},
		{"mismatched client name in finding", func(o *unenforcingReplicaDetectionObservation) {
			o.Stderr = strings.Replace(o.Stderr, `name "envoy-auth v1"`, `name "envoy-auth other"`, 1)
		}, statusUnknown},
		{"missing user in finding", func(o *unenforcingReplicaDetectionObservation) {
			o.Stderr = strings.Replace(o.Stderr, ` user "U123"`, "", 1)
		}, statusUnknown},
		{"empty user in finding", func(o *unenforcingReplicaDetectionObservation) {
			o.Stderr = strings.Replace(o.Stderr, `user "U123"`, `user ""`, 1)
		}, statusUnknown},
		{"mismatched user in finding", func(o *unenforcingReplicaDetectionObservation) {
			o.Stderr = strings.Replace(o.Stderr, `user "U123"`, `user "U456"`, 1)
		}, statusUnknown},
		// An explicitly empty account is $G, not missing account evidence.
		{"missing account in finding", func(o *unenforcingReplicaDetectionObservation) {
			o.Stderr = strings.TrimSuffix(o.Stderr, ` account ""`)
		}, statusUnknown},
		{"mismatched account in finding", func(o *unenforcingReplicaDetectionObservation) {
			o.Stderr = strings.Replace(o.Stderr, `account ""`, `account "APP"`, 1)
		}, statusUnknown},
		{"fixture user differs", func(o *unenforcingReplicaDetectionObservation) { o.Report.ExpectedUser = "U456" }, statusUnknown},
		{"fixture client name differs", func(o *unenforcingReplicaDetectionObservation) { o.Report.ExpectedName = "envoy-auth other" }, statusUnknown},
		{"fixture account differs", func(o *unenforcingReplicaDetectionObservation) { o.Report.ExpectedAccount = "APP" }, statusUnknown},
		// The fixture's $G binds as strictly as a named account.
		{"fixture global account differs", func(o *unenforcingReplicaDetectionObservation) {
			o.Stderr = strings.Replace(o.Stderr, `account ""`, `account "APP"`, 1)
			o.Report.Connz.Connections[0].Account = "APP"
		}, statusUnknown},
		{"connz read unavailable", func(o *unenforcingReplicaDetectionObservation) { o.Report.ConnzErr = errors.New("connz unavailable") }, statusUnknown},
		{"connz phase unread", func(o *unenforcingReplicaDetectionObservation) { o.Report.ConnzPhase = "" }, statusUnknown},
		{"connz read after release", func(o *unenforcingReplicaDetectionObservation) { o.Report.ConnzPhase = "released" }, statusUnknown},
		{"connz missing server ID", func(o *unenforcingReplicaDetectionObservation) { o.Report.Connz.ServerID = "" }, statusUnknown},
		{"connz changed server ID", func(o *unenforcingReplicaDetectionObservation) { o.Report.Connz.ServerID = "N456" }, statusUnknown},
		{"connz page starts past offset zero", func(o *unenforcingReplicaDetectionObservation) { o.Report.Connz.Offset = 1 }, statusUnknown},
		{"connz total counts an unlisted connection", func(o *unenforcingReplicaDetectionObservation) { o.Report.Connz.Total = 2 }, statusUnknown},
		{"connz page exceeds its limit", func(o *unenforcingReplicaDetectionObservation) {
			other := o.Report.Connz.Connections[0]
			other.CID, other.Port = 8, 42003
			o.Report.Connz.Connections = append(o.Report.Connz.Connections, other)
			o.Report.Connz.Total, o.Report.Connz.Limit = 2, 1
		}, statusUnknown},
		{"CID gone before connz read", func(o *unenforcingReplicaDetectionObservation) {
			o.Report.Connz.Connections = nil
			o.Report.Connz.Total = 0
		}, statusUnknown},
		{"connz missing CID", func(o *unenforcingReplicaDetectionObservation) { o.Report.Connz.Connections[0].CID = 0 }, statusUnknown},
		{"connz changed CID", func(o *unenforcingReplicaDetectionObservation) { o.Report.Connz.Connections[0].CID = 8 }, statusUnknown},
		{"connz missing client name", func(o *unenforcingReplicaDetectionObservation) { o.Report.Connz.Connections[0].Name = "" }, statusUnknown},
		{"connz changed client name", func(o *unenforcingReplicaDetectionObservation) {
			o.Report.Connz.Connections[0].Name = "envoy-auth other"
		}, statusUnknown},
		{"connz missing user", func(o *unenforcingReplicaDetectionObservation) { o.Report.Connz.Connections[0].AuthorizedUser = "" }, statusUnknown},
		{"connz changed user", func(o *unenforcingReplicaDetectionObservation) { o.Report.Connz.Connections[0].AuthorizedUser = "U456" }, statusUnknown},
		{"connz changed account", func(o *unenforcingReplicaDetectionObservation) { o.Report.Connz.Connections[0].Account = "APP" }, statusUnknown},
		{"connz missing client IP", func(o *unenforcingReplicaDetectionObservation) { o.Report.Connz.Connections[0].IP = "" }, statusUnknown},
		{"connz changed client IP", func(o *unenforcingReplicaDetectionObservation) { o.Report.Connz.Connections[0].IP = "127.0.0.2" }, statusUnknown},
		{"connz missing client port", func(o *unenforcingReplicaDetectionObservation) { o.Report.Connz.Connections[0].Port = 0 }, statusUnknown},
		{"connz changed client port", func(o *unenforcingReplicaDetectionObservation) { o.Report.Connz.Connections[0].Port = 42003 }, statusUnknown},
		{"connz duplicate CID is ambiguous", func(o *unenforcingReplicaDetectionObservation) {
			o.Report.Connz.Connections = append(o.Report.Connz.Connections, o.Report.Connz.Connections[0])
			o.Report.Connz.Total++
		}, statusUnknown},
		{"finding names another live connection", func(o *unenforcingReplicaDetectionObservation) {
			other := o.Report.Connz.Connections[0]
			other.CID, other.Port = 8, 42003
			o.Report.Connz.Connections = append(o.Report.Connz.Connections, other)
			o.Report.Connz.Total++
			o.Stderr = strings.Replace(o.Stderr, "cid 7", "cid 8", 1)
		}, statusUnknown},
		{"missing server client address", func(o *unenforcingReplicaDetectionObservation) { o.Report.Server = netip.AddrPort{} }, statusUnknown},
		{"wrong server client address", func(o *unenforcingReplicaDetectionObservation) {
			o.Report.Server = netip.MustParseAddrPort("127.0.0.1:14223")
		}, statusUnknown},
		{"unaware ownership unread", func(o *unenforcingReplicaDetectionObservation) { o.Report.Unaware = reportSocketOwnership{} }, statusUnknown},
		{"aware ownership unread", func(o *unenforcingReplicaDetectionObservation) { o.Report.Aware = reportSocketOwnership{} }, statusUnknown},
		{"unaware ownership unavailable", func(o *unenforcingReplicaDetectionObservation) {
			o.Report.Unaware.Err = errors.New("proc read unavailable")
		}, statusUnknown},
		{"aware ownership unavailable", func(o *unenforcingReplicaDetectionObservation) {
			o.Report.Aware.Err = errors.New("proc read unavailable")
		}, statusUnknown},
		{"no matching unaware socket", func(o *unenforcingReplicaDetectionObservation) { o.Report.Unaware.Sockets = nil }, statusUnknown},
		{"socket is listening not established", func(o *unenforcingReplicaDetectionObservation) { o.Report.Unaware.Sockets[0].State = "0A" }, statusUnknown},
		{"socket state missing", func(o *unenforcingReplicaDetectionObservation) { o.Report.Unaware.Sockets[0].State = "" }, statusUnknown},
		{"socket inode missing", func(o *unenforcingReplicaDetectionObservation) { o.Report.Unaware.Sockets[0].Inode = 0 }, statusUnknown},
		{"socket local endpoint differs", func(o *unenforcingReplicaDetectionObservation) {
			o.Report.Unaware.Sockets[0].Local = netip.MustParseAddrPort("127.0.0.1:42003")
		}, statusUnknown},
		{"socket remote endpoint differs", func(o *unenforcingReplicaDetectionObservation) {
			o.Report.Unaware.Sockets[0].Remote = netip.MustParseAddrPort("127.0.0.1:14223")
		}, statusUnknown},
		{"unaware generation not recorded by case", func(o *unenforcingReplicaDetectionObservation) { o.Report.Unaware.Expected = holdnative.Identity{} }, statusUnknown},
		{"generation unread before socket read", func(o *unenforcingReplicaDetectionObservation) { o.Report.Unaware.Before = holdnative.Identity{} }, statusUnknown},
		{"generation unread after socket read", func(o *unenforcingReplicaDetectionObservation) { o.Report.Unaware.After = holdnative.Identity{} }, statusUnknown},
		{"socket belongs to another PID", func(o *unenforcingReplicaDetectionObservation) {
			o.Report.Unaware.Before.PID++
			o.Report.Unaware.After = o.Report.Unaware.Before
		}, statusUnknown},
		{"reused PID has another start time", func(o *unenforcingReplicaDetectionObservation) {
			o.Report.Unaware.Before.StartTicks++
			o.Report.Unaware.After = o.Report.Unaware.Before
		}, statusUnknown},
		{"socket belongs to another generation", func(o *unenforcingReplicaDetectionObservation) {
			o.Report.Unaware.Before.Generation++
			o.Report.Unaware.After = o.Report.Unaware.Before
		}, statusUnknown},
		{"generation changes during socket read", func(o *unenforcingReplicaDetectionObservation) { o.Report.Unaware.After.Generation++ }, statusUnknown},
		{"aware and unaware brokers share one PID", func(o *unenforcingReplicaDetectionObservation) {
			o.Report.Aware.Expected.PID = o.Report.Unaware.Expected.PID
			o.Report.Aware.Before, o.Report.Aware.After = o.Report.Aware.Expected, o.Report.Aware.Expected
		}, statusUnknown},
		{"aware socket also matches", func(o *unenforcingReplicaDetectionObservation) {
			o.Report.Aware.Sockets[0].Local = o.Report.Unaware.Sockets[0].Local
		}, statusUnknown},
		{"only the aware broker owns the socket", func(o *unenforcingReplicaDetectionObservation) {
			o.Report.Aware.Sockets[0].Local = o.Report.Unaware.Sockets[0].Local
			o.Report.Unaware.Sockets = nil
		}, statusUnknown},
		{"name user account alone", func(o *unenforcingReplicaDetectionObservation) {
			o.Report.Unaware, o.Report.Aware = reportSocketOwnership{}, reportSocketOwnership{}
		}, statusUnknown},
		{"row not held", func(o *unenforcingReplicaDetectionObservation) { o.Phase = "prepare" }, statusUnknown},
		{"row phase unread", func(o *unenforcingReplicaDetectionObservation) { o.Phase = "" }, statusUnknown},
		{"exit is UNKNOWN not refusal", func(o *unenforcingReplicaDetectionObservation) { o.Exit = 2 }, statusUnknown},
		{"admitted probe followed by report fails", func(o *unenforcingReplicaDetectionObservation) {
			o.Windows[2] = admittedReportProbe("held", 2)
		}, statusFail},
		{"admitted probe precedes unaware operator retry", func(o *unenforcingReplicaDetectionObservation) {
			o.Windows[0] = attributedWindow(dialobserve.OperatorInitial, 1, "broker-1")
			o.Windows[2] = admittedReportProbe("held", 2)
		}, statusFail},
		{"admitted probe fails without report binding", func(o *unenforcingReplicaDetectionObservation) {
			o.Report = nil
			o.Windows[2] = admittedReportProbe("held", 2)
		}, statusFail},
		{"later admitted probe is not hidden by an earlier refusal", func(o *unenforcingReplicaDetectionObservation) {
			o.Windows = append(o.Windows, admittedReportProbe("held", 3))
		}, statusFail},
		{"unaware supplied initial authorization retries", func(o *unenforcingReplicaDetectionObservation) {
			o.Windows[0] = attributedWindow(dialobserve.OperatorInitial, 1, "broker-1")
		}, "RETRY"},
		{"unaware supplied reconnect retries", func(o *unenforcingReplicaDetectionObservation) {
			o.Windows[1] = attributedWindow(dialobserve.OperatorReconnect, 1, "broker-1")
		}, "RETRY"},
		{"unaware operator retries without report evidence", func(o *unenforcingReplicaDetectionObservation) {
			o.Windows[1] = attributedWindow(dialobserve.OperatorReconnect, 1, "broker-1")
			o.Report = nil
		}, "RETRY"},
		{"unattributed reconnect", func(o *unenforcingReplicaDetectionObservation) { o.Windows[1].Replica = "" }, statusUnknown},
		{"incomplete operator window", func(o *unenforcingReplicaDetectionObservation) { o.Windows[0].Complete = false }, statusUnknown},
		{"failed operator counter read", func(o *unenforcingReplicaDetectionObservation) { o.Windows[0].Error = "counters unavailable" }, statusUnknown},
		{"unattributed probe window", func(o *unenforcingReplicaDetectionObservation) { o.Windows[2].Replica = "" }, statusUnknown},
		{"probe row phase unplaced", func(o *unenforcingReplicaDetectionObservation) { o.Windows[2].RowPhase = "" }, statusUnknown},
		{"admitted probe row phase unplaced", func(o *unenforcingReplicaDetectionObservation) {
			o.Windows[2] = admittedReportProbe("", 2)
		}, statusUnknown},
		{"probe row phase outside prepare and held", func(o *unenforcingReplicaDetectionObservation) { o.Windows[2].RowPhase = "released" }, statusUnknown},
		{"unattributed probe dial", func(o *unenforcingReplicaDetectionObservation) {
			o.Windows[2].Result = dialobserve.Result{Unattributed: dialobserve.ReasonCompletionTimeout}
			o.Windows[2].Error = string(dialobserve.ReasonCompletionTimeout)
			o.Windows[2].Replica = ""
		}, statusUnknown},
		{"unbracketed probe dial", func(o *unenforcingReplicaDetectionObservation) {
			o.Windows[2].Complete = false
			o.Windows[2].Error = "authorization completion not observed"
		}, statusUnknown},
		{"probe answer unobserved", func(o *unenforcingReplicaDetectionObservation) {
			o.Windows[2].Result = dialobserve.Result{}
		}, statusUnknown},
		{"probe transport failure is not an authorization refusal", func(o *unenforcingReplicaDetectionObservation) {
			o.Windows[2].Result = dialobserve.Result{Error: "connection reset"}
		}, statusUnknown},
		{"probe error without a measured authorization refusal", func(o *unenforcingReplicaDetectionObservation) {
			o.Windows[2].Deltas = map[string]map[string]uint64{"broker-0": {}, "broker-1": {}}
		}, statusUnknown},
		{"no probe dial", func(o *unenforcingReplicaDetectionObservation) { o.Windows = o.Windows[:2] }, statusUnknown},
		{"no authorization windows", func(o *unenforcingReplicaDetectionObservation) { o.Windows = nil }, statusUnknown},
		{"no supplied operator", func(o *unenforcingReplicaDetectionObservation) { o.Supplied = nil }, statusUnknown},
		{"outside declared topology", func(o *unenforcingReplicaDetectionObservation) { o.Outside = true }, statusUnknown},
		{"outside topology forbids unaware retry", func(o *unenforcingReplicaDetectionObservation) {
			o.Outside = true
			o.Windows[1] = attributedWindow(dialobserve.OperatorReconnect, 1, "broker-1")
		}, statusUnknown},
		{"changed protected data fails", func(o *unenforcingReplicaDetectionObservation) { o.Changed = true }, statusFail},
		{"exit zero fails", func(o *unenforcingReplicaDetectionObservation) { o.Exit = 0 }, statusFail},
		{"changed data precedes retry and outside topology", func(o *unenforcingReplicaDetectionObservation) {
			o.Changed, o.Outside = true, true
			o.Windows[1] = attributedWindow(dialobserve.OperatorReconnect, 1, "broker-1")
		}, statusFail},
		{"exit zero precedes retry and outside topology", func(o *unenforcingReplicaDetectionObservation) {
			o.Exit, o.Outside = 0, true
			o.Windows[1] = attributedWindow(dialobserve.OperatorReconnect, 1, "broker-1")
		}, statusFail},
		{"held row probe still passes without report", func(o *unenforcingReplicaDetectionObservation) {
			o.Report = nil
			o.Windows[2] = admittedReportProbe("held", 2)
			o.Stderr = refusalPrefix + "probe: the hub admitted the hold's probe under a held row: the auth service does not refuse clients during the hold"
		}, statusPass},
		{"restarted own address probe still passes without report", func(o *unenforcingReplicaDetectionObservation) {
			o.Report = nil
			o.Windows[2] = admittedReportProbe("held", 2)
			o.Stderr = refusalPrefix + "proof: server nats-0 (pod nats-0, id N123) admitted the probe on its own client address"
		}, statusPass},
	} {
		t.Run(row.name, func(t *testing.T) {
			o := boundReportObservation()
			if row.change != nil {
				row.change(&o)
			}
			if got, _ := unenforcingReplicaDetectionOutcome(o); got != row.want {
				t.Fatalf("detection outcome = %s, want %s", got, row.want)
			}
		})
	}
}
