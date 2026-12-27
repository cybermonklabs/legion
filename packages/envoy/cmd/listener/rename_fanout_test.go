package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	renamePair     = "sjawhar/legion=cybermonklabs/legion"
	renamePR       = "8821"
	renameSecret   = "rename-fanout-secret"
	renameSHA      = "e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8"
	renameDelivPR  = "d-rename-fanout-pr-8821"
	renameDelivRev = "d-rename-fanout-review-8821"
	renameDelivCmt = "d-rename-fanout-comment-8821"

	renameInterestCreate = "$JS.API.CONSUMER.CREATE.KV_" + bus.InterestBucket
	renameRefusedLine    = "envoy nats stream request refused while NATS reconnects; sending it again once connected"
)

var (
	renameCurPR      = contracts.GithubSubject("cybermonklabs", "legion", "pr."+renamePR)
	renameCurChecks  = contracts.GithubSubject("cybermonklabs", "legion", "pr."+renamePR+".checks")
	renameCurReview  = contracts.GithubSubject("cybermonklabs", "legion", "pr."+renamePR+".review")
	renameCurMention = contracts.GithubSubject("cybermonklabs", "legion", "pr."+renamePR+".mention")
	renameCurRepoMen = contracts.GithubSubject("cybermonklabs", "legion", "mention")
	renameCurComment = contracts.GithubSubject("cybermonklabs", "legion", "pr."+renamePR+".comment")

	renameOldPR      = contracts.GithubSubject("sjawhar", "legion", "pr."+renamePR)
	renameOldChecks  = contracts.GithubSubject("sjawhar", "legion", "pr."+renamePR+".checks")
	renameOldReview  = contracts.GithubSubject("sjawhar", "legion", "pr."+renamePR+".review")
	renameOldMention = contracts.GithubSubject("sjawhar", "legion", "pr."+renamePR+".mention")
	renameOldRepoMen = contracts.GithubSubject("sjawhar", "legion", "mention")
	renameOldComment = contracts.GithubSubject("sjawhar", "legion", "pr."+renamePR+".comment")
)

func TestRenameFansOutUnderTheFormerName(t *testing.T) {
	t.Parallel()
	rig := startRenameCase(t, "rename-on", renamePair, false)
	frames := rig.drive(t, true)

	assertRenameSubjects(t, rig.listener, "the stream", renameStoredSubjects(frames), []string{
		renameCurChecks, renameOldChecks,
		renameCurPR, renameOldPR,
		renameCurReview, renameOldReview,
		renameCurMention, renameOldMention,
		renameCurRepoMen, renameOldRepoMen,
		renameCurComment, renameOldComment,
	})

	assertRenameCopy(t, rig.listener, "the CI settlement", frames[0], frames[1])
	assertRenameCopy(t, rig.listener, "the pull_request delivery", frames[2], frames[3])

	assertRenameSubjects(t, rig.listener, "S1 (the former name)", renameMsgSubjects(rig.s1.take(t, 5)), []string{
		renameOldChecks, renameOldPR, renameOldReview, renameOldMention, renameOldComment,
	})

	assertRenameSubjects(t, rig.listener, "S2 (the former name's reviews)", renameMsgSubjects(rig.s2.take(t, 1)), []string{
		renameOldReview,
	})

	assertRenameSubjects(t, rig.listener, "S3 (the current name)", renameMsgSubjects(rig.s3.take(t, 5)), []string{
		renameCurChecks, renameCurPR, renameCurReview, renameCurMention, renameCurComment,
	})

	both := rig.s4.take(t, 10)
	assertRenameSubjects(t, rig.listener, "S4 (both names)", renameMsgSubjects(both), []string{
		renameCurChecks, renameOldChecks,
		renameCurPR, renameOldPR,
		renameCurReview, renameOldReview,
		renameCurMention, renameOldMention,
		renameCurComment, renameOldComment,
	})
	for i := 0; i < len(both); i += 2 {
		own := renameDecode(t, rig.listener, both[i].Subject, both[i].Data)
		copied := renameDecode(t, rig.listener, both[i+1].Subject, both[i+1].Data)
		if own.EventID != copied.EventID {
			t.Fatalf("S4 (both names): the frames on %s and %s carry event_id %q and %q, want one id: a client subscribed to both names dedupes by event_id and would show this event twice\n%s",
				both[i].Subject, both[i+1].Subject, own.EventID, copied.EventID, rig.listener.Output.String())
		}
	}
}

func TestRenameUnsetPublishesTheCurrentNameAlone(t *testing.T) {
	t.Parallel()
	rig := startRenameCase(t, "rename-off", "", true)
	frames := rig.drive(t, false)

	assertRenameSubjects(t, rig.listener, "the stream", renameStoredSubjects(frames), []string{
		renameCurChecks, renameCurPR, renameCurReview, renameCurMention, renameCurRepoMen, renameCurComment,
	})

	assertRenameSubjects(t, rig.listener, "S3 (the current name)", renameMsgSubjects(rig.s3.take(t, 5)), []string{
		renameCurChecks, renameCurPR, renameCurReview, renameCurMention, renameCurComment,
	})
	assertRenameSubjects(t, rig.listener, "S4 (both names)", renameMsgSubjects(rig.s4.take(t, 5)), []string{
		renameCurChecks, renameCurPR, renameCurReview, renameCurMention, renameCurComment,
	})

	if err := rig.client.Conn.Flush(); err != nil {
		t.Fatalf("flush the subscribers' connection: %v", err)
	}
	rig.s1.empty(t, rig.listener)
	rig.s2.empty(t, rig.listener)
}

type renameCase struct {
	client   *bus.Client
	listener *listenerProcess
	s1       *renameSub
	s2       *renameSub
	s3       *renameSub
	s4       *renameSub
}

func startRenameCase(t *testing.T, machineID, renames string, staleStart bool) *renameCase {
	t.Helper()
	client := setupTestNATS(t)
	seedDueCIRecord(t, client, "cybermonklabs", "legion", renamePR, renameSHA)

	rig := &renameCase{
		client: client,
		s1:     subscribeRename(t, client, "S1 (the former name)", renameOldPR, renameOldPR+".>"),
		s2:     subscribeRename(t, client, "S2 (the former name's reviews)", renameOldReview),
		s3:     subscribeRename(t, client, "S3 (the current name)", renameCurPR, renameCurPR+".>"),
		s4:     subscribeRename(t, client, "S4 (both names)", renameCurPR, renameCurPR+".>", renameOldPR, renameOldPR+".>"),
	}

	env := []string{
		"ENVOY_WEBHOOKS=github",
		"ENVOY_GITHUB_WEBHOOK_SECRET=" + renameSecret,
		"ENVOY_REVIEWER_APP_ID=1",
	}
	if renames != "" {
		env = append(env, "ENVOY_GITHUB_REPOSITORY_RENAMES="+renames)
	}
	uri := client.Conn.ConnectedUrl()
	var hold *testnats.ReplyHold
	var create *testnats.HeldReplies
	if staleStart {
		hold = testnats.StartReplyHold(t, uri)
		create = hold.Hold(renameInterestCreate)
		uri = hold.URL()
	}
	rig.listener = startListenerProcess(t, promptListenerBinary(t), uri, machineID, env...)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's output:\n%s", rig.listener.Output.String())
		}
	})
	if staleStart {
		staleRenameStart(t, rig.listener, testnats.ServerAt(client.Conn.ConnectedUrl()), hold, create)
	}
	rig.listener.waitHealthy(t)
	return rig
}

func staleRenameStart(t *testing.T, listener *listenerProcess, server *testnats.Server, hold *testnats.ReplyHold, create *testnats.HeldReplies) {
	t.Helper()
	testwait.Until(t, "the listener's interest watcher to send its first consumer create, whose answer the hold keeps, or the listener to exit", func() (string, bool) {
		select {
		case <-create.Withheld():
		case <-listener.Exited:
		default:
			return lastOutputLine(listener.Output.String()), false
		}
		return "", true
	})
	select {
	case <-listener.Exited:
		return
	default:
	}
	thaw := server.FreezeReplies(t)
	t.Cleanup(thaw)
	testwait.UntilChanged(t, "the listener to exit or to log "+strconv.Quote(renameRefusedLine), func() (string, bool, <-chan struct{}) {
		output, changed := listener.Output.Snapshot()
		select {
		case <-listener.Exited:
			return "", true, nil
		default:
		}
		return lastOutputLine(output), strings.Contains(output, renameRefusedLine), changed
	})
	thaw()
	hold.Release()
}

func (c *renameCase) drive(t *testing.T, copies bool) []bus.StoredMessage {
	t.Helper()
	per := 1
	if copies {
		per = 2
	}

	want := per
	c.awaitStream(t, want)

	postRenameWebhook(t, c.listener, "pull_request", renameDelivPR,
		`{"action":"opened","number":`+renamePR+`,`+
			`"pull_request":{"number":`+renamePR+`,"title":"rename fan-out","html_url":"https://github.com/cybermonklabs/legion/pull/`+renamePR+`","user":{"login":"rename-author"},"body":"a pull request body with no trigger in it"},`+
			`"repository":{"name":"legion","owner":{"login":"cybermonklabs"},"full_name":"cybermonklabs/legion"},`+
			`"sender":{"login":"rename-author","type":"User"}}`)
	want += per
	c.awaitStream(t, want)

	postRenameWebhook(t, c.listener, "pull_request_review", renameDelivRev,
		`{"action":"submitted",`+
			`"review":{"state":"approved","body":"reads fine to me","user":{"login":"rename-reviewer"},"html_url":"https://github.com/cybermonklabs/legion/pull/`+renamePR+`#pullrequestreview-1"},`+
			`"pull_request":{"number":`+renamePR+`,"title":"rename fan-out","html_url":"https://github.com/cybermonklabs/legion/pull/`+renamePR+`"},`+
			`"repository":{"name":"legion","owner":{"login":"cybermonklabs"},"full_name":"cybermonklabs/legion"},`+
			`"sender":{"login":"rename-reviewer","type":"User"}}`)
	want += per
	c.awaitStream(t, want)

	postRenameWebhook(t, c.listener, "issue_comment", renameDelivCmt,
		`{"action":"created",`+
			`"issue":{"number":`+renamePR+`,"title":"rename fan-out","html_url":"https://github.com/cybermonklabs/legion/pull/`+renamePR+`","pull_request":{"url":"https://api.github.com/repos/cybermonklabs/legion/pulls/`+renamePR+`"}},`+
			`"comment":{"body":"@legion please read the rename fan-out","user":{"login":"rename-author"},"html_url":"https://github.com/cybermonklabs/legion/pull/`+renamePR+`#issuecomment-1"},`+
			`"repository":{"name":"legion","owner":{"login":"cybermonklabs"},"full_name":"cybermonklabs/legion"},`+
			`"sender":{"login":"rename-author","type":"User"}}`)
	want += 3 * per
	return c.awaitStream(t, want)
}

func (c *renameCase) awaitStream(t *testing.T, count int) []bus.StoredMessage {
	t.Helper()
	ctx := testwait.Context(t)
	var frames []bus.StoredMessage
	testwait.Until(t, "the stream to hold "+strconv.Itoa(count)+" messages on notifications.github.>", func() ([]string, bool) {
		frames = renameStreamFrames(t, ctx, c.client)
		return renameStoredSubjects(frames), len(frames) >= count
	})
	return frames
}

func renameStreamFrames(t *testing.T, ctx context.Context, client *bus.Client) []bus.StoredMessage {
	t.Helper()
	var frames []bus.StoredMessage
	for seq := uint64(1); ; {
		message, err := client.NextStoredMessage(ctx, "notifications.github.>", seq)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return frames
		}
		if err != nil {
			t.Fatalf("read the stream's first message on notifications.github.> at or after sequence %d: %v", seq, err)
		}
		frames = append(frames, message)
		seq = message.Sequence + 1
	}
}

type renameSub struct {
	name string
	msgs chan *natsgo.Msg
}

func subscribeRename(t *testing.T, client *bus.Client, name string, subjects ...string) *renameSub {
	t.Helper()
	sub := &renameSub{name: name, msgs: make(chan *natsgo.Msg, 64)}
	for _, subject := range subjects {
		subscription, err := client.Conn.ChanSubscribe(subject, sub.msgs)
		if err != nil {
			t.Fatalf("%s: subscribe %s: %v", name, subject, err)
		}
		t.Cleanup(func() { _ = subscription.Unsubscribe() })
	}
	if err := client.Conn.Flush(); err != nil {
		t.Fatalf("%s: flush its subscriptions: %v", name, err)
	}
	return sub
}

func (s *renameSub) take(t *testing.T, count int) []*natsgo.Msg {
	t.Helper()
	got := make([]*natsgo.Msg, 0, count)
	for len(got) < count {
		got = append(got, testwait.Receive(t, s.name+" to receive frame "+strconv.Itoa(len(got)+1)+" of "+strconv.Itoa(count), s.msgs))
	}
	return got
}

func (s *renameSub) empty(t *testing.T, listener *listenerProcess) {
	t.Helper()
	select {
	case message := <-s.msgs:
		t.Fatalf("%s received %q with ENVOY_GITHUB_REPOSITORY_RENAMES unset, want nothing: the listener published under the former name with no rename configured\n%s",
			s.name, message.Subject, listener.Output.String())
	default:
	}
}

func postRenameWebhook(t *testing.T, listener *listenerProcess, event, delivery, body string) {
	t.Helper()
	mac := hmac.New(sha256.New, []byte(renameSecret))
	mac.Write([]byte(body))
	request, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(listener.port)+"/webhook/github", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build the %s delivery %s: %v", event, delivery, err)
	}
	request.Header.Set("X-GitHub-Delivery", delivery)
	request.Header.Set("X-GitHub-Event", event)
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	status, answer := do(t, request)
	if status != http.StatusOK {
		t.Fatalf("the %s delivery %s: status %d %q, want 200\n%s", event, delivery, status, answer, listener.Output.String())
	}
}

func assertRenameCopy(t *testing.T, listener *listenerProcess, what string, own, copied bus.StoredMessage) {
	t.Helper()
	original := renameDecode(t, listener, own.Subject, own.Data)
	second := renameDecode(t, listener, copied.Subject, copied.Data)
	if original.Topic != own.Subject {
		t.Fatalf("%s: the message stored on %s carries topic %q, want its own subject\n%s", what, own.Subject, original.Topic, listener.Output.String())
	}
	if second.Topic != copied.Subject {
		t.Fatalf("%s: the copy stored on %s carries topic %q, want its own subject\n%s", what, copied.Subject, second.Topic, listener.Output.String())
	}
	equalised := second
	equalised.Topic = original.Topic
	left, right := reflect.ValueOf(original), reflect.ValueOf(equalised)
	for i := range left.NumField() {
		field := left.Type().Field(i).Name
		if !reflect.DeepEqual(left.Field(i).Interface(), right.Field(i).Interface()) {
			t.Fatalf("%s: the copy on %s differs from the envelope on %s in %s: the copy has %#v, want the original's %#v\n%s",
				what, copied.Subject, own.Subject, field, right.Field(i).Interface(), left.Field(i).Interface(), listener.Output.String())
		}
	}
}

func assertRenameSubjects(t *testing.T, listener *listenerProcess, who string, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s holds %d subjects, want %d:\n got  %v\n want %v\n%s", who, len(got), len(want), got, want, listener.Output.String())
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s holds %q at position %d, want %q:\n got  %v\n want %v\n%s", who, got[i], i, want[i], got, want, listener.Output.String())
		}
	}
}

func renameDecode(t *testing.T, listener *listenerProcess, subject string, data []byte) contracts.Envelope {
	t.Helper()
	var envelope contracts.Envelope
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatalf("decode the message on %s: %v: %s\n%s", subject, err, data, listener.Output.String())
	}
	return envelope
}

func renameStoredSubjects(frames []bus.StoredMessage) []string {
	subjects := make([]string, 0, len(frames))
	for _, frame := range frames {
		subjects = append(subjects, frame.Subject)
	}
	return subjects
}

func renameMsgSubjects(frames []*natsgo.Msg) []string {
	subjects := make([]string, 0, len(frames))
	for _, frame := range frames {
		subjects = append(subjects, frame.Subject)
	}
	return subjects
}
