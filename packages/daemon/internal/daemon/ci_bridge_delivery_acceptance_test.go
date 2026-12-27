package daemon

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testenvoy"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const bridgeDeliveryTestHead = "eb7061164a33e284fa57ed4c630646f2ebb71074"

func TestCIBridgeLiveDeliveryControl(t *testing.T) {
	original, err := filepath.Abs("../workflow/check_states.go")
	if err != nil { t.Fatal(err) }
	source, err := os.ReadFile(original)
	if err != nil { t.Fatal(err) }
	from := []byte("\t\t\tif err := e.tellCheckFailure(ctx, tx, *issue, fact); err != nil {\n\t\t\t\treturn intake.Result{}, err\n\t\t\t}")
	if bytes.Count(source, from) != 1 { t.Fatal("cannot disable precisely the early delivery call") }
	scratch := t.TempDir()
	copy := filepath.Join(scratch, "check_states.go")
	if err := os.WriteFile(copy, bytes.Replace(source, from, nil, 1), 0o600); err != nil { t.Fatal(err) }
	config, err := json.Marshal(struct{ Replace map[string]string }{map[string]string{original: copy}})
	if err != nil { t.Fatal(err) }
	overlay := filepath.Join(scratch, "overlay.json")
	if err := os.WriteFile(overlay, config, 0o600); err != nil { t.Fatal(err) }
	cmd := exec.CommandContext(t.Context(), "go", "test", "-count=1", "-v", "-overlay", overlay, "-run", "^TestCIBridgeFailureActuallyReachesTheImplementer$", ".")
	log, err := cmd.CombinedOutput()
	if dir := os.Getenv("LEGION_GO_JOB_ARTIFACTS"); dir != "" {
		if err := os.WriteFile(filepath.Join(dir, "ci-bridge-delivery-control.log"), log, 0o600); err != nil { t.Fatal(err) }
	}
	var status *exec.ExitError
	if !errors.As(err, &status) || status.ExitCode() != 1 ||
		!bytes.Contains(log, []byte("before suite settlement, want one early unit failure; received 0")) ||
		!bytes.Contains(log, []byte("implementer receiver saw a settled integration failure")) {
		t.Fatalf("disabling early delivery must remove the first message without breaking settled delivery: %v\n%s", err, log)
	}
	t.Logf("disabled early delivery: first assertion failed with no early message; the same actual receiver still saw the settlement\n%s", log)
}

func TestCIBridgeFailureActuallyReachesTheImplementer(t *testing.T) {
	natsURL := testnats.URL(t)
	listener := bridgeDeliveryListener(t, natsURL)
	r := &busRig{liveProof: newLiveProofWith(t, natsURL, false, true), rt: fake.NewRuntime(), built: &built{}, logs: &syncBuffer{}}
	r.cfg.EnvoyURL, r.cfg.EnvoyTokenFile = listener.BaseURL(), listener.TokenFile(t)
	key := r.key(208)
	const number = 42
	const session = "ses_ci_bridge_implementer"
	token, err := claim.NewToken(r.project, key, claim.RoleImplementer)
	if err != nil { t.Fatal(err) }
	tester, err := claim.NewToken(r.project, key, claim.RoleTester)
	if err != nil { t.Fatal(err) }
	issue := r.rootAt(key, phase.Testing)
	issue.Status, issue.DispatchStatus = workflow.PhaseStatus(phase.Testing), workflow.PhaseStatus(phase.Testing)
	r.board.show(key, issue.DispatchStatus)
	pool := r.st.Pool()
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := seedCheckStateIssue(ctx, tx, records, issue); err != nil { return err }
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: key, AdmittedAt: time.Now().UTC()}); err != nil { return err }
		if err := openTreeTx(ctx, tx, r.cfg.Project, key); err != nil { return err }
		for _, row := range []record.PhaseRow{{Issue: key, Role: claim.RoleImplementer, Claim: token}, {Issue: key, Role: claim.RoleTester, Claim: tester}} {
			if err := records.PutPhase(ctx, tx, row); err != nil { return err }
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{
			Issue: key, Repo: liveRepo, Number: number, State: record.PullRequestOpen,
			Branch: claim.IssueBranch(key), Base: "main", HeadSHA: statesHeadOne,
		})
	})
	frames := bridgeImplementerFrames(t, listener, natsURL, token, session)
	r.boot()
	if err := r.st.PutClaim(t.Context(), supervise.Claim{Token: token, Role: claim.RoleImplementer, Project: r.project,
		Issue: key, Tree: key, TreeEpoch: 1, Generation: 1, ServingGeneration: 1, State: supervise.StateIdle,
		Session: session, SessionFile: filepath.Join(t.TempDir(), session+".jsonl"), PluginContract: api.DaemonAPIVersion(),
	}); err != nil { t.Fatal(err) }

	lifetime, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	drain := func(stage string) []string {
		t.Helper()
		barrier := "acceptance barrier " + stage
		enqueueOutbox(t, pool, r.records, mustOutboxRow(t, key, record.RoleMessage{Role: string(token), Body: barrier}, time.Now()))
		var seen []string
		for {
			select {
			case <-lifetime.Done():
				t.Fatalf("implementer %s never received the outbox barrier %q; received %q\nlistener:\n%s", session, barrier, seen, listener.Output())
			case frame := <-frames:
				body := frame.text()
				var decoded string
				if json.Unmarshal([]byte(body), &decoded) == nil { body = decoded }
				if body == barrier || frame.PayloadSummary == barrier { return seen }
				if strings.Contains(body, "Evidence: dispatch://") || strings.Contains(body, `"unit"`) || strings.Contains(body, `"integration"`) {
					t.Logf("received by %s: event %s: %s", session, frame.EventID, body)
					seen = append(seen, body)
				}
			}
		}
	}
	if seen := drain("receiver ready"); len(seen) != 0 { t.Fatalf("initial receiver already saw CI notices: %q", seen) }

	subject := "notifications.dispatch.issue."+r.cfg.Project+"."+key+".check.state_changed"
	seq := int64(1)
	publish := func(head, check, reason, ciCase string, results ...string) (int64, json.RawMessage) {
		t.Helper()
		seq++
		stored, id := r.board.storeNext(map[string]any{
			"issue_key": key, "project": r.cfg.Project, "seq": seq,
			"type": "check.state_changed", "notify": false, "created_at": time.Now().UTC().Format(time.RFC3339Nano),
			"actor": map[string]string{"kind":"system", "id":"dispatch-check-states"},
			"payload": map[string]any{
				"issue": key, "repo": liveRepo, "head": head, "pull_requests": []int{number}, "checks": []string{"unit","integration"},
				"check_artifact_id": "0a3f6c1e-5b2d-4e8a-9c7f-1d2e3f4a5b6c", "check_version": 1, "check": check,
				"state": "no", "reason": reason, "roles": []string{}, "results": results, "ci_case": ciCase, "serial": seq,
			},
		})
		var saved struct{ ID int64 }
		if err := json.Unmarshal(stored, &saved); err != nil || saved.ID == 0 { t.Fatalf("retained event %s: %s (%v)", id, stored, err) }
		r.handled(r.publishEnvelope(subject, dispatchEnvelope(subject, saved.ID, stored)))
		r.waitProcessed(saved.ID)
		return saved.ID, stored
	}
	publish(statesHeadOne, "integration", "no_result", "not_completed")
	if got := heldStates(t, pool, key, statesHeadOne); !slices.Equal(got, []string{"integration=no"}) { t.Fatalf("integration running event did not reach the current head: %v", got) }
	if seen := drain("other job running"); len(seen) != 0 { t.Fatalf("a pending integration job sent a failure: %q", seen) }
	id, first := publish(statesHeadOne, "unit", "fail", "failure", "ci-run:7")
	if got := heldStates(t, pool, key, statesHeadOne); !slices.Equal(got, []string{"integration=no", "unit=no"}) { t.Fatalf("current failure and running job were not both recorded: %v", got) }
	var checked string
	if err := pool.QueryRow(t.Context(), `select checked_head from pull_requests where issue = $1`, key).Scan(&checked); err != nil || checked != "" {
		t.Fatalf("suite already settled before checking early delivery: checked_head=%q err=%v", checked, err)
	}
	if seen := drain("early current failure"); len(seen) != 1 || !strings.Contains(seen[0], `"unit"`) || !strings.Contains(seen[0], statesHeadOne) {
		t.Errorf("before suite settlement, want one early unit failure; received %d: %q", len(seen), seen)
	}
	r.handled(r.publishEnvelope(subject, dispatchEnvelope(subject, id, first)))
	publish(statesHeadOne, "unit", "fail", "failure", "ci-run:7")
	publish(statesHeadTwo, "unit", "fail", "failure", "ci-run:6")
	if got := heldStates(t, pool, key, statesHeadTwo); !slices.Equal(got, []string{"unit=no"}) { t.Fatalf("former-head event did not reach intake: %v", got) }
	if seen := drain("replay and former head"); len(seen) != 0 { t.Errorf("replay or former head sent another failure: %q", seen) }

	group := func(names ...string) map[string]any { return map[string]any{"count": len(names), "checks": names} }
	payload, err := json.Marshal(map[string]any{
		"kind": "checks", "repo": liveRepo, "number": "42", "sha": statesHeadOne, "generation": 1,
		"snapshot": "bridge-settlement", "settled_at": time.Now().UnixMilli(),
		"check_runs": []map[string]any{{"name":"unit", "id":7}, {"name":"integration", "id":8}},
		"failed": group("unit", "integration"), "passed": group(), "cancelled": group(), "running": group(),
		"queued": group(), "skipped": group(), "failing_checks": []string{"unit", "integration"},
	})
	if err != nil { t.Fatal(err) }
	settlement := r.liveProof.publish(fmt.Sprintf("%s.pr.%d.checks", r.githubSubjectPrefix(), number), "github", "bridge-suite-settled", string(payload))
	r.waitProcessedAs("github", settlement)
	if err := pool.QueryRow(t.Context(), `select checked_head from pull_requests where issue = $1`, key).Scan(&checked); err != nil || checked != statesHeadOne {
		t.Fatalf("actual suite settlement did not affect the current PR: checked_head=%q err=%v", checked, err)
	}
	seen := drain("suite settled")
	if len(seen) == 1 && strings.Contains(seen[0], `"integration"`) {
		t.Log("implementer receiver saw a settled integration failure")
	}
	if len(seen) != 1 || !strings.Contains(seen[0], `"integration"`) || strings.Contains(seen[0], `"unit"`) {
		t.Errorf("after suite settlement, want only the different integration failure, not another notice for unit: %q", seen)
	}
}

func bridgeDeliveryListener(t *testing.T, natsURL string) *testenvoy.Listener {
	t.Helper()
	bins := t.TempDir()
	dir, err := filepath.Abs("../../../../packages/envoy")
	if err != nil { t.Fatal(err) }
	build := exec.CommandContext(t.Context(), "go", "build", "-buildvcs=true", "-o", bins+string(os.PathSeparator), "./cmd/listener", "./internal/testnats/cmd/fixturebuckets")
	build.Dir = dir
	if log, err := build.CombinedOutput(); err != nil { t.Fatalf("build the real listener and scratch broker provisioner: %v\n%s", err, log) }
	binary := filepath.Join(bins, "listener")
	info, err := buildinfo.ReadFile(binary)
	if err != nil || info.Path != "github.com/sjawhar/envoy/cmd/listener" { t.Fatalf("read built listener identity: %v / %+v", err, info) }
	if !slices.ContainsFunc(info.Settings, func(setting debug.BuildSetting) bool {
		return setting.Key == "vcs.revision" && setting.Value == bridgeDeliveryTestHead
	}) {
		t.Fatalf("listener did not build from %s: %+v", bridgeDeliveryTestHead, info.Settings)
	}
	t.Logf("built the real listener at %s", bridgeDeliveryTestHead)
	provision := exec.CommandContext(t.Context(), filepath.Join(bins, "fixturebuckets"))
	provision.Env = []string{"FIXTUREBUCKETS_URL=" + natsURL}
	if log, err := provision.CombinedOutput(); err != nil {
		t.Fatalf("provision the isolated JetStream server: %v\n%s", err, log)
	} else {
		t.Logf("%s", log)
	}
	listener := testenvoy.Start(t, binary, natsURL, testenvoy.Options{})
	t.Cleanup(func() { if t.Failed() { t.Logf("listener log:\n%s", listener.Output()) } })
	return listener
}

func bridgeImplementerFrames(t *testing.T, listener *testenvoy.Listener, natsURL string, token claim.Token, session string) <-chan idleRigEnvelope {
	t.Helper()
	nc := testnats.Connect(t, natsURL)
	frames := make(chan idleRigEnvelope, 64)
	if _, err := nc.Subscribe(idleRigDeliverSubjectPrefix+session, func(msg *nats.Msg) {
		if msg.Header.Get(idleRigProbeHeader) == "1" {
			if msg.Reply != "" { if err := msg.Respond([]byte(idleRigRelayDone)); err != nil { t.Error(err) } }
			return
		}
		var frame idleRigEnvelope
		if err := json.Unmarshal(msg.Data, &frame); err != nil || frame.EventID == "" { t.Errorf("invalid Envoy relay frame: %s (%v)", msg.Data, err); return }
		if err := msg.Respond([]byte(idleRigRelayReceived)); err != nil { t.Error(err); return }
		select { case frames <- frame: default: t.Errorf("too many implementer receiver frames: %+v", frame) }
		if err := msg.Respond([]byte(idleRigRelayDone)); err != nil { t.Error(err) }
	}); err != nil { t.Fatal(err) }
	if err := nc.Flush(); err != nil { t.Fatal(err) }
	post := func(route string, body map[string]any) []byte {
		t.Helper()
		data, err := json.Marshal(body)
		if err != nil { t.Fatal(err) }
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, listener.BaseURL()+route, bytes.NewReader(data))
		if err != nil { t.Fatal(err) }
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+listener.Token())
		client := &http.Client{Timeout: 10*time.Second}
		res, err := client.Do(req)
		if err != nil { t.Fatal(err) }
		defer res.Body.Close()
		answer, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != http.StatusOK { t.Fatalf("%s: %s %s, %v", route, res.Status, answer, err) }
		return answer
	}
	registration := post("/v1/interests/subscribe", map[string]any{
		"session_id": session, "dir": t.TempDir(), "host": "127.0.0.1", "title": "acceptance implementer", "topics": []string{},
		"self_subscribed": true, "capabilities": []string{"prompt_async"}, "plugin": "idle-rig", "plugin_version": "0",
		"delivery": map[string]any{"consumer":true, "epoch":"bridge-acceptance"},
	})
	var delivery struct{ Delivery struct {Mode, Subject string} }
	if err := json.Unmarshal(registration, &delivery); err != nil || delivery.Delivery.Mode != idleRigDeliveryConsumer ||
		delivery.Delivery.Subject != idleRigDeliverSubjectPrefix+session {
		t.Fatalf("implementer registered on the wrong delivery surface: %s (%v)", registration, err)
	}
	post("/v1/roles/set", map[string]any{"role": string(token), "session_id": session})
	testwait.Eventually(t, "the listener registering the fixture's implementer for its role", func() bool {
		holder, state, err := notify.New(listener.BaseURL(), listener.Token()).RoleHolder(t.Context(), string(token))
		return err == nil && state == notify.StateLive && holder == session
	})
	return frames
}
