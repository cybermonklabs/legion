package bus

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
)

// UsesCoreTransport reports whether topic travels over core NATS rather than JetStream
// (publishPathOf), as the client last read the deployed stream's subjects: a role lane or its
// exception lane, which the stream must never retain (TestStreamConfigExcludesRoleLanes) and which
// take core NATS even from a stream that still captures them, and a notification topic that
// neither the deployed stream (DeployedStreamCaptures) nor this build (StreamCaptures) captures:
// an ad-hoc topic such as notifications.lxspec.probe.all and the exception lane of one, and the
// exception lanes of the github, dispatch, slack, legion, ghostwispr and whatsapp topics, since
// the stream captures the exception lanes of agent and team topics alone (streamSubjects).
// JetStream answers a publish to a subject no stream captures only with "no responders", and not
// at all while a core subscriber holds the subject, since that subscriber is handed the
// acknowledgement request: the publish would wait out its whole deadline for an acknowledgement
// that never comes, after the subscribers had already received the message. A subject outside
// NotificationTopicPrefix keeps JetStream.
//
// A topic this build stores never takes core NATS, whatever the deployed stream captures: while
// the deployed stream does not capture it, its publish is refused before anything is sent, once a
// read of the subjects that started after the publish asked agrees (ErrSubjectNotDeployed,
// undeployedOnFreshRead), and UsesCoreTransport answers false for it. Core NATS stores nothing,
// so sending such a topic there, as a narrowed stream once made this client do, hands it only to
// whoever is subscribed at that instant and answers its sender as if it were stored.
//
// A publish judges a topic this answers core for again before it sends it over core NATS, a role
// lane excepted (PublishTakesJetStream), so a topic only a newer build's subject captures, added
// since the client last read them, takes JetStream once that read captures it: the stream stores
// a core publish of a topic it captures too, but under no Nats-Msg-Id, so a repeat is stored
// again, and with no acknowledgement, so a store the stream refuses goes unreported. The
// listener's publish route answers 400 to a core topic other than a role lane (ReachesNoSession)
// once a read of the subjects that started after the request asked leaves it uncaptured
// (SubjectsAsk.Uncaptured), since no session's consumer would hold it.
func (c *Client) UsesCoreTransport(topic string) bool {
	return c.publishPathOf(topic) == overCoreNATS
}

// publishPath is the way a publish of one topic goes (publishPathOf).
type publishPath uint8

const (
	// overJetStream is a publish the stream stores: through JetStream, under its message id.
	overJetStream publishPath = iota
	// overCoreNATS is a publish no stream stores: over core NATS, to the subscribers connected now.
	overCoreNATS
	// refusedUndeployed is a publish of a topic this build stores that the deployed stream does not
	// capture: nothing is sent (ErrSubjectNotDeployed).
	refusedUndeployed
)

func (p publishPath) String() string {
	switch p {
	case overJetStream:
		return "JetStream"
	case overCoreNATS:
		return "core NATS"
	case refusedUndeployed:
		return "refused, not deployed"
	}
	return fmt.Sprintf("publishPath(%d)", uint8(p))
}

// ErrSubjectNotDeployed is wrapped by the error of a publish that sent nothing because its topic is
// one this build stores and the deployed stream does not capture it, as a read of the stream's
// subjects that started after the publish asked confirms (undeployedOnFreshRead). It is none of
// ErrRefused, ErrUnacknowledged, ErrUnavailable, ErrStreamFull and ErrPublishDenied: the same
// publish is stored once the stream captures the topic again, so a caller retries it as any other
// failure. The listener's send and publish routes answer it 503 with Retry-After under a prefix of
// its own that says the message was not sent and may be sent again later (cmd/listener's
// writeBusUnavailable, contracts.MessageNotSentPrefix), not as a bus that did not answer, since the
// bus was never asked, and its webhooks answer 503, which Dispatch's redelivery sweep has GitHub
// send again.
var ErrSubjectNotDeployed = errors.New("nothing was sent: the deployed stream does not capture a topic this build stores")

// subjectNotDeployed is the refusal of a publish of topic that undeployedOnFreshRead refused: it
// wraps ErrSubjectNotDeployed and names the stream and the topic.
func subjectNotDeployed(topic string) error {
	return fmt.Errorf("%w (stream %s, topic %s)", ErrSubjectNotDeployed, Stream, topic)
}

// UndeployedRefusal is the refusal a publish of topic meets before anything is sent, as
// PublishAckWithin answers it (ErrSubjectNotDeployed, from the same judgement,
// undeployedOnFreshRead), or nil for a topic the client would send. Like the publish's, it refuses
// only once a read of the deployed stream's subjects that started after this call agrees with the
// subjects the client holds, and waits within ctx for that read. A caller that does work on a
// publish's behalf before the publish asks it first, so a publish the bus refuses raises nothing:
// cmd/listener's send route answers this refusal before it reports a stopped target's wake, which
// would otherwise go out once per send a sender repeats at Retry-After: 1 for as long as a
// narrowing lasts.
func (c *Client) UndeployedRefusal(ctx context.Context, topic string) error {
	if c.undeployedOnFreshRead(ctx, c.AskDeployedSubjects(), topic) {
		return subjectNotDeployed(topic)
	}
	return nil
}

// undeployedOnFreshRead reports whether a publish of topic is refused as one the deployed stream
// does not capture (ErrSubjectNotDeployed): the subjects the client holds refuse it
// (publishPathOf's refusedUndeployed), and a read of the deployed subjects that started after ask
// leaves it uncaptured too (subjectsReadSince), which waits out the rest of
// streamSubjectsRereadGap after the last such read and shares a read with every judgement asked
// before it started. The subjects the client holds can be streamSubjectsRefresh old, and during a
// roll a newer build's start gives the stream back a subject a narrowing took, so a refusal on
// them alone would reject a message the stream stores. Where no such read can be had - the client
// holds no connection, ctx ends first, the read fails, or its NATS user may not read the stream
// (subjectsRefused) - nothing is refused, and the publish goes through JetStream, which stores it
// when the stream captures the topic and answers no responders when it does not: a topic this
// build stores never takes core NATS. A topic the held subjects send some other way reads nothing.
func (c *Client) undeployedOnFreshRead(ctx context.Context, ask SubjectsAsk, topic string) bool {
	if c == nil || c.publishPathOf(topic) != refusedUndeployed {
		return false
	}
	read := c.subjectsReadSince(ctx, ask.seq)
	return read != nil && !subjectsCapture(read.subjects, topic)
}

// publishPathOf is the one verdict on the path a publish of topic takes, which UsesCoreTransport
// (and ReachesNoSession and PublishTakesJetStream through it) and undeployedOnFreshRead read:
// UndeployedRefusal, PublishAckOn, PublishStoredAck (and PublishStoredAs through it) and
// PublishRetained refuse by the latter, and PublishAckWithin (and the five publish functions that
// go through it) reads both, through PublishTakesJetStream and publishAckOn. publishJetStream
// reads it not at all: its one caller, publishAckOn (reached from PublishAckOn and
// PublishAckWithinKeptFor), has decided the path already. Its answers,
// in order:
//
//  1. A subject outside NotificationTopicPrefix takes JetStream.
//  2. A role lane or its exception lane (RoleLane) takes core NATS.
//  3. A topic the deployed stream captures (DeployedStreamCaptures) takes JetStream, also one only
//     a newer build's subject captures: two builds on one stream both store it. A client that has
//     not read the deployed subjects judges by the subjects this build compiles.
//  4. A topic this build stores (StreamCaptures) that the deployed stream does not capture is
//     refused (refusedUndeployed): nothing is sent, neither over JetStream, where no stream would
//     answer, nor over core NATS, where nothing stores it. That is the verdict of the subjects the
//     client holds, and a publish is refused only once a read that started after it asked agrees
//     (undeployedOnFreshRead); else it takes JetStream.
//  5. Any other topic takes core NATS: an ad-hoc topic no stream stores.
//
// The verdict reads the client's last read of the deployed subjects, which it makes every
// streamSubjectsRefresh and at each judgement that reads them again, and keeps when a read fails.
// So after a narrowing, until the client's next read, a publish takes JetStream and no stream
// answers it ("no responders"); and after the stream captures the topic again, a publish's own
// read finds that, and the publish is stored.
func (c *Client) publishPathOf(topic string) publishPath {
	switch {
	case !strings.HasPrefix(topic, NotificationTopicPrefix):
		return overJetStream
	case RoleLane(topic):
		return overCoreNATS
	case c.DeployedStreamCaptures(topic):
		return overJetStream
	case StreamCaptures(topic):
		return refusedUndeployed
	default:
		return overCoreNATS
	}
}

// DeployedStreamCaptures reports whether the deployed stream retains a publish to topic: some
// subject of the stream matches it, and it is no role lane or exception lane of one, which the
// stream must never retain even where it still captures them.
//
// The capture is judged on the subjects of the deployed stream as the client last read them - read
// at each ensure of an owning client, at connect for any other, every streamSubjectsRefresh, and at
// each read a judgement makes again (startRereadLocked), of which the client keeps, among those
// that ended, the one that started last (keepSubjects) - and on the subjects this build compiles
// (StreamCaptures) only while the client has never read them.
// A nil client has read no deployed stream - a caller that holds none, and the deps a test builds
// without one - so it answers on the compiled subjects too. Two builds can run at once, and the
// deployed stream holds the subjects of both: a topic under a subject only the newer build adds is
// published through JetStream, with its MsgId, by the older build too once its transport has read
// the subjects again (PublishTakesJetStream), and the older build's listener refuses a publish of
// it only on a read made after the publish asked (SubjectsAsk.Uncaptured, undeployedOnFreshRead).
// That listener's registration stores, and its session consumer filter carries, a followed topic
// whatever this answers (cmd/listener's subscribeHandler and sessionConsumerFilter), so neither
// takes a no from subjects read before the newer build added its own.
//
// It decides the transport only together with StreamCaptures (publishPathOf): a topic this build
// stores that the deployed stream does not capture is refused, once a read made after the publish
// asked agrees, and never sent over core NATS. Nor does a session's consumer filter read it: the
// listener's filter holds every topic of the session's interest row whatever the deployed stream
// captures (cmd/listener's sessionConsumerFilter), so a narrowing takes no topic out of it. The
// listener reads it of a message already stored, to judge whether the session's own consumer
// relays that message (cmd/listener's delivery.go).
func (c *Client) DeployedStreamCaptures(topic string) bool {
	if RoleLane(topic) {
		return false
	}
	if c != nil {
		if read := c.deployedSubjects.Load(); read != nil {
			return subjectsCapture(read.subjects, topic)
		}
	}
	return StreamCaptures(topic)
}

// SubjectsAsk is the moment a request asked its client to judge topics on the deployed stream's
// subjects, as a point among the client's reads of them (Client.AskDeployedSubjects): a read
// numbered after it (subjectsReadSeq) took its number, and so sent its request, after the request
// asked. A request takes one ask and judges each of its topics under it (Uncaptured), so the
// topics of one registration share the read the first of them waits for.
type SubjectsAsk struct {
	client *Client
	seq    uint64
}

// AskDeployedSubjects is the ask of a request that judges topics on the deployed stream's subjects
// from now on (SubjectsAsk.Uncaptured). A nil client's ask judges the subjects this build
// compiles.
func (c *Client) AskDeployedSubjects() SubjectsAsk {
	if c == nil {
		return SubjectsAsk{}
	}
	return SubjectsAsk{client: c, seq: c.subjectsReadSeq.Load()}
}

// Uncaptured reports whether the deployed stream leaves topic uncaptured, judged on a read of its
// subjects that started after the ask (AskDeployedSubjects): a subject a newer build added a
// moment before the request asked, inside streamSubjectsRereadGap of the client's last read,
// captures the topic too. It is for a caller that refuses or warns on that
// no: the listener's publish route refuses the publish (ReachesNoSession, cmd/listener's
// publishHandler), and its registration warns that no stream subject captures the topic yet
// (uncapturedTopics), keeping the topic either way. During a roll the newer build's start
// adds its subjects to the stream, and an older pod that read the subjects before then would
// otherwise judge a topic on one of them uncaptured until its next read.
//
// A topic the subjects the client holds capture is captured, with no read. A role lane, or the
// exception lane of one, is uncaptured, and so is a topic outside NotificationTopicPrefix, with no
// read either: no subject a build adds makes either a topic the stream stores for a session. Any
// other topic waits for the client's next read that starts after the ask (subjectsReadSince):
// inside streamSubjectsRereadGap of the last read's end it waits out the rest of the gap, and a
// read in flight that started before the ask is waited for and then read again. Every judgement
// under asks taken before a read started shares that read, so a burst costs the server one
// STREAM.INFO per gap.
//
// Where no such read can be had - the client holds no connection, ctx ends first, or the read
// fails - the answer is captured, so the caller refuses nothing and warns of nothing: a refused
// publish of a topic the stream does capture is a message lost, and an accepted one of a topic it
// does not is a message stored nowhere, which loses nothing a refusal would have kept. ctx bounds
// the caller's wait and not the read, which other callers may share. The one exception is a client
// whose NATS user may not read the stream (subjectsRefused): no read will ever come, the subjects
// it holds are all there is, and the answer is theirs. A nil client answers on the subjects this
// build compiles, for the same reason.
func (a SubjectsAsk) Uncaptured(ctx context.Context, topic string) bool {
	c := a.client
	if c.DeployedStreamCaptures(topic) {
		return false
	}
	if c == nil || !strings.HasPrefix(topic, NotificationTopicPrefix) || subjectsCapture(roleLaneSubjects, topic) {
		return true
	}
	if read := c.subjectsReadSince(ctx, a.seq); read != nil {
		return !subjectsCapture(read.subjects, topic)
	}
	return c.subjectsRefused.Load() && !c.DeployedStreamCaptures(topic)
}

// subjectsReadSince returns the read of the deployed stream's subjects the client keeps once that
// is a read numbered after asked (subjectsReadSeq), starting one on the connection the client is
// connected over when it must: inside streamSubjectsRereadGap of the last such read's end it waits
// out the rest of the gap first, and a read in flight numbered at or before asked is waited for
// and then read again. It returns nil when no such read can be had: the client holds no
// connection, ctx ends, the read that started after asked failed, or the NATS user may not read
// the stream (subjectsRefused). A read that another started after asked - a periodic read, an
// ensure's, another judgement's - serves too.
func (c *Client) subjectsReadSince(ctx context.Context, asked uint64) *subjectsRead {
	for {
		if kept := c.deployedSubjects.Load(); kept != nil && kept.seq > asked {
			return kept
		}
		if c.subjectsRefused.Load() || ctx.Err() != nil {
			return nil
		}
		c.subjectsRereadMu.Lock()
		reading, seq := c.subjectsRereading, c.subjectsRereadSeq
		var gap time.Duration
		if reading == nil {
			conn := c.ConnectedConn()
			if conn == nil {
				c.subjectsRereadMu.Unlock()
				return nil
			}
			if gap = streamSubjectsRereadGap - time.Since(c.subjectsRereadAt); gap <= 0 {
				reading, seq = c.startRereadLocked(conn)
			}
		}
		c.subjectsRereadMu.Unlock()
		if reading == nil {
			wait := time.NewTimer(gap)
			select {
			case <-wait.C:
			case <-ctx.Done():
				wait.Stop()
				return nil
			}
			continue
		}
		select {
		case <-reading:
		case <-ctx.Done():
			return nil
		}
		if seq > asked {
			// That read started after the ask and has ended: what the client keeps now is its
			// answer or a later read's, and anything older means it failed.
			if kept := c.deployedSubjects.Load(); kept != nil && kept.seq > asked {
				return kept
			}
			return nil
		}
	}
}

// startRereadLocked starts a judgement's read of the deployed subjects on conn.
// It returns the channel its end closes and its number, recorded before the request is sent.
// It also records the start time (subjectsRereadStarted) before the connection-lock wait.
// A publish's transport uses that time to decide whether to join it (rereadForTransport).
// nats.go starts its request timer before the request waits for the connection lock.
// The subjectsRereadWait request timeout excludes the preceding connection-lock wait.
// An unanswered reconnect handshake can hold the lock. The status read waits out only a hold already
// in progress. It does not wait for a successful connection: a failed reconnect attempt leaves
// conn reconnecting, so the request can still fail. A reconnect after the status read can also
// interrupt the request. Neither the caller's goroutine nor subjectsRereadMu waits for the lock.
// The caller holds subjectsRereadMu and has found no such read in flight.
func (c *Client) startRereadLocked(conn *nats.Conn) (chan struct{}, uint64) {
	reading := make(chan struct{})
	seq := c.subjectsReadSeq.Add(1)
	c.subjectsRereading, c.subjectsRereadSeq, c.subjectsRereadStarted = reading, seq, time.Now()
	go func() {
		conn.Status()
		c.readDeployedSubjectsAs(context.Background(), conn, c.subjectsRereadWait(), seq)
		c.subjectsRereadMu.Lock()
		c.subjectsRereading = nil
		c.subjectsRereadAt = time.Now()
		c.subjectsRereadMu.Unlock()
		close(reading)
	}()
	return reading, seq
}

// subjectsRereadWait is a judgement's request timeout after the connection-lock wait
// (startRereadLocked), not a timeout for the whole background read.
// It is also the join-age threshold for a publish's transport (rereadForTransport).
// Its value is the client's request wait (WithRequestWait), or firstStreamSubjectsRead for a
// client that set none, so every deployed client keeps 2 s.
func (c *Client) subjectsRereadWait() time.Duration {
	return cmp.Or(c.requestWait, firstStreamSubjectsRead)
}

// SubjectsRereadEnded is when the last read of the deployed subjects that a judgement started
// (startRereadLocked) ended, zero before the first: the moment streamSubjectsRereadGap runs from.
// It is a seam for tests, which time a stream subject they add inside that gap from it rather than
// from a moment they noticed after the read, which is later than its end; nothing else calls it.
func (c *Client) SubjectsRereadEnded() time.Time {
	c.subjectsRereadMu.Lock()
	defer c.subjectsRereadMu.Unlock()
	return c.subjectsRereadAt
}

// ReachesNoSession reports whether a topic a caller names would deliver to no session at all: a
// notification topic that neither the deployed stream nor this build captures, which takes core
// NATS (UsesCoreTransport), and that is not a role lane. A session receives what its own consumer
// delivers, which is what the stream stored, so a publish to such a topic reaches nobody, now or
// later. POST /v1/messages/publish refuses such a publish by name, since its sender is there to
// read the answer, and POST /v1/interests/subscribe names such a topic in a warning
// (cmd/listener/api.go). Each takes that no from SubjectsAsk.Uncaptured. A role lane is the
// exception the name's "no session" turns on: it travels over core NATS to the listener, which
// forwards the message to its holder's agent subject, where the stream stores it for the holder's
// own consumer.
//
// It is a method for the same reason UsesCoreTransport is: the question is what the DEPLOYED
// stream captures as well as what this binary compiles. While two builds serve one NATS, the
// stream holds the subjects of both, so a topic only the newer build adds reaches a session's
// consumer and the older build must not refuse a publish of it on the subjects this client last
// read (deployedSubjects). A topic this build stores is never one of these, even while the
// deployed stream does not capture it: its publish is refused as a bus fault the sender retries
// (ErrSubjectNotDeployed), not as a topic that reaches nobody, and its interest is kept, since the
// stream stores it again once a narrowing ends.
func (c *Client) ReachesNoSession(topic string) bool {
	return c.UsesCoreTransport(topic) && !strings.HasPrefix(topic, contracts.RoleTopicPrefix)
}
