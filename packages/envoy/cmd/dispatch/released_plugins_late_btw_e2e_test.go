//go:build e2e

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	releasedLateMachine = "released-late"

	shownAsCommentLine = "Shown as an ordinary comment. This agent cannot answer side questions until its plugin is updated. " +
		"To ask now, mention it in a new comment."
)

type releasedLateRig struct {
	natsURL  string
	cut      *releasedCut
	gate     *releasedGate
	outbox   *testnats.Proxy
	dispatch *dispatchProcess
	settings []string
	listener *listenertest.Listener
}

func newReleasedLateRig(t *testing.T) *releasedLateRig {
	t.Helper()
	releasedInput(t, storetest.DatabaseURLEnv)
	_, natsURL := testnats.Start(t)
	identity := newReleasedIdentity(t)
	rig := &releasedLateRig{
		natsURL: natsURL, cut: newReleasedCut(t, natsURL), gate: newReleasedGate(t), outbox: testnats.StartProxy(t, natsURL),
	}
	rig.dispatch = startDispatchProcessWith(t, databaseURLOf(t, storetest.OpenRelease1Mapping(t)), dispatchOptions{
		NATSURL: rig.outbox.URL(),
		Binary:  os.Getenv("RELEASED_PLUGINS_DISPATCH"),
		WebDist: releasedInput(t, "RELEASED_PLUGINS_WEB_DIST"),
		Env: map[string]string{
			"ENVOY_URL":                  rig.gate.server.URL,
			"ENVOY_ACCOUNT_TOKEN_FILE":   identity.token(t, releasedDispatch),
			"DISPATCH_OIDC_ISSUER":       identity.issuer.URL(),
			"DISPATCH_OIDC_AUDIENCE":     releasedAudience,
			"DISPATCH_LISTENER_ACCOUNTS": releasedLateMachine + "/" + releasedListener,
		},
	})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch's output:\n%s", rig.dispatch.Output.String())
		}
	})
	rig.dispatch.waitHealthy(t)
	rig.settings = append(identity.listenerSettings(),
		"ENVOY_DISPATCH_URL="+rig.dispatch.url(""),
		"ENVOY_DISPATCH_ACCOUNT_TOKEN_FILE="+identity.token(t, releasedListener),
		"ENVOY_NOTIFICATIONS_ALLOW_MSG_TTL=true")
	rig.startListener(t)
	rig.dispatch.createProject(t, releasedProject, "Core")
	if issue, _ := rig.dispatch.createIssueIn(t, releasedProject, "Ask a released plugin", "A plugin that was published."); issue != releasedIssue {
		t.Fatalf("Dispatch made issue %s, want %s", issue, releasedIssue)
	}
	return rig
}

func (r *releasedLateRig) startListener(t *testing.T) {
	t.Helper()
	r.listener = startReleasedListener(t, r.natsURL, releasedLateMachine, listenertest.Options{Token: releasedToken, Env: r.settings})
	r.gate.point(t, r.listener.URL)
}

func (r *releasedLateRig) start(t *testing.T, host *releasedHost, calls ...releasedCall) string {
	t.Helper()
	session := host.start(t, map[string]string{
		"ENVOY_URL":          r.gate.server.URL,
		"ENVOY_NATS_URL":     r.cut.proxy.URL(),
		"ENVOY_TOKEN":        releasedToken,
		"ENVOY_HEARTBEAT_MS": "2000",
		"DISPATCH_URL":       r.dispatch.url(""),
		"DISPATCH_TOKEN":     dispatchTestAgentToken,
	}, calls...)
	awaitReleasedSession(t, r.listener.URL, session, "with side questions", func(entry listenerwire.SessionInfo) bool {
		return slices.Contains(entry.Capabilities, "btw") && (len(calls) == 0 || followsReleasedTopic(entry))
	})
	return session
}

func (r *releasedLateRig) post(t *testing.T, words, session, mode string) string {
	t.Helper()
	input := map[string]any{"body": words}
	if session != "" {
		input["mentions"], input["delivery"] = []map[string]string{{"target": "session:" + session}}, mode
	}
	created := r.dispatch.call(t, http.MethodPost, "/api/v1/issues/"+releasedIssue+"/comments", jsonBody(t, input), http.StatusCreated)
	var comment struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(created, &comment); err != nil || comment.ID == "" {
		t.Fatalf("decode the comment: %v: %s", err, created)
	}
	return comment.ID
}

type releasedAttempt struct {
	Attempt        int     `json:"attempt"`
	Delivery       string  `json:"delivery"`
	State          string  `json:"state"`
	Error          *string `json:"error"`
	ReplyID        *string `json:"reply_id"`
	ShownAsComment bool    `json:"shown_as_comment"`
}

func (r *releasedLateRig) attempt(t *testing.T, comment string, number int) (attempt releasedAttempt, answer string) {
	t.Helper()
	var read struct {
		Comment struct {
			Deliveries []releasedAttempt `json:"deliveries"`
		} `json:"comment"`
	}
	raw := getJSON(t, r.dispatch, "/api/v1/comments/"+comment, &read)
	for _, attempt := range read.Comment.Deliveries {
		if attempt.Attempt == number {
			return attempt, string(raw)
		}
	}
	t.Fatalf("comment %s has no attempt %d: %s", comment, number, raw)
	return releasedAttempt{}, ""
}

func (r *releasedLateRig) awaitSent(t *testing.T, comment string, number int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("attempt %d of %s to read sent", number, comment), func() (string, bool) {
		attempt, answer := r.attempt(t, comment, number)
		if attempt.State != "sent" && attempt.State != "pending" {
			t.Fatalf("attempt %d reads %s, want sent: %s", number, attempt.State, answer)
		}
		return answer, attempt.State == "sent"
	})
}

func (r *releasedLateRig) taken(t *testing.T, host *releasedHost, session string) {
	t.Helper()
	host.awaitShown(t, tellReleasedSession(t, r.listener.URL, session), 1)
}

func (r *releasedLateRig) topicTaken(t *testing.T, host *releasedHost) {
	t.Helper()
	after := releasedWords("ASKED-OF-NOBODY")
	r.post(t, after, "", "")
	host.awaitShown(t, after, 1)
}

func (r *releasedLateRig) requireShownAsComment(t *testing.T, host *releasedHost, question releasedQuestion) {
	t.Helper()
	host.requireShown(t, question.words, 1)
	if asked := host.ask(t, "state", nil).SideQuestions; len(asked) > 0 {
		t.Errorf("%s ran the side questions %q, want none", host.plugin.name, asked)
	}
	r.awaitSent(t, question.comment, 1)
	awaitReleasedSettled(t, r.cut.conn, question.session)
	attempt, answer := r.attempt(t, question.comment, 1)
	if attempt.State != "sent" || attempt.Error != nil || attempt.ReplyID != nil {
		t.Errorf("the attempt reads %s, want sent with no error and no reply: %s", attempt.State, answer)
	}
	if !attempt.ShownAsComment {
		t.Errorf("the attempt does not read as shown as a comment: %s", answer)
		return
	}
	page := exec.CommandContext(testwait.Context(t), "bun", releasedInput(t, "RELEASED_PLUGINS_PAGE"),
		r.dispatch.url("/issues/"+releasedIssue+"/comments/"+question.comment), dispatchTestLogin,
		releasedInput(t, "RELEASED_PLUGINS_CHROMIUM"), question.words, shownAsCommentLine)
	var log bytes.Buffer
	page.Stderr = &log
	lines, err := page.Output()
	if err != nil {
		t.Fatalf("read the comment's page: %v:\n%s", err, log.String())
	}
	if got := strings.TrimSpace(string(lines)); got != "1" {
		t.Errorf("the comment's page has the line %q %s times, want once:\n%s", shownAsCommentLine, got, log.String())
	}
}

type releasedQuestion struct{ session, comment, words string }

func (r *releasedLateRig) question(t *testing.T, host *releasedHost, session string) releasedQuestion {
	t.Helper()
	question := releasedQuestion{session: session, words: releasedWords("ASKED-BY-THE-WAY")}
	host.ask(t, "refuse", map[string]any{"text": question.words})
	return question
}

func TestReleasedPluginsShowALateSideQuestionAsAComment(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T, rig *releasedLateRig, host *releasedHost)
	}{
		{"1-stored-while-the-session-is-away", func(t *testing.T, rig *releasedLateRig, host *releasedHost) {
			askedWhileAway(t, rig, host)
		}},
		{"2-given-back-once", func(t *testing.T, rig *releasedLateRig, host *releasedHost) {
			askedAndGivenBack(t, rig, host, func() {})
		}},
		{"3-given-back-once-and-the-listener-starts-again", func(t *testing.T, rig *releasedLateRig, host *releasedHost) {
			askedAndGivenBack(t, rig, host, func() {
				rig.listener.Terminate(t)
				rig.listener.WaitExit(t, "SIGTERM")
				rig.startListener(t)
			})
		}},
		{"4-in-time-with-no-topic", func(t *testing.T, rig *releasedLateRig, host *releasedHost) {
			askedInTime(t, rig, host)
		}},
		{"4b-in-time-with-the-topics-frame-behind", askedInTimeBeforeTheTopic},
		{"5-a-retry-in-steer", retriedInSteer},
		{"6-a-new-comment-as-the-line-says", mentionedInANewComment},
		{"7-the-topics-frame-first", askedAfterTheTopic},
	} {
		t.Run(row.name, func(t *testing.T) {
			eachReleasedPlugin(t, func(t *testing.T, plugin releasedPlugin) {
				rig := newReleasedLateRig(t)
				row.run(t, rig, startReleasedHost(t, plugin))
			})
		})
	}
}

func askedWhileAway(t *testing.T, rig *releasedLateRig, host *releasedHost) releasedQuestion {
	t.Helper()
	question := rig.question(t, host, rig.start(t, host, followsTheIssue))
	topic := rig.outbox.Withhold("", question.words)
	host.ask(t, "pause", nil)
	question.comment = rig.post(t, question.words, question.session, "btw")
	rig.awaitSent(t, question.comment, 1)
	testwait.Receive(t, "the topic's frame that the test holds", topic.Held())
	host.ask(t, "kill", nil)

	rig.start(t, host)
	rig.taken(t, host, question.session)
	topic.Release()
	rig.topicTaken(t, host)
	rig.requireShownAsComment(t, host, question)
	return question
}

func askedAndGivenBack(t *testing.T, rig *releasedLateRig, host *releasedHost, betweenHandOns func()) {
	question := rig.question(t, host, rig.start(t, host, followsTheIssue))
	topic := rig.outbox.Withhold("", question.words)
	rig.cut.givesBackOnce(t, question.session, question.words, func() {
		question.comment = rig.post(t, question.words, question.session, "btw")
	})
	rig.awaitSent(t, question.comment, 1)
	testwait.Receive(t, "the topic's frame that the test holds", topic.Held())
	betweenHandOns()

	rig.cut.proxy.Restore()
	rig.taken(t, host, question.session)
	topic.Release()
	rig.topicTaken(t, host)
	rig.requireShownAsComment(t, host, question)
}

func askedInTime(t *testing.T, rig *releasedLateRig, host *releasedHost) releasedQuestion {
	t.Helper()
	question := rig.question(t, host, rig.start(t, host))
	question.comment = rig.post(t, question.words, question.session, "btw")
	rig.awaitSent(t, question.comment, 1)
	rig.taken(t, host, question.session)
	rig.requireShownAsComment(t, host, question)
	return question
}

func askedInTimeBeforeTheTopic(t *testing.T, rig *releasedLateRig, host *releasedHost) {
	question := rig.question(t, host, rig.start(t, host, followsTheIssue))
	topic := rig.outbox.Withhold("", question.words)
	question.comment = rig.post(t, question.words, question.session, "btw")
	rig.awaitSent(t, question.comment, 1)
	rig.taken(t, host, question.session)
	topic.Release()
	rig.topicTaken(t, host)
	rig.requireShownAsComment(t, host, question)
}

func retriedInSteer(t *testing.T, rig *releasedLateRig, host *releasedHost) {
	question := askedWhileAway(t, rig, host)
	rig.dispatch.call(t, http.MethodPost, "/api/v1/comments/"+question.comment+"/deliveries",
		jsonBody(t, map[string]string{"target": "session:" + question.session, "delivery": "steer"}), http.StatusCreated)
	rig.awaitSent(t, question.comment, 2)
	rig.taken(t, host, question.session)
	host.requireShown(t, question.words, 2)
}

func mentionedInANewComment(t *testing.T, rig *releasedLateRig, host *releasedHost) {
	question := askedInTime(t, rig, host)
	words := releasedWords("ASKED-AGAIN")
	rig.awaitSent(t, rig.post(t, words, question.session, "steer"), 1)
	rig.taken(t, host, question.session)
	host.requireShown(t, words, 1)
}

func askedAfterTheTopic(t *testing.T, rig *releasedLateRig, host *releasedHost) {
	question := rig.question(t, host, rig.start(t, host, followsTheIssue))
	open := rig.gate.holdSends()
	t.Cleanup(open)
	question.comment = rig.post(t, question.words, question.session, "btw")
	host.awaitShown(t, question.words, 1)
	open()
	rig.awaitSent(t, question.comment, 1)
	rig.taken(t, host, question.session)
	rig.requireShownAsComment(t, host, question)
}
