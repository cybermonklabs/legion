//go:build natslive

package catchup_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/senderbudget"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/topology"
)

type contextResult interface {
	listenerwire.CatchupRegisterResult | native.ContextCommitAnswer
}

type contextReply[R contextResult] struct {
	Change    string
	Result    *R
	Refusal   *native.ContextRefusal
	Challenge *native.ContextChallenge
	Error     string
}

type registrationReply = contextReply[listenerwire.CatchupRegisterResult]
type changeReply = contextReply[native.ContextCommitAnswer]

func decodeContextReply[R contextResult](msg *nats.Msg) (contextReply[R], error) {
	if code := msg.Header.Get(micro.ErrorCodeHeader); code != "" {
		word := msg.Header.Get(micro.ErrorHeader)
		if code != "400" || word != "bad_request" && word != "private_subject" && word != "restricted_lane" {
			return contextReply[R]{}, fmt.Errorf("unexpected services error %s %s", code, word)
		}
		return contextReply[R]{Error: word}, nil
	}
	if refusal, err := native.DecodeContextRefusal(msg.Data); err == nil {
		return contextReply[R]{Change: refusal.Change, Refusal: &refusal}, nil
	}
	if challenge, err := native.DecodeContextChallenge(msg.Data); err == nil {
		return contextReply[R]{Change: challenge.Change, Challenge: &challenge}, nil
	}
	var result R
	var change string
	switch any(result).(type) {
	case listenerwire.CatchupRegisterResult:
		registered, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterResult](msg.Data)
		if err != nil {
			return contextReply[R]{}, err
		}
		result = any(registered).(R)
		change = registered.Commit.Change
	case native.ContextCommitAnswer:
		committed, err := native.DecodeContextCommitAnswer(msg.Data)
		if err != nil {
			return contextReply[R]{}, err
		}
		result = any(committed).(R)
		change = committed.Change
	}
	return contextReply[R]{Change: change, Result: &result}, nil
}

func askContext[R contextResult](c *contextClient, verb listenerwire.CatchupVerb, body []byte) contextReply[R] {
	c.t.Helper()
	msg, err := c.conn.RequestWithContext(testnats.Context(c.t), c.subject(verb), body)
	if err != nil {
		c.t.Fatalf("send a %s request: %v", verb, err)
	}
	answer, err := decodeContextReply[R](msg)
	if err != nil {
		c.t.Fatalf("decode bare %s answer %q: %v", verb, msg.Data, err)
	}
	return answer
}

func askContextAsync[R contextResult](c *contextClient, verb listenerwire.CatchupVerb, body []byte) <-chan asked[contextReply[R]] {
	c.t.Helper()
	subject, ctx := c.subject(verb), testnats.Context(c.t)
	out := make(chan asked[contextReply[R]], 1)
	go func() {
		msg, err := c.conn.RequestWithContext(ctx, subject, body)
		if err != nil {
			out <- asked[contextReply[R]]{err: err}
			return
		}
		answer, err := decodeContextReply[R](msg)
		out <- asked[contextReply[R]]{answer: answer, err: err}
	}()
	return out
}

func contextRefusedAs(t *testing.T, what, word string, result *native.ContextCommitAnswer, refusal *native.ContextRefusal) *native.ContextRefusal {
	t.Helper()
	if result != nil || refusal == nil || refusal.Refused != word {
		t.Fatalf("%s answered result %+v, refusal %+v; want native refusal %s", what, result, refusal, word)
	}
	return refusal
}

// A session's registration and unfollow cross the session account's import, so the service takes
// each with a reply nats-server mapped under the import's reply family, _R_., and not under the
// session's own inbox prefix: the unfollow commits, and the operator, which hears the store
// account's answers under _R_., sees the commit answer there.
func TestASessionUnfollowThroughTheImportArrivesUnderTheImportReplyFamilyAndCommits(t *testing.T) {
	r := newRig(t, rigConfig{})
	logs := &logLines{}
	r.start("a", 0, replicaConfig{logger: slog.New(slog.NewJSONHandler(logs, nil))})
	c := r.contextOf(1, rigSession, 0)
	first := askContextAsync[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, encode(t, c.registerRequest(alphaTopic, betaTopic)))
	challenged(t, "the first registration through the import", answerOf(t, logs, c.subject(listenerwire.CatchupVerbRegister), first))
	c.registered(alphaTopic, betaTopic)
	answers := make(chan *nats.Msg, 16)
	if _, err := r.operator.ChanSubscribe(listenerwire.CatchupImportReplyPrefix+">", answers); err != nil {
		t.Fatalf("subscribe the operator to the import's reply family: %v", err)
	}
	if err := r.operator.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the operator's subscription: %v", err)
	}
	change := newChangeID()
	unfollow := listenerwire.CatchupUnfollowRequest{RequestID: newRequestID(), Change: change, Topics: []string{alphaTopic}}
	answer := answerOf(t, logs, c.subject(listenerwire.CatchupVerbUnfollow),
		askContextAsync[native.ContextCommitAnswer](c, listenerwire.CatchupVerbUnfollow, encode(t, unfollow)))
	c.changed(listenerwire.CatchupVerbUnfollow, change, answer)
	seq := stored(t, "the unfollow through the import", answer.Result, answer.Refusal)
	for {
		msg := testwait.Receive(t, "the unfollow's answer under "+listenerwire.CatchupImportReplyPrefix, answers)
		committed, err := native.DecodeContextCommitAnswer(msg.Data)
		if err != nil || committed.Change != change {
			continue
		}
		if committed.Seq != seq {
			t.Errorf("the answer the operator saw on %s names seq %d, want the session's %d", msg.Subject, committed.Seq, seq)
		}
		break
	}
	if h := r.writer.Head(rigSession, c.ctx); h.Value == nil || !slices.Equal(h.Value.Follows, topicDigests(t, []string{betaTopic})) {
		t.Errorf("after the unfollow the head is %+v, want it to follow %s alone", h.Value, betaTopic)
	}
}

// answerOf is the answer answers delivers to the request on subject. A request the replica will not
// answer, one it drops as outside its caller kind's reply family or one whose answer it failed to
// send, fails t as soon as the replica logs that in logs, rather than when the wait for the answer
// gives up. With no log to read, it waits for the answer alone.
func answerOf[Ans any](t *testing.T, logs *logLines, subject string, answers <-chan asked[Ans]) Ans {
	t.Helper()
	var got asked[Ans]
	if logs == nil {
		got = testwait.Receive(t, "the answer to the request on "+subject, answers)
	} else {
		var line string
		answered := testwait.Until(t, "the request on "+subject+" to be answered, or the replica to log that it will not answer it", func() (bool, bool) {
			select {
			case got = <-answers:
				return true, true
			default:
			}
			var logged bool
			line, logged = logs.unanswered(subject)
			return false, logged
		})
		if !answered {
			t.Fatalf("the replica answered no request on %s: it logged %s", subject, line)
		}
	}
	if got.err != nil {
		t.Fatalf("the request on %s: %v", subject, got.err)
	}
	return got.answer
}

// No session-kind endpoint acts on a request whose reply is outside the import's reply family. A
// writer stores a valid body of each verb of listenerwire.AllCatchupVerbs for a registered context
// of session S and has a push consumer deliver each to that verb's endpoint for the context with a
// $JS.ACK. reply, and a stored read to read.session.<S>, which only read-other-kinds takes. S's
// session user then publishes each body on its endpoint with no reply subject. The replica logs
// each refusal with its endpoint, subject, kind and reply, and writes nothing: no head, text or
// authority key of the context, no request in the queue, no predecessor-progress key, no
// sender-budget record and no dead letter. The bodies are of the kind that would write: a tail with
// a progress report of a predecessor that is not live, an unfollow of a topic the context follows,
// a dead letter of a copy in its mailbox and a reservation of an agent's publication, which the
// replica's sender limit makes a write of the session's budget record.
func TestARequestOutsideItsKindsReplyFamilyIsDroppedOnEverySessionEndpoint(t *testing.T) {
	const predecessor = "ses_catchup_dropped_predecessor"
	r := newRig(t, rigConfig{})
	chains := catchuptest.NewChains()
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorUnresponsive, time.Now().Add(time.Hour), predecessor)...)
	logs := &logLines{}
	a := r.start("a", 0, replicaConfig{chain: chains, logger: slog.New(slog.NewJSONHandler(logs, nil)),
		env: []string{bus.SenderMessagesPerMinuteEnvVar + "=60", bus.SenderMessageBurstEnvVar + "=2"}})
	r.cover(a)
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	refused := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: c.ctx})
	r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: predecessor, ContextID: newContext()})
	head := r.writer.Head(rigSession, c.ctx)
	report := native.ProgressReport{{Session: predecessor, LastSeq: r.writer.MailboxTail()}}
	progress := listenerwire.CatchupProgressReport(report)
	bodies := map[listenerwire.CatchupVerb][]byte{
		listenerwire.CatchupVerbTail:       encode(t, listenerwire.CatchupTailRequest{RequestID: newRequestID(), Progress: &progress}),
		listenerwire.CatchupVerbCatchup:    encode(t, own(newRequestID(), 0)),
		listenerwire.CatchupVerbInherited:  encode(t, listenerwire.CatchupInheritedRequest{Request: newRequestID(), Progress: report}),
		listenerwire.CatchupVerbRegister:   encode(t, c.registerRequest(alphaTopic, betaTopic)),
		listenerwire.CatchupVerbFollow:     encode(t, listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: newChangeID(), Topics: []string{betaTopic}}),
		listenerwire.CatchupVerbUnfollow:   encode(t, listenerwire.CatchupUnfollowRequest{RequestID: newRequestID(), Change: newChangeID(), Topics: []string{alphaTopic}}),
		listenerwire.CatchupVerbRetire:     encode(t, listenerwire.CatchupRetireRequest{RequestID: newRequestID(), Change: newChangeID()}),
		listenerwire.CatchupVerbDeadLetter: encode(t, listenerwire.CatchupDeadLetterRequest{RequestID: newRequestID(), MailboxSeq: refused, Reason: "host_refused"}),
		listenerwire.CatchupVerbReserve:    encode(t, listenerwire.CatchupReserveRequest{RequestID: newRequestID(), PublicationID: id.New(), Source: senderbudget.AgentSource}),
		listenerwire.CatchupVerbSettle:     encode(t, listenerwire.CatchupSettleRequest{RequestID: newRequestID(), PublicationID: id.New(), Instance: id.New(), Outcome: listenerwire.CatchupSettleStored}),
		listenerwire.CatchupVerbRead:       encode(t, readAfter(alphaTopic, r.writer.NotificationsIdentity(), 0, 10)),
		listenerwire.CatchupVerbTexts:      encode(t, listenerwire.CatchupTextsRequest{RequestID: newRequestID(), Digests: topicDigests(t, []string{alphaTopic})}),
	}
	for _, verb := range listenerwire.AllCatchupVerbs {
		body, ok := bodies[verb]
		if !ok {
			t.Fatalf("the verb %s has no body here: add a valid request of its type", verb)
		}
		if err := decoders[listenerwire.CatchupVerbTypes[verb][0]](body); err != nil {
			t.Fatalf("the %s body %s is no valid %s: %v", verb, body, listenerwire.CatchupVerbTypes[verb][0], err)
		}
	}
	readOther := native.CatchupPrefix + string(listenerwire.CatchupVerbRead) + ".session." + rigSession

	mark := r.mark(a)
	var drops []sent
	for _, verb := range listenerwire.AllCatchupVerbs {
		drops = append(drops, deliverByPushConsumer(t, r, "session", c.subject(verb), bodies[verb]))
	}
	drops = append(drops, deliverByPushConsumer(t, r, "session", readOther, bodies[listenerwire.CatchupVerbRead]))
	for _, verb := range listenerwire.AllCatchupVerbs {
		if err := c.conn.Publish(c.subject(verb), bodies[verb]); err != nil {
			t.Fatalf("publish the %s body with no reply: %v", verb, err)
		}
		drops = append(drops, sent{"session", c.subject(verb), ""})
	}
	if err := c.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the session's publishes: %v", err)
	}
	ckey, err := native.ContextCkey(rigSession, c.ctx)
	if err != nil {
		t.Fatalf("the context's key prefix: %v", err)
	}
	keys := "$KV." + native.ContextRecordsBucket + "." + ckey + "."
	headKey := catchuptest.HeadKey(t, rigSession, c.ctx)
	replies := repliesOf(drops)
	requireDropped(t, r, logs, mark, func(subject string) bool {
		// A read writes nothing, so a served read shows only as its answer on the delivery's reply.
		return replies[subject] || subject == headKey || strings.HasPrefix(subject, keys) ||
			strings.HasPrefix(subject, topology.CatchupRequestsSubjectPrefix) ||
			strings.HasPrefix(subject, "$KV."+native.PositionsBucket+".") ||
			strings.HasPrefix(subject, "$KV."+topology.SenderBudgetBucket+".") ||
			strings.HasPrefix(subject, native.DeadLetterPrefix)
	}, drops...)
	if after := r.writer.Head(rigSession, c.ctx); after.Revision != head.Revision {
		t.Errorf("the head of S's context moved from revision %d to %d", head.Revision, after.Revision)
	}
	if got := r.predecessorProgress(rigSession, c.ctx, predecessor); !sameProgress(got, listenerwire.CatchupPredecessorProgress{}) {
		t.Errorf("the predecessor-progress key holds %+v, want none", got)
	}
	if letters := c.deadLetters(); len(letters) != 0 {
		t.Errorf("the context's dead-letter subject holds %d records, want none", len(letters))
	}
}

// No store-account user may publish a session's request: the server refuses, by its permissions,
// the unfollow of a registered context of the rig session from each of the cluster's answering,
// storage, writer, operator, daemon and Dispatch users, once with no reply, which only the user's
// grant can refuse, and once with an _R_. reply, which the server refuses for any client. No forged
// request reaches the service: nothing is written to the bucket within a span after the publishes,
// and the context's head and the bucket's last sequence do not move. The Dispatch user may not
// subscribe to another identity's reply prefix either.
func TestNoStoreAccountUserMayPublishASessionRequest(t *testing.T) {
	const token = "infra"
	identity := bus.ListenerSpelling("dispatch.example.internal")
	r := newRig(t, rigConfig{daemonTokens: []string{token}, dispatchIdentities: []string{identity}})
	r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic, betaTopic)
	others, err := listenerwire.CatchupDispatchReplyPrefix(bus.ListenerSpelling("other.example.internal"))
	if err != nil {
		t.Fatalf("another identity's reply prefix: %v", err)
	}
	requireSubscribeRefused(t, r.cluster.Connect(t, 1, r.cluster.Dispatch(t, identity)), others+".>")
	head := r.writer.Head(rigSession, c.ctx)
	last := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	written := make(chan *nats.Msg, 64)
	if _, err := r.operator.ChanSubscribe("$KV."+native.ContextRecordsBucket+".>", written); err != nil {
		t.Fatalf("subscribe the operator to the bucket's writes: %v", err)
	}
	if err := r.operator.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the operator's subscription: %v", err)
	}
	subject := c.subject(listenerwire.CatchupVerbUnfollow)
	body := encode(t, listenerwire.CatchupUnfollowRequest{RequestID: newRequestID(), Change: newChangeID(), Topics: []string{alphaTopic}})
	static := func(user testnats.CatchupUser) func(*testing.T) *nats.Conn {
		return func(t *testing.T) *nats.Conn { return r.cluster.Connect(t, 1, user) }
	}
	kind := func(user string) func(*testing.T) *nats.Conn {
		return func(t *testing.T) *nats.Conn { return r.cluster.ConnectCatchup(t, 1, user) }
	}
	for _, user := range []struct {
		name    string
		connect func(*testing.T) *nats.Conn
	}{
		{"answering", kind(natscred.CatchupAnswerUser)},
		{"storage", kind(natscred.CatchupStoreUser)},
		{"writer", static(r.cluster.Writer)},
		{"operator", static(r.cluster.Operator)},
		{"daemon", static(r.cluster.Daemon(t, token))},
		{"dispatch", static(r.cluster.Dispatch(t, identity))},
	} {
		t.Run(user.name, func(t *testing.T) {
			// A connection's last error keeps a refusal after a later publish the server takes, so
			// each publish has a connection of its own.
			requirePublishRefused(t, user.connect(t), subject, body)
			requirePublishRefused(t, user.connect(t), subject, body, listenerwire.CatchupImportReplyPrefix+"forged."+user.name)
		})
	}
	testwait.Quiet(t, "a write of the bucket "+native.ContextRecordsBucket, written, 2*time.Second,
		"a forged unfollow the server let through commits its head within this span; nothing marks a request that never reaches the service")
	if after := r.writer.Head(rigSession, c.ctx); after.Revision != head.Revision {
		t.Errorf("the head moved from revision %d to %d after the store-account users' publishes", head.Revision, after.Revision)
	}
	if after := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; after != last {
		t.Errorf("the bucket's last sequence moved from %d to %d after the store-account users' publishes", last, after)
	}
}

// requireSubscribeRefused subscribes conn to subject and fails t unless the server refused the
// subscription with its permissions violation, which it sends before its answer to the flush after
// the subscription, as requirePublishRefused reads a publish's.
func requireSubscribeRefused(t *testing.T, conn *nats.Conn, subject string) {
	t.Helper()
	if _, err := conn.SubscribeSync(subject); err != nil {
		t.Fatalf("send the subscription to %s: %v", subject, err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush after the subscription to %s: %v", subject, err)
	}
	if err := conn.LastError(); !errors.Is(err, nats.ErrPermissionViolation) || !strings.Contains(err.Error(), `Subscription to "`+subject+`"`) {
		t.Fatalf("after the subscription to %s the connection's last error is %v, want the server's permissions violation for it", subject, err)
	}
}

// A daemon's read acts only under its own token's reply prefix. The cluster has the daemon users of
// two tokens, and each request below carries one valid read body on the first token's read
// subject. That daemon's request, with a reply under its reply prefix, gets the read's answer. A
// writer's push consumer's delivery of the body with its $JS.ACK. reply, that daemon's publish with
// no reply, its publish with a reply under nats.go's _INBOX., and its publish with a reply under the
// other token's reply prefix each get no answer: the replica logs each refusal, publishes nothing on
// any of their replies and sends no request that names ENVOY_MAILBOXES, the stream the read reads.
func TestADaemonReadActsOnlyUnderItsTokensReplyPrefix(t *testing.T) {
	r := newRig(t, rigConfig{daemonTokens: []string{infraToken, opsToken}})
	logs := &logLines{}
	a := r.start("a", 0, replicaConfig{logger: slog.New(slog.NewJSONHandler(logs, nil))})
	r.cover(a)
	x := newContext()
	r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: x, OriginSubject: contracts.AgentSubject(catchuptest.CopyProject, rigSession)})
	zero := uint64(0)
	request := listenerwire.CatchupDaemonReadRequest{RequestID: newRequestID(), SessionID: rigSession, ContextID: x, StreamID: r.writer.MailboxIdentity(), AfterSeq: &zero, Max: 10}
	body := encode(t, request)
	subject, err := native.DaemonReadSubject(infraToken)
	if err != nil {
		t.Fatalf("the daemon's read subject: %v", err)
	}
	others, err := native.DaemonReplyPrefix(opsToken)
	if err != nil {
		t.Fatalf("the other daemon's reply prefix: %v", err)
	}
	daemon := r.cluster.Connect(t, 2, r.cluster.Daemon(t, infraToken))
	r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, subject)
	answer := answerOf(t, logs, subject, requestAsync[listenerwire.CatchupDaemonReadAnswer](t, daemon, subject, body))
	if answer.RequestID != request.RequestID || answer.Result == nil {
		raw, _ := json.Marshal(answer)
		t.Fatalf("the daemon's read under its reply prefix was answered %s, want its result", raw)
	}
	if err := catchup.FlushForTest(testnats.Context(t), a.service); err != nil {
		t.Fatalf("flush the replica's connections: %v", err)
	}

	mark := r.mark(a)
	kind := listenerwire.CatchupDaemonReadKind
	drops := []sent{deliverByPushConsumer(t, r, kind, subject, body)}
	for _, reply := range []string{"", "_INBOX.daemon-read", others + ".daemon-read"} {
		if err := daemon.PublishMsg(&nats.Msg{Subject: subject, Reply: reply, Data: body}); err != nil {
			t.Fatalf("publish the read with reply %q: %v", reply, err)
		}
		drops = append(drops, sent{kind, subject, reply})
	}
	if err := daemon.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the daemon's publishes: %v", err)
	}
	replies := repliesOf(drops)
	requireDropped(t, r, logs, mark, func(subject string) bool { return replies[subject] || strings.Contains(subject, native.MailboxStream) }, drops...)
}

// sent is a request the test sent to an endpoint: its caller kind, its subject and its reply.
type sent struct{ kind, subject, reply string }

// repliesOf is the set of non-empty replies among drops: an answer to a dropped request goes there.
func repliesOf(drops []sent) map[string]bool {
	replies := map[string]bool{}
	for _, d := range drops {
		if d.reply != "" {
			replies[d.reply] = true
		}
	}
	return replies
}

// replicaMark is how many subjects replica p had published on its connections, and on its pinned
// connection, and how many requests its endpoints had taken, at a moment of the test.
type replicaMark struct {
	p                           *replica
	published, pinned, requests int
}

// mark is the mark now of p, the rig's one replica: its endpoints' count is the sum its $SRV.STATS
// answer gives (endpointsTook).
func (r *rig) mark(p *replica) replicaMark {
	r.t.Helper()
	return replicaMark{p: p, published: len(p.subjects(r.t)), pinned: len(p.pinnedSubjects(r.t)), requests: r.endpointsTook()}
}

// endpointsTook is the sum of every endpoint's request count in the $SRV.STATS answer of the rig's
// one replica. NATS Services counts a request once its endpoint's handler returns.
func (r *rig) endpointsTook() int {
	r.t.Helper()
	n := 0
	for _, count := range endpointRequests(r.t, r.operator) {
		n += count
	}
	return n
}

// dropped reports whether the log holds the WARN line of a request the replica dropped as outside
// its kind's reply family: the line that names the endpoint that took it, its subject, its caller
// kind and its reply.
func (l *logLines) dropped(d sent) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for line := range strings.Lines(l.buf.String()) {
		var fields map[string]any
		if json.Unmarshal([]byte(line), &fields) == nil && fields["level"] == "WARN" && fields["endpoint"] != nil &&
			fields["kind"] == d.kind && fields["subject"] == d.subject && fields["reply"] == d.reply {
			return true
		}
	}
	return false
}

// unanswered is the line the log holds of a request on subject that the replica will not answer,
// and whether it holds one: the WARN line of its drop as outside its caller kind's reply family, or
// of an answer the replica failed to send, each of which names the endpoint and the subject.
func (l *logLines) unanswered(subject string) (string, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for line := range strings.Lines(l.buf.String()) {
		var fields map[string]any
		if json.Unmarshal([]byte(line), &fields) == nil && fields["level"] == "WARN" && fields["endpoint"] != nil && fields["subject"] == subject {
			return strings.TrimSpace(line), true
		}
	}
	return "", false
}

// requireDropped waits until logs holds the refusal of each of drops, until mark's replica has
// taken every one of drops at its endpoints, or until it has sent, since mark, a request that taken
// reports as one that serving a request of drops would send; then fails t unless every refusal is
// logged and the replica sent no such request. The replica logs a drop before the endpoint's
// handler returns, so a refusal not logged once every drop was taken is never logged.
func requireDropped(t *testing.T, r *rig, logs *logLines, mark replicaMark, taken func(subject string) bool, drops ...sent) {
	t.Helper()
	a := mark.p
	read := func() (missing []sent, sentSince []string) {
		for _, d := range drops {
			if !logs.dropped(d) {
				missing = append(missing, d)
			}
		}
		for _, subject := range slices.Concat(a.subjects(t)[mark.published:], a.pinnedSubjects(t)[mark.pinned:]) {
			if taken(subject) {
				sentSince = append(sentSince, subject)
			}
		}
		return missing, sentSince
	}
	testwait.Until(t, "each refusal to be logged, the endpoints to take every dropped request, or a request to be served", func() (string, bool) {
		missing, sentSince := read()
		took := r.endpointsTook() - mark.requests
		return fmt.Sprintf("refusals not logged %v, dropped requests taken %d of %d, requests sent %v", missing, took, len(drops), sentSince),
			len(missing) == 0 || took >= len(drops) || len(sentSince) > 0
	})
	if err := catchup.FlushForTest(testnats.Context(t), a.service); err != nil {
		t.Fatalf("flush the replica's connections: %v", err)
	}
	missing, sentSince := read()
	if len(sentSince) > 0 {
		t.Errorf("the replica served a request outside its kind's reply family: it sent %v", sentSince)
	}
	for _, d := range missing {
		t.Errorf("the replica logged no refusal of the %s request on %s with reply %q", d.kind, d.subject, d.reply)
	}
}

// deliverByPushConsumer has a push consumer deliver body once to subject, a request subject of the
// caller kind kind, under that subject and with the $JS.ACK. reply of its acknowledgement, as a
// store-account identity that may make streams and consumers can, and returns the delivery as sent.
// A consumer delivers a message under the subject its stream stored it on, and no store-account user
// may publish a session's request (TestNoStoreAccountUserMayPublishASessionRequest), so the body
// reaches subject only through a source: the rig's writer stores it in ENVOY_NOTIFICATIONS, and the
// cluster's writer user makes a scratch stream that sources it with a transform onto subject, and a
// push consumer of that stream. nats-server starts a push consumer's deliveries only once a
// subscription names its deliver subject exactly, and an endpoint subscribes a wildcard, so the
// operator subscribes subject first. The scratch stream is deleted before the helper returns, so it
// holds nothing else.
func deliverByPushConsumer(t *testing.T, r *rig, kind, subject string, body []byte) sent {
	t.Helper()
	delivered, err := r.operator.SubscribeSync(subject)
	if err != nil {
		t.Fatalf("subscribe the operator to %s: %v", subject, err)
	}
	defer func() { _ = delivered.Unsubscribe() }()
	if err := r.operator.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the operator's subscription: %v", err)
	}
	stored := "notifications.github.acme.delivered." + id.New()
	r.writer.Notification(stored, body)
	js, err := jetstream.New(r.cluster.Connect(t, 0, r.cluster.Writer), testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the writer's JetStream: %v", err)
	}
	scratch := "delivered-" + id.New()
	if _, err := js.CreateStream(testnats.Context(t), jetstream.StreamConfig{
		Name:    scratch,
		Storage: jetstream.MemoryStorage,
		Sources: []*jetstream.StreamSource{{Name: bus.Stream, SubjectTransforms: []jetstream.SubjectTransformConfig{{Source: stored, Destination: subject}}}},
	}); err != nil {
		t.Fatalf("make a stream that sources %s onto %s: %v", stored, subject, err)
	}
	defer func() {
		if err := js.DeleteStream(testnats.Context(t), scratch); err != nil {
			t.Errorf("delete the scratch stream %s: %v", scratch, err)
		}
	}()
	if _, err := js.CreatePushConsumer(testnats.Context(t), scratch, jetstream.ConsumerConfig{
		Durable:        scratch,
		DeliverSubject: subject,
		AckPolicy:      jetstream.AckExplicitPolicy,
		MaxDeliver:     1,
	}); err != nil {
		t.Fatalf("make a push consumer that delivers %s's message to %s: %v", scratch, subject, err)
	}
	msg, err := delivered.NextMsgWithContext(testnats.Context(t))
	if err != nil {
		t.Fatalf("the push consumer's delivery to %s: %v", subject, err)
	}
	if msg.Subject != subject || !strings.HasPrefix(msg.Reply, "$JS.ACK.") || !bytes.Equal(msg.Data, body) {
		t.Fatalf("the push consumer delivered %q on %s with reply %q, want the stored body on %s with a $JS.ACK. reply", msg.Data, msg.Subject, msg.Reply, subject)
	}
	return sent{kind, subject, msg.Reply}
}
