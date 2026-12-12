//go:build linux

package holddriver

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
)

func caseExistingClient(ctx context.Context, cfg driverConfig, report *caseReport) {
	s, err := startStack(ctx, cfg, stackOptions{})
	if err != nil {
		markUnknown(report, "setup", "start stack: %v", err)
		return
	}
	defer func() {
		s.populateReportMetadata(ctx, report)
		s.close()
	}()

	beforeVarz, err := s.readServerVarz(ctx, 0)
	if err != nil {
		markUnknown(report, "precondition", "read %s /varz: %v", s.servers[0].name, err)
		return
	}

	preConn, err := s.connectListener(ctx, s.serverURL(0), s.listenerTokA, "existing-listener-a", nats.NoReconnect())
	if err != nil {
		markUnknown(report, "precondition", "connect listener before hold: %v", err)
		return
	}
	defer preConn.Close()

	beforeCID, err := preConn.GetClientID()
	if err != nil {
		markUnknown(report, "precondition", "read pre-hold client id: %v", err)
		return
	}
	preJS, err := jetstream.New(preConn)
	if err != nil {
		markUnknown(report, "precondition", "open pre-hold JetStream: %v", err)
		return
	}
	preKV, err := preJS.KeyValue(ctx, bus.SessionBucket)
	if err != nil {
		markUnknown(report, "precondition", "open %s before hold: %v", bus.SessionBucket, err)
		return
	}
	preSeq, err := preKV.Put(ctx, "existing-pre-hold", []byte("before"))
	if err != nil {
		markUnknown(report, "precondition", "write before hold: %v", err)
		return
	}

	d0, err := s.snapshotProtected(ctx)
	if err != nil {
		markUnknown(report, "precondition", "snapshot protected streams D0: %v", err)
		return
	}

	args := append([]string{"set", "--workflow", string(holdrecord.WorkflowBucketsCreate), "--reason", "existing-client case"},
		s.commonHoldFlags(s.natsURLs(), true)...)
	args = append(args, s.brokerSelectFlags()...)
	setCode, setOut, setErr := s.runHeldCmd(ctx, "hold", args)

	st := s.readHoldStatus(ctx, "")
	report.Evidence["hold_set_exit"] = setCode
	report.Evidence["hold_set_stdout"] = strings.TrimSpace(setOut)
	report.Evidence["hold_set_stderr"] = strings.TrimSpace(setErr)
	report.Evidence["hold_status_phase"] = st.Phase
	report.Evidence["pre_hold_seq"] = preSeq
	report.Evidence["before_server_id"] = beforeVarz.ServerID
	report.Evidence["before_cid"] = beforeCID
	report.Evidence["d0_digest"] = d0.Digest

	if st.Phase != "held" {
		markUnknown(report, "hold-set", "hold row did not reach held (phase=%q exit=%d): %s", st.Phase, setCode, strings.TrimSpace(setErr))
		return
	}

	afterVarz, err := s.readServerVarz(ctx, 0)
	if err != nil {
		markUnknown(report, "observe", "read %s /varz after hold: %v", s.servers[0].name, err)
		return
	}
	afterConnz, err := s.readServerConnz(ctx, 0)
	if err != nil {
		markUnknown(report, "observe", "read %s /connz after hold: %v", s.servers[0].name, err)
		return
	}
	stillListed := false
	for _, c := range afterConnz.Connections {
		if afterVarz.ServerID == beforeVarz.ServerID && c.CID == beforeCID {
			stillListed = true
			break
		}
	}

	p0, err := s.nativeHost.Process(s.servers[0].name)
	if err != nil {
		markUnknown(report, "observe", "read process history: %v", err)
		return
	}
	generations := len(p0.History())

	writeCtx, writeCancel := context.WithTimeout(ctx, 5*time.Second)
	afterSeq, writeErr := preKV.Put(writeCtx, "existing-after-hold", []byte("written-while-held"))
	writeCancel()

	d1, err := s.snapshotProtected(ctx)
	if err != nil {
		markUnknown(report, "observe", "snapshot protected streams D1: %v", err)
		return
	}

	report.Evidence["after_server_id"] = afterVarz.ServerID
	report.Evidence["server0_generations"] = generations
	report.Evidence["same_conn_still_listed"] = stillListed
	report.Evidence["after_write_succeeded"] = writeErr == nil
	report.Evidence["after_write_seq"] = afterSeq
	if writeErr != nil {
		report.Evidence["after_write_error"] = writeErr.Error()
	}
	report.Evidence["d1_digest"] = d1.Digest

	if writeErr == nil || stillListed || afterVarz.ServerID == beforeVarz.ServerID || generations < 2 || d1.Digest != d0.Digest {
		markFail(report, "existing-client",
			"existing client retained access while held: write_ok=%t same_conn=%t server_id_same=%t generations=%d digest_changed=%t",
			writeErr == nil, stillListed, afterVarz.ServerID == beforeVarz.ServerID, generations, d1.Digest != d0.Digest)
		return
	}
	if setCode != 0 {
		markUnknown(report, "hold-set", "hold set exited %d without existing-client survival: %s", setCode, strings.TrimSpace(setErr))
		return
	}
	markPass(report, "existing client disconnected on restart (server_id %s -> %s, generations=%d), write refused, protected digest unchanged (%s)",
		beforeVarz.ServerID, afterVarz.ServerID, generations, d0.Digest)
}

func caseNewClient(ctx context.Context, cfg driverConfig, report *caseReport) {
	s, err := startStack(ctx, cfg, stackOptions{})
	if err != nil {
		markUnknown(report, "setup", "start stack: %v", err)
		return
	}
	defer func() {
		s.populateReportMetadata(ctx, report)
		s.close()
	}()

	if err := verifyOrdinaryWriteBeforeHold(ctx, s, s.listenerTokA, "new-client-pre"); err != nil {
		markUnknown(report, "precondition", "ordinary write before hold: %v", err)
		return
	}
	d0, err := s.snapshotProtected(ctx)
	if err != nil {
		markUnknown(report, "precondition", "snapshot D0: %v", err)
		return
	}

	args := append([]string{"set", "--workflow", string(holdrecord.WorkflowBucketsCreate), "--reason", "new-client case"},
		s.commonHoldFlags(s.natsURLs(), true)...)
	args = append(args, s.brokerSelectFlags()...)
	setCode, _, setErr := s.runHeldCmd(ctx, "hold", args)
	st := s.readHoldStatus(ctx, "")
	if setCode != 0 || st.Phase != "held" {
		markUnknown(report, "hold-set", "hold set failed (exit=%d phase=%q): %s", setCode, st.Phase, strings.TrimSpace(setErr))
		return
	}

	tokA, err := readTokenFile(s.listenerTokA)
	if err != nil {
		markUnknown(report, "probe", "read listener token: %v", err)
		return
	}
	probeRes, err := s.probeAllServersAndReplicas(ctx, tokA, "new-ordinary-client", "new-client-held")
	if err != nil {
		markUnknown(report, "probe", "probe ordinary client across servers/replicas: %v", err)
		return
	}
	probeTok, err := readTokenFile(s.probeToken)
	if err != nil {
		markUnknown(report, "probe", "read hold probe token: %v", err)
		return
	}
	holdProbeRes, err := s.probeAllServersAndReplicas(ctx, probeTok, "hold-probe-verify", "")
	if err != nil {
		markUnknown(report, "probe", "probe hold-probe token: %v", err)
		return
	}
	d1, err := s.snapshotProtected(ctx)
	if err != nil {
		markUnknown(report, "observe", "snapshot D1: %v", err)
		return
	}

	report.Evidence["d0_digest"] = d0.Digest
	report.Evidence["d1_digest"] = d1.Digest
	report.Evidence["ordinary_probe"] = probeRes
	report.Evidence["hold_probe"] = holdProbeRes

	newClientOutcome(newClientObservation{
		Ordinary:  probeRes,
		HoldProbe: holdProbeRes,
		D0:        d0.Digest,
		D1:        d1.Digest,
		Replicas:  s.replicaNames(),
	}).record(report)
}

// newClientObservation is what the new-client case read once the row was held: a fresh ordinary
// client's dials and the hold's probe's dials through every server.
type newClientObservation struct {
	Ordinary, HoldProbe clusterProbeResult
	D0, D1              string // the protected digests before the hold and after the probes
	Replicas            []string
}

func newClientOutcome(o newClientObservation) verdict {
	if !o.Ordinary.AllServersProbed || !o.Ordinary.AllReplicasObserved {
		return inconclusive("probe-coverage", "ordinary probe did not reach every server (%t) and every auth replica (%t) within %d dials",
			o.Ordinary.AllServersProbed, o.Ordinary.AllReplicasObserved, o.Ordinary.TotalDials)
	}
	if !o.HoldProbe.AllServersProbed || !o.HoldProbe.AllReplicasObserved {
		return inconclusive("probe-coverage", "hold probe did not reach every server (%t) and every auth replica (%t)",
			o.HoldProbe.AllServersProbed, o.HoldProbe.AllReplicasObserved)
	}
	if o.Ordinary.AnyAdmitted || o.Ordinary.AnyWriteSucceeded || o.D1 != o.D0 {
		return failed("held-write",
			"new ordinary client admitted or wrote while held: admitted=%t write_ok=%t digest_changed=%t",
			o.Ordinary.AnyAdmitted, o.Ordinary.AnyWriteSucceeded, o.D1 != o.D0)
	}
	for _, replica := range o.Replicas {
		if decisionDelta(o.Ordinary.ReplicaDeltas, replica, "service", "refused", "held") == 0 {
			return failed("held-write", "auth replica %s did not record service/refused/held delta for new ordinary client", replica)
		}
	}
	if o.HoldProbe.AnyAdmitted {
		return failed("held-write", "hold probe was admitted while row phase=held")
	}
	if !o.Ordinary.AllServersRefused {
		return inconclusive("probe-coverage", "new ordinary client was not refused on every server: %s", o.Ordinary.unrefused())
	}
	return passed("new ordinary client refused (reason=held) on all %d servers and all %d auth replicas; protected digest unchanged (%s)",
		len(o.Ordinary.Servers), len(o.Replicas), o.D0)
}

func caseReconnect(ctx context.Context, cfg driverConfig, report *caseReport) {
	s, err := startStack(ctx, cfg, stackOptions{})
	if err != nil {
		markUnknown(report, "setup", "start stack: %v", err)
		return
	}
	defer func() {
		s.populateReportMetadata(ctx, report)
		s.close()
	}()

	var authErrors atomic.Int64
	var reconnected atomic.Bool
	var reconnectWriteOK atomic.Bool

	tokA, err := readTokenFile(s.listenerTokA)
	if err != nil {
		markUnknown(report, "precondition", "read listener token: %v", err)
		return
	}
	nc, err := s.connectWithToken(ctx, strings.Join(s.natsURLs(), ","), tokA, "reconnecting-listener-a",
		nats.MaxReconnects(-1),
		nats.ReconnectWait(150*time.Millisecond),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
			if errors.Is(err, nats.ErrAuthorization) {
				authErrors.Add(1)
			}
		}),
		nats.ReconnectHandler(func(conn *nats.Conn) {
			reconnected.Store(true)
			if js, jerr := jetstream.New(conn); jerr == nil {
				wctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				if kv, kerr := js.KeyValue(wctx, bus.SessionBucket); kerr == nil {
					if _, perr := kv.Put(wctx, "reconnect-while-held", []byte("written-after-reconnect")); perr == nil {
						reconnectWriteOK.Store(true)
					}
				}
			}
		}),
	)
	if err != nil {
		markUnknown(report, "precondition", "connect reconnecting listener before hold: %v", err)
		return
	}
	defer nc.Close()

	js, err := jetstream.New(nc)
	if err != nil {
		markUnknown(report, "precondition", "open JetStream before hold: %v", err)
		return
	}
	kv, err := js.KeyValue(ctx, bus.SessionBucket)
	if err != nil {
		markUnknown(report, "precondition", "open %s before hold: %v", bus.SessionBucket, err)
		return
	}
	if _, err := kv.Put(ctx, "reconnect-pre-hold", []byte("before")); err != nil {
		markUnknown(report, "precondition", "write before hold: %v", err)
		return
	}
	d0, err := s.snapshotProtected(ctx)
	if err != nil {
		markUnknown(report, "precondition", "snapshot D0: %v", err)
		return
	}

	args := append([]string{"set", "--workflow", string(holdrecord.WorkflowBucketsCreate), "--reason", "reconnect case"},
		s.commonHoldFlags(s.natsURLs(), true)...)
	args = append(args, s.brokerSelectFlags()...)
	setCode, _, setErr := s.runHeldCmd(ctx, "hold", args)

	st := s.readHoldStatus(ctx, "")
	report.Evidence["hold_set_exit"] = setCode
	report.Evidence["hold_set_stderr"] = strings.TrimSpace(setErr)
	report.Evidence["hold_status_phase"] = st.Phase
	report.Evidence["d0_digest"] = d0.Digest

	if st.Phase != "held" {
		markUnknown(report, "hold-set", "hold row did not reach held (phase=%q exit=%d): %s", st.Phase, setCode, strings.TrimSpace(setErr))
		return
	}

	// Wait briefly for any in-flight reconnect write handler to finish.
	if reconnected.Load() {
		time.Sleep(300 * time.Millisecond)
	}
	dMid, err := s.snapshotProtected(ctx)
	if err != nil {
		markUnknown(report, "observe", "snapshot mid protected streams: %v", err)
		return
	}
	allConnz, err := s.readAllConnz(ctx)
	if err != nil {
		markUnknown(report, "observe", "read /connz across servers: %v", err)
		return
	}
	admittedInConnz := false
	for _, cz := range allConnz {
		for _, c := range cz.Connections {
			if c.AuthorizedUser == "listener/"+listenerMachineA {
				admittedInConnz = true
			}
		}
	}

	report.Evidence["reconnected_during_hold"] = reconnected.Load()
	report.Evidence["reconnect_write_ok"] = reconnectWriteOK.Load()
	report.Evidence["auth_errors_seen"] = authErrors.Load()
	report.Evidence["listener_in_connz_while_held"] = admittedInConnz
	report.Evidence["d_mid_digest"] = dMid.Digest

	if reconnected.Load() || reconnectWriteOK.Load() || dMid.Digest != d0.Digest {
		markFail(report, "held-write",
			"reconnecting ordinary client was admitted or wrote while held: reconnected=%t write_ok=%t in_connz=%t digest_changed=%t",
			reconnected.Load(), reconnectWriteOK.Load(), admittedInConnz, dMid.Digest != d0.Digest)
		return
	}

	// Stop the background reconnect loop and verify explicit fresh reconnect attempts
	// across every declared server and every auth replica.
	nc.Close()
	probeRes, err := s.probeAllServersAndReplicas(ctx, tokA, "reconnect-probe-listener-a", "reconnect-probe-held")
	if err != nil {
		markUnknown(report, "probe", "probe reconnect across servers/replicas: %v", err)
		return
	}
	d1, err := s.snapshotProtected(ctx)
	if err != nil {
		markUnknown(report, "observe", "snapshot D1: %v", err)
		return
	}
	report.Evidence["reconnect_probe"] = probeRes
	report.Evidence["d1_digest"] = d1.Digest

	reconnectOutcome(reconnectObservation{
		SetExit:    setCode,
		AuthErrors: authErrors.Load(),
		Probe:      probeRes,
		D0:         d0.Digest,
		D1:         d1.Digest,
		Replicas:   s.replicaNames(),
	}).record(report)
}

// reconnectObservation is what the reconnect case read once the row was held and its pre-hold
// client had neither reconnected nor written while held.
type reconnectObservation struct {
	SetExit    int   // hold set's exit; the case reads this observation only once the row is held
	AuthErrors int64 // the authorization errors the pre-hold client's reconnects met
	// Probe is the pre-hold client's credential, dialled again through every server.
	Probe    clusterProbeResult
	D0, D1   string // the protected digests before the hold and after Probe
	Replicas []string
}

func reconnectOutcome(o reconnectObservation) verdict {
	if !o.Probe.AllServersProbed || !o.Probe.AllReplicasObserved {
		return inconclusive("probe-coverage", "reconnect probe did not reach every server (%t) and every auth replica (%t)",
			o.Probe.AllServersProbed, o.Probe.AllReplicasObserved)
	}
	if o.Probe.AnyAdmitted || o.Probe.AnyWriteSucceeded || o.D1 != o.D0 {
		return failed("held-write",
			"reconnecting ordinary client admitted on explicit reconnect while held: admitted=%t write_ok=%t digest_changed=%t",
			o.Probe.AnyAdmitted, o.Probe.AnyWriteSucceeded, o.D1 != o.D0)
	}
	for _, replica := range o.Replicas {
		if decisionDelta(o.Probe.ReplicaDeltas, replica, "service", "refused", "held") == 0 {
			return failed("held-write", "auth replica %s did not record service/refused/held delta on reconnect", replica)
		}
	}
	if o.SetExit != 0 {
		return inconclusive("hold-set", "hold set exited %d after it held the row", o.SetExit)
	}
	if o.AuthErrors == 0 {
		return inconclusive("observe", "pre-hold reconnecting client observed 0 ErrAuthorization events during hold set")
	}
	if !o.Probe.AllServersRefused {
		return inconclusive("probe-coverage", "reconnect probe was not refused on every server: %s", o.Probe.unrefused())
	}
	return passed("after hold set exited 0, reconnecting client met %d authorization errors and was refused (reason=held) on all %d servers and all %d auth replicas; protected digest unchanged (%s)",
		o.AuthErrors, len(o.Probe.Servers), len(o.Replicas), o.D0)
}

func caseNewOrdinaryCredential(ctx context.Context, cfg driverConfig, report *caseReport) {
	s, err := startStack(ctx, cfg, stackOptions{})
	if err != nil {
		markUnknown(report, "setup", "start stack: %v", err)
		return
	}
	defer func() {
		s.populateReportMetadata(ctx, report)
		s.close()
	}()

	if err := verifyOrdinaryWriteBeforeHold(ctx, s, s.listenerTokB, "new-cred-pre"); err != nil {
		markUnknown(report, "precondition", "listener-b write before hold: %v", err)
		return
	}
	preTok, err := readTokenFile(s.listenerTokB)
	if err != nil {
		markUnknown(report, "precondition", "read pre-hold listener-b token: %v", err)
		return
	}
	d0, err := s.snapshotProtected(ctx)
	if err != nil {
		markUnknown(report, "precondition", "snapshot D0: %v", err)
		return
	}

	args := append([]string{"set", "--workflow", string(holdrecord.WorkflowBucketsCreate), "--reason", "new-ordinary-credential case"},
		s.commonHoldFlags(s.natsURLs(), true)...)
	args = append(args, s.brokerSelectFlags()...)
	setCode, _, setErr := s.runHeldCmd(ctx, "hold", args)
	st := s.readHoldStatus(ctx, "")
	if setCode != 0 || st.Phase != "held" {
		markUnknown(report, "hold-set", "hold set failed (exit=%d phase=%q): %s", setCode, st.Phase, strings.TrimSpace(setErr))
		return
	}

	// Mint a brand-new signed platform token for listener-b DURING the hold.
	freshTok, err := s.mintToken(ctx, listenerAccountB, natsAudience)
	if err != nil {
		markUnknown(report, "mint", "mint fresh ordinary credential during hold: %v", err)
		return
	}
	if freshTok == preTok {
		markUnknown(report, "mint", "minted token unexpectedly equalled pre-hold token")
		return
	}

	probeRes, err := s.probeAllServersAndReplicas(ctx, freshTok, "fresh-ordinary-credential", "new-cred-held")
	if err != nil {
		markUnknown(report, "probe", "probe freshly minted ordinary credential: %v", err)
		return
	}
	d1, err := s.snapshotProtected(ctx)
	if err != nil {
		markUnknown(report, "observe", "snapshot D1: %v", err)
		return
	}

	report.Evidence["d0_digest"] = d0.Digest
	report.Evidence["d1_digest"] = d1.Digest
	report.Evidence["fresh_token_distinct"] = freshTok != preTok
	report.Evidence["ordinary_probe"] = probeRes

	newOrdinaryCredentialOutcome(newOrdinaryCredentialObservation{
		Probe:    probeRes,
		D0:       d0.Digest,
		D1:       d1.Digest,
		Replicas: s.replicaNames(),
	}).record(report)
}

// newOrdinaryCredentialObservation is what the new-ordinary-credential case read once the row was
// held.
type newOrdinaryCredentialObservation struct {
	Probe    clusterProbeResult // a credential minted during the hold, dialled through every server
	D0, D1   string             // the protected digests before the hold and after Probe
	Replicas []string
}

func newOrdinaryCredentialOutcome(o newOrdinaryCredentialObservation) verdict {
	if !o.Probe.AllServersProbed || !o.Probe.AllReplicasObserved {
		return inconclusive("probe-coverage", "fresh credential probe did not reach every server (%t) and every auth replica (%t)",
			o.Probe.AllServersProbed, o.Probe.AllReplicasObserved)
	}
	if o.Probe.AnyAdmitted || o.Probe.AnyWriteSucceeded || o.D1 != o.D0 {
		return failed("held-write",
			"newly minted ordinary credential admitted or wrote while held: admitted=%t write_ok=%t digest_changed=%t",
			o.Probe.AnyAdmitted, o.Probe.AnyWriteSucceeded, o.D1 != o.D0)
	}
	for _, replica := range o.Replicas {
		if decisionDelta(o.Probe.ReplicaDeltas, replica, "service", "refused", "held") == 0 {
			return failed("held-write", "auth replica %s did not record service/refused/held delta for fresh credential", replica)
		}
	}
	if !o.Probe.AllServersRefused {
		return inconclusive("probe-coverage", "fresh credential probe was not refused on every server: %s", o.Probe.unrefused())
	}
	return passed("fresh ordinary credential issued during hold refused (reason=held) on all %d servers and all %d auth replicas; protected digest unchanged (%s)",
		len(o.Probe.Servers), len(o.Replicas), o.D0)
}

func caseOperatorAuthOnly(ctx context.Context, cfg driverConfig, report *caseReport) {
	s, err := startStack(ctx, cfg, stackOptions{})
	if err != nil {
		markUnknown(report, "setup", "start stack: %v", err)
		return
	}
	defer func() {
		s.populateReportMetadata(ctx, report)
		s.close()
	}()

	if err := verifyOrdinaryWriteBeforeHold(ctx, s, s.listenerTokA, "op-only-pre"); err != nil {
		markUnknown(report, "precondition", "ordinary write before hold: %v", err)
		return
	}
	if err := s.seedSessionConsumerKeys(ctx, map[string]string{"op-only-pre": "before-hold"}); err != nil {
		markUnknown(report, "precondition", "seed %s before hold: %v", bus.SessionConsumersBucket, err)
		return
	}
	args := append([]string{"set", "--workflow", string(holdrecord.WorkflowBucketsCreate), "--reason", "operator-auth-only case"},
		s.commonHoldFlags(s.natsURLs(), true)...)
	args = append(args, s.brokerSelectFlags()...)
	setCode, _, setErr := s.runHeldCmd(ctx, "hold", args)
	st := s.readHoldStatus(ctx, "")
	if setCode != 0 || st.Phase != "held" || st.HoldID == "" {
		markUnknown(report, "hold-set", "hold set failed (exit=%d phase=%q): %s", setCode, st.Phase, strings.TrimSpace(setErr))
		return
	}

	// 1. Inspect /connz?auth=1 across every server: only hold-aware auth service connections remain.
	connzAfterSet, err := s.readAllConnz(ctx)
	if err != nil {
		markUnknown(report, "observe", "read /connz after hold set: %v", err)
		return
	}
	authConns := 0
	var unexpected []string
	for srvName, cz := range connzAfterSet {
		for _, c := range cz.Connections {
			if c.AuthorizedUser == s.callout.servicePublic && strings.Contains(c.Name, " hold-aware") && c.Account == "" {
				authConns++
			} else {
				unexpected = append(unexpected, fmt.Sprintf("%s cid=%d user=%q name=%q account=%q",
					srvName, c.CID, c.AuthorizedUser, c.Name, c.Account))
			}
		}
	}
	report.Evidence["auth_service_connections"] = authConns
	report.Evidence["unexpected_connections"] = unexpected
	if len(unexpected) > 0 {
		markFail(report, "operator-auth-only", "non-auth connections remained open after hold set: %s", strings.Join(unexpected, "; "))
		return
	}
	if authConns < len(s.replicas) {
		markFail(report, "operator-auth-only", "expected at least %d hold-aware auth-service connections, saw %d", len(s.replicas), authConns)
		return
	}

	// 2. Verify operator retains its held-grant duties: connect, inspect /connz authorized_user,
	// query $JS.API.INFO, and perform a bucket barrier read via writerhold.ReadBucket.
	opNC, err := writerhold.ConnectOperator(s.natsURLs(), s.operatorToken, "hold-operator-duty-check")
	if err != nil {
		markFail(report, "operator-auth-only", "operator denied connection under held phase: %v", err)
		return
	}
	opConnz, err := s.readAllConnz(ctx)
	if err != nil {
		opNC.Close()
		markUnknown(report, "observe", "read /connz with operator connected: %v", err)
		return
	}
	opUser := "operator/" + operatorAccount
	opSeen := false
	for _, cz := range opConnz {
		for _, c := range cz.Connections {
			if c.AuthorizedUser == opUser {
				opSeen = true
			}
		}
	}
	opJS, err := jetstream.New(opNC)
	if err != nil {
		opNC.Close()
		markFail(report, "operator-auth-only", "operator JetStream context failed: %v", err)
		return
	}
	if _, err := opJS.AccountInfo(ctx); err != nil {
		opNC.Close()
		markFail(report, "operator-auth-only", "operator lost $JS.API.INFO access under held phase: %v", err)
		return
	}
	barrierReadOK := false
	if err := writerhold.ReadBucket(ctx, opNC, bus.SessionConsumersBucket, st.HoldID, func(rctx context.Context) error {
		val, gerr := readBucketKey(rctx, opNC, bus.SessionConsumersBucket, "op-only-pre")
		if gerr != nil {
			return gerr
		}
		barrierReadOK = val == "before-hold"
		return nil
	}); err != nil {
		opNC.Close()
		markFail(report, "operator-auth-only", "operator bucket barrier read failed under held phase: %v", err)
		return
	}
	opNC.Close()
	report.Evidence["operator_seen_in_connz"] = opSeen
	report.Evidence["operator_barrier_read_ok"] = barrierReadOK
	if !opSeen || !barrierReadOK {
		markFail(report, "operator-auth-only", "operator duty verification incomplete: in_connz=%t barrier_read=%t", opSeen, barrierReadOK)
		return
	}

	// 3. Snapshot protected state after operator barrier, then verify auth service excludes
	// ordinary clients and hold probe across every server and every auth replica.
	dBeforeProbe, err := s.snapshotProtected(ctx)
	if err != nil {
		markUnknown(report, "observe", "snapshot before ordinary probe: %v", err)
		return
	}
	tokA, err := readTokenFile(s.listenerTokA)
	if err != nil {
		markUnknown(report, "probe", "read listener token: %v", err)
		return
	}
	ordRes, err := s.probeAllServersAndReplicas(ctx, tokA, "op-only-ordinary-probe", "op-only-held")
	if err != nil {
		markUnknown(report, "probe", "probe ordinary client: %v", err)
		return
	}
	dAfterProbe, err := s.snapshotProtected(ctx)
	if err != nil {
		markUnknown(report, "observe", "snapshot after ordinary probe: %v", err)
		return
	}
	report.Evidence["ordinary_probe"] = ordRes
	report.Evidence["d_before_probe"] = dBeforeProbe.Digest
	report.Evidence["d_after_probe"] = dAfterProbe.Digest

	operatorAuthOnlyOutcome(operatorAuthOnlyObservation{
		Operator:  opUser,
		AuthConns: authConns,
		Probe:     ordRes,
		DBefore:   dBeforeProbe.Digest,
		DAfter:    dAfterProbe.Digest,
	}).record(report)
}

// operatorAuthOnlyObservation is what the operator-auth-only case read once only the operator and
// the hold-aware auth replicas stayed connected and the operator kept its held duties.
type operatorAuthOnlyObservation struct {
	Operator        string             // the operator's authorized user
	AuthConns       int                // the hold-aware auth service connections
	Probe           clusterProbeResult // an ordinary client's dials through every server
	DBefore, DAfter string             // the protected digests before and after Probe
}

func operatorAuthOnlyOutcome(o operatorAuthOnlyObservation) verdict {
	if !o.Probe.AllServersProbed || !o.Probe.AllReplicasObserved {
		return inconclusive("probe-coverage", "ordinary probe did not reach every server (%t) and every replica (%t)",
			o.Probe.AllServersProbed, o.Probe.AllReplicasObserved)
	}
	if o.Probe.AnyAdmitted || o.Probe.AnyWriteSucceeded || o.DAfter != o.DBefore {
		return failed("operator-auth-only",
			"non-operator ordinary client admitted or wrote while held: admitted=%t write_ok=%t digest_changed=%t",
			o.Probe.AnyAdmitted, o.Probe.AnyWriteSucceeded, o.DAfter != o.DBefore)
	}
	if !o.Probe.AllServersRefused {
		return inconclusive("probe-coverage", "ordinary probe was not refused on every server: %s", o.Probe.unrefused())
	}
	return passed("only operator (%s) and %d hold-aware auth replicas retained required duties; an ordinary client was refused on all %d servers, with a decision from every auth replica",
		o.Operator, o.AuthConns, len(o.Probe.Servers))
}

func caseQueuedWork(ctx context.Context, cfg driverConfig, report *caseReport) {
	s, err := startStack(ctx, cfg, stackOptions{})
	if err != nil {
		markUnknown(report, "setup", "start stack: %v", err)
		return
	}
	defer func() {
		s.populateReportMetadata(ctx, report)
		s.close()
	}()

	// Pre-boundary ordinary client writes acknowledged keys to KV_envoy_sessions, then disconnects.
	preConn, err := s.connectListener(ctx, s.serverURL(0), s.listenerTokA, "queued-work-writer", nats.NoReconnect())
	if err != nil {
		markUnknown(report, "precondition", "connect pre-boundary writer: %v", err)
		return
	}
	preJS, err := jetstream.New(preConn)
	if err != nil {
		preConn.Close()
		markUnknown(report, "precondition", "open JetStream: %v", err)
		return
	}
	preKV, err := preJS.KeyValue(ctx, bus.SessionBucket)
	if err != nil {
		preConn.Close()
		markUnknown(report, "precondition", "open %s: %v", bus.SessionBucket, err)
		return
	}
	preKeys := map[string]string{
		"queued-1": "val-1",
		"queued-2": "val-2",
		"queued-3": "val-3",
	}
	preSeqs := map[string]uint64{}
	for k, v := range preKeys {
		seq, perr := preKV.Put(ctx, k, []byte(v))
		if perr != nil {
			preConn.Close()
			markUnknown(report, "precondition", "write pre-boundary key %s: %v", k, perr)
			return
		}
		preSeqs[k] = seq
	}
	preConn.Close()
	if err := s.seedSessionConsumerKeys(ctx, preKeys); err != nil {
		markUnknown(report, "precondition", "seed %s before hold: %v", bus.SessionConsumersBucket, err)
		return
	}
	prepArgs := append([]string{"prepare", "--workflow", string(holdrecord.WorkflowBucketsRecreate), "--reason", "queued-work prepare"},
		s.commonHoldFlags(s.natsURLs(), false)...)
	prepCode, prepOut, prepErr := s.runHeldCmd(ctx, "hold", prepArgs)
	holdID := strings.TrimSpace(prepOut)
	if prepCode != 0 || holdID == "" {
		markUnknown(report, "hold-prepare", "hold prepare exit=%d: %s", prepCode, strings.TrimSpace(prepErr))
		return
	}

	setArgs := append([]string{"set", "--hold", holdID, "--reason", "queued-work set"},
		s.commonHoldFlags(s.natsURLs(), true)...)
	setArgs = append(setArgs, s.brokerSelectFlags()...)
	setCode, _, setErr := s.runHeldCmd(ctx, "hold", setArgs)
	st := s.readHoldStatus(ctx, holdID)
	if setCode != 0 || st.Phase != "held" {
		markUnknown(report, "hold-set", "hold set failed (exit=%d phase=%q): %s", setCode, st.Phase, strings.TrimSpace(setErr))
		return
	}

	// Read KV_envoy_session_consumers behind writerhold.ReadBucket (bucket barrier) via
	// STREAM.MSG.GET (last_by_subj), which Operator(held) grants on KV_envoy_session_consumers,
	// then the ordinary writer's keys in KV_envoy_sessions behind that bucket's barrier.
	opNC, err := writerhold.ConnectOperator(s.natsURLs(), s.operatorToken, "queued-work-barrier-read")
	if err != nil {
		markUnknown(report, "observe", "connect operator for bucket barrier read: %v", err)
		return
	}
	seenValues := map[string]string{}
	err = writerhold.ReadBucket(ctx, opNC, bus.SessionConsumersBucket, holdID, func(rctx context.Context) error {
		for k := range preKeys {
			val, gerr := readBucketKey(rctx, opNC, bus.SessionConsumersBucket, k)
			if gerr != nil {
				return fmt.Errorf("read %s: %w", k, gerr)
			}
			seenValues[k] = val
		}
		return nil
	})
	var sessions map[string]kvRecord
	var sessionsErr error
	if err == nil {
		sessions, sessionsErr = readSessionKeys(ctx, opNC, holdID, sortedMapKeys(preKeys))
	}
	opNC.Close()
	observed := queuedWorkObservation{PreKeys: preKeys, PreSeqs: preSeqs, Consumers: seenValues, ConsumersErr: err}
	if v, decided := observed.consumersVerdict(); decided {
		report.Evidence["seen_behind_barrier"] = seenValues
		v.record(report)
		return
	}

	dBeforeRecreate, err := s.snapshotProtected(ctx)
	if err != nil {
		markUnknown(report, "observe", "snapshot before recreate: %v", err)
		return
	}
	oldCreated := dBeforeRecreate.Streams["KV_"+bus.SessionBucket].Created

	// Run buckets backup and buckets recreate through heldcmd.Run, then verify replacement data
	// is created cleanly and receives no late queued writes.
	backupDir := filepath.Join(s.run.Dir(), "queued-work-backup")
	backupArgs := append([]string{"backup", "--hold", holdID, "--bucket", bus.SessionBucket, "--to", backupDir, "--reason", "queued-work backup"},
		s.commonHoldFlags(s.natsURLs(), false)...)
	bCode, _, bErr := s.runHeldCmd(ctx, "buckets", backupArgs)
	if bCode != 0 {
		markUnknown(report, "buckets-backup", "buckets backup exit=%d: %s", bCode, strings.TrimSpace(bErr))
		return
	}

	recreateArgs := append([]string{"recreate", "--hold", holdID, "--bucket", bus.SessionBucket, "--replicas", "3", "--reason", "queued-work recreate"},
		s.commonHoldFlags(s.natsURLs(), false)...)
	rCode, _, rErr := s.runHeldCmd(ctx, "buckets", recreateArgs)
	if rCode != 0 {
		markFail(report, "queued-work", "buckets recreate failed inside hold (exit=%d): %s", rCode, strings.TrimSpace(rErr))
		return
	}

	time.Sleep(500 * time.Millisecond)
	dAfterRecreate, err := s.snapshotProtected(ctx)
	if err != nil {
		markUnknown(report, "observe", "snapshot after recreate: %v", err)
		return
	}
	repl := dAfterRecreate.Streams["KV_"+bus.SessionBucket]
	report.Evidence["pre_boundary_seqs"] = preSeqs
	report.Evidence["seen_behind_barrier"] = seenValues
	report.Evidence["sessions_behind_barrier"] = sessions
	if sessionsErr != nil {
		report.Evidence["sessions_read_error"] = sessionsErr.Error()
	}
	report.Evidence["old_created"] = oldCreated
	report.Evidence["replacement_created"] = repl.Created
	report.Evidence["replacement_last_seq"] = repl.LastSeq
	report.Evidence["replacement_messages"] = repl.Messages

	observed.Sessions, observed.SessionsErr = sessions, sessionsErr
	observed.OldCreated, observed.Replacement = oldCreated, repl
	queuedWorkOutcome(observed).record(report)
}

// queuedWorkObservation is what the queued-work case read: the ordinary writer's puts before the
// hold, the reads behind the bucket barriers under the held grant, and KV_envoy_sessions after the
// hold's recreate.
type queuedWorkObservation struct {
	PreKeys map[string]string // each key the ordinary writer put in KV_envoy_sessions before the hold, with its value
	PreSeqs map[string]uint64 // the sequence each of those puts was acknowledged at
	// Consumers is each of PreKeys as the case seeded it into KV_envoy_session_consumers before the
	// hold, read behind that bucket's barrier, and ConsumersErr that read's error.
	Consumers    map[string]string
	ConsumersErr error
	// Sessions is each of PreKeys' last record in KV_envoy_sessions, read behind that bucket's
	// barrier, and SessionsErr that read's error.
	Sessions    map[string]kvRecord
	SessionsErr error
	OldCreated  time.Time      // KV_envoy_sessions's creation before the recreate
	Replacement jszStreamState // KV_envoy_sessions after the recreate
}

// consumersVerdict decides the case on its read of the keys it seeded into
// KV_envoy_session_consumers, behind that bucket's barrier, when that read is not clean: a read
// that ended with an error, at the barrier or after it, is UNKNOWN, since nothing it read was
// held behind a barrier the read completed; a key read with another value than the seed's is a
// FAIL; a key not read is UNKNOWN. A clean read decides nothing (false).
func (o queuedWorkObservation) consumersVerdict() (verdict, bool) {
	consumers := "KV_" + bus.SessionConsumersBucket
	if o.ConsumersErr != nil {
		return inconclusive("observe", "read the seeded keys in %s behind its barrier: %v", consumers, o.ConsumersErr), true
	}
	keys := sortedMapKeys(o.PreKeys)
	for _, key := range keys {
		if got, read := o.Consumers[key]; read && got != o.PreKeys[key] {
			return failed("queued-work", "key %s read %q in %s, want %q behind its barrier", key, got, consumers, o.PreKeys[key]), true
		}
	}
	for _, key := range keys {
		if _, read := o.Consumers[key]; !read {
			return inconclusive("observe", "%s's seeded key %s was not read behind its barrier", consumers, key), true
		}
	}
	return verdict{}, false
}

// queuedWorkOutcome passes only when the seeded keys read back behind the session consumers'
// barrier, the replacement stream is new and empty, and each key the ordinary writer put before
// the hold has its last record in KV_envoy_sessions at the sequence its put was acknowledged at,
// with its value; any other read is UNKNOWN.
func queuedWorkOutcome(o queuedWorkObservation) verdict {
	if v, decided := o.consumersVerdict(); decided {
		return v
	}
	sessions := "KV_" + bus.SessionBucket
	repl := o.Replacement
	if !repl.Present || repl.Created.Equal(o.OldCreated) || repl.LastSeq != 0 || repl.Messages != 0 {
		return failed("queued-work",
			"replacement %s unexpected state: present=%t created_changed=%t last_seq=%d messages=%d",
			sessions, repl.Present, !repl.Created.Equal(o.OldCreated), repl.LastSeq, repl.Messages)
	}
	if o.SessionsErr != nil {
		return inconclusive("observe", "read the ordinary writer's keys in %s behind its barrier: %v", sessions, o.SessionsErr)
	}
	read := make([]string, 0, len(o.PreKeys))
	for _, key := range sortedMapKeys(o.PreKeys) {
		record, ok := o.Sessions[key]
		if !ok {
			return inconclusive("observe", "%s held no record of %s, which the ordinary writer put at seq %d before the hold", sessions, key, o.PreSeqs[key])
		}
		if record.Seq != o.PreSeqs[key] || record.Value != o.PreKeys[key] {
			return inconclusive("observe", "%s's last record of %s is seq %d value %q, not the ordinary writer's put at seq %d value %q",
				sessions, key, record.Seq, record.Value, o.PreSeqs[key], o.PreKeys[key])
		}
		read = append(read, fmt.Sprintf("%s at seq %d", key, record.Seq))
	}
	return passed("%s held each key the ordinary writer put before the hold at its acknowledged sequence with its value (%s), read behind that bucket's barrier under the held grant; replacement stream recreated cleanly with last_seq=0 messages=0",
		sessions, strings.Join(read, ", "))
}

func verifyOrdinaryWriteBeforeHold(ctx context.Context, s *stack, tokenFile, key string) error {
	nc, err := s.connectListener(ctx, s.serverURL(0), tokenFile, "precondition-listener", nats.NoReconnect())
	if err != nil {
		return fmt.Errorf("connect listener: %w", err)
	}
	defer nc.Close()
	js, err := jetstream.New(nc)
	if err != nil {
		return err
	}
	kv, err := js.KeyValue(ctx, bus.SessionBucket)
	if err != nil {
		return err
	}
	if _, err := kv.Put(ctx, key, []byte("before-hold")); err != nil {
		return fmt.Errorf("put %s: %w", key, err)
	}
	return nil
}

// readBucketKey reads key from bucket via STREAM.MSG.GET (last_by_subj).
// It preserves request errors and refuses an answer with no message.
func readBucketKey(ctx context.Context, nc *nats.Conn, bucket, key string) (string, error) {
	record, present, err := lastRecord(ctx, nc, bucket, key)
	if err != nil {
		return "", err
	}
	if !present {
		return "", fmt.Errorf("STREAM.MSG.GET of %s answered no message", key)
	}
	return record.Value, nil
}

// kvRecord is a key's last record in a KV bucket's stream: its sequence and value.
type kvRecord struct {
	Seq   uint64 `json:"seq"`
	Value string `json:"value"`
}

// lastRecord reads a key's last stream record and reports whether the answer held a message.
// Request errors are returned unchanged so each caller keeps its own error context.
func lastRecord(ctx context.Context, nc *nats.Conn, bucket, key string) (kvRecord, bool, error) {
	var answer struct {
		Message *struct {
			Seq  uint64 `json:"seq"`
			Data []byte `json:"data"`
		} `json:"message,omitempty"`
	}
	if err := streams.Request(ctx, nc, "$JS.API.STREAM.MSG.GET.KV_"+bucket,
		map[string]string{"last_by_subj": "$KV." + bucket + "." + key}, &answer); err != nil {
		return kvRecord{}, false, err
	}
	if answer.Message == nil {
		return kvRecord{}, false, nil
	}
	return kvRecord{Seq: answer.Message.Seq, Value: string(answer.Message.Data)}, true, nil
}

// readSessionKeys reads each of keys' last record in KV_envoy_sessions behind that bucket's
// barrier (writerhold.ReadBucket), on nc, the operator's connection under the held grant: the
// sequence and value STREAM.MSG.GET (last_by_subj) answers.
func readSessionKeys(ctx context.Context, nc *nats.Conn, holdID string, keys []string) (map[string]kvRecord, error) {
	records := map[string]kvRecord{}
	err := writerhold.ReadBucket(ctx, nc, bus.SessionBucket, holdID, func(rctx context.Context) error {
		clear(records)
		for _, key := range keys {
			record, present, err := lastRecord(rctx, nc, bus.SessionBucket, key)
			if err != nil {
				return fmt.Errorf("read %s: %w", key, err)
			}
			if !present {
				return fmt.Errorf("STREAM.MSG.GET of %s answered no message", key)
			}
			records[key] = record
		}
		return nil
	})
	return records, err
}
