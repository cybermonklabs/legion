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
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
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
	forFullMembers(s.calls)
	return s
}

func forFullMembers(c *Calls) {
	c.settings.Member, c.settings.Clock = visible.FullMember, c.settings.Walker.Clock
}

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
	return body, raw, contracts.GitHubCICopyReference(event, receipt)
}

func (s ciRig) owes(session string, reference contracts.Envelope) native.SessionReadOne {
	s.t.Helper()
	text, err := json.Marshal(reference)
	require.NoError(s.t, err)
	place := s.holdsOf(session, reference.Topic, "", string(text), nil)
	return native.SessionReadOne{
		SessionLogPlace: native.SessionLogPlace{LogID: place.LogID, LogSeq: place.LogSeq}, MailboxID: mailIdentity, Session: session, Seq: place.Seq,
	}
}

func byList(asked native.SessionReadOne) native.SessionReadOne {
	return native.SessionReadOne{SessionLogPlace: asked.SessionLogPlace}
}

func (s ciRig) one(p *replica, session string, asked native.SessionReadOne) (native.SessionReadOneResult, error) {
	s.t.Helper()
	got, err := p.calls.ReadOne(s.context(), p.conn, callerOf(s.t, session, fullScope), asked)
	return got.Result, err
}

func (s ciRig) says(status, session string, asked native.SessionReadOne) *native.SessionMailCopy {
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
		ContextID: callerOf(s.t, session, fullScope).ContextID, Scope: textOf(s.t, fullScope), Owner: fullScope.Owner,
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

	const elsewhere = "ses_e"
	s.follows(elsewhere, "notifications.github.acme.gadgets.ci.>")
	s.says("not_for_you", elsewhere, byList(asked))
	for _, session := range []string{owed, wide} {
		got, err := s.calls.ReadOne(s.context(), s.conn, callerOf(t, session, fullScope), byList(asked))
		require.NoError(t, err)
		require.Equal(t, "not_for_you", got.Result.Status)
		require.Empty(t, got.Texts, "a text was read for %s, whose list names no CI events", session)
	}
	s.says("not_for_you", stranger, asked)
	wrongCopy := asked
	wrongCopy.Session = stranger
	s.says("not_for_you", stranger, wrongCopy)
	s.says("not_for_you", owed, wrongCopy)
	push := s.holdsOf(owed, "notifications.github.acme.widgets.push", "", string(textFrom(t, "github", "notifications.github.acme.widgets.push", "{}")), nil)
	ordinary := asked
	ordinary.LogSeq, ordinary.Seq = push.LogSeq, push.Seq
	s.says("not_for_you", owed, ordinary)
	s.says("not_for_you", follower, byList(ordinary))
	otherNumber := asked
	otherNumber.LogSeq = push.LogSeq
	s.says("not_for_you", owed, otherNumber)

	otherMailbox := asked
	otherMailbox.MailboxID = "mail-b." + lossValue
	_, err := s.one(s.replica, owed, otherMailbox)
	require.Equal(t, &Refused{Code: "other_mailbox", MailboxID: mailIdentity}, err)

	const next = "ses_n"
	s.signIn(next, ownTopic)
	s.says("not_for_you", next, asked)
	s.replaces(next, owed)
	s.says("message", next, asked)

	s.calls.settings.Member = visible.LimitedMember
	s.says("not_for_you", next, asked)
	s.says("not_for_you", follower, byList(asked))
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
	forFullMembers(silent.calls)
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

func (s ciRig) refers(reference contracts.Envelope) native.SessionReadOne {
	s.t.Helper()
	text, err := json.Marshal(reference)
	require.NoError(s.t, err)
	return native.SessionReadOne{SessionLogPlace: native.SessionLogPlace{LogID: logIdentity, LogSeq: s.put(reference.Topic, text)}}
}

func (s ciRig) holdsTheNextText() (p *replica, sent func() int, release func()) {
	s.t.Helper()
	relay := testnats.StartUnansweredRelayOn(s.t, s.cluster.URLs()[0], "$JS.API.STREAM.MSG.GET."+ciStore)
	p = s.equips(s.startReplica(relay.URL()))
	forFullMembers(p.calls)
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
		callers[i] = callerOf(t, session, fullScope)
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
	ctx, caller := s.context(), callerOf(t, follower, fullScope)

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
