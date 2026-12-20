package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
)

// githubRelayOwner owns every repository these rows deliver GitHub events of.
const githubRelayOwner = "acme"

// ciResultsWorkflow is the file name of the CI-results workflow (contracts.CIResultsPath), whose
// every run Dispatch's CI lane reads.
const ciResultsWorkflow = "ci-results.yaml"

// githubRelayRig is a relay rig whose one session follows every GitHub event of one repository,
// with the listener's GitHub webhook route publishing onto the rig's stream as main.go's route
// does (webhook.GitHubHandler over the listener's own client), so each event a row delivers is
// the envelope the normalizer makes of it. The relay's clock never moves, so no receipt wait ends
// and no pause restarts the relay to send a frame again.
type githubRelayRig struct {
	*relayRig
	repo      string
	sessionID string
	standIn   *sessionStandIn
	hook      http.Handler
}

// newGithubRelayRig is the rig for repo, its session registered and its stand-in answering each
// frame received and done.
func newGithubRelayRig(t *testing.T, repo string) *githubRelayRig {
	t.Helper()
	rig, _ := newRelayRigOnFakeClock(t)
	g := &githubRelayRig{relayRig: rig, repo: repo, sessionID: "ses_" + repo,
		hook: webhook.GitHubHandler(webhookSecret, "@legion", "", rig.harness.client, noCI{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))}
	g.standIn = startSessionStandIn(t, rig.url, g.sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(g.sessionID, "epoch-1", g.topics()))
	return g
}

// topics is the topic the session follows: every GitHub event of the rig's repository.
func (g *githubRelayRig) topics() string {
	return contracts.GithubRepositoryPrefix(githubRelayOwner, g.repo) + ".>"
}

// repository is the repository object of the rig's deliveries, whose default branch is main.
func (g *githubRelayRig) repository() map[string]any {
	return map[string]any{"name": g.repo, "full_name": githubRelayOwner + "/" + g.repo, "owner": map[string]any{"login": githubRelayOwner}, "default_branch": "main"}
}

// deliver posts one signed GitHub delivery of event with body to the webhook route, and fails the
// test unless the route stored it: the route answers 200 only once the stream has acknowledged
// every envelope it publishes of the delivery.
func (g *githubRelayRig) deliver(t *testing.T, event string, body map[string]any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the %s delivery: %v", event, err)
	}
	recorder := httptest.NewRecorder()
	g.hook.ServeHTTP(recorder, githubDelivery(event, "d-"+id.New(), string(raw)))
	wantDeliveryServed(t, "the "+event+" delivery", recorder)
}

// pullRequest is the body of a pull_request delivery of action for pull request 7 of the rig's
// repository, merged or not, whose pull request's description is body.
func (g *githubRelayRig) pullRequest(action string, merged bool, body string) map[string]any {
	state := "open"
	if merged {
		state = "closed"
	}
	return map[string]any{
		"action":     action,
		"repository": g.repository(),
		"sender":     map[string]any{"login": "octocat"},
		"pull_request": map[string]any{
			"number": 7, "title": "Teach the relay what a session reads", "body": body,
			"html_url": "https://example.invalid/" + githubRelayOwner + "/" + g.repo + "/pull/7",
			"user":     map[string]any{"login": "octocat"}, "author_association": "MEMBER",
			"state": state, "draft": false, "merged": merged,
			"head": map[string]any{"ref": "feature/relay", "sha": "head-sha", "repo": map[string]any{"full_name": githubRelayOwner + "/" + g.repo}},
			"base": map[string]any{"ref": "main"},
		},
	}
}

// commentEdit is the body of an edited delivery of event, issue_comment or
// pull_request_review_comment, of a comment on item 9 of the rig's repository: with changes.body,
// as GitHub writes it for an edit that changed the body, when changed, and with an empty changes
// otherwise.
func (g *githubRelayRig) commentEdit(event string, changed bool) map[string]any {
	changes := map[string]any{}
	if changed {
		changes["body"] = map[string]any{"from": "The comment as it read before the edit"}
	}
	body := map[string]any{
		"action":     "edited",
		"repository": g.repository(),
		"sender":     map[string]any{"login": "octocat"},
		"changes":    changes,
		"comment": map[string]any{
			"body": "The comment as it reads now", "user": map[string]any{"login": "octocat"}, "author_association": "MEMBER",
			"html_url": "https://example.invalid/" + githubRelayOwner + "/" + g.repo + "/9#comment", "path": "README.md", "line": 3,
		},
	}
	item := map[string]any{"number": 9, "title": "Say what a session reads", "user": map[string]any{"login": "octocat"}, "head": map[string]any{"sha": "head-sha"}}
	if event == "issue_comment" {
		body["issue"] = item
	} else {
		body["pull_request"] = item
	}
	return body
}

// workflowRun is the body of a workflow_run delivery of action, of run 41 of the workflow file
// .github/workflows/<file> on branch of the rig's repository, of a push and naming no pull request.
func (g *githubRelayRig) workflowRun(action, file, branch string) map[string]any {
	run := map[string]any{
		"id": 41, "run_attempt": 1, "name": "CI results", "path": ".github/workflows/" + file, "head_branch": branch,
		"head_repository": map[string]any{"full_name": githubRelayOwner + "/" + g.repo}, "event": "push", "head_sha": "run-sha",
		"status":        map[string]string{"requested": "queued", "in_progress": "in_progress", "completed": "completed"}[action],
		"pull_requests": []any{},
		"html_url":      "https://example.invalid/" + githubRelayOwner + "/" + g.repo + "/actions/runs/41",
	}
	if action == "completed" {
		run["conclusion"] = "success"
	}
	return map[string]any{"action": action, "repository": g.repository(), "sender": map[string]any{"login": "octocat"}, "workflow_run": run}
}

// framesBeforeMarker stores a marker on the session's own agent subject after every delivery the
// row made, and returns the frames the session received before the marker, in stream order, once
// the session's consumer has every message through the marker acknowledged. The relay sends
// frames in stream order, and acknowledges each event it withholds as it reaches it, so those are
// every frame the session is sent of the row's deliveries, and every event the relay withheld is
// acknowledged.
func (g *githubRelayRig) framesBeforeMarker(t *testing.T) []relayedFrame {
	t.Helper()
	marker, markerSeq := g.storeEvent(t, contracts.LegacyAgentSubject(g.sessionID))
	var frames []relayedFrame
	for {
		frame := testwait.Receive(t, fmt.Sprintf("the frames through marker event %q (received before it: %v)", marker.EventID, frameEvents(frames)), g.standIn.frames)
		if frame.item.EventID == marker.EventID {
			awaitAcked(t, g.consumers, g.sessionID, markerSeq)
			return frames
		}
		frames = append(frames, frame)
	}
}

// requireWithheldCounted fails the test unless envoy_session_github_withheld_total on the rig's
// /metrics counts at least one event under each of reasons. A redelivered event is withheld and
// counted again, so the row asserts no exact count.
func (g *githubRelayRig) requireWithheldCounted(t *testing.T, reasons ...string) {
	t.Helper()
	page := registryBody(t, g.harness.metrics)
	for _, reason := range reasons {
		if got := counterValue(t, page, `envoy_session_github_withheld_total{reason="`+reason+`"}`); got < 1 {
			t.Errorf("envoy_session_github_withheld_total{reason=%q} = %d, want at least 1:\n%s", reason, got, page)
		}
	}
}

// githubPayload is the payload of item, a GitHub event's flat object of strings.
func githubPayload(t *testing.T, item contracts.Envelope) map[string]string {
	t.Helper()
	var payload map[string]string
	if err := json.Unmarshal([]byte(item.Payload), &payload); err != nil {
		t.Fatalf("decode the payload of %s on %s: %v", item.EventID, item.Topic, err)
	}
	return payload
}

// frameFacts is, for each frame, the values of its payload's fields, space-separated, as a row
// compares what reached the session.
func frameFacts(t *testing.T, frames []relayedFrame, fields ...string) []string {
	t.Helper()
	facts := make([]string, len(frames))
	for i, frame := range frames {
		payload := githubPayload(t, frame.item)
		values := make([]string, len(fields))
		for j, field := range fields {
			values[j] = payload[field]
		}
		facts[i] = strings.Join(values, " ")
	}
	return facts
}

// frameSubjects is the subject each frame says the stream stored its message on.
func frameSubjects(frames []relayedFrame) []string {
	subjects := make([]string, len(frames))
	for i, frame := range frames {
		subjects[i] = frame.msg.Header.Get(relayHeaderSubject)
	}
	return subjects
}

// readOnADurable reads the first n messages stored under subject on a durable consumer of the
// test's own, name, that starts at the stream's first message, and acknowledges each: a service
// that reads GitHub events (the Legion daemon's intake, Dispatch's delivery intake) reads them on
// a durable of its own, never through a session's relay.
func readOnADurable(t *testing.T, rig *relayRig, name, subject string, n int) []*natsgo.Msg {
	t.Helper()
	sub, err := rig.harness.client.JS().SubscribeSync(subject, natsgo.Durable(name), natsgo.DeliverAll(), natsgo.AckExplicit(), natsgo.BindStream(bus.Stream))
	if err != nil {
		t.Fatalf("open the durable %s on %s: %v", name, subject, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	ctx := testwait.Context(t)
	messages := make([]*natsgo.Msg, 0, n)
	for len(messages) < n {
		msg, err := sub.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatalf("read message %d of %d on the durable %s: %v", len(messages)+1, n, name, err)
		}
		if err := msg.Ack(); err != nil {
			t.Fatalf("acknowledge message %d on the durable %s: %v", len(messages)+1, name, err)
		}
		messages = append(messages, msg)
	}
	return messages
}

// durableEnvelope is msg, a message a durable read, as the stream holds it (storedEnvelope): its
// stream sequence, when the stream stored it, and its envelope.
func durableEnvelope(t *testing.T, msg *natsgo.Msg) storedEnvelope {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal(msg.Data, &item); err != nil {
		t.Fatalf("decode the stored message on %s: %v", msg.Subject, err)
	}
	meta, err := msg.Metadata()
	if err != nil {
		t.Fatalf("read the stored message's metadata on %s: %v", msg.Subject, err)
	}
	return storedEnvelope{seq: meta.Sequence.Stream, at: meta.Timestamp, item: item}
}

// A session is sent a pull request event without its pull request's body: the frame's payload
// holds every field the stored payload holds but body and body_truncated, and its envelope every
// field of the stored one but that payload. The description is longer than the payload's cap, so
// the stream stores its first part with body_truncated, and the frame leaves both out.
func TestASessionGetsAPullRequestEnvelopeWithoutItsBody(t *testing.T) {
	t.Parallel()
	g := newGithubRelayRig(t, "relay_pr_body")
	g.deliver(t, "pull_request", g.pullRequest("opened", false, strings.Repeat("A long description. ", 200)))

	frames := g.framesBeforeMarker(t)
	if len(frames) != 1 {
		t.Fatalf("the session received %d frames of the pull request event, want 1: %v", len(frames), frameEvents(frames))
	}
	frame := frames[0]
	held := storedEnvelopes(t, g.harness.client, frame.msg.Header.Get(relayHeaderSubject))
	if len(held) != 1 || held[0].seq != frame.seq {
		t.Fatalf("the stream holds %d messages on the frame's subject, want the one the frame carries, at %d", len(held), frame.seq)
	}
	stored := held[0].item
	storedPayload := githubPayload(t, stored)
	if storedPayload["body"] == "" || storedPayload["body_truncated"] != "true" {
		t.Fatalf("the stream stored the pull request with body %q and body_truncated %q, want its description's first part, cut", storedPayload["body"], storedPayload["body_truncated"])
	}
	want := maps.Clone(storedPayload)
	delete(want, "body")
	delete(want, "body_truncated")
	if got := githubPayload(t, frame.item); !maps.Equal(got, want) {
		t.Fatalf("the session's frame carries the payload %v, want the stored payload without its body: %v", got, want)
	}
	sent := frame.item
	sent.Payload = stored.Payload
	if !reflect.DeepEqual(sent, stored) {
		t.Fatalf("the session's frame carries the envelope %+v, want the stored envelope but for its payload: %+v", sent, stored)
	}
}

// The stream keeps a pull request event whole: a durable that is not a session's, as the Legion
// daemon's intake reads pull request events on a durable of its own (pullRequestFact reads the
// body), reads the body the session's frame of the same stored message leaves out.
func TestTheDaemonsConsumerStillGetsThePullRequestBody(t *testing.T) {
	t.Parallel()
	g := newGithubRelayRig(t, "relay_pr_daemon")
	const description = "Closes the gap the daemon reads off this description."
	g.deliver(t, "pull_request", g.pullRequest("synchronize", false, description))

	frames := g.framesBeforeMarker(t)
	if len(frames) != 1 {
		t.Fatalf("the session received %d frames of the pull request event, want 1: %v", len(frames), frameEvents(frames))
	}
	if payload := githubPayload(t, frames[0].item); payload["body"] != "" {
		t.Fatalf("the session's frame carries the body %q, want none", payload["body"])
	}
	stored := durableEnvelope(t, readOnADurable(t, g.relayRig, "daemon_"+g.repo, g.topics(), 1)[0])
	if stored.seq != frames[0].seq {
		t.Fatalf("the daemon's durable read stream sequence %d first, want the session's frame's %d", stored.seq, frames[0].seq)
	}
	if got := githubPayload(t, stored.item)["body"]; got != description {
		t.Fatalf("the daemon's durable read the body %q, want the pull request's description %q", got, description)
	}
}

// A pull request's dequeued that followed its merge (merged true) reaches no session: the relay
// acknowledges it and counts it. A dequeued of a pull request the merge queue let go unmerged
// (merged false) still reaches the session.
func TestASessionGetsNoDequeuedAfterAMerge(t *testing.T) {
	t.Parallel()
	g := newGithubRelayRig(t, "relay_pr_dequeued")
	g.deliver(t, "pull_request", g.pullRequest("dequeued", true, "Merged by the queue."))
	g.deliver(t, "pull_request", g.pullRequest("dequeued", false, "Taken out of the queue."))

	if got, want := frameFacts(t, g.framesBeforeMarker(t), "action", "merged"), []string{"dequeued false"}; !slices.Equal(got, want) {
		t.Fatalf("the session received the pull request events %q, want %q: the dequeued of the unmerged pull request alone", got, want)
	}
	g.requireWithheldCounted(t, withheldDequeuedAfterMerge)
}

// A pull request's auto_merge_enabled, auto_merge_disabled, labeled and converted_to_draft reach
// no session: the relay acknowledges each and counts it under its action. The ready_for_review
// after them still reaches the session.
func TestASessionGetsNoAutoMergeLabeledOrDraftEvent(t *testing.T) {
	t.Parallel()
	g := newGithubRelayRig(t, "relay_pr_actions")
	for _, action := range []string{"auto_merge_enabled", "auto_merge_disabled", "labeled", "converted_to_draft", "ready_for_review"} {
		g.deliver(t, "pull_request", g.pullRequest(action, false, "The description."))
	}

	if got, want := frameFacts(t, g.framesBeforeMarker(t), "action"), []string{"ready_for_review"}; !slices.Equal(got, want) {
		t.Fatalf("the session received the pull request events %q, want %q", got, want)
	}
	g.requireWithheldCounted(t, "pull_request_auto_merge_enabled", "pull_request_auto_merge_disabled", "pull_request_labeled", "pull_request_converted_to_draft")
}

// An edit of an issue comment or a review comment whose body did not change reaches no session:
// GitHub's delivery carries no changes.body, the normalizer writes body_changed false, and the
// relay acknowledges the event and counts it. An edit whose body changed, of either kind, still
// reaches the session with body_changed true.
func TestACommentEditWithTheSameBodyReachesNoSession(t *testing.T) {
	t.Parallel()
	g := newGithubRelayRig(t, "relay_comment_edit")
	for _, event := range []string{"issue_comment", "pull_request_review_comment"} {
		g.deliver(t, event, g.commentEdit(event, false))
	}
	for _, event := range []string{"issue_comment", "pull_request_review_comment"} {
		g.deliver(t, event, g.commentEdit(event, true))
	}

	if got, want := frameFacts(t, g.framesBeforeMarker(t), "action", "parent_kind", "body_changed"), []string{"edited issue true", "edited pr true"}; !slices.Equal(got, want) {
		t.Fatalf("the session received the comment edits %q, want %q: the two whose body changed alone", got, want)
	}
	g.requireWithheldCounted(t, withheldCommentBodyUnchanged)
}

// A workflow run reaches a session only when its action is completed: the relay acknowledges a
// requested and an in_progress run and counts each.
func TestAWorkflowRunReachesASessionOnlyWhenCompleted(t *testing.T) {
	t.Parallel()
	g := newGithubRelayRig(t, "relay_workflow_session")
	for _, action := range []string{"requested", "in_progress", "completed"} {
		g.deliver(t, "workflow_run", g.workflowRun(action, "build.yaml", "feature/relay"))
	}

	frames := g.framesBeforeMarker(t)
	if got, want := frameFacts(t, frames, "action", "status"), []string{"completed completed"}; !slices.Equal(got, want) {
		t.Fatalf("the session received the workflow runs %q, want %q", got, want)
	}
	if got, want := frameSubjects(frames), []string{contracts.GithubWorkflowSubject(githubRelayOwner, g.repo, "build.yaml", "completed")}; !slices.Equal(got, want) {
		t.Fatalf("the session's workflow run was stored on %q, want %q", got, want)
	}
	g.requireWithheldCounted(t, withheldWorkflowRunNotCompleted)
}

// The relay's rule changes nothing the listener publishes: each action of a CI-results run on the
// default branch is stored on its workflow subject and its default-branch copy's, and a durable
// that is not a session's, as Dispatch's delivery intake reads every GitHub event on a durable of
// its own (readCIResultsRun among its readers), reads all six, while the session that follows the
// same repository is sent the completed run's two alone.
func TestAWorkflowRunOfEachActionStillReachesTheGithubStream(t *testing.T) {
	t.Parallel()
	g := newGithubRelayRig(t, "relay_workflow_github_stream")
	// stored is each subject the listener stores the runs on, in publish order; want is each with
	// the action of the run stored there.
	var stored, want []string
	for _, action := range []string{"requested", "in_progress", "completed"} {
		g.deliver(t, "workflow_run", g.workflowRun(action, ciResultsWorkflow, "main"))
		for _, subject := range []string{
			contracts.GithubDefaultBranchWorkflowSubject(githubRelayOwner, g.repo, ciResultsWorkflow, action, "push"),
			contracts.GithubWorkflowSubject(githubRelayOwner, g.repo, ciResultsWorkflow, action),
		} {
			stored = append(stored, subject)
			want = append(want, subject+" "+action)
		}
	}

	frames := g.framesBeforeMarker(t)
	if got, want := frameSubjects(frames), stored[4:]; !slices.Equal(got, want) {
		t.Fatalf("the session received the workflow runs stored on %q, want the completed run's alone, %q", got, want)
	}
	var read []string
	for _, msg := range readOnADurable(t, g.relayRig, "github_stream_"+g.repo, g.topics(), len(stored)) {
		read = append(read, msg.Subject+" "+githubPayload(t, durableEnvelope(t, msg).item)["action"])
	}
	if !slices.Equal(read, want) {
		t.Fatalf("the durable read the workflow runs %q, want every action's run on its two subjects, %q", read, want)
	}
}

// githubRuleEnvelope is a stored envelope of source on topic, carrying payload, as the rule's table
// hands it to sessionGithubFrame.
func githubRuleEnvelope(t *testing.T, topic, source string, payload map[string]string) []byte {
	t.Helper()
	item := listenerTestEnvelope(topic, "github.rule-"+id.New())
	item.Source = source
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("encode the payload: %v", err)
		}
		item.Payload = string(encoded)
	}
	return marshalListenerEnvelope(t, item)
}

// The session's GitHub rule (sessionGithubFrame) decides a frame by the envelope the stream
// stored alone: it withholds the events no session acts on, under their reason, sends a pull
// request event without its pull request's body, and sends every other frame as the stream stored
// it, a frame it cannot read as a GitHub event's envelope and a GitHub envelope on a subject that
// is no GitHub subject included.
func TestTheSessionGithubRuleDecidesEachFrame(t *testing.T) {
	t.Parallel()
	pr := contracts.GithubSubject(githubRelayOwner, "relay_rule", "pr.7")
	comment := contracts.GithubSubject(githubRelayOwner, "relay_rule", "issue.9.comment")
	workflow := func(action string) string {
		return contracts.GithubWorkflowSubject(githubRelayOwner, "relay_rule", "build.yaml", action)
	}
	pullRequest := func(action, merged string, more ...string) map[string]string {
		payload := map[string]string{"kind": "pr", "action": action, "repo": githubRelayOwner + "/relay_rule", "number": "7", "merged": merged}
		for i := 0; i+1 < len(more); i += 2 {
			payload[more[i]] = more[i+1]
		}
		return payload
	}
	for _, row := range []struct {
		name     string
		subject  string
		data     []byte
		withheld string
		// leftOut is the payload keys the frame sends without; nil sends the stored bytes.
		leftOut []string
	}{
		{name: "a pull request's opened goes out without its body and its cut mark", subject: pr,
			data:    githubRuleEnvelope(t, pr, "github", pullRequest("opened", "false", "body", "The description.", "body_truncated", "true")),
			leftOut: []string{"body", "body_truncated"}},
		{name: "a merged pull request's closed goes out without its body", subject: pr,
			data:    githubRuleEnvelope(t, pr, "github", pullRequest("closed", "true", "body", "The description.")),
			leftOut: []string{"body"}},
		{name: "a pull request event keeps a stored envelope field this build does not declare", subject: pr,
			data:    withEnvelopeField(t, githubRuleEnvelope(t, pr, "github", pullRequest("edited", "false", "body", "The description.")), "field_of_a_later_release", `"kept"`),
			leftOut: []string{"body"}},
		{name: "a pull request event whose payload holds no body goes out as stored", subject: pr,
			data: githubRuleEnvelope(t, pr, "github", pullRequest("synchronize", "false"))},
		{name: "a dequeued after a merge is withheld", subject: pr,
			data: githubRuleEnvelope(t, pr, "github", pullRequest("dequeued", "true", "body", "b")), withheld: withheldDequeuedAfterMerge},
		{name: "a dequeued of an unmerged pull request goes out without its body", subject: pr,
			data: githubRuleEnvelope(t, pr, "github", pullRequest("dequeued", "false", "body", "b")), leftOut: []string{"body"}},
		{name: "an auto_merge_enabled is withheld", subject: pr,
			data: githubRuleEnvelope(t, pr, "github", pullRequest("auto_merge_enabled", "false")), withheld: "pull_request_auto_merge_enabled"},
		{name: "an auto_merge_disabled is withheld", subject: pr,
			data: githubRuleEnvelope(t, pr, "github", pullRequest("auto_merge_disabled", "false")), withheld: "pull_request_auto_merge_disabled"},
		{name: "a labeled is withheld", subject: pr,
			data: githubRuleEnvelope(t, pr, "github", pullRequest("labeled", "false", "body", "b")), withheld: "pull_request_labeled"},
		{name: "a converted_to_draft is withheld", subject: pr,
			data: githubRuleEnvelope(t, pr, "github", pullRequest("converted_to_draft", "false")), withheld: "pull_request_converted_to_draft"},
		{name: "a comment edit whose body did not change is withheld", subject: comment,
			data:     githubRuleEnvelope(t, comment, "github", map[string]string{"kind": "comment", "action": "edited", "body_changed": "false"}),
			withheld: withheldCommentBodyUnchanged},
		{name: "a comment edit whose body changed goes out as stored", subject: comment,
			data: githubRuleEnvelope(t, comment, "github", map[string]string{"kind": "comment", "action": "edited", "body_changed": "true"})},
		{name: "a comment's created goes out as stored with its body", subject: comment,
			data: githubRuleEnvelope(t, comment, "github", map[string]string{"kind": "comment", "action": "created", "body": "Hello."})},
		{name: "a requested workflow run is withheld", subject: workflow("requested"),
			data: githubRuleEnvelope(t, workflow("requested"), "github", map[string]string{"kind": "workflow", "action": "requested"}), withheld: withheldWorkflowRunNotCompleted},
		{name: "an in_progress workflow run is withheld", subject: workflow("in_progress"),
			data: githubRuleEnvelope(t, workflow("in_progress"), "github", map[string]string{"kind": "workflow", "action": "in_progress"}), withheld: withheldWorkflowRunNotCompleted},
		{name: "a completed workflow run goes out as stored", subject: workflow("completed"),
			data: githubRuleEnvelope(t, workflow("completed"), "github", map[string]string{"kind": "workflow", "action": "completed"})},
		{name: "a checks settlement goes out as stored", subject: pr + ".checks",
			data: []byte(`{"event_id":"e1","source":"github","source_event_id":"s1","topic":"` + pr + `.checks","dedupe_key":"github.checks.k","issued_at":1,"payload_summary":"checks settled","payload":"{\"kind\":\"checks\",\"passed\":{\"count\":1}}","trace_id":"t1"}`)},
		{name: "an envelope of another source on a GitHub subject goes out as stored", subject: pr,
			data: githubRuleEnvelope(t, pr, "agent", pullRequest("labeled", "false", "body", "b"))},
		{name: "a pull request's payload on an agent subject goes out as stored", subject: contracts.LegacyAgentSubject("ses_rule"),
			data: githubRuleEnvelope(t, contracts.LegacyAgentSubject("ses_rule"), "github", pullRequest("labeled", "false", "body", "b"))},
		{name: "a GitHub envelope with no payload goes out as stored", subject: pr,
			data: githubRuleEnvelope(t, pr, "github", nil)},
		{name: "a frame that is no envelope goes out as stored", subject: pr,
			data: []byte(`{"kind":"pr","action":"labeled"}`)},
		{name: "a frame that is no JSON goes out as stored", subject: pr,
			data: []byte(`not json`)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			verdict := sessionGithubFrame(row.subject, row.data)
			if verdict.withheld != row.withheld {
				t.Fatalf("sessionGithubFrame withheld the frame under %q, want %q", verdict.withheld, row.withheld)
			}
			if row.withheld != "" {
				if verdict.data != nil {
					t.Fatalf("sessionGithubFrame withheld the frame and sends %s, want nothing", verdict.data)
				}
				return
			}
			if row.leftOut == nil {
				if !bytes.Equal(verdict.data, row.data) {
					t.Fatalf("sessionGithubFrame sends %s, want the stored bytes %s", verdict.data, row.data)
				}
				return
			}
			var stored, sent contracts.Envelope
			if err := json.Unmarshal(row.data, &stored); err != nil {
				t.Fatalf("decode the stored envelope: %v", err)
			}
			if err := decodeStoredEnvelope(verdict.data, &sent); err != nil {
				t.Fatalf("the frame sessionGithubFrame sends is no envelope the session reads (%v): %s", err, verdict.data)
			}
			want := githubPayload(t, stored)
			for _, key := range row.leftOut {
				delete(want, key)
			}
			if got := githubPayload(t, sent); !maps.Equal(got, want) {
				t.Fatalf("sessionGithubFrame sends the payload %v, want %v", got, want)
			}
			sent.Payload = stored.Payload
			if !reflect.DeepEqual(sent, stored) {
				t.Fatalf("sessionGithubFrame sends the envelope %+v, want the stored one but for its payload: %+v", sent, stored)
			}
			// Every stored field but the payload goes out as its stored bytes, one that
			// contracts.Envelope does not declare included.
			var storedFields, sentFields map[string]json.RawMessage
			if err := json.Unmarshal(row.data, &storedFields); err != nil {
				t.Fatalf("decode the stored fields: %v", err)
			}
			if err := json.Unmarshal(verdict.data, &sentFields); err != nil {
				t.Fatalf("decode the sent fields: %v", err)
			}
			delete(storedFields, "payload")
			delete(sentFields, "payload")
			if !maps.EqualFunc(sentFields, storedFields, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) }) {
				t.Fatalf("sessionGithubFrame sends the fields %s, want the stored ones but for the payload: %s", verdict.data, row.data)
			}
		})
	}
}

// withEnvelopeField is data, a stored envelope, with the top-level field name set to value, a JSON
// text: a field a later release's writer adds that this build's contracts.Envelope does not
// declare.
func withEnvelopeField(t *testing.T, data []byte, name, value string) []byte {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatalf("decode the envelope: %v", err)
	}
	fields[name] = json.RawMessage(value)
	out, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode the envelope: %v", err)
	}
	return out
}
