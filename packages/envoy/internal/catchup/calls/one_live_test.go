//go:build natslive

package calls

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/chains"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/program"
)

const (
	ciSubject = "notifications.github.acme.widgets.ci.workflow_job.completed"
	ciStore   = "ENVOY_CI_COPIES"
)

type ciRig struct{ *stocked }

func startCIRig(t *testing.T) ciRig {
	t.Helper()
	r := startRig(t)
	r.createStream(streamOf(ciStore, "envoy.ci.copies.>", "ci-a"))
	s := ciRig{stock(r)}
	s.listsPrivate()
	moves(s.calls)
	return s
}

func moves(c *Calls) { c.settings.Clock = c.settings.Walker.Clock }

func (s ciRig) stores(delivery, note string) (body string, raw uint64, reference contracts.Envelope) {
	s.t.Helper()
	return s.storesFor("acme/widgets", delivery, note)
}

func (s ciRig) storesFor(repository, delivery, note string) (body string, raw uint64, reference contracts.Envelope) {
	s.t.Helper()
	body = `{"action":"completed","note":"` + note + `","repository":{"full_name":"` + repository + `"},"workflow_job":{"id":51,"head_sha":"abcdef1234567890abcdef1234567890abcdef12","run_attempt":1}}`
	input := contracts.GithubEnvelopeInput{Event: "workflow_job", Delivery: delivery, EventID: "event-" + delivery, TraceID: "trace-1"}
	require.NoError(s.t, json.Unmarshal([]byte(body), &input.Body))
	event, is := contracts.GithubCICopy(input, []byte(body))
	require.True(s.t, is)
	stored := event
	stored.Topic = contracts.GitHubCICopyReferenceStreamSubject(event.Topic)
	text, err := json.Marshal(stored)
	require.NoError(s.t, err)
	raw = s.put(stored.Topic, text)
	receipt, err := contracts.GitHubCIReceiptForCopy(input, raw, 1)
	require.NoError(s.t, err)
	reference, err = contracts.GitHubCICopyReference(event, receipt, 0)
	require.NoError(s.t, err)
	return body, raw, reference
}

func (s ciRig) owes(session string, reference contracts.Envelope) native.SessionReadOneRequest {
	s.t.Helper()
	text, err := json.Marshal(reference)
	require.NoError(s.t, err)
	place := s.holdsOf(session, reference.Topic, "", string(text), nil)
	return native.SessionReadOneRequest{
		LogID: place.LogID, LogSeq: place.LogSeq,
		Copy: &native.SessionCopyPlace{MailboxID: mailIdentity, Session: session, Seq: place.Seq},
	}
}

func byList(asked native.SessionReadOneRequest) native.SessionReadOneRequest {
	asked.Copy = nil
	return asked
}

func (s ciRig) one(p *replica, session string, asked native.SessionReadOneRequest) (native.SessionReadOneResult, error) {
	s.t.Helper()
	got, err := p.calls.ReadOne(s.context(), p.conn, callerOf(s.t, session, fullMember()), asked)
	return got.Result, err
}

func (s ciRig) says(status, session string, asked native.SessionReadOneRequest) *native.SessionMailCopy {
	s.t.Helper()
	got, err := s.one(s.replica, session, asked)
	require.NoError(s.t, err)
	require.Equal(s.t, status, got.Status)
	require.Equal(s.t, status == "message", got.Message != nil)
	return got.Message
}

func (s ciRig) follows(session, topic string) {
	s.t.Helper()
	s.plant(session, listentry.List{
		ContextID: callerOf(s.t, session, fullScope).ContextID, Scope: textOf(s.t, fullScope),
		ListID: newID(), Topics: []string{topic}, TakenOff: map[string][]string{},
	})
}

func TestWhoMayReadACIEventByItsNumber(t *testing.T) {
	s := startCIRig(t)
	const owed, follower, wide, stranger = "ses_a", "ses_b", "ses_w", "ses_x"
	s.follows(wide, "notifications.github.acme.widgets.>")
	s.signIn(owed, ownTopic)
	s.signIn(stranger, ownTopic)
	s.follows(follower, "notifications.github.acme.widgets.ci.>")
	body, _, reference := s.stores("delivery-1", "one")
	asked := s.owes(owed, reference)

	message := s.says("message", owed, asked)
	require.Equal(t, asked.LogSeq, message.LogSeq)
	require.Equal(t, "message", message.Kind)
	require.Equal(t, "github", message.Publisher)
	require.Equal(t, ciSubject, message.OriginSubject)
	require.Len(t, message.MessageID, 64)
	var event contracts.Envelope
	require.NoError(t, json.Unmarshal([]byte(message.Body), &event))
	require.Equal(t, body, event.Payload)
	require.Equal(t, ciSubject, event.Topic)
	require.Equal(t, "github", event.Source)
	require.Equal(t, message, s.says("message", follower, byList(asked)))

	watcher, err := program.Name("https://cluster.example", "system:serviceaccount:billing:watch")
	require.NoError(t, err)
	s.follows(watcher, "notifications.github.acme.widgets.ci.>")
	everyones := s.calls.settings.MayFollow
	s.calls.settings.MayFollow = func(string) ([]string, error) { return []string{publicTopic}, nil }
	require.Equal(t, message, s.says("message", watcher, byList(asked)), "a replica with an older file passes over a topic of the program's list")
	s.calls.settings.MayFollow = everyones

	const elsewhere = "ses_e"
	s.follows(elsewhere, "notifications.github.acme.gadgets.ci.>")
	s.says("not_for_you", elsewhere, byList(asked))
	for _, session := range []string{owed, wide} {
		got, err := s.calls.ReadOne(s.context(), s.conn, callerOf(t, session, fullMember()), byList(asked))
		require.NoError(t, err)
		require.Equal(t, "not_for_you", got.Result.Status)
		require.Empty(t, got.Texts, "a text was read for %s, whose list names no CI events", session)
	}
	s.says("not_for_you", stranger, asked)
	wrongCopy := asked
	wrongCopy.Copy = &native.SessionCopyPlace{MailboxID: mailIdentity, Session: stranger, Seq: asked.Copy.Seq}
	s.says("not_for_you", stranger, wrongCopy)
	s.says("not_for_you", owed, wrongCopy)
	push := s.holdsOf(owed, "notifications.github.acme.widgets.push", "", string(textFrom(t, "github", "notifications.github.acme.widgets.push", "{}")), nil)
	ordinary := asked
	ordinary.LogSeq, ordinary.Copy = push.LogSeq, &native.SessionCopyPlace{MailboxID: mailIdentity, Session: owed, Seq: push.Seq}
	s.says("not_for_you", owed, ordinary)
	s.says("not_for_you", follower, byList(ordinary))
	otherNumber := asked
	otherNumber.LogSeq = push.LogSeq
	s.says("not_for_you", owed, otherNumber)

	otherMailbox := asked
	otherMailbox.Copy = &native.SessionCopyPlace{MailboxID: "mail-b." + lossValue, Session: owed, Seq: asked.Copy.Seq}
	_, err = s.one(s.replica, owed, otherMailbox)
	require.Equal(t, &Refused{Code: "other_mailbox", MailboxID: mailIdentity}, err)

	const next = "ses_n"
	s.signIn(next, ownTopic)
	s.says("not_for_you", next, asked)
	s.replaces(next, owed)
	s.says("message", next, asked)

	for session, asked := range map[string]native.SessionReadOneRequest{next: asked, follower: byList(asked)} {
		got, err := s.calls.ReadOne(s.context(), s.conn, callerOf(t, session, fullScope), asked)
		require.NoError(t, err)
		require.Equal(t, native.SessionReadOneResult{Status: "not_for_you"}, got.Result, "%s is a limited member", session)
	}
}

func TestWhatIsLeftOfACIEvent(t *testing.T) {
	s := startCIRig(t)
	const owed, follower = "ses_a", "ses_b"
	s.signIn(owed, ownTopic)
	s.follows(follower, "notifications.github.acme.widgets.ci.>")

	_, _, reference := s.stores("delivery-large", strings.Repeat("x", 1_010_000))
	large := s.owes(owed, reference)
	s.says("too_large", owed, large)

	_, raw, reference := s.stores("delivery-gone", "gone")
	gone := s.owes(owed, reference)
	silent := s.losing("$JS.API.STREAM.MSG.GET." + ciStore)
	moves(silent.calls)
	_, err := s.one(silent, owed, gone)
	var again *lists.TryAgain
	require.ErrorAs(t, err, &again)
	require.Equal(t, "the CI event is unread in its store", again.Why)
	require.NoError(t, s.js.DeleteMsg(ciStore, raw))
	s.says("ended", owed, gone)
	s.says("ended", follower, byList(gone))

	_, _, reference = s.stores("delivery-lost", "lost")
	lost := s.owes(owed, reference)
	require.NoError(t, s.js.DeleteMsg(bus.Stream, lost.LogSeq))
	s.says("ended", owed, lost)
	s.says("not_for_you", follower, byList(lost))
	otherLog := lost
	otherLog.LogID = "log-b." + lossValue
	s.says("not_for_you", owed, otherLog)

	const formerSubject = "notifications.github.acme.old-widgets.ci.workflow_job.completed"
	_, _, reference = s.stores("delivery-former", "former")
	reference.Topic = formerSubject
	former := s.owes(owed, reference)
	_, err = s.one(s.replica, owed, former)
	require.ErrorAs(t, err, &again)
	require.Equal(t, "the settings do not know the former name of a repository", again.Why)
	s.says("not_for_you", follower, byList(former))
	s.calls.settings.Renames, err = ghrename.Parse("acme/old-widgets=acme/widgets")
	require.NoError(t, err)
	require.Equal(t, formerSubject, s.says("message", owed, former).OriginSubject)
	_, _, reference = s.storesFor("acme/old-widgets", "delivery-before", "before the rename")
	before := s.owes(owed, reference)
	require.Equal(t, formerSubject, s.says("message", owed, before).OriginSubject)
	const formerFollower = "ses_o"
	s.follows(formerFollower, "notifications.github.acme.old-widgets.ci.>")
	for _, session := range []string{follower, formerFollower} {
		require.Equal(t, former.LogSeq, s.says("message", session, byList(former)).LogSeq)
		require.Equal(t, before.LogSeq, s.says("message", session, byList(before)).LogSeq)
	}

	kept := s.holds(owed, nil)
	require.NoError(t, s.js.PurgeStream(native.MailboxStream, &nats.StreamPurgeRequest{Sequence: kept.Seq}))
	_, err = s.one(s.replica, owed, former)
	require.ErrorAs(t, err, &again)
	require.Equal(t, "the copy that names the event is unread", again.Why)
	s.advance(endedAfter + time.Second)
	s.says("ended", owed, former)
}

func TestACIEventOfTheLogBeforeThePresentOneStillComes(t *testing.T) {
	s := startCIRig(t)
	const owed = "ses_a"
	s.signIn(owed, ownTopic)
	body, _, reference := s.stores("delivery-1", "one")
	shared := s.owes(owed, reference)
	_, _, reference = s.stores("delivery-2", "two")
	above := s.owes(owed, reference)
	s.loses(native.FanoutLossStoreLog, native.FanoutLoss{Value: strings.Repeat("9", 32), Before: lossValue, Through: shared.LogSeq, At: 1, StreamID: "log-a"})

	message := s.says("message", owed, shared)
	require.Equal(t, shared.LogSeq, message.LogSeq)
	var event contracts.Envelope
	require.NoError(t, json.Unmarshal([]byte(message.Body), &event))
	require.Equal(t, body, event.Payload)
	s.says("ended", owed, above)
}

func TestAnEventWhoseCopyTheLeaderLacksComesByTheReaderOfOldMail(t *testing.T) {
	s := startCIRig(t)
	const owed = "ses_a"
	s.signIn(owed, ownTopic)
	s.holds(owed, nil)
	_, _, reference := s.stores("delivery-1", "one")
	asked := s.owes(owed, reference)
	entry := s.entryAt(asked.Copy.Seq)
	require.NoError(t, s.js.DeleteMsg(native.MailboxStream, asked.Copy.Seq))

	s.elsewhere = true
	_, err := s.one(s.replica, owed, asked)
	var again *lists.TryAgain
	require.ErrorAs(t, err, &again)
	require.Equal(t, "the copy that names the event is unread", again.Why)
	s.elsewhere = false
	s.serversSay(asked.Copy.Seq, chains.Single{Entry: entry, Found: chains.Here})
	s.says("message", owed, asked)
	s.serversSay(asked.Copy.Seq, chains.Single{Found: chains.Nowhere})
	s.says("ended", owed, asked)
}

func TestACIEventComesByAReferenceWithABrokenHeader(t *testing.T) {
	s := startCIRig(t)
	const follower = "ses_b"
	s.follows(follower, "notifications.github.acme.widgets.ci.>")
	body, _, reference := s.stores("delivery-1", "one")
	text, err := json.Marshal(reference)
	require.NoError(t, err)
	asked := native.SessionReadOneRequest{LogID: logIdentity, LogSeq: s.putBrokenHeader(reference.Topic, string(text))}
	message := s.says("message", follower, asked)
	require.Equal(t, asked.LogSeq, message.LogSeq)
	var event contracts.Envelope
	require.NoError(t, json.Unmarshal([]byte(message.Body), &event))
	require.Equal(t, body, event.Payload)
}

func (s ciRig) refers(reference contracts.Envelope) native.SessionReadOneRequest {
	s.t.Helper()
	text, err := json.Marshal(reference)
	require.NoError(s.t, err)
	return native.SessionReadOneRequest{LogID: logIdentity, LogSeq: s.put(reference.Topic, text)}
}

func (s ciRig) holdsTheNextText() (p *replica, sent func() int, release func()) {
	s.t.Helper()
	relay := testnats.StartUnansweredRelayOn(s.t, s.cluster.URLs()[0], "$JS.API.STREAM.MSG.GET."+ciStore)
	p = s.equips(s.startReplica(relay.URL()))
	moves(p.calls)
	released := make(chan struct{})
	relay.HoldNext(released)
	return p, relay.Sent, sync.OnceFunc(func() { close(released) })
}

func TestManyCallsForCIEventsHaveOneTextUnderWay(t *testing.T) {
	s := startCIRig(t)
	const many = 8
	callers := make([]Caller, many)
	for i := range callers {
		session := fmt.Sprintf("ses_%d", i)
		s.follows(session, "notifications.github.acme.widgets.ci.>")
		callers[i] = callerOf(t, session, fullMember())
	}
	_, _, reference := s.stores("delivery-1", "one")
	asked := s.refers(reference)
	p, sent, release := s.holdsTheNextText()
	defer release()
	ctx := s.context()

	var calls sync.WaitGroup
	for _, caller := range callers {
		calls.Go(func() {
			got, err := p.calls.ReadOne(ctx, p.conn, caller, asked)
			assert.NoError(t, err)
			assert.Equal(t, "message", got.Result.Status)
		})
	}
	testwait.Until(t, "the first text of an event", func() (int, bool) { return sent(), sent() != 0 })
	testwait.Pause(time.Second)
	underWay := sent()
	release()
	calls.Wait()
	require.Equal(t, 1, underWay, "a second text was asked for before the first had its answer")
	require.Equal(t, many, sent())
}

func TestASessionHasOneCIEventUnderWayBesideItsSearch(t *testing.T) {
	s := startCIRig(t)
	const follower = "ses_b"
	s.follows(follower, "notifications.github.acme.widgets.ci.>")
	onTopic := s.put(alphaIssue, issueText(t, alphaIssue, "ALPHA", `{}`))
	_, _, reference := s.stores("delivery-1", "one")
	asked := s.refers(reference)
	p, sent, release := s.holdsTheNextText()
	defer release()
	ctx, caller := s.context(), callerOf(t, follower, fullMember())

	var first sync.WaitGroup
	first.Go(func() {
		got, err := p.calls.ReadOne(ctx, p.conn, caller, asked)
		assert.NoError(t, err)
		assert.Equal(t, "message", got.Result.Status)
	})
	testwait.Until(t, "the text of the event", func() (int, bool) { return sent(), sent() != 0 })
	_, err := s.one(p, follower, asked)
	require.ErrorIs(t, err, ErrBusy)
	page, cleanup, err := p.calls.ReadPage(ctx, p.conn, newSearcher(), caller, native.SessionReadRequest{RequestID: readNonce, Topic: readTopic, Limit: 50})
	cleanup(testnats.Context(t))
	require.NoError(t, err)
	require.Equal(t, []uint64{onTopic}, numbersIn(page))
	require.Equal(t, 1, sent())
	release()
	first.Wait()
	got, err := s.one(p, follower, asked)
	require.NoError(t, err)
	require.Equal(t, "message", got.Status)
}
