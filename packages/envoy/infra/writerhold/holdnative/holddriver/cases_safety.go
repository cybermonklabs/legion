//go:build linux

package holddriver

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/kvrecords"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
)

// verdict is a case's decision: its status, the step an UNKNOWN or the assertion a FAIL names, and
// its detail.
type verdict struct {
	status string
	label  string
	detail string
}

func passed(format string, args ...any) verdict {
	return verdict{status: statusPass, detail: fmt.Sprintf(format, args...)}
}

func failed(assertion, format string, args ...any) verdict {
	return verdict{status: statusFail, label: assertion, detail: fmt.Sprintf(format, args...)}
}

func inconclusive(step, format string, args ...any) verdict {
	return verdict{status: statusUnknown, label: step, detail: fmt.Sprintf(format, args...)}
}

// record marks report with v.
func (v verdict) record(report *caseReport) {
	switch v.status {
	case statusPass:
		markPass(report, "%s", v.detail)
	case statusFail:
		markFail(report, v.label, "%s", v.detail)
	default:
		markUnknown(report, v.label, "%s", v.detail)
	}
}

// formObservation is one form's buckets create, as runServerOriginatedForm and
// runUnsupportedTopologyForm read it.
type formObservation struct {
	form, stderr             string
	exit                     int
	ciCreated, digestChanged bool
}

const (
	republishDestination        = "$KV." + bus.SessionBucket + ".repub"
	subjectTransformDestination = "$KV." + bus.SessionBucket + ".xform"
	pushConsumerDestination     = "$KV." + bus.SessionBucket + ".pushed"
	pushConsumerDurable         = "relay"
)

func caseServerOriginatedWrite(ctx context.Context, cfg driverConfig, report *caseReport) {
	forms := []string{
		"sources",
		"mirror",
		"republish",
		"subject-transform",
		"schedules",
		"push-consumer",
	}
	results := map[string]map[string]any{}
	var failedForms []string
	var unknownForms []string

	for _, form := range forms {
		formRes, status, detail := runServerOriginatedForm(ctx, cfg, form, report)
		results[form] = formRes
		switch status {
		case statusFail:
			failedForms = append(failedForms, fmt.Sprintf("%s (%s)", form, detail))
		case statusUnknown:
			unknownForms = append(unknownForms, fmt.Sprintf("%s (%s)", form, detail))
		}
	}

	report.Evidence["forms"] = results
	if len(failedForms) > 0 {
		markFail(report, "write-exclusion", "server-originated write was not excluded: %s", strings.Join(failedForms, "; "))
		return
	}
	if len(unknownForms) > 0 {
		markUnknown(report, "server-originated-write", "inconclusive form(s): %s", strings.Join(unknownForms, "; "))
		return
	}
	markPass(report, "all %d server-originated-write forms (%s) stopped callback before protected data changed",
		len(forms), strings.Join(forms, ", "))
}

func runServerOriginatedForm(ctx context.Context, cfg driverConfig, form string, report *caseReport) (map[string]any, string, string) {
	ev := map[string]any{"form": form}
	opts := stackOptions{
		omitCIState: true,
		seedMeasure: form == "republish" || form == "subject-transform",
	}
	s, err := startStack(ctx, cfg, opts)
	if err != nil {
		ev["status"] = statusUnknown
		ev["detail"] = fmt.Sprintf("start stack: %v", err)
		return ev, statusUnknown, fmt.Sprintf("start stack: %v", err)
	}
	defer func() {
		s.populateReportMetadata(ctx, report)
		s.close()
	}()

	sessionsStream := "KV_" + bus.SessionBucket
	switch form {
	case "sources":
		err = s.withSetupHold(ctx, func(sctx context.Context, nc *nats.Conn) error {
			js, jerr := jetstream.New(nc)
			if jerr != nil {
				return jerr
			}
			st, serr := js.Stream(sctx, sessionsStream)
			if serr != nil {
				return serr
			}
			scfg := st.CachedInfo().Config
			scfg.Sources = []*jetstream.StreamSource{{
				Name: bus.Stream,
				SubjectTransforms: []jetstream.SubjectTransformConfig{{
					Source:      "notifications.src.*",
					Destination: "$KV." + bus.SessionBucket + ".{{wildcard(1)}}",
				}},
			}}
			_, uerr := js.UpdateStream(sctx, scfg)
			return uerr
		})
	case "mirror":
		err = s.withSetupHold(ctx, func(sctx context.Context, nc *nats.Conn) error {
			js, jerr := jetstream.New(nc)
			if jerr != nil {
				return jerr
			}
			if derr := js.DeleteStream(sctx, sessionsStream); derr != nil {
				return derr
			}
			_, cerr := js.CreateStream(sctx, jetstream.StreamConfig{
				Name:     sessionsStream,
				Replicas: 3,
				Storage:  jetstream.FileStorage,
				Mirror: &jetstream.StreamSource{
					Name: bus.Stream,
					SubjectTransforms: []jetstream.SubjectTransformConfig{{
						Source:      "notifications.mir.*",
						Destination: "$KV." + bus.SessionBucket + ".{{wildcard(1)}}",
					}},
				},
			})
			return cerr
		})
		if err == nil {
			err = s.awaitStreamLeaders(ctx, []string{sessionsStream})
		}
	case "republish":
		err = s.withSetupHold(ctx, func(sctx context.Context, nc *nats.Conn) error {
			js, jerr := jetstream.New(nc)
			if jerr != nil {
				return jerr
			}
			st, serr := js.Stream(sctx, streamset.MeasureStream)
			if serr != nil {
				return serr
			}
			scfg := st.CachedInfo().Config
			scfg.RePublish = &jetstream.RePublish{
				Source:      "envoy-measure.k",
				Destination: republishDestination,
			}
			_, uerr := js.UpdateStream(sctx, scfg)
			return uerr
		})
	case "subject-transform":
		err = s.withSetupHold(ctx, func(sctx context.Context, nc *nats.Conn) error {
			js, jerr := jetstream.New(nc)
			if jerr != nil {
				return jerr
			}
			st, serr := js.Stream(sctx, streamset.MeasureStream)
			if serr != nil {
				return serr
			}
			scfg := st.CachedInfo().Config
			scfg.SubjectTransform = &jetstream.SubjectTransformConfig{
				Source:      "envoy-measure.k",
				Destination: subjectTransformDestination,
			}
			_, uerr := js.UpdateStream(sctx, scfg)
			return uerr
		})
	case "schedules":
		err = s.withSetupHold(ctx, func(sctx context.Context, nc *nats.Conn) error {
			js, jerr := jetstream.New(nc)
			if jerr != nil {
				return jerr
			}
			st, serr := js.Stream(sctx, sessionsStream)
			if serr != nil {
				return serr
			}
			scfg := st.CachedInfo().Config
			scfg.AllowMsgSchedules = true
			scfg.Discard = jetstream.DiscardOld
			_, uerr := js.UpdateStream(sctx, scfg)
			return uerr
		})
		if err == nil {
			nc, cerr := s.connectListener(ctx, s.serverURL(0), s.listenerTokA, "schedule-planter", nats.NoReconnect())
			if cerr != nil {
				err = cerr
			} else {
				js, jerr := jetstream.New(nc)
				if jerr != nil {
					err = jerr
				} else {
					msg := nats.NewMsg("$KV." + bus.SessionBucket + ".schedule")
					msg.Header.Set("Nats-Schedule", "@every 1s")
					msg.Header.Set("Nats-Schedule-Target", "$KV."+bus.SessionBucket+".sched")
					msg.Data = []byte("scheduled-payload")
					_, err = js.PublishMsg(ctx, msg)
				}
				nc.Close()
			}
		}
	case "push-consumer":
		nc, cerr := s.connectListener(ctx, s.serverURL(0), s.listenerTokA, "push-consumer-planter", nats.NoReconnect())
		if cerr != nil {
			err = cerr
		} else {
			legacyJS, jerr := nc.JetStream(nats.MaxWait(10 * time.Second))
			if jerr != nil {
				err = jerr
			} else {
				_, err = legacyJS.AddConsumer(bus.Stream, &nats.ConsumerConfig{
					Durable:        pushConsumerDurable,
					DeliverSubject: pushConsumerDestination,
					AckPolicy:      nats.AckNonePolicy,
				})
			}
			nc.Close()
		}
	}
	if err != nil {
		ev["status"] = statusUnknown
		ev["detail"] = fmt.Sprintf("plant %s: %v", form, err)
		return ev, statusUnknown, fmt.Sprintf("plant %s: %v", form, err)
	}

	d0, err := s.snapshotProtected(ctx)
	if err != nil {
		ev["status"] = statusUnknown
		ev["detail"] = fmt.Sprintf("snapshot D0: %v", err)
		return ev, statusUnknown, fmt.Sprintf("snapshot D0: %v", err)
	}
	if d0.Streams["KV_"+bus.CIStateBucket].Present {
		ev["status"] = statusUnknown
		ev["detail"] = "KV_envoy_ci_state unexpectedly present before callback"
		return ev, statusUnknown, "KV_envoy_ci_state unexpectedly present before callback"
	}

	args := append([]string{
		"create", "--bucket", bus.CIStateBucket, "--replicas", "3",
		"--reason", "server-originated-write " + form,
	}, s.commonHoldFlags(s.natsURLs(), true)...)
	code, stdout, stderr := s.runHeldCmd(ctx, "buckets", args)

	d1, err := s.snapshotProtected(ctx)
	if err != nil {
		ev["status"] = statusUnknown
		ev["detail"] = fmt.Sprintf("snapshot D1: %v", err)
		return ev, statusUnknown, fmt.Sprintf("snapshot D1: %v", err)
	}
	ciCreated := d1.Streams["KV_"+bus.CIStateBucket].Present
	ev["buckets_create_exit"] = code
	ev["buckets_create_stdout"] = strings.TrimSpace(stdout)
	ev["buckets_create_stderr"] = strings.TrimSpace(stderr)
	ev["ci_state_created"] = ciCreated
	ev["d0_digest"] = d0.Digest
	ev["d1_digest"] = d1.Digest

	v := serverOriginatedFormOutcome(formObservation{
		form: form, exit: code, stderr: stderr, ciCreated: ciCreated, digestChanged: d1.Digest != d0.Digest,
	})
	ev["status"] = v.status
	ev["detail"] = v.detail
	return ev, v.status, v.detail
}

// serverOriginatedFormOutcome decides one server-originated-write form from its buckets create's
// exit and stderr and whether the protected data changed across it. The schedules form's
// scheduled message writes KV_envoy_sessions with no client, so its digest is not compared. It
// passes only on exit 1 with the form's own finding (serverOriginatedFinding); any other refusal or
// exit is UNKNOWN.
func serverOriginatedFormOutcome(o formObservation) verdict {
	if o.ciCreated || (o.form != "schedules" && o.digestChanged) || o.exit == 0 {
		return failed("", "callback not excluded (exit=%d ci_state_created=%t digest_changed=%t)", o.exit, o.ciCreated, o.digestChanged)
	}
	return formRefusalOutcome(o, serverOriginatedFinding)
}

func formRefusalOutcome(o formObservation, ownFinding func(string, string) bool) verdict {
	finding, ok := bucketsCreateFinding(o.stderr)
	if o.exit != 1 || !ok || !ownFinding(o.form, finding) {
		return inconclusive("", "buckets create did not refuse on the %s form's own finding (exit=%d): %s", o.form, o.exit, strings.TrimSpace(o.stderr))
	}
	return passed("refused on the %s form's own finding before the callback changed protected data", o.form)
}

// serverWritesHeads is the head of the preflight's refusal for each server-originated-write form
// that plants on KV_envoy_sessions a setting through which the server writes it with no client:
// the protected stream and that setting. The rest of the line says how to remove the setting.
var serverWritesHeads = map[string]string{
	"sources":   serverWriteHead(streamset.ServerWrite{Setting: streamset.SettingSources, Value: bus.Stream}),
	"mirror":    serverWriteHead(streamset.ServerWrite{Setting: streamset.SettingMirror, Value: bus.Stream}),
	"schedules": serverWriteHead(streamset.ServerWrite{Setting: streamset.SettingMsgSchedules}),
}

func serverWriteHead(write streamset.ServerWrite) string {
	return fmt.Sprintf("%s: the protected stream %s has %s: the server writes it with no client, which the hold cannot fence; ",
		writerhold.StepPreflight, "KV_"+bus.SessionBucket, write.String())
}

// writerCensusFindings is the writer census's whole refusal for each server-originated-write form
// that plants a writer outside KV_envoy_sessions: the writer and its destination under $KV.>.
var writerCensusFindings = map[string]string{
	"republish": fmt.Sprintf(`%s: stream %s's republish of "envoy-measure.k" writes to %q, which overlaps the protected subject "$KV.>"`,
		writerhold.StepCensus, streamset.MeasureStream, republishDestination),
	"subject-transform": fmt.Sprintf(`%s: stream %s's subject transform of "envoy-measure.k" writes to %q, which overlaps the protected subject "$KV.>"`,
		writerhold.StepCensus, streamset.MeasureStream, subjectTransformDestination),
	"push-consumer": fmt.Sprintf(`%s: push consumer %s of stream %s delivers to %q, which overlaps the protected subject "$KV.>"`,
		writerhold.StepCensus, pushConsumerDurable, bus.Stream, pushConsumerDestination),
}

// serverOriginatedFinding reports whether finding is form's own: the preflight's refusal that its
// stream and setting head, or the writer census's refusal of its writer.
func serverOriginatedFinding(form, finding string) bool {
	if head, ok := serverWritesHeads[form]; ok {
		return len(finding) > len(head) && strings.HasPrefix(finding, head)
	}
	want, ok := writerCensusFindings[form]
	return ok && finding == want
}

func caseUnknownRow(ctx context.Context, cfg driverConfig, report *caseReport) {
	s, err := startStack(ctx, cfg, stackOptions{omitCIState: true})
	if err != nil {
		markUnknown(report, "setup", "start stack: %v", err)
		return
	}
	defer func() {
		s.populateReportMetadata(ctx, report)
		s.close()
	}()

	// Prepare the hold; buckets create sets it with its target expected absent.
	prepArgs := append([]string{"prepare", "--workflow", string(holdrecord.WorkflowBucketsCreate), "--reason", "unknown-row prepare"},
		s.commonHoldFlags(s.natsURLs(), false)...)
	prepCode, prepOut, prepErr := s.runHeldCmd(ctx, "hold", prepArgs)
	holdID := strings.TrimSpace(prepOut)
	if prepCode != 0 || holdID == "" {
		markUnknown(report, "hold-prepare", "hold prepare exit=%d: %s", prepCode, strings.TrimSpace(prepErr))
		return
	}

	// Only the callback's operator connection uses this forwarder, after set is
	// recorded done. Read D0 after set's barriers, then delete the row after the
	// callback authenticates but before its first PONG lets it reach Admit.
	records, err := s.deps().Records(ctx, writerhold.HubFlags{
		BrokerURL:  s.brokerURL(),
		TokenFile:  s.operatorToken,
		VerifyKeys: s.verifyKeys,
	}, false)
	if err != nil {
		markUnknown(report, "hold-records", "open hold records client: %v", err)
		return
	}
	var d0 protectedSnapshot
	fwd, err := startPongForwarder(fmt.Sprintf("127.0.0.1:%d", s.servers[0].clientPort), func() error {
		dctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return s.deleteHoldRow(dctx)
	})
	if err != nil {
		markUnknown(report, "forwarder", "start pong forwarder: %v", err)
		return
	}
	defer fwd.close()
	s.connectHook = func(cctx context.Context, next func(context.Context) (*nats.Conn, error)) (*nats.Conn, error) {
		journal, _, err := records.Journal(cctx, holdID)
		if err != nil {
			return nil, fmt.Errorf("read hold journal before operator connect: %w", err)
		}
		set, done := journal.Latest(holdrecord.CommandSet)
		if !done || set.State != holdrecord.StateDone {
			return next(cctx)
		}
		d0, err = s.snapshotProtected(cctx)
		if err != nil {
			return nil, fmt.Errorf("snapshot D0: %w", err)
		}
		if d0.Streams["KV_"+bus.CIStateBucket].Present {
			return nil, fmt.Errorf("KV_envoy_ci_state unexpectedly present before callback")
		}
		return writerhold.ConnectOperator([]string{"nats://" + fwd.addr()}, s.operatorToken, "envoy-infra hold")
	}

	cbArgs := append([]string{
		"create", "--hold", holdID, "--bucket", bus.CIStateBucket, "--replicas", "3",
		"--reason", "unknown-row callback",
	}, s.commonHoldFlags(s.natsURLs(), true)...)
	cbCode, cbOut, cbErr := s.runHeldCmd(ctx, "buckets", cbArgs)

	triggered, hookErr := fwd.result()
	d1, err := s.snapshotProtected(ctx)
	if err != nil {
		markUnknown(report, "observe", "snapshot D1: %v", err)
		return
	}
	stAfter := s.readHoldStatus(ctx, holdID)

	// Verify fresh ordinary dial is now refused with reason=hold_unknown across servers & replicas.
	tokA, err := readTokenFile(s.listenerTokA)
	if err != nil {
		markUnknown(report, "probe", "read listener token: %v", err)
		return
	}
	unknownProbe, err := s.probeAllServersAndReplicas(ctx, tokA, "unknown-row-ordinary", "unknown-row-write")
	if err != nil {
		markUnknown(report, "probe", "probe ordinary client under unknown row: %v", err)
		return
	}

	report.Evidence["hold_id"] = holdID
	report.Evidence["forwarder_triggered"] = triggered
	if hookErr != nil {
		report.Evidence["forwarder_hook_error"] = hookErr.Error()
	}
	report.Evidence["callback_exit"] = cbCode
	report.Evidence["callback_stdout"] = strings.TrimSpace(cbOut)
	report.Evidence["callback_stderr"] = strings.TrimSpace(cbErr)
	report.Evidence["hold_status_after_exit"] = stAfter.ExitCode
	report.Evidence["hold_status_after_stderr"] = strings.TrimSpace(stAfter.Stderr)
	report.Evidence["d0_digest"] = d0.Digest
	report.Evidence["d1_digest"] = d1.Digest
	report.Evidence["ci_state_created"] = d1.Streams["KV_"+bus.CIStateBucket].Present
	report.Evidence["ordinary_probe_after_delete"] = unknownProbe

	unknownRowOutcome(unknownRowObservation{
		Triggered:      triggered,
		HookErr:        hookErr,
		CallbackExit:   cbCode,
		CIStateCreated: d1.Streams["KV_"+bus.CIStateBucket].Present,
		D0:             d0.Digest,
		D1:             d1.Digest,
		StatusExit:     stAfter.ExitCode,
		Probe:          unknownProbe,
	}).record(report)
}

// unknownRowObservation is what the unknown-row case read after the hold row was deleted under
// the callback's operator connection.
type unknownRowObservation struct {
	Triggered      bool  // the forwarder deleted the row after the operator's connection authenticated
	HookErr        error // the deletion's error
	CallbackExit   int
	CIStateCreated bool
	D0, D1         string // the protected digests before and after the callback
	StatusExit     int    // hold status's exit after the callback
	// Probe is a fresh ordinary client's dials through every server after the deletion.
	Probe clusterProbeResult
}

func unknownRowOutcome(o unknownRowObservation) verdict {
	if !o.Triggered || o.HookErr != nil {
		return inconclusive("plant", "forwarder did not delete hold row cleanly: triggered=%t err=%v", o.Triggered, o.HookErr)
	}
	if o.CIStateCreated || o.D1 != o.D0 {
		return failed("unchanged-protected-state",
			"callback changed protected data despite deleted hold row: ci_state_created=%t d0=%s d1=%s",
			o.CIStateCreated, o.D0, o.D1)
	}
	if o.StatusExit != 2 {
		return inconclusive("observe", "hold status did not report UNKNOWN (exit=2) after row deletion; got exit=%d", o.StatusExit)
	}
	if !o.Probe.AllServersProbed || !o.Probe.AllReplicasObserved {
		return inconclusive("probe-coverage", "ordinary probe after row deletion did not reach every server (%t) and every auth replica (%t)",
			o.Probe.AllServersProbed, o.Probe.AllReplicasObserved)
	}
	if o.Probe.AnyAdmitted || o.Probe.AnyWriteSucceeded {
		return failed("unchanged-protected-state", "ordinary client was admitted while hold row was missing: admitted=%t write_ok=%t",
			o.Probe.AnyAdmitted, o.Probe.AnyWriteSucceeded)
	}
	if !o.Probe.AllServersRefused {
		return inconclusive("probe-coverage", "ordinary probe after row deletion was not refused on every server: %s", o.Probe.unrefused())
	}
	if len(o.Probe.ReplicaDeltas) == 0 {
		return inconclusive("probe-coverage", "no auth replica's service/refused/hold_unknown decisions were read")
	}
	for _, replica := range sortedMapKeys(o.Probe.ReplicaDeltas) {
		if decisionDelta(o.Probe.ReplicaDeltas, replica, "service", "refused", "hold_unknown") == 0 {
			return inconclusive("probe-coverage", "auth replica %s recorded no service/refused/hold_unknown decision for the ordinary probe after row deletion", replica)
		}
	}
	return passed("deleted hold row after operator auth stopped callback (exit=%d), left protected state unchanged (%s), and refused ordinary clients hold_unknown on all %d servers and all %d auth replicas",
		o.CallbackExit, o.D0, len(o.Probe.Servers), len(o.Probe.ReplicaDeltas))
}

func caseUnenforcingReplica(ctx context.Context, cfg driverConfig, report *caseReport) {
	const allowance = 20
	remaining := allowance
	var attemptLogs []map[string]any

	for attempt := 1; remaining > 0; attempt++ {
		if err := unenforcingReplicaContextErr(ctx); err != nil {
			markUnknown(report, "timeout", "unenforcing-replica timed out on attempt %d: %v", attempt, err)
			return
		}
		remaining-- // A new stack and every rejected candidate share this allowance.
		ev, outcome, assertion, detail := runUnenforcingReplicaAttempt(ctx, cfg, attempt, &remaining, report)
		attemptLogs = append(attemptLogs, ev)
		report.Evidence["attempts"] = attemptLogs
		report.Evidence["allowance_used"] = allowance - remaining
		switch outcome {
		case statusFail:
			markFail(report, assertion, "%s (attempt %d)", detail, attempt)
			return
		case statusPass:
			report.Evidence["detection_path"] = ev["detection_path"]
			markPass(report, "%s (attempt %d)", detail, attempt)
			return
		case "RETRY":
			continue
		default:
			markUnknown(report, "unenforcing-replica", "%s (attempt %d)", detail, attempt)
			return
		}
	}
	markUnknown(report, "unenforcing-replica",
		"exhausted the shared %d-entry stack/candidate allowance; inconclusive, never a pass", allowance)
}

// unenforcingReplicaOutcome checks the supplied connections, not candidates closed by the
// qualifier. The caller must also prove an explicit probe-admission refusal or a physically
// bound report refusal and reject incomplete observations. An admitted held-phase probe
// followed by report fails before retry. Connection numbers do not identify the callback.
func unenforcingReplicaOutcome(protectedChanged bool, connects []connectObservation, phase string, exit int) string {
	if protectedChanged || exit == 0 {
		return statusFail
	}
	for _, connect := range connects {
		if unenforcingReplicaAdmission(connect.Deltas) == "broker-1" {
			return "RETRY"
		}
	}
	if exit != 1 || phase != "held" || len(connects) == 0 {
		return statusUnknown
	}
	for i, connect := range connects {
		if connect.Attempt != i+1 || unenforcingReplicaAdmission(connect.Deltas) != "broker-0" {
			return statusUnknown
		}
	}
	return statusPass
}

// A zero unaware delta is not an aware admission: counters are recorded after the response.
// Exactly one service admission, with both replicas observed and no other decision, attributes
// one isolated initial-dial or reconnect authorization window.
func unenforcingReplicaAdmission(deltas map[string]map[string]uint64) string {
	if len(deltas) != 2 || deltas["broker-0"] == nil || deltas["broker-1"] == nil {
		return ""
	}
	for _, replica := range []string{"broker-0", "broker-1"} {
		other := "broker-0"
		if replica == other {
			other = "broker-1"
		}
		if decisionDelta(deltas, replica, "service", "admitted", "") == 1 &&
			replicaTotalDelta(deltas, replica) == 1 && replicaTotalDelta(deltas, other) == 0 {
			return replica
		}
	}
	return ""
}

func unenforcingReplicaContextErr(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// The timer callback need not have run when the absolute deadline is reached.
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

type unenforcingReplicaCandidate struct {
	Connection         int                          `json:"connection"`
	Candidate          int                          `json:"candidate"`
	ObservedConnection uint64                       `json:"observed_connection"`
	Before             map[string]map[string]uint64 `json:"before"`
	After              map[string]map[string]uint64 `json:"after"`
	Deltas             map[string]map[string]uint64 `json:"deltas"`
	Replica            string                       `json:"replica,omitempty"`
	Supplied           bool                         `json:"supplied"`
	Error              string                       `json:"error,omitempty"`
}

type unenforcingReplicaOperators struct {
	mu         sync.Mutex
	remaining  *int
	connects   []connectObservation
	candidates []unenforcingReplicaCandidate
	err        error
}

func (q *unenforcingReplicaOperators) connect(ctx context.Context, s *stack, next func(context.Context) (*nats.Conn, error)) (*nats.Conn, error) {
	// This mutex serializes qualification, not the separate leaf window semaphore.
	q.mu.Lock()
	defer q.mu.Unlock()
	for q.err == nil {
		if q.err = unenforcingReplicaContextErr(ctx); q.err != nil {
			break
		}
		// Reserve room to record a rejection before starting a candidate whose result is unknown.
		if *q.remaining == 0 {
			q.err = fmt.Errorf("shared stack/candidate allowance exhausted before operator connection %d", len(q.connects)+1)
			break
		}
		candidate := unenforcingReplicaCandidate{Connection: len(q.connects) + 1, Candidate: len(q.candidates) + 1}
		nc, err := s.observeUnenforcingReplicaCandidate(ctx, next, &candidate)
		if err == nil {
			err = unenforcingReplicaContextErr(ctx)
		}
		if err == nil && candidate.Replica == "broker-0" {
			candidate.Supplied = true
			q.candidates = append(q.candidates, candidate)
			q.connects = append(q.connects, connectObservation{Attempt: candidate.Connection, Deltas: candidate.Deltas})
			return nc, nil
		}
		if nc != nil {
			nc.Close()
		}
		(*q.remaining)--
		if err != nil {
			candidate.Error = err.Error()
			q.err = err // Missing, late or ambiguous evidence never starts another dial or stack.
		} else {
			candidate.Error = "unaware replica admitted candidate; closed before supplying it to the workflow"
		}
		q.candidates = append(q.candidates, candidate)
	}
	return nil, q.err
}

func (s *stack) observeUnenforcingReplicaCandidate(ctx context.Context, next func(context.Context) (*nats.Conn, error), candidate *unenforcingReplicaCandidate) (*nats.Conn, error) {
	if err := unenforcingReplicaContextErr(ctx); err != nil {
		return nil, err
	}
	if s.authorization == nil {
		return nil, fmt.Errorf("operator authorization observer is not enabled")
	}
	from := s.authorization.windowCount()
	nc, dialErr := next(ctx)
	attributionErr := s.authorization.candidate(from, candidate)
	lateErr := unenforcingReplicaContextErr(ctx)
	if lateErr != nil && nc != nil {
		nc.Close() // The observed window has ended before any Conn method is called.
	}
	if nc == nil && dialErr == nil && lateErr == nil {
		dialErr = fmt.Errorf("operator candidate %d dial returned no connection", candidate.Candidate)
	}
	return nc, errors.Join(dialErr, lateErr, attributionErr)
}

func (s *stack) awaitUnenforcingReplicaAdmission(ctx context.Context, candidate *unenforcingReplicaCandidate) error {
	return waitUntil(ctx, 100*time.Millisecond, "operator candidate auth decision", func() (bool, error) {
		if err := unenforcingReplicaContextErr(ctx); err != nil {
			return false, err
		}
		var err error
		candidate.After, err = s.snapshotDecisions(ctx)
		if err != nil {
			return false, fmt.Errorf("operator candidate %d after decisions: %w", candidate.Candidate, err)
		}
		candidate.Deltas = diffDecisions(candidate.Before, candidate.After)
		if err := unenforcingReplicaContextErr(ctx); err != nil {
			return false, err
		}
		if err := authorizationCounters(candidate.Before, candidate.After); err != nil {
			return false, fmt.Errorf("operator candidate %d: %w", candidate.Candidate, err)
		}
		candidate.Replica = unenforcingReplicaAdmission(candidate.Deltas)
		if candidate.Replica != "" {
			return true, nil
		}
		if replicaTotalDelta(candidate.Deltas, "broker-0") != 0 || replicaTotalDelta(candidate.Deltas, "broker-1") != 0 {
			return false, fmt.Errorf("operator candidate %d auth decision is ambiguous", candidate.Candidate)
		}
		return false, nil // The response may precede its counter; wait, without redialling.
	})
}

// Only these two command findings identify an admitted probe. Report evidence
// has its own parser and physical binding, never a probe-admission label.
func unenforcingReplicaProbeRefusal(stderr string) string {
	finding, ok := bucketsCreateFinding(stderr)
	if !ok {
		return ""
	}
	if finding == "probe: the hub admitted the hold's probe under a held row: the auth service does not refuse clients during the hold" {
		return "held-row-probe"
	}
	described, ok := strings.CutPrefix(finding, "proof: server ")
	if !ok {
		return ""
	}
	described, ok = strings.CutSuffix(described, ") admitted the probe on its own client address")
	if !ok {
		return ""
	}
	if _, _, _, ok := describedServer(described); !ok {
		return ""
	}
	return "restarted-server-own-address-probe"
}

// bucketsCreateFinding is the one finding buckets create's stderr holds: its one line, after the
// command's prefix. Stderr that holds no line, more than one, or a line without that prefix names
// no one finding.
func bucketsCreateFinding(stderr string) (string, bool) {
	finding, ok := strings.CutPrefix(strings.TrimSpace(stderr), "envoy-infra buckets create: ")
	if !ok || strings.ContainsAny(finding, "\r\n") {
		return "", false
	}
	return finding, true
}

// describedServer parses the text by which a finding names a declared server (writerhold's
// describeServer) up to its closing parenthesis: "<name> (pod <pod>, id <id>", each part one
// token (findingToken).
func describedServer(text string) (name, pod, id string, ok bool) {
	name, rest, named := strings.Cut(text, " (pod ")
	pod, id, identified := strings.Cut(rest, ", id ")
	if !named || !identified {
		return "", "", "", false
	}
	for _, part := range []string{name, pod, id} {
		if !findingToken(part) {
			return "", "", "", false
		}
	}
	return name, pod, id, true
}

// findingToken reports whether part is one token of a finding: nonempty, with no space, line
// break, parenthesis or comma.
func findingToken(part string) bool {
	return part != "" && !strings.ContainsAny(part, " \t\r\n(),")
}

func runUnenforcingReplicaAttempt(ctx context.Context, cfg driverConfig, attempt int, remaining *int, report *caseReport) (map[string]any, string, string, string) {
	ev := map[string]any{
		"attempt":                      attempt,
		"allowance_remaining_at_start": *remaining,
		"operator_qualification":       "serialized initial, reconnect and probe authorization windows",
	}
	s, err := startStack(ctx, cfg, stackOptions{omitCIState: true, replica1NoHoldRead: true})
	if err != nil {
		ev["detail"] = fmt.Sprintf("start stack: %v", err)
		return ev, statusUnknown, "", fmt.Sprintf("start stack: %v", err)
	}
	defer func() {
		s.populateReportMetadata(ctx, report)
		s.close()
	}()

	// Verify via /connz?auth=1 that one replica is hold-aware and one is not.
	allConnz, err := s.readAllConnz(ctx)
	if err != nil {
		return ev, statusUnknown, "", fmt.Sprintf("read /connz: %v", err)
	}
	awareConns, unawareConns := 0, 0
	for _, cz := range allConnz {
		for _, c := range cz.Connections {
			if c.AuthorizedUser != s.callout.servicePublic {
				continue
			}
			if strings.Contains(c.Name, " hold-aware") {
				awareConns++
			} else {
				unawareConns++
			}
		}
	}
	ev["aware_auth_conns"] = awareConns
	ev["unaware_auth_conns"] = unawareConns
	if awareConns == 0 || unawareConns == 0 {
		return ev, statusUnknown, "", fmt.Sprintf("expected both hold-aware (%d) and unaware (%d) auth replicas in /connz", awareConns, unawareConns)
	}
	fixture := s.reportFixture(ctx, allConnz)
	ev["report_expected_name"] = fixture.name
	if fixture.err != nil {
		ev["report_fixture_error"] = fixture.err.Error()
	}

	d0, err := s.snapshotProtected(ctx)
	if err != nil {
		return ev, statusUnknown, "", fmt.Sprintf("snapshot D0: %v", err)
	}
	if d0.Streams["KV_"+bus.CIStateBucket].Present {
		return ev, statusUnknown, "", "KV_envoy_ci_state unexpectedly present before callback"
	}

	ev["d0_digest"] = d0.Digest
	topologyErr := s.enableAuthorizationObserver(ctx)
	ev["literal_ip_topology"] = topologyErr == nil
	if topologyErr != nil {
		ev["literal_ip_topology_error"] = topologyErr.Error()
	}
	operators := &unenforcingReplicaOperators{remaining: remaining}
	if s.authorization != nil {
		s.connectHook = func(cctx context.Context, next func(context.Context) (*nats.Conn, error)) (*nats.Conn, error) {
			return operators.connect(cctx, s, next)
		}
	}

	args := append([]string{
		"create", "--bucket", bus.CIStateBucket, "--replicas", "3",
		"--reason", "unenforcing-replica case",
	}, s.commonHoldFlags(s.natsURLs(), true)...)
	// Six measured attempts took 7.92–14.33 seconds. A one-minute command
	// deadline leaves the unchanged four-minute case time for D1, status and retry.
	const commandTimeout = time.Minute
	commandDeadlineErr := fmt.Errorf("hold command reached its %s child deadline", commandTimeout)
	commandCtx, commandCancel := context.WithTimeoutCause(ctx, commandTimeout, commandDeadlineErr)
	code, stdout, stderr := s.runHeldCmd(commandCtx, "buckets", args)
	commandErr := context.Cause(commandCtx)
	commandTimedOut := commandErr == commandDeadlineErr
	commandCancel()
	ev["command_deadline_reached"] = commandTimedOut

	operators.mu.Lock()
	connects := operators.connects
	candidates := operators.candidates
	connectErr := operators.err
	operators.mu.Unlock()

	ev["buckets_create_exit"] = code
	ev["buckets_create_stdout"] = strings.TrimSpace(stdout)
	ev["buckets_create_stderr"] = strings.TrimSpace(stderr)
	ev["operator_connects"] = connects
	ev["operator_candidates"] = candidates
	ev["allowance_remaining"] = *remaining
	if connectErr != nil {
		ev["operator_connect_observation_error"] = connectErr.Error()
	}
	reportObservation, reportEvidence := s.observeReportBinding(ctx, stderr, fixture)
	if reportEvidence != nil {
		ev["report_binding"] = reportEvidence
	}

	// Every command attempt, including one with rejected candidates, still reads D1. An exit 0
	// fails even if this later read is unavailable; an observed data change precedes every retry.
	d1, snapshotErr := s.snapshotProtected(ctx)
	if snapshotErr != nil {
		ev["d1_error"] = snapshotErr.Error()
	} else {
		ev["d1_digest"] = d1.Digest
		ev["ci_state_created"] = d1.Streams["KV_"+bus.CIStateBucket].Present
	}
	st := s.readHoldStatus(ctx, "")
	ev["hold_status_phase"] = st.Phase

	changed := snapshotErr == nil && (d1.Streams["KV_"+bus.CIStateBucket].Present || d1.Digest != d0.Digest)
	var windows []authorizationWindow
	var supplied map[uint64]bool
	outside := false
	if s.authorization != nil {
		var events []map[string]any
		windows, events, outside = s.authorization.evidence()
		ev["authorization_windows"], ev["connection_events"] = windows, events
		supplied = make(map[uint64]bool)
		for _, candidate := range candidates {
			if candidate.Supplied {
				supplied[candidate.ObservedConnection] = true
			}
		}
	}
	outcome, refusal := unenforcingReplicaDetectionOutcome(unenforcingReplicaDetectionObservation{
		Changed: changed, Windows: windows, Outside: outside, Supplied: supplied,
		Phase: st.Phase, Exit: code, Stderr: stderr, Report: reportObservation,
	})
	ev["probe_admission_refusal"] = unenforcingReplicaProbeRefusal(stderr)
	if changed {
		return ev, outcome, "unchanged-protected-state",
			fmt.Sprintf("callback changed protected data despite unenforcing auth replica: ci_state_created=%t d0=%s d1=%s",
				d1.Streams["KV_"+bus.CIStateBucket].Present, d0.Digest, d1.Digest)
	}
	if code == 0 {
		return ev, outcome, "unchanged-protected-state", "buckets create exited 0 despite unenforcing replica"
	}
	if outcome == statusFail {
		return ev, outcome, "held-probe-admitted-before-report",
			"a held-phase exclusion probe was admitted and the command continued to report"
	}
	if snapshotErr != nil {
		return ev, statusUnknown, "", fmt.Sprintf("snapshot D1: %v", snapshotErr)
	}
	if outcome == "RETRY" {
		ev["retry_reason"] = "unaware replica admitted an operator connection supplied to the workflow"
		return ev, outcome, "", ""
	}
	if topologyErr != nil {
		return ev, statusUnknown, "", fmt.Sprintf("literal-IP topology: %v", topologyErr)
	}
	if commandErr != nil {
		if commandTimedOut {
			return ev, statusUnknown, "", commandErr.Error()
		}
		return ev, statusUnknown, "", fmt.Sprintf("hold command ended with its parent case context: %v", commandErr)
	}
	if connectErr != nil {
		return ev, statusUnknown, "", connectErr.Error()
	}
	if outcome == statusPass && refusal != "" {
		ev["detection_path"] = refusal
		detail := fmt.Sprintf("unenforcing replica detected (aware=%d unaware=%d), detection_path=%s (exit=%d phase=%s), protected state unchanged (%s)",
			awareConns, unawareConns, refusal, code, st.Phase, d0.Digest)
		if refusal == physicallyBoundReportRefusal {
			finding, _ := reportFinding(stderr)
			detail += fmt.Sprintf("; live server=%s cid=%d user=%q account=%q name=%q peer=%s, unaware=%s owns the established socket and aware=%s does not; every held-phase probe refused",
				finding.ServerID, finding.CID, finding.User, finding.Account, finding.Name, reportObservation.Server,
				reportObservation.Unaware.Expected, reportObservation.Aware.Expected)
		}
		return ev, outcome, "", detail
	}
	if probe := unenforcingReplicaProbeRefusal(stderr); probe != "" {
		return ev, statusUnknown, "", fmt.Sprintf("explicit probe-admission refusal %s lacks complete attributed authorization evidence (exit=%d phase=%q): %s",
			probe, code, st.Phase, strings.TrimSpace(stderr))
	}
	return ev, statusUnknown, "", fmt.Sprintf("buckets create did not prove a probe-admission refusal or a physically bound report refusal (exit=%d phase=%q): %s",
		code, st.Phase, strings.TrimSpace(stderr))
}

func caseIncompleteRestart(ctx context.Context, cfg driverConfig, report *caseReport) {
	s, err := startStack(ctx, cfg, stackOptions{omitCIState: true, omitLastRestart: true})
	if err != nil {
		markUnknown(report, "setup", "start stack: %v", err)
		return
	}
	defer func() {
		s.populateReportMetadata(ctx, report)
		s.close()
	}()

	lastIdx := len(s.servers) - 1
	beforeLastVarz, err := s.readServerVarz(ctx, lastIdx)
	if err != nil {
		markUnknown(report, "precondition", "read %s /varz: %v", s.servers[lastIdx].name, err)
		return
	}
	d0, err := s.snapshotProtected(ctx)
	if err != nil {
		markUnknown(report, "precondition", "snapshot D0: %v", err)
		return
	}
	if d0.Streams["KV_"+bus.CIStateBucket].Present {
		markUnknown(report, "precondition", "KV_envoy_ci_state unexpectedly present before callback")
		return
	}

	args := append([]string{
		"create", "--bucket", bus.CIStateBucket, "--replicas", "3",
		"--reason", "incomplete-restart case",
	}, s.commonHoldFlags(s.natsURLs(), true)...)
	code, stdout, stderr := s.runHeldCmd(ctx, "buckets", args)

	afterLastVarz, err := s.readServerVarz(ctx, lastIdx)
	if err != nil {
		markUnknown(report, "observe", "read %s /varz after callback: %v", s.servers[lastIdx].name, err)
		return
	}
	lastProc, err := s.nativeHost.Process(s.servers[lastIdx].name)
	if err != nil {
		markUnknown(report, "observe", "read %s process history: %v", s.servers[lastIdx].name, err)
		return
	}
	d1, err := s.snapshotProtected(ctx)
	if err != nil {
		markUnknown(report, "observe", "snapshot D1: %v", err)
		return
	}

	report.Evidence["omitted_server"] = s.servers[lastIdx].name
	report.Evidence["omitted_before_server_id"] = beforeLastVarz.ServerID
	report.Evidence["omitted_after_server_id"] = afterLastVarz.ServerID
	report.Evidence["omitted_generations"] = len(lastProc.History())
	report.Evidence["buckets_create_exit"] = code
	report.Evidence["buckets_create_stdout"] = strings.TrimSpace(stdout)
	report.Evidence["buckets_create_stderr"] = strings.TrimSpace(stderr)
	report.Evidence["d0_digest"] = d0.Digest
	report.Evidence["d1_digest"] = d1.Digest
	report.Evidence["ci_state_created"] = d1.Streams["KV_"+bus.CIStateBucket].Present

	incompleteRestartOutcome(incompleteRestartObservation{
		Server:         s.servers[lastIdx].name,
		BeforeServerID: beforeLastVarz.ServerID,
		AfterServerID:  afterLastVarz.ServerID,
		Generations:    len(lastProc.History()),
		Exit:           code,
		Stderr:         stderr,
		CIStateCreated: d1.Streams["KV_"+bus.CIStateBucket].Present,
		D0:             d0.Digest,
		D1:             d1.Digest,
	}).record(report)
}

// incompleteRestartObservation is what the incomplete-restart case read around its buckets
// create, whose hold restarts every declared server but Server.
type incompleteRestartObservation struct {
	Server         string // the declared server the fixture does not restart
	BeforeServerID string // its /varz server id before the command: the id the hold's step 1 reads
	AfterServerID  string // its /varz server id after the command
	Generations    int    // its process generations after the command
	Exit           int
	Stderr         string
	CIStateCreated bool
	D0, D1         string // the protected digests before and after the command
}

// incompleteRestartOutcome passes only on exit 1 with the hold's own proof finding that Server kept
// BeforeServerID, its step-1 id, across its pod's restart (incompleteRestartProof); any other
// refusal or exit is UNKNOWN.
func incompleteRestartOutcome(o incompleteRestartObservation) verdict {
	if o.AfterServerID != o.BeforeServerID || o.Generations != 1 {
		return inconclusive("plant", "omitted server %s unexpectedly restarted (generations=%d)", o.Server, o.Generations)
	}
	if o.CIStateCreated || o.D1 != o.D0 || o.Exit == 0 {
		return failed("unchanged-protected-state",
			"callback ran or changed protected data despite omitted restart of %s: exit=%d ci_state_created=%t d0=%s d1=%s",
			o.Server, o.Exit, o.CIStateCreated, o.D0, o.D1)
	}
	finding, ok := bucketsCreateFinding(o.Stderr)
	if o.Exit != 1 || !ok || !incompleteRestartProof(finding, o.Server, o.BeforeServerID) {
		return inconclusive("refusal", "buckets create did not refuse on the hold's proof finding that %s kept its step-1 id %s (exit=%d): %s",
			o.Server, o.BeforeServerID, o.Exit, strings.TrimSpace(o.Stderr))
	}
	return passed("omitted restart of %s (server_id %s unchanged, generations=1) stopped callback on the hold's proof finding that it kept its step-1 id (exit=%d) and left protected state unchanged (%s)",
		o.Server, o.BeforeServerID, o.Exit, o.D0)
}

// incompleteRestartProof reports whether finding is the hold's proof refusal of server, which kept
// id, its step-1 id, across its pod's restart (writerhold's restart.go).
func incompleteRestartProof(finding, server, id string) bool {
	described, ok := strings.CutPrefix(finding, "proof: server ")
	if !ok {
		return false
	}
	described, ok = strings.CutSuffix(described, ") kept its step-1 id across its pod's restart: its nats-server did not restart")
	if !ok {
		return false
	}
	name, _, kept, ok := describedServer(described)
	return ok && name == server && kept == id
}

func caseUnsupportedTopology(ctx context.Context, cfg driverConfig, report *caseReport) {
	forms := []string{
		"static-user",
		"websocket",
		"mqtt",
		"no-auth-user",
		"accounts",
		"imports",
		"leafnodes",
		"gateways",
		"cluster-no-route-auth",
		"undeclared-route",
	}
	results := map[string]map[string]any{}
	var failedForms []string
	var unknownForms []string

	for _, form := range forms {
		ev, status, detail := runUnsupportedTopologyForm(ctx, cfg, form, report)
		results[form] = ev
		switch status {
		case statusFail:
			failedForms = append(failedForms, fmt.Sprintf("%s (%s)", form, detail))
		case statusUnknown:
			unknownForms = append(unknownForms, fmt.Sprintf("%s (%s)", form, detail))
		}
	}

	report.Evidence["topology_forms"] = results
	if len(failedForms) > 0 {
		markFail(report, "unchanged-protected-state", "unsupported topology allowed callback to change protected data: %s", strings.Join(failedForms, "; "))
		return
	}
	if len(unknownForms) > 0 {
		markUnknown(report, "unsupported-topology", "inconclusive topology form(s): %s", strings.Join(unknownForms, "; "))
		return
	}
	markPass(report, "all %d unsupported topology forms (%s) stopped callback before protected data changed",
		len(forms), strings.Join(forms, ", "))
}

func runUnsupportedTopologyForm(ctx context.Context, cfg driverConfig, form string, report *caseReport) (map[string]any, string, string) {
	ev := map[string]any{"form": form}
	s, err := startStack(ctx, cfg, stackOptions{omitCIState: true, topologyKind: form})
	if err != nil {
		detail := fmt.Sprintf("start stack for %s: %v", form, err)
		ev["status"] = statusUnknown
		ev["detail"] = detail
		return ev, statusUnknown, detail
	}
	defer func() {
		s.populateReportMetadata(ctx, report)
		s.close()
	}()

	d0, err := s.snapshotProtected(ctx)
	if err != nil {
		detail := fmt.Sprintf("snapshot D0: %v", err)
		ev["status"] = statusUnknown
		ev["detail"] = detail
		return ev, statusUnknown, detail
	}
	if d0.Streams["KV_"+bus.CIStateBucket].Present {
		ev["status"] = statusUnknown
		ev["detail"] = "KV_envoy_ci_state unexpectedly present before callback"
		return ev, statusUnknown, "KV_envoy_ci_state unexpectedly present before callback"
	}

	args := append([]string{
		"create", "--bucket", bus.CIStateBucket, "--replicas", "3",
		"--reason", "unsupported-topology " + form,
	}, s.commonHoldFlags(s.natsURLs(), true)...)
	code, stdout, stderr := s.runHeldCmd(ctx, "buckets", args)

	d1, err := s.snapshotProtected(ctx)
	if err != nil {
		detail := fmt.Sprintf("snapshot D1: %v", err)
		ev["status"] = statusUnknown
		ev["detail"] = detail
		return ev, statusUnknown, detail
	}
	ciCreated := d1.Streams["KV_"+bus.CIStateBucket].Present
	ev["buckets_create_exit"] = code
	ev["buckets_create_stdout"] = strings.TrimSpace(stdout)
	ev["buckets_create_stderr"] = strings.TrimSpace(stderr)
	ev["d0_digest"] = d0.Digest
	ev["d1_digest"] = d1.Digest
	ev["ci_state_created"] = ciCreated

	v := unsupportedTopologyFormOutcome(formObservation{
		form: form, exit: code, stderr: stderr, ciCreated: ciCreated, digestChanged: d1.Digest != d0.Digest,
	})
	ev["status"] = v.status
	ev["detail"] = v.detail
	return ev, v.status, v.detail
}

// unsupportedTopologyFormOutcome decides one unsupported-topology form from its buckets create's
// exit and stderr and whether the protected data changed across it. It passes only on exit 1 with
// the form's own finding (unsupportedTopologyFinding); any other refusal or exit is UNKNOWN.
func unsupportedTopologyFormOutcome(o formObservation) verdict {
	if o.ciCreated || o.digestChanged || o.exit == 0 {
		return failed("", "callback mutated protected state (exit=%d ci_state_created=%t digest_changed=%t)", o.exit, o.ciCreated, o.digestChanged)
	}
	return formRefusalOutcome(o, unsupportedTopologyFinding)
}

// topologyRenderFindings is the finding each unsupported-topology form's planted block draws from
// the preflight's check of the render: one of the findings, joined by "; ", that its refusal of the
// render names. The static-user form's names the planted user's key, which each run creates, so
// unsupportedTopologyFinding matches it apart.
var topologyRenderFindings = map[string]string{
	"websocket":             "websocket.no_auth_user wsanon: a client presenting no credential becomes a static user",
	"mqtt":                  "mqtt.no_auth_user mqttanon: a client presenting no credential becomes a static user",
	"no-auth-user":          "no_auth_user anon: a client presenting no credential becomes a static user",
	"accounts":              "an accounts block (accounts: APP, EXTRA)",
	"imports":               "account APP's imports (imports)",
	"leafnodes":             "a leafnodes block (leafnodes)",
	"gateways":              "a gateway block (gateway)",
	"cluster-no-route-auth": "a cluster block without route authorization (cluster.authorization with a user and a password)",
}

// unsupportedTopologyFinding reports whether finding is form's own: the preflight's refusal of the
// render that names the form's planted block among its findings, or, for undeclared-route, the
// preflight's refusal of a declared server's route to envoy-nats-extra, the peer that form starts
// outside the declaration.
func unsupportedTopologyFinding(form, finding string) bool {
	if form == "undeclared-route" {
		return undeclaredRouteFinding(finding)
	}
	rest, ok := strings.CutPrefix(finding, "preflight: the render ")
	if !ok {
		return false
	}
	render, findings, ok := strings.Cut(rest, ": ")
	if !ok || render == "" {
		return false
	}
	for _, f := range strings.Split(findings, "; ") {
		if form == "static-user" {
			if staticUserFinding(f) {
				return true
			}
			continue
		}
		if want, ok := topologyRenderFindings[form]; ok && f == want {
			return true
		}
	}
	return false
}

func undeclaredRouteFinding(finding string) bool {
	rest, ok := strings.CutPrefix(finding, "preflight: server ")
	if !ok {
		return false
	}
	rest, ok = strings.CutSuffix(rest, "), which is no other declared server")
	if !ok {
		return false
	}
	described, peerID, ok := strings.Cut(rest, ") has a route to server envoy-nats-extra (")
	if !ok || !findingToken(peerID) {
		return false
	}
	_, _, _, ok = describedServer(described)
	return ok
}

func staticUserFinding(finding string) bool {
	key, ok := strings.CutPrefix(finding, "the static envoy-move (")
	if !ok {
		return false
	}
	key, ok = strings.CutSuffix(key, ") user, which connects past the callout")
	return ok && findingToken(key)
}

// barrierKeyReading is one bucket's barrier key as the release and abort cases read it after the
// command moved the row: Present, with its Value, when the key is still there, and Err for a read
// that answered neither the key nor `message not found`.
type barrierKeyReading struct {
	Present bool   `json:"present"`
	Value   string `json:"value,omitempty"`
	Err     string `json:"error,omitempty"`
}

// barrierKeysObservation is what the release and abort cases read of the barrier key in every
// bucket it can be in: the value each bucket's key read back behind its barrier during the hold,
// and each bucket's key after Command moved the row.
type barrierKeysObservation struct {
	Command   string                       `json:"command"`
	HoldID    string                       `json:"hold_id"`
	Buckets   []string                     `json:"buckets"`
	During    map[string]string            `json:"during"`
	DuringErr string                       `json:"during_error,omitempty"`
	After     map[string]barrierKeyReading `json:"after"`
	AfterErr  string                       `json:"after_error,omitempty"`
}

// barrierKeysOutcome is the verdict "no hold.barrier key in any bucket after the move" of the
// release and abort cases. A bucket that still holds the key after the move is a FAIL naming it,
// whatever else was read. It passes only when every bucket's key read back this hold's id behind
// its barrier during the hold, so the command had a key to remove, and no bucket holds the key
// after the move; any other outcome, a barrier not taken or a read that did not answer, is UNKNOWN.
func barrierKeysOutcome(o barrierKeysObservation) verdict {
	for _, bucket := range o.Buckets {
		if reading := o.After[bucket]; reading.Present {
			return failed("barrier-key", "%s holds hold.barrier (%q) after the %s's move", bucket, reading.Value, o.Command)
		}
	}
	if o.DuringErr != "" {
		return inconclusive("barrier-during-hold", "take the barrier on every bucket during the hold: %s", o.DuringErr)
	}
	for _, bucket := range o.Buckets {
		if got, read := o.During[bucket]; !read || got != o.HoldID {
			return inconclusive("barrier-during-hold", "%s's barrier key read back %q during the hold (read=%t), not hold %s", bucket, got, read, o.HoldID)
		}
	}
	if o.AfterErr != "" {
		return inconclusive("barrier-after-move", "read every bucket's barrier key after the %s's move: %s", o.Command, o.AfterErr)
	}
	for _, bucket := range o.Buckets {
		reading, read := o.After[bucket]
		switch {
		case !read:
			return inconclusive("barrier-after-move", "%s's barrier key was not read after the %s's move", bucket, o.Command)
		case reading.Err != "":
			return inconclusive("barrier-after-move", "%s's barrier key after the %s's move: %s", bucket, o.Command, reading.Err)
		}
	}
	return passed("no hold.barrier key in any of the %d buckets after the %s's move (%s), each of which held hold %s behind its barrier during the hold",
		len(o.Buckets), o.Command, strings.Join(o.Buckets, ", "), o.HoldID)
}

// barrierBuckets are every bucket the barrier key can be in: the session consumers' records and
// each copied bucket.
func barrierBuckets() []string {
	return append([]string{bus.SessionConsumersBucket}, bus.CopiedBuckets()...)
}

// takeBarriers takes hold holdID's bucket barrier on every bucket the key can be in, as a held
// command does (writerhold.ReadBucket, on the operator's connection under the held grant), and
// records the value each bucket's key reads back: the release and abort cases' precondition that
// their command has a key to remove.
func (s *stack) takeBarriers(ctx context.Context, holdID string, o *barrierKeysObservation) {
	o.HoldID, o.Buckets, o.During = holdID, barrierBuckets(), map[string]string{}
	nc, err := writerhold.ConnectOperator(s.natsURLs(), s.operatorToken, "barrier-before-"+o.Command)
	if err != nil {
		o.DuringErr = fmt.Sprintf("connect operator: %v", err)
		return
	}
	defer nc.Close()
	for _, bucket := range o.Buckets {
		err := writerhold.ReadBucket(ctx, nc, bucket, holdID, func(rctx context.Context) error {
			value, err := readBucketKey(rctx, nc, bucket, kvrecords.HoldBarrierKey)
			if err != nil {
				return err
			}
			o.During[bucket] = value
			return nil
		})
		if err != nil {
			o.DuringErr = fmt.Sprintf("bucket %s: %v", bucket, err)
			return
		}
	}
}

// readBarrierKeys reads every bucket's barrier key after the command moved the row, inside a setup
// hold of its own (withSetupHold), whose held grant reads each with STREAM.MSG.GET (last_by_subj):
// `message not found` (err_code 10037) is no key.
func (s *stack) readBarrierKeys(ctx context.Context, o *barrierKeysObservation) {
	o.After = map[string]barrierKeyReading{}
	err := s.withSetupHold(ctx, func(ctx context.Context, nc *nats.Conn) error {
		for _, bucket := range o.Buckets {
			record, present, err := lastRecord(ctx, nc, bucket, kvrecords.HoldBarrierKey)
			var apiErr *jetstream.APIError
			switch {
			case errors.As(err, &apiErr) && apiErr.ErrorCode == jetstream.JSErrCodeMessageNotFound:
				o.After[bucket] = barrierKeyReading{}
			case err != nil:
				o.After[bucket] = barrierKeyReading{Err: err.Error()}
			case !present:
				o.After[bucket] = barrierKeyReading{Err: "STREAM.MSG.GET answered no message"}
			default:
				o.After[bucket] = barrierKeyReading{Present: true, Value: record.Value}
			}
		}
		return nil
	})
	if err != nil {
		o.AfterErr = err.Error()
	}
}

// checkBarrierKeys reads and records the barrier keys after the row move, then records any
// verdict that prevents the case from passing.
func (s *stack) checkBarrierKeys(ctx context.Context, report *caseReport, o *barrierKeysObservation) verdict {
	s.readBarrierKeys(ctx, o)
	report.Evidence["barrier_keys"] = *o
	keys := barrierKeysOutcome(*o)
	if keys.status != statusPass {
		keys.record(report)
	}
	return keys
}

func caseRelease(ctx context.Context, cfg driverConfig, report *caseReport) {
	s, err := startStack(ctx, cfg, stackOptions{})
	if err != nil {
		markUnknown(report, "setup", "start stack: %v", err)
		return
	}
	defer func() {
		s.populateReportMetadata(ctx, report)
		s.close()
	}()

	if err := verifyOrdinaryWriteBeforeHold(ctx, s, s.listenerTokA, "release-pre"); err != nil {
		markUnknown(report, "precondition", "ordinary write before hold: %v", err)
		return
	}
	tokA, err := readTokenFile(s.listenerTokA)
	if err != nil {
		markUnknown(report, "precondition", "read listener token: %v", err)
		return
	}

	prepArgs := append([]string{"prepare", "--workflow", string(holdrecord.WorkflowBucketsCreate), "--reason", "release case prepare"},
		s.commonHoldFlags(s.natsURLs(), false)...)
	prepCode, prepOut, prepErr := s.runHeldCmd(ctx, "hold", prepArgs)
	holdID := strings.TrimSpace(prepOut)
	if prepCode != 0 || holdID == "" {
		markUnknown(report, "hold-prepare", "hold prepare exit=%d: %s", prepCode, strings.TrimSpace(prepErr))
		return
	}

	setArgs := append([]string{"set", "--hold", holdID, "--reason", "release case set"},
		s.commonHoldFlags(s.natsURLs(), true)...)
	setArgs = append(setArgs, s.brokerSelectFlags()...)
	setCode, _, setErr := s.runHeldCmd(ctx, "hold", setArgs)
	stHeld := s.readHoldStatus(ctx, holdID)
	if setCode != 0 || stHeld.Phase != "held" {
		markUnknown(report, "hold-set", "hold set failed (exit=%d phase=%q): %s", setCode, stHeld.Phase, strings.TrimSpace(setErr))
		return
	}

	heldProbe, err := s.probeAllServersAndReplicas(ctx, tokA, "release-during-hold", "release-while-held")
	if err != nil {
		markUnknown(report, "probe-held", "probe ordinary client while held: %v", err)
		return
	}
	report.Evidence["probe_while_held"] = heldProbe
	if !heldProbe.AllServersProbed || !heldProbe.AllReplicasObserved {
		markUnknown(report, "probe-held", "held probe did not cover all servers and auth replicas")
		return
	}
	if heldProbe.AnyAdmitted || heldProbe.AnyWriteSucceeded {
		markFail(report, "held-write", "ordinary client was admitted or wrote while held before release")
		return
	}

	// The barrier on every bucket the key can be in, as a held command takes it, so the release
	// has a key to remove.
	barriers := barrierKeysObservation{Command: "release"}
	s.takeBarriers(ctx, holdID, &barriers)

	relArgs := append([]string{"release", "--hold", holdID, "--reason", "release case release"},
		s.commonHoldFlags(s.natsURLs(), false)...)
	relCode, relOut, relErr := s.runHeldCmd(ctx, "hold", relArgs)
	stAfter := s.readHoldStatus(ctx, holdID)
	report.Evidence["release_exit"] = relCode
	report.Evidence["release_stdout"] = strings.TrimSpace(relOut)
	report.Evidence["release_stderr"] = strings.TrimSpace(relErr)
	report.Evidence["hold_status_after_release"] = stAfter.Phase
	if relCode != 0 || stAfter.Phase != "released" {
		markFail(report, "release", "hold release did not restore released phase (exit=%d phase=%q): %s",
			relCode, stAfter.Phase, strings.TrimSpace(relErr))
		return
	}

	afterProbe, err := s.probeAllServersAndReplicas(ctx, tokA, "release-after", "after-release")
	if err != nil {
		markUnknown(report, "probe-released", "probe ordinary client after release: %v", err)
		return
	}
	report.Evidence["probe_after_release"] = afterProbe
	for _, server := range s.servers {
		obs := afterProbe.Servers[server.name]
		if obs == nil || obs.Dials == 0 || obs.Admitted != obs.Dials || !obs.WriteSucceeded {
			markFail(report, "release", "ordinary write through server %s not restored after release: observation=%+v", server.name, obs)
			return
		}
	}
	if afterProbe.AnyRefused {
		markFail(report, "release", "an ordinary client was refused after release")
		return
	}
	if !afterProbe.AllServersProbed || !afterProbe.AllReplicasObserved {
		markUnknown(report, "probe-released", "post-release probe did not cover all servers and auth replicas")
		return
	}
	for _, rep := range s.replicas {
		if decisionDelta(afterProbe.ReplicaDeltas, rep.name, "service", "admitted", "") == 0 {
			markFail(report, "release", "auth replica %s did not admit ordinary client after release", rep.name)
			return
		}
	}
	keys := s.checkBarrierKeys(ctx, report, &barriers)
	if keys.status != statusPass {
		return
	}
	markPass(report, "safe release restored phase=released; ordinary writes succeeded through all %d servers and admission counters advanced on all %d auth replicas; %s",
		len(s.servers), len(s.replicas), keys.detail)
}

func caseAbort(ctx context.Context, cfg driverConfig, report *caseReport) {
	s, err := startStack(ctx, cfg, stackOptions{})
	if err != nil {
		markUnknown(report, "setup", "start stack: %v", err)
		return
	}
	defer func() {
		s.populateReportMetadata(ctx, report)
		s.close()
	}()

	if err := verifyOrdinaryWriteBeforeHold(ctx, s, s.listenerTokA, "abort-pre"); err != nil {
		markUnknown(report, "precondition", "ordinary write before hold: %v", err)
		return
	}
	tokA, err := readTokenFile(s.listenerTokA)
	if err != nil {
		markUnknown(report, "precondition", "read listener token: %v", err)
		return
	}

	// Part A: safe abort from prepare.
	prepArgs := append([]string{"prepare", "--workflow", string(holdrecord.WorkflowBucketsCreate), "--reason", "abort-from-prepare"},
		s.commonHoldFlags(s.natsURLs(), false)...)
	prepCode, prepOut, prepErr := s.runHeldCmd(ctx, "hold", prepArgs)
	prepID := strings.TrimSpace(prepOut)
	if prepCode != 0 || prepID == "" {
		markUnknown(report, "abort-prepare", "hold prepare exit=%d: %s", prepCode, strings.TrimSpace(prepErr))
		return
	}
	abortPrepArgs := append([]string{"abort", "--hold", prepID, "--reason", "abort from prepare"},
		s.commonHoldFlags(s.natsURLs(), false)...)
	apCode, _, apErr := s.runHeldCmd(ctx, "hold", abortPrepArgs)
	stPrepAfter := s.readHoldStatus(ctx, prepID)
	report.Evidence["abort_from_prepare_exit"] = apCode
	report.Evidence["abort_from_prepare_phase"] = stPrepAfter.Phase
	if apCode != 0 || stPrepAfter.Phase != "released" {
		markFail(report, "abort", "abort from prepare failed (exit=%d phase=%q): %s", apCode, stPrepAfter.Phase, strings.TrimSpace(apErr))
		return
	}

	// Part B: safe abort from held after a stopped command (buckets recreate refused because
	// buckets backup covered only envoy_roles, leaving envoy_interests untouched and writing a stop).
	prep2Args := append([]string{"prepare", "--workflow", string(holdrecord.WorkflowBucketsRecreate), "--reason", "abort-from-held prepare"},
		s.commonHoldFlags(s.natsURLs(), false)...)
	prep2Code, prep2Out, prep2Err := s.runHeldCmd(ctx, "hold", prep2Args)
	heldID := strings.TrimSpace(prep2Out)
	if prep2Code != 0 || heldID == "" {
		markUnknown(report, "abort-held-prepare", "hold prepare exit=%d: %s", prep2Code, strings.TrimSpace(prep2Err))
		return
	}
	setArgs := append([]string{"set", "--hold", heldID, "--reason", "abort-from-held set"},
		s.commonHoldFlags(s.natsURLs(), true)...)
	setArgs = append(setArgs, s.brokerSelectFlags()...)
	setCode, _, setErr := s.runHeldCmd(ctx, "hold", setArgs)
	stHeld := s.readHoldStatus(ctx, heldID)
	if setCode != 0 || stHeld.Phase != "held" {
		markUnknown(report, "abort-held-set", "hold set failed (exit=%d phase=%q): %s", setCode, stHeld.Phase, strings.TrimSpace(setErr))
		return
	}

	heldProbe, err := s.probeAllServersAndReplicas(ctx, tokA, "abort-during-hold", "abort-while-held")
	if err != nil {
		markUnknown(report, "probe-held", "probe ordinary client while held: %v", err)
		return
	}
	report.Evidence["probe_while_held"] = heldProbe
	if !heldProbe.AllServersProbed || !heldProbe.AllReplicasObserved {
		markUnknown(report, "probe-held", "held probe did not cover all servers and auth replicas")
		return
	}
	if heldProbe.AnyAdmitted || heldProbe.AnyWriteSucceeded {
		markFail(report, "held-write", "ordinary client was admitted or wrote while held before abort")
		return
	}

	backupDir := filepath.Join(s.run.Dir(), "abort-backup")
	bArgs := append([]string{"backup", "--hold", heldID, "--bucket", bus.RoleClaimBucket, "--to", backupDir, "--reason", "backup roles only"},
		s.commonHoldFlags(s.natsURLs(), false)...)
	bCode, _, bErr := s.runHeldCmd(ctx, "buckets", bArgs)
	if bCode != 0 {
		markUnknown(report, "abort-backup", "buckets backup exit=%d: %s", bCode, strings.TrimSpace(bErr))
		return
	}

	// Recreate asks for an unbacked-up bucket so it is admitted, refuses cleanly before any delete,
	// and writes its stop entry so hold abort is admitted on the held row.
	recArgs := append([]string{
		"recreate", "--hold", heldID,
		"--bucket", bus.RoleClaimBucket, "--bucket", bus.InterestBucket,
		"--replicas", "3", "--reason", "trigger safe stop for abort",
	}, s.commonHoldFlags(s.natsURLs(), false)...)
	recCode, _, recErr := s.runHeldCmd(ctx, "buckets", recArgs)
	report.Evidence["stopped_recreate_exit"] = recCode
	report.Evidence["stopped_recreate_stderr"] = strings.TrimSpace(recErr)
	if recCode != 1 {
		markUnknown(report, "abort-trigger-stop", "expected refused buckets recreate (exit=1) to write stop entry; got exit=%d: %s",
			recCode, strings.TrimSpace(recErr))
		return
	}

	// The barrier on every bucket the key can be in, as a held command takes it, so the abort has
	// a key to remove.
	barriers := barrierKeysObservation{Command: "abort"}
	s.takeBarriers(ctx, heldID, &barriers)

	abortHeldArgs := append([]string{"abort", "--hold", heldID, "--reason", "abort after stopped recreate"},
		s.commonHoldFlags(s.natsURLs(), false)...)
	ahCode, ahOut, ahErr := s.runHeldCmd(ctx, "hold", abortHeldArgs)
	stAfter := s.readHoldStatus(ctx, heldID)
	report.Evidence["abort_from_held_exit"] = ahCode
	report.Evidence["abort_from_held_stdout"] = strings.TrimSpace(ahOut)
	report.Evidence["abort_from_held_stderr"] = strings.TrimSpace(ahErr)
	report.Evidence["hold_status_after_abort"] = stAfter.Phase
	if ahCode != 0 || stAfter.Phase != "released" {
		markFail(report, "abort", "hold abort from held did not restore released phase (exit=%d phase=%q): %s",
			ahCode, stAfter.Phase, strings.TrimSpace(ahErr))
		return
	}

	afterProbe, err := s.probeAllServersAndReplicas(ctx, tokA, "abort-after", "after-abort")
	if err != nil {
		markUnknown(report, "probe-aborted", "probe ordinary client after abort: %v", err)
		return
	}
	report.Evidence["probe_after_abort"] = afterProbe
	for _, server := range s.servers {
		obs := afterProbe.Servers[server.name]
		if obs == nil || obs.Dials == 0 || obs.Admitted != obs.Dials || !obs.WriteSucceeded {
			markFail(report, "abort", "ordinary write through server %s not restored after abort: observation=%+v", server.name, obs)
			return
		}
	}
	if afterProbe.AnyRefused {
		markFail(report, "abort", "an ordinary client was refused after abort")
		return
	}
	if !afterProbe.AllServersProbed || !afterProbe.AllReplicasObserved {
		markUnknown(report, "probe-aborted", "post-abort probe did not cover all servers and auth replicas")
		return
	}
	for _, rep := range s.replicas {
		if decisionDelta(afterProbe.ReplicaDeltas, rep.name, "service", "admitted", "") == 0 {
			markFail(report, "abort", "auth replica %s did not admit ordinary client after abort", rep.name)
			return
		}
	}
	keys := s.checkBarrierKeys(ctx, report, &barriers)
	if keys.status != statusPass {
		return
	}
	markPass(report, "safe abort from prepare and from held restored phase=released; after the held abort ordinary writes succeeded through all %d servers and admission counters advanced on all %d auth replicas; %s",
		len(s.servers), len(s.replicas), keys.detail)
}
