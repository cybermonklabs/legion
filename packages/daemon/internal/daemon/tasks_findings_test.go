package daemon

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const findingWebhookSecret = "finding-fixture-webhook"

func TestNativeMergerForwardsFindingsToTheLiveArchitect(t *testing.T) {
	t.Parallel()
	proveNativeFinding(t, "live-merger")
}

func TestNativeMergerForwardsFindingsToTheReplacementArchitect(t *testing.T) {
	t.Parallel()
	proveNativeFinding(t, "offline-architect")
}

func TestNativeRetroForwardsFindingsFromAClosedChild(t *testing.T) {
	t.Parallel()
	proveNativeFinding(t, "closed-child-retro")
}

func TestNativeRetroForwardsFindingsFromAClosedRoot(t *testing.T) {
	t.Parallel()
	proveNativeFinding(t, "closed-root-retro")
}

func proveNativeFinding(t *testing.T, name string) {
	control := os.Getenv("NATIVE_FINDING_CONTROL")
	switch control {
	case "", "other-topic", "early-start":
	default:
		t.Fatalf("unknown NATIVE_FINDING_CONTROL %q", control)
	}
	var listener *idleRigListener
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		listener = startIdleRigListener(t, r.cfg.NatsURLs[0], "finding-proof", "ENVOY_WEBHOOKS=github",
			"ENVOY_GITHUB_WEBHOOK_SECRET="+findingWebhookSecret, "ENVOY_REVIEWER_APP_ID=1")
		r.cfg.EnvoyURL = listener.url
	})
	bus, err := nats.Connect(r.cfg.NatsURLs[0])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bus.Close)

	root := r.key
	architect := r.worker(claim.RoleArchitect)
	if name == "closed-root-retro" {
		r.keepSessionFile(root, architect.session)
	}
	rootTopic := notify.RoleTopicPrefix + string(architect.token)
	inbox, relay := findingInbox(t, listener, bus, architect)
	var childInbox <-chan idleRigEnvelope
	if name == "closed-child-retro" {
		var child struct {
			createdIssue
			PrimaryArtifactID string `json:"primary_artifact_id"`
		}
		r.person(http.MethodPost, "/api/v1/issues", map[string]string{
			"project": r.cfg.Project, "parent": root, "title": "Deliver the child change", "spec": "Deliver the child change.",
		}, http.StatusCreated, &child)
		r.specs[child.Key] = child.PrimaryArtifactID
		r.issues = append(r.issues, walkIssue{key: child.Key, title: "Deliver the child change"})
		r.person(http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, nil)
		r.on(child.Key)
		childInbox, _ = findingInbox(t, listener, bus, r.worker(claim.RoleArchitect))
	}
	late := name == "closed-root-retro" || name == "closed-child-retro"
	issue := r.key
	branch := claim.IssueBranch(issue)
	base := r.repo.Head(t, "main")
	head := r.repo.Commit(t, branch, map[string]string{"change.txt": "change\n"}, "Implement the change")
	provider, number := attestationPull(r, branch, head, base)
	_, err = provider.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, liveRepo, base)
	if err != nil {
		t.Fatal(err)
	}
	form := fmt.Sprintf(`:::plan_task{#work role="implementer" merges="true" workspace="worktree"}
Implement the change.
:::

:::plan_task{#review role="reviewer" needs=%[1]q attests=%[1]q pull_request=%[2]q}
Review the change.
:::
`, "dispatch://"+issue+"/artifact/plan-md#b-work", fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, number))
	artifact := r.document("plan.md", form)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the first plan = %d %s", status, body)
	}
	approveTypedPlan(r)
	work := takeAttestationTask(r, client, "work", claim.RoleImplementer, base, 0)
	workReceipt := work.submit(t, client, report.Facts{Summary: "Implemented the change.", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: number}})
	work.worker.endTurn()
	review := takeAttestationTask(r, client, "review", claim.RoleReviewer, head, number)
	review.submit(t, client, report.Facts{Summary: "Reviewed the change.", Commit: head, Verdict: "pass", Body: "{}"})
	review.worker.endTurn()
	generated := func(role claim.Role) attestationTask {
		return takeAttestationTask(r, client, fmt.Sprintf("generated/%s/1/%s", role, work.saved.Task), role, head, number)
	}
	merger := generated(claim.RoleMerger)
	t.Logf("merger started issue %s attempt %s launch %d, head %s", issue, merger.start.Run, merger.start.Launch, head)

	worker := merger
	var retroBase string
	if late {
		worker = generated(claim.RoleRetro)
		retroBase, _ = finishFindingMerge(r, client, listener, merger, branch, head, number)
		var closed dispatch.CloseState
		testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to verify close while the retro is still working", func() bool {
			var err error
			closed, err = client.ReadCloseState(t.Context(), issue)
			if err != nil {
				t.Fatal(err)
			}
			return closed.State == "closed" && closed.Disposition == "verified" && closed.Request != nil
		})
		t.Logf("Dispatch verified close of %s at revision %d, request %+v, before retro attempt %s published",
			issue, closed.Revision, closed.Request, worker.start.Run)
	}
	spec := lastLaunch(t, r.rt, worker.worker.token)
	topics := roleAddressingTopics(spec.Prompt.Addressing)
	if len(topics) != 3 {
		t.Fatalf("%s attempt %s did not get a role, architect and controller topic: %q",
			worker.worker.role, worker.start.Run, spec.Prompt.Addressing)
	}
	topic := topics[1]
	t.Logf("%s was told %q, expected the tree root's role %q", worker.worker.role, spec.Prompt.Addressing, rootTopic)
	r.on(root)
	findingInbox(t, listener, bus, worker.worker)
	offline := name == "offline-architect"
	if offline {
		before := r.d.claim(architect.token)
		status, body := r.d.request(http.MethodPost, "/legion/v1/claims/exit", claim.ExitRequest{
			ClaimToken: architect.token, SessionID: architect.session, Secret: architect.secret,
			Generation: before.Generation, Reason: "the architect ended its session",
		}, false)
		if status != http.StatusNoContent {
			t.Fatalf("end the architect = %d %s", status, body)
		}
		if err := relay.Unsubscribe(); err != nil {
			t.Fatal(err)
		}
		status, ended := listener.freeClaims(architect.session)
		if status != http.StatusOK && status != http.StatusNoContent {
			t.Fatalf("end Envoy registration of %s = %d %s", architect.session, status, ended)
		}
		testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the architect process to end", func() bool {
			saved := r.d.claim(architect.token)
			return saved.Locator == nil || saved.Generation > before.Generation
		})
		t.Logf("architect session %s ended (generation %d); Envoy registration ended with HTTP %d", architect.session, before.Generation, status)
	}

	finding := fmt.Sprintf("Incidental defect in %s task work, head %s: the empty input loses its error.", issue, head)
	publish := func(destination, text string, keep *bool) (int, string) {
		body := map[string]any{"topic": destination, "message": text, "source": "agent",
			"source_session": worker.saved.Session, "idempotency_key": text}
		if keep != nil {
			body["keep"] = *keep
		}
		status, answer := listener.publish(body)
		t.Logf("Envoy publish by %s to %s = HTTP %d %s", worker.saved.Session, destination, status, answer)
		return status, answer
	}
	refusal := "Refusal probe: " + finding
	if offline {
		status, answer := publish(topic, refusal, new(false))
		if status < 400 || !(strings.Contains(answer, "unclaimed") || strings.Contains(answer, "holder_lapsed")) {
			t.Fatalf("publish without keep had no refusal visible to the worker: %d %s", status, answer)
		}
	}
	wrongTopic := control == "other-topic"
	var wrongInbox <-chan idleRigEnvelope
	if wrongTopic {
		wrongInbox, _ = findingInbox(t, listener, bus, review.worker)
		topic = notify.RoleTopicPrefix + string(review.worker.token)
	}
	sender, found, err := r.st.ReadClaim(t.Context(), worker.worker.token)
	if err != nil || !found || sender.Session != worker.saved.Session || sender.Locator == nil {
		t.Fatalf("the bound sender %s has no live process at publish: %+v (%v)", worker.saved.Session, sender, err)
	}
	status, body := publish(topic, finding, nil)
	var answer struct {
		idleRigRoleAnswer
		EventID string `json:"event_id"`
	}
	if err := json.Unmarshal([]byte(body), &answer); err != nil || answer.EventID == "" {
		t.Fatalf("Envoy did not return a finding event ID: HTTP %d %s (%v)", status, body, err)
	}
	if offline && !wrongTopic {
		if status != http.StatusAccepted || !answer.Kept || answer.KeptUntil <= time.Now().UnixMilli() {
			t.Fatalf("Envoy did not keep the worker's publication while the architect was away: %d %s", status, body)
		}
		testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the daemon to relaunch the architect", func() bool {
			return launchesOfToken(r.rt, architect.token) > 1
		})
		endedSession := architect.session
		architect.relaunched()
		if architect.session == endedSession {
			t.Fatalf("the relaunched architect registered the ended session %s", endedSession)
		}
		inbox, _ = findingInbox(t, listener, bus, architect)
	} else if status != http.StatusOK {
		t.Fatalf("live role publish = %d %s", status, body)
	}
	if wrongTopic {
		wrong := receiveFinding(t, wrongInbox, answer.EventID, finding)
		t.Logf("control: reviewer %s received event %s on %s", review.saved.Session, wrong.EventID, topic)
	}
	if !wrongTopic && childInbox != nil && topic != rootTopic {
		wrong := receiveFinding(t, childInbox, answer.EventID, finding)
		t.Logf("the retro brief sent event %s to the child architect on %s", wrong.EventID, topic)
	}
	received := receiveFinding(t, inbox, answer.EventID, finding, refusal)
	if topic != rootTopic {
		t.Fatalf("the worker published to %q, want the tree root's role %q", topic, rootTopic)
	}
	if held := r.d.claim(architect.token); held.Session != architect.session || held.Locator == nil {
		t.Fatalf("the relay named session %s but the daemon has no running architect there: %+v", architect.session, held)
	}
	t.Logf("architect %s of %s actually received finding event %s, %q", architect.session, root, received.EventID, received.text())
	barrier := "After " + finding
	barrierStatus, barrierBody := publish(rootTopic, barrier, nil)
	if barrierStatus != http.StatusOK {
		t.Fatalf("send receipt barrier = %d %s", barrierStatus, barrierBody)
	}
	receiveFinding(t, inbox, "", barrier, finding, refusal)

	if late {
		worker.submit(t, client, report.Facts{Summary: "Forwarded the finding to the root architect.",
			Rating: new(4), RatingReason: new("The plan gave the work an independent review.")})
		worker.worker.endTurn()
		if issue != root {
			next := fmt.Sprintf(":::plan_task{#repair role=\"implementer\" merges=\"false\" workspace=\"worktree\"}\nFix this finding: %s\n:::\n",
				received.text())
			rootPlan := r.document("plan.md", next)
			if status, body := r.registerPlan(rootPlan, 1); status != http.StatusOK {
				t.Fatalf("root architect could not select the finding's task: %d %s", status, body)
			}
			approveTypedPlan(r)
			startFindingRepair(r, client, received, retroBase)
		}
		return
	}

	needs := ""
	if control != "early-start" {
		needs = fmt.Sprintf(" needs=%q", "dispatch://"+issue+"/artifact/plan-md#b-work")
	}
	next := fmt.Sprintf("\n:::plan_task{#repair role=\"implementer\" merges=\"false\" workspace=\"worktree\"%s}\nFix this finding: %s\n:::\n", needs, received.text())
	updateTypedPlan(r, artifact, 2, form+next, http.StatusOK)
	view := readTypedPlan(t, client, issue)
	active := attestationAttempt(t, view, merger.start.Run)
	slot := typedPlanSlot(t, view, "repair")
	t.Logf("plan version 2 selected while merger %s is current=%t; repair ready=%t launch_ready=%t attempt=%q",
		active.ID, active.Current, slot.Ready, slot.LaunchReady, slot.Attempt)
	if !active.Current || active.Report != nil || slot.Ready || slot.LaunchReady || slot.Attempt != "" || len(view.FailureRounds) != 0 {
		t.Errorf("new task did not wait behind the still-running merge: merger %+v, repair %+v, returns %+v",
			active, slot, view.FailureRounds)
	}
	var granted string
	awaitGrant := func() {
		testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to grant the repair", func() bool {
			granted = typedPlanSlot(t, readTypedPlan(t, client, issue), "repair").Attempt
			return granted != ""
		})
	}
	if control == "early-start" {
		awaitGrant()
	}
	nextHead, finalizationSeq := finishFindingMerge(r, client, listener, merger, branch, head, number)
	if granted == "" {
		awaitGrant()
	}
	var grantSeq int64
	if err := provider.QueryRow(t.Context(), `select (task->>'team_seq')::bigint from workflow_task_attempts
		where issue_key = $1 and id = $2::uuid`, issue, granted).Scan(&grantSeq); err != nil {
		t.Fatalf("read the stored grant sequence for repair attempt %s: %v", granted, err)
	}
	t.Logf("Dispatch granted repair attempt %s at issue sequence %d; protected finalization was sequence %d", granted, grantSeq, finalizationSeq)
	if finalizationSeq <= 0 || grantSeq < finalizationSeq {
		t.Fatalf("repair was granted before protected finalization: grant sequence %d, finalization sequence %d", grantSeq, finalizationSeq)
	}
	repair := startFindingRepair(r, client, received, nextHead)
	if repair.start.Run != granted {
		t.Fatalf("started repair attempt %s, want the checked grant %s", repair.start.Run, granted)
	}
	requireAttestationResult(t, readTypedPlan(t, client, issue), "work", workReceipt)
}

func startFindingRepair(r *tasksRig, client *dispatch.HTTPClient, received idleRigEnvelope, head string) attestationTask {
	t := r.t
	t.Helper()
	repair := takeAttestationTask(r, client, "repair", claim.RoleImplementer, head, 0)
	if !strings.Contains(repair.message, received.text()) {
		t.Fatalf("new task did not carry the received evidence: %q", repair.message)
	}
	t.Logf("new task repair started on %s in session %s attempt %s launch %d at %s",
		r.key, repair.saved.Session, repair.start.Run, repair.start.Launch, head)
	return repair
}

func finishFindingMerge(r *tasksRig, client *dispatch.HTTPClient, listener *idleRigListener, merger attestationTask, branch, head string, number int) (string, int64) {
	r.t.Helper()
	merged, finalizationSeq := landFindingMerge(r, listener, branch, head, number)
	reportFindingMerge(r, client, merger, head, number, merged)
	return merged, finalizationSeq
}

func landFindingMerge(r *tasksRig, listener *idleRigListener, branch, head string, number int) (string, int64) {
	t := r.t
	t.Helper()
	pullPath := fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, number)
	var pull map[string]any
	r.hub("merge", http.MethodGet, pullPath, nil, http.StatusOK, &pull)
	merged := mergeAttestationInput(r, "main", branch)
	r.hub("merge", http.MethodPatch, pullPath, map[string]string{"state": "closed"}, http.StatusOK, nil)
	r.githubMu.Lock()
	r.merged[number] = merged
	r.githubMu.Unlock()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	pull["state"], pull["merged"], pull["merge_commit_sha"] = "closed", true, merged
	pull["merged_at"], pull["closed_at"], pull["updated_at"] = now, now, now
	pull["user"] = map[string]any{"login": "fixture-worker", "type": "User"}
	payload, err := json.Marshal(map[string]any{
		"action": "closed", "number": number, "pull_request": pull,
		"repository": map[string]any{"id": attestationRepositoryID, "full_name": liveRepo,
			"name": "widgets", "default_branch": "main", "owner": map[string]string{"login": "acme"}},
		"installation": map[string]int{"id": 77}, "sender": map[string]string{"login": "fixture-worker", "type": "User"},
	})
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(findingWebhookSecret))
	mac.Write(payload)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, listener.url+"/webhook/github", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Event", "pull_request")
	request.Header.Set("X-GitHub-Delivery", "land-"+r.key)
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("Envoy webhook of merged %s#%d = %d %s", liveRepo, number, response.StatusCode, body)
	}
	var finalizationSeq int64
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to record protected finalization from the webhook", func() bool {
		for _, event := range scratchEventsOf(t, r.dispatch.base, r.key) {
			if event.Type != "pull_request.finalized" {
				continue
			}
			var final struct {
				Number    int    `json:"number"`
				Head      string `json:"head"`
				Merge     string `json:"merge"`
				Protected bool   `json:"protected"`
			}
			if err := json.Unmarshal(event.Payload, &final); err != nil {
				t.Fatal(err)
			}
			if final.Number == number && final.Head == head && final.Merge == merged && final.Protected {
				finalizationSeq = event.Seq
				t.Logf("Dispatch recorded protected merge from webhook as event %d, sequence %d, %s", event.ID, event.Seq, event.Payload)
				return true
			}
		}
		return false
	})
	return merged, finalizationSeq
}

func reportFindingMerge(r *tasksRig, client *dispatch.HTTPClient, merger attestationTask, head string, number int, merged string) {
	t := r.t
	t.Helper()
	receipt := merger.submit(t, client, report.Facts{Summary: "Merged the change.", Commit: head,
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: number, MergeCommit: merged}})
	merger.worker.endTurn()
	t.Logf("the same merger finished attempt %s launch %d with receipt %s at protected head %s",
		merger.start.Run, merger.start.Launch, receipt.ID, merged)
}

func findingInbox(t *testing.T, listener *idleRigListener, bus *nats.Conn, worker *stepClaimant) (<-chan idleRigEnvelope, *nats.Subscription) {
	t.Helper()
	session := worker.session
	messages := make(chan idleRigEnvelope, 128)
	sub, err := bus.Subscribe(idleRigDeliverSubjectPrefix+session, func(msg *nats.Msg) {
		if msg.Header.Get(idleRigProbeHeader) != "1" {
			var envelope idleRigEnvelope
			if err := json.Unmarshal(msg.Data, &envelope); err != nil {
				t.Errorf("decode the Envoy relay of %s: %v", session, err)
				return
			}
			messages <- envelope
		}
		_ = msg.Respond([]byte(idleRigRelayDone))
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := bus.Flush(); err != nil {
		t.Fatal(err)
	}
	for _, call := range []struct {
		path string
		body map[string]any
	}{
		{"/v1/interests/subscribe", map[string]any{"session_id": session, "topics": []string{}, "self_subscribed": true,
			"delivery": map[string]any{"consumer": true, "epoch": fmt.Sprint(worker.r.d.claim(worker.token).Generation)}}},
		{"/v1/roles/set", map[string]any{"session_id": session, "role": string(worker.token)}},
	} {
		if status, answer := listener.call(call.path, call.body); status != http.StatusOK {
			t.Fatalf("%s of %s = %d %s", call.path, session, status, answer)
		}
	}
	return messages, sub
}

func receiveFinding(t *testing.T, inbox <-chan idleRigEnvelope, eventID, text string, unexpected ...string) idleRigEnvelope {
	t.Helper()
	timer := time.NewTimer(4 * time.Second)
	defer timer.Stop()
	for {
		select {
		case envelope := <-inbox:
			if envelope.text() == text {
				if envelope.EventID == "" {
					t.Fatalf("the Envoy relay of %q has no event ID", text)
				}
				if eventID != "" && envelope.EventID != eventID {
					t.Fatalf("the Envoy relay of %q carried event %s, want published event %s", text, envelope.EventID, eventID)
				}
				return envelope
			}
			for _, forbidden := range unexpected {
				if envelope.text() == forbidden {
					t.Fatalf("the architect received an unexpected Envoy relay of %q: %+v", forbidden, envelope)
				}
			}
		case <-timer.C:
			t.Fatalf("the architect received no Envoy relay carrying %q", text)
		}
	}
}
