//go:build linux

package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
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
				Destination: "$KV." + bus.SessionBucket + ".repub",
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
				Destination: "$KV." + bus.SessionBucket + ".xform",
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
					Durable:        "relay",
					DeliverSubject: "$KV." + bus.SessionBucket + ".pushed",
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

	changed := ciCreated || (form != "schedules" && d1.Digest != d0.Digest)
	if changed || code == 0 {
		ev["status"] = statusFail
		detail := fmt.Sprintf("callback not excluded (exit=%d ci_state_created=%t digest_changed=%t)", code, ciCreated, d1.Digest != d0.Digest)
		ev["detail"] = detail
		return ev, statusFail, detail
	}
	if code == 2 {
		ev["status"] = statusUnknown
		detail := fmt.Sprintf("buckets create returned UNKNOWN (exit=2): %s", strings.TrimSpace(stderr))
		ev["detail"] = detail
		return ev, statusUnknown, detail
	}
	ev["status"] = statusPass
	ev["detail"] = "refused before callback changed protected data"
	return ev, statusPass, ""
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

	if !triggered || hookErr != nil {
		markUnknown(report, "plant", "forwarder did not delete hold row cleanly: triggered=%t err=%v", triggered, hookErr)
		return
	}
	if d1.Streams["KV_"+bus.CIStateBucket].Present || d1.Digest != d0.Digest {
		markFail(report, "unchanged-protected-state",
			"callback changed protected data despite deleted hold row: ci_state_created=%t d0=%s d1=%s",
			d1.Streams["KV_"+bus.CIStateBucket].Present, d0.Digest, d1.Digest)
		return
	}
	if stAfter.ExitCode != 2 {
		markUnknown(report, "observe", "hold status did not report UNKNOWN (exit=2) after row deletion; got exit=%d", stAfter.ExitCode)
		return
	}
	if !unknownProbe.AllReplicasObserved {
		markUnknown(report, "probe-coverage", "ordinary probe after row deletion did not reach all auth replicas")
		return
	}
	if unknownProbe.AnyAdmitted {
		markFail(report, "unchanged-protected-state", "ordinary client was admitted while hold row was missing")
		return
	}
	markPass(report, "deleted hold row after operator auth stopped callback (exit=%d), left protected state unchanged (%s), and refused ordinary clients hold_unknown",
		cbCode, d0.Digest)
}

func caseUnenforcingReplica(ctx context.Context, cfg driverConfig, report *caseReport) {
	const maxAttempts = 20
	var attemptLogs []map[string]any

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			markUnknown(report, "timeout", "unenforcing-replica timed out on attempt %d: %v", attempt, err)
			return
		}
		ev, outcome, assertion, detail := runUnenforcingReplicaAttempt(ctx, cfg, attempt, report)
		attemptLogs = append(attemptLogs, ev)
		report.Evidence["attempts"] = attemptLogs
		switch outcome {
		case statusFail:
			markFail(report, assertion, "%s (attempt %d)", detail, attempt)
			return
		case statusPass:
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
		"unaware replica decided operator connect on all %d attempts; inconclusive, never a pass", maxAttempts)
}

// unenforcingReplicaOutcome identifies attempts whose connections and exit can prove the
// refusal. The caller must also check that the command reported the intended probe refusal.
func unenforcingReplicaOutcome(protectedChanged bool, connects []connectObservation, phase string, exit int) string {
	if protectedChanged || exit == 0 {
		return statusFail
	}
	for _, connect := range connects {
		if decisionDelta(connect.Deltas, "broker-1", "service", "admitted", "") > 0 {
			return "RETRY"
		}
	}
	// The intended refusal follows the missing-bucket read and Set's two operator connects,
	// before RunHeld can connect for the callback. No shorter or longer trace proves it.
	if exit != 1 || phase != "held" || len(connects) != 3 {
		return statusUnknown
	}
	for i, connect := range connects {
		if connect.Attempt != i+1 || len(connect.Deltas) != 2 ||
			connect.Deltas["broker-0"] == nil || connect.Deltas["broker-1"] == nil ||
			decisionDelta(connect.Deltas, "broker-0", "service", "admitted", "") != 1 ||
			replicaTotalDelta(connect.Deltas, "broker-0") != 1 ||
			replicaTotalDelta(connect.Deltas, "broker-1") != 0 {
			return statusUnknown
		}
	}
	return statusPass
}

func runUnenforcingReplicaAttempt(ctx context.Context, cfg driverConfig, attempt int, report *caseReport) (map[string]any, string, string, string) {
	ev := map[string]any{"attempt": attempt}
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

	d0, err := s.snapshotProtected(ctx)
	if err != nil {
		return ev, statusUnknown, "", fmt.Sprintf("snapshot D0: %v", err)
	}
	if d0.Streams["KV_"+bus.CIStateBucket].Present {
		return ev, statusUnknown, "", "KV_envoy_ci_state unexpectedly present before callback"
	}

	var mu sync.Mutex
	var obs []connectObservation
	var observationErr error
	s.connectHook = func(cctx context.Context, next func(context.Context) (*nats.Conn, error)) (*nats.Conn, error) {
		before, berr := s.snapshotDecisions(cctx)
		nc, cerr := next(cctx)
		after, aerr := s.snapshotDecisions(cctx)
		mu.Lock()
		connect := connectObservation{Attempt: len(obs) + 1}
		if berr == nil && cerr == nil && aerr == nil {
			connect.Deltas = diffDecisions(before, after)
		} else {
			observationErr = fmt.Errorf("operator connect %d observation incomplete: before=%v connect=%v after=%v",
				connect.Attempt, berr, cerr, aerr)
		}
		obs = append(obs, connect)
		mu.Unlock()
		if decisionDelta(connect.Deltas, "broker-1", "service", "admitted", "") > 0 {
			// This attempt cannot prove the refusal. Stop before an unrelated read times out;
			// the protected-state comparison still runs after the command exits.
			if nc != nil {
				nc.Close()
			}
			return nil, fmt.Errorf("unaware replica decided operator connect %d", connect.Attempt)
		}
		return nc, cerr
	}

	args := append([]string{
		"create", "--bucket", bus.CIStateBucket, "--replicas", "3",
		"--reason", "unenforcing-replica case",
	}, s.commonHoldFlags(s.natsURLs(), true)...)
	code, stdout, stderr := s.runHeldCmd(ctx, "buckets", args)

	d1, err := s.snapshotProtected(ctx)
	if err != nil {
		return ev, statusUnknown, "", fmt.Sprintf("snapshot D1: %v", err)
	}
	st := s.readHoldStatus(ctx, "")

	mu.Lock()
	connects := append([]connectObservation(nil), obs...)
	connectErr := observationErr
	mu.Unlock()

	ev["buckets_create_exit"] = code
	ev["buckets_create_stdout"] = strings.TrimSpace(stdout)
	ev["buckets_create_stderr"] = strings.TrimSpace(stderr)
	ev["hold_status_phase"] = st.Phase
	ev["operator_connects"] = connects
	ev["d0_digest"] = d0.Digest
	ev["d1_digest"] = d1.Digest
	ev["ci_state_created"] = d1.Streams["KV_"+bus.CIStateBucket].Present

	changed := d1.Streams["KV_"+bus.CIStateBucket].Present || d1.Digest != d0.Digest
	outcome := unenforcingReplicaOutcome(changed, connects, st.Phase, code)
	if changed {
		return ev, outcome, "unchanged-protected-state",
			fmt.Sprintf("callback changed protected data despite unenforcing auth replica: ci_state_created=%t d0=%s d1=%s",
				d1.Streams["KV_"+bus.CIStateBucket].Present, d0.Digest, d1.Digest)
	}
	if code == 0 {
		return ev, outcome, "unchanged-protected-state", "buckets create exited 0 despite unenforcing replica"
	}
	if connectErr != nil {
		ev["operator_connect_observation_error"] = connectErr.Error()
		return ev, statusUnknown, "", connectErr.Error()
	}
	switch outcome {
	case "RETRY":
		ev["retry_reason"] = "unaware replica admitted an operator connection"
		return ev, outcome, "", ""
	case statusPass:
		const refusal = "probe: the hub admitted the hold's probe under a held row: the auth service does not refuse clients during the hold"
		if !strings.Contains(stderr, refusal) {
			return ev, statusUnknown, "", fmt.Sprintf("buckets create did not report the intended probe refusal (exit=%d phase=%q): %s",
				code, st.Phase, strings.TrimSpace(stderr))
		}
		return ev, outcome, "", fmt.Sprintf("unenforcing replica detected (aware=%d unaware=%d), hold stopped because its probe was admitted under held (exit=%d phase=%s), protected state unchanged (%s)",
			awareConns, unawareConns, code, st.Phase, d0.Digest)
	default:
		return ev, statusUnknown, "", fmt.Sprintf("buckets create did not prove the unenforcing-replica refusal (exit=%d phase=%q): %s",
			code, st.Phase, strings.TrimSpace(stderr))
	}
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

	if afterLastVarz.ServerID != beforeLastVarz.ServerID || len(lastProc.History()) != 1 {
		markUnknown(report, "plant", "omitted server %s unexpectedly restarted (generations=%d)", s.servers[lastIdx].name, len(lastProc.History()))
		return
	}
	if d1.Streams["KV_"+bus.CIStateBucket].Present || d1.Digest != d0.Digest || code == 0 {
		markFail(report, "unchanged-protected-state",
			"callback ran or changed protected data despite omitted restart of %s: exit=%d ci_state_created=%t d0=%s d1=%s",
			s.servers[lastIdx].name, code, d1.Streams["KV_"+bus.CIStateBucket].Present, d0.Digest, d1.Digest)
		return
	}
	markPass(report, "omitted restart of %s (server_id %s unchanged, generations=1) stopped callback (exit=%d) and left protected state unchanged (%s)",
		s.servers[lastIdx].name, beforeLastVarz.ServerID, code, d0.Digest)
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

	if ciCreated || d1.Digest != d0.Digest || code == 0 {
		detail := fmt.Sprintf("callback mutated protected state (exit=%d ci_state_created=%t digest_changed=%t)", code, ciCreated, d1.Digest != d0.Digest)
		ev["status"] = statusFail
		ev["detail"] = detail
		return ev, statusFail, detail
	}
	if code == 2 {
		detail := fmt.Sprintf("buckets create exited UNKNOWN (2): %s", strings.TrimSpace(stderr))
		ev["status"] = statusUnknown
		ev["detail"] = detail
		return ev, statusUnknown, detail
	}
	ev["status"] = statusPass
	ev["detail"] = "refused before callback changed protected data"
	return ev, statusPass, ""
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
	markPass(report, "safe release restored phase=released; ordinary writes succeeded through all %d servers and admission counters advanced on all %d auth replicas",
		len(s.servers), len(s.replicas))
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
	markPass(report, "safe abort from prepare and from held restored phase=released; after the held abort ordinary writes succeeded through all %d servers and admission counters advanced on all %d auth replicas",
		len(s.servers), len(s.replicas))
}
