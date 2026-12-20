package main

// session_github_frames.go is the rule for what the session relay hands a session of a GitHub
// event (sessionRelays.relayNATS): only the events and the fields an agent session acts on. It
// judges a frame by the envelope the stream stored, and nothing else, and changes nothing the
// stream stores. The services that read GitHub events read the stored envelopes whole, each on a
// durable of its own and never through this relay: the Legion daemon reads a pull request's body
// and its dequeued events (packages/daemon/internal/intake), Dispatch's merge window its
// converted_to_draft, enqueued and dequeued events (internal/dispatch/delivery/window_facts.go),
// and Dispatch's CI lane every action of a workflow run (internal/dispatch/delivery/intake.go).

import (
	"encoding/json"
	"log/slog"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The reasons envoy_session_github_withheld_total counts a GitHub event under that the relay
// acknowledged without sending it to its session (sessionGithubFrame).
const (
	// withheldDequeuedAfterMerge: a pull request's dequeued that followed its merge (merged
	// true), which tells a session nothing the merge did not. A dequeued with merged false, a
	// pull request taken out of the merge queue unmerged, still reaches the session.
	withheldDequeuedAfterMerge = "pull_request_dequeued_after_merge"
	// withheldCommentBodyUnchanged: an edit of an issue or review comment whose body did not
	// change (body_changed false: GitHub's delivery carried no changes.body).
	withheldCommentBodyUnchanged = "comment_edited_body_unchanged"
	// withheldWorkflowRunNotCompleted: a workflow run of any action but completed.
	withheldWorkflowRunNotCompleted = "workflow_run_not_completed"
)

// withheldPullRequestActions is the reason, by action, of each pull request event that reaches no
// session, whatever its pull request holds.
var withheldPullRequestActions = map[string]string{
	"auto_merge_enabled":  "pull_request_auto_merge_enabled",
	"auto_merge_disabled": "pull_request_auto_merge_disabled",
	"labeled":             "pull_request_labeled",
	"converted_to_draft":  "pull_request_converted_to_draft",
}

// newSessionGithubWithheldCounter is envoy_session_github_withheld_total, the GitHub events the
// session relay acknowledged without sending them to their session, by reason.
func newSessionGithubWithheldCounter(met *metrics.Registry) *metrics.Counter {
	return met.NewCounter("envoy_session_github_withheld_total",
		"GitHub events the session relay acknowledged without sending them to their session, by reason: pull_request_dequeued_after_merge, pull_request_auto_merge_enabled, pull_request_auto_merge_disabled, pull_request_labeled, pull_request_converted_to_draft, comment_edited_body_unchanged and workflow_run_not_completed; the stream keeps each one whole for every other reader")
}

// sessionGithubVerdict is the relay's decision on one frame for its session (sessionGithubFrame):
// the bytes the frame carries, or the reason the relay withholds the frame, "" for a frame it
// sends.
type sessionGithubVerdict struct {
	data     []byte
	withheld string
}

// sessionGithubFrame decides the frame of data, the message the stream stored on subject, for the
// session the relay is to send it to. A GitHub event (a message on a GitHub subject whose envelope,
// read under the durable path's rules (decodeStoredEnvelope), has the source github) is judged by
// its payload's kind and action:
//
//   - a pull request event (kind pr) is withheld when it is a dequeued whose merged is true, or an
//     auto_merge_enabled, auto_merge_disabled, labeled or converted_to_draft
//     (withheldPullRequestActions); any other is sent with its pull request's body left out
//     (pullRequestWithoutBody);
//   - a comment's edited (kind comment: an issue_comment or a pull_request_review_comment) is
//     withheld when its body_changed is false; one whose body_changed is true, every edit the
//     stream stored before the normalizer told an unchanged body apart among them, is sent as
//     stored;
//   - a workflow run (kind workflow) is withheld unless its action is completed.
//
// Every other frame is sent as the stream stored it, a frame this cannot read as a GitHub event's
// envelope included.
func sessionGithubFrame(subject string, data []byte) sessionGithubVerdict {
	sent := sessionGithubVerdict{data: data}
	if !strings.HasPrefix(subject, contracts.GithubTopicPrefix) {
		return sent
	}
	var item contracts.Envelope
	if decodeStoredEnvelope(data, &item) != nil || item.Source != "github" {
		return sent
	}
	var payload map[string]json.RawMessage
	if json.Unmarshal([]byte(item.Payload), &payload) != nil {
		return sent
	}
	action := jsonText(payload["action"])
	switch jsonText(payload["kind"]) {
	case "pr":
		if action == "dequeued" && jsonText(payload["merged"]) == "true" {
			return sessionGithubVerdict{withheld: withheldDequeuedAfterMerge}
		}
		if reason, withheld := withheldPullRequestActions[action]; withheld {
			return sessionGithubVerdict{withheld: reason}
		}
		return pullRequestWithoutBody(payload, data)
	case "comment":
		if action == "edited" && jsonText(payload["body_changed"]) == "false" {
			return sessionGithubVerdict{withheld: withheldCommentBodyUnchanged}
		}
	case "workflow":
		if action != "completed" {
			return sessionGithubVerdict{withheld: withheldWorkflowRunNotCompleted}
		}
	}
	return sent
}

// pullRequestWithoutBody is the frame of a pull request event the stream stored as data with
// payload, with the pull request's body left out of its payload: body, and body_truncated, which
// says only how much of that body the payload held. Only the envelope's payload is replaced: every
// other field of the stored envelope, one this build's contracts.Envelope does not declare among
// them, and every other field of the payload goes out as stored. A payload that holds neither, or
// a frame that cannot be written again, sends data as it is.
func pullRequestWithoutBody(payload map[string]json.RawMessage, data []byte) sessionGithubVerdict {
	_, body := payload["body"]
	_, truncated := payload["body_truncated"]
	if !body && !truncated {
		return sessionGithubVerdict{data: data}
	}
	var stored map[string]json.RawMessage
	if json.Unmarshal(data, &stored) != nil {
		return sessionGithubVerdict{data: data}
	}
	delete(payload, "body")
	delete(payload, "body_truncated")
	rewritten, err := json.Marshal(payload)
	if err != nil {
		return sessionGithubVerdict{data: data}
	}
	if stored["payload"], err = json.Marshal(string(rewritten)); err != nil {
		return sessionGithubVerdict{data: data}
	}
	frame, err := json.Marshal(stored)
	if err != nil {
		return sessionGithubVerdict{data: data}
	}
	return sessionGithubVerdict{data: frame}
}

// withholdGithubFrame acknowledges msg, a GitHub event the relay sends sessionID none of
// (sessionGithubFrame), counts it under reason and logs it at debug level: the consumer holds it
// no longer, and nothing else is ever sent for it, so a refusal of it the relay holds ends there,
// with its line naming github_withheld (endRefusal; streamID is the stream msg was pulled from),
// as a frame an earlier listener sent and the session refused does once this one withholds it.
// An acknowledgement that fails is logged at WARN, counts nothing and keeps that refusal: the
// consumer delivers the event again, and the relay withholds it again.
func (m *sessionRelays) withholdGithubFrame(sessionID, streamID string, msg bus.SessionMessage, reason string) {
	if err := msg.Ack(); err != nil {
		m.logger.Warn("session relay could not acknowledge a GitHub event it withholds from the session; the consumer delivers it again",
			slog.String("session_id", sessionID), slog.String("subject", msg.Subject), slog.Uint64("stream_seq", msg.StreamSeq),
			slog.String("reason", reason), slog.String("error", err.Error()))
		return
	}
	m.endRefusal(sessionID, streamID, msg.StreamSeq, relayRefusalEndGithubWithheld)
	m.cfg.sessionGithubWithheld.Inc([2]string{"reason", reason})
	m.logger.LogEvent(slog.LevelDebug, "session relay withheld a GitHub event from the session",
		slog.String("session_id", sessionID), slog.String("subject", msg.Subject), slog.Uint64("stream_seq", msg.StreamSeq),
		slog.String("reason", reason))
}
