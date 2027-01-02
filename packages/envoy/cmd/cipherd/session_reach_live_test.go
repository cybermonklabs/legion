//go:build unix && testhooks

package main

import (
	"embed"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

//go:embed session_reach_*_test.go
var reachFiles embed.FS

func init() { runCases = listed(reachFiles) }

func (p *reachSession) sendsToARole(t *testing.T, as string) native.RoleSendAnswer {
	t.Helper()
	name := bus.PublishDedupePrefix + id.New()
	envelope, err := json.Marshal(contracts.MessageEnvelope(contracts.Message{SourceSession: as, Text: "read this"}, contracts.RoleSubject(project, "reviewer"), name))
	if err != nil {
		t.Fatal(err)
	}
	body, err := native.EncodeRoleSendRequest(native.RoleSendRequest{
		PublicationID: name, Role: "reviewer", Project: project, Projects: []string{project}, Envelope: envelope,
		DeliveryMode: native.RoleDeliveryOrdinary, Authority: native.RoleRequestAuthority{Scope: &p.authority},
	})
	if err != nil {
		t.Fatal(err)
	}
	subject, err := native.RoleSendSubject(native.RoleCallerSession, p.name, p.contextID)
	if err != nil {
		t.Fatal(err)
	}
	replies, err := native.RoleServiceReplyPrefix(native.RoleCallerSession, p.name, p.contextID)
	if err != nil {
		t.Fatal(err)
	}
	said := p.asks(t, subject, replies, id.New(), body)
	answer, err := native.DecodeRoleSendAnswer(said)
	if err != nil {
		t.Fatalf("read the role service's answer %q: %v", said, err)
	}
	return answer
}

func (p *reachSession) readsMail(t *testing.T, request native.SessionMailRequest) native.SessionMailPage {
	t.Helper()
	request.RequestID = id.New()
	body, err := native.EncodeSessionMailRequest(request)
	if err != nil {
		t.Fatal(err)
	}
	said := p.asksReadService(t, native.SessionCallVerbMail, request.RequestID, body)
	answer, err := native.DecodeSessionMailAnswer(said)
	if err != nil || answer.Result == nil {
		t.Fatalf("the read service answers %s %q (%v), want a page", p.name, said, err)
	}
	return *answer.Result
}

// requireHolds asks the read service for what the session's mailbox holds and it has not confirmed.
func (p *reachSession) requireHolds(t *testing.T, name string) (native.SessionMailPage, native.SessionMailCopy) {
	t.Helper()
	page := p.readsMail(t, native.SessionMailRequest{})
	if len(page.Copies) != 1 || page.Copies[0].Session != p.name || !strings.Contains(page.Copies[0].Body, name) {
		t.Fatalf("the mailbox of %s holds %+v, want %s alone", p.name, page.Copies, name)
	}
	return page, page.Copies[0]
}

func (s *reachStand) lastInMailbox(t *testing.T, mailbox string) string {
	t.Helper()
	stored, err := jetStreamOf(t, s.maker(native.MailboxStream)).GetLastMsg(native.MailboxStream, mailbox, nats.Context(testwait.Context(t)))
	if err != nil {
		t.Fatal(err)
	}
	return string(stored.Data)
}

func addressed(t *testing.T) func(subject string, err error) string {
	return func(subject string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return subject
	}
}

func TestASessionReachesItsOwnMailAlone(t *testing.T) {
	t.Parallel()
	for name, onNewServers := range map[string]bool{"today's servers": false, "the new servers": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newReachStand(t, onNewServers)
			for transport, address := range s.transports {
				t.Run(transport, func(t *testing.T) { s.requireOwnMailAlone(t, strings.ToLower(transport), address) })
			}
		})
	}
}

func (s *reachStand) requireOwnMailAlone(t *testing.T, transport, address string) {
	t.Helper()
	me, other := s.joins(t, "ses_one_"+transport, address, true), s.joins(t, "ses_other_"+transport, address, false)
	topic := "notifications.team.example." + transport
	me.follows(t, topic)
	mine := s.publishes(t, contracts.LegacyAgentSubject(me.name))
	theirs := s.publishes(t, contracts.LegacyAgentSubject(other.name))
	followed := s.publishes(t, topic)
	me.requireGets(t, mine, followed)
	other.requireGets(t, theirs)
	subject := addressed(t)
	mailbox := subject(native.SessionMailboxSubject(other.name, other.contextID))
	reach := hubReach{session: me.conn, service: s.maker(native.MailboxStream)}

	t.Run("its message to a role goes out under its own name", func(t *testing.T) {
		if answer := me.sendsToARole(t, me.name); answer.Outcome != native.RoleSendOutcomeDelivered {
			t.Fatalf("the role service answers %+v, want delivered", answer)
		}
		if pass := testwait.Receive(t, "the listener to get the message", s.passes); pass.Caller.Session != me.name {
			t.Errorf("the listener gets the message from %q, want %q", pass.Caller.Session, me.name)
		}
	})

	t.Run("a text that names the other session changes nothing", func(t *testing.T) {
		if answer := me.sendsToARole(t, other.name); answer.Outcome != native.RoleSendOutcomeRefused || answer.Reason != native.RoleSendRefusalSenderMismatch {
			t.Errorf("the role service answers a message in the name of the other session %+v, want it refused for its sender", answer)
		}
		if len(s.passes) != 0 {
			t.Error("the listener gets a message in the name of the other session")
		}
		page, held := other.requireHolds(t, theirs)
		named := native.SessionMailRequest{MailboxID: page.MailboxID, After: map[string]uint64{other.name: held.Seq - 1}}
		if got := other.readsMail(t, named); !slices.ContainsFunc(got.Copies, func(mail native.SessionMailCopy) bool { return strings.Contains(mail.Body, theirs) }) {
			t.Fatalf("the other session gets %+v by this request, so it shows nothing of a session that may not have it", got.Copies)
		}
		got := me.readsMail(t, named)
		if text, err := json.Marshal(got); err != nil || strings.Contains(string(text), theirs) || strings.Contains(string(text), other.name) {
			t.Errorf("the session gets %s (%v), want nothing of the other session in it", text, err)
		}
		if _, own := got.Through[me.name]; !own || len(got.Through) != 1 {
			t.Errorf("the page names the places %+v, want that of %s alone", got.Through, me.name)
		}
		requestID := id.New()
		receipt, err := native.EncodeSessionReceiptRequest(native.SessionReceiptRequest{
			RequestID: requestID, MailboxID: page.MailboxID, LogID: page.LogID,
			Places: map[string]native.SessionPlace{other.name: {Seq: held.Seq, LogID: held.LogID, LogSeq: held.LogSeq}},
		})
		if err != nil {
			t.Fatal(err)
		}
		said := me.asksReadService(t, native.SessionCallVerbReceipt, requestID, receipt)
		answer, err := native.DecodeSessionReceiptAnswer(said)
		if err != nil || answer.Result == nil {
			t.Fatalf("the read service answers a receipt for the other session %q (%v), want the places of the session that sent it", said, err)
		}
		if _, own := answer.Result.Places[me.name]; !own || len(answer.Result.Places) != 1 {
			t.Errorf("the read service answers the places %+v, want that of %s alone", answer.Result.Places, me.name)
		}
		other.requireHolds(t, theirs)
	})

	t.Run("nothing else goes out", func(t *testing.T) {
		for what, to := range map[string]string{
			"write another's mail":              mailbox,
			"ask for another's mail":            subject(native.SessionServiceSubject(native.SessionCallVerbMail, other.name, other.contextID)),
			"confirm another's mail":            subject(native.SessionServiceSubject(native.SessionCallVerbReceipt, other.name, other.contextID)),
			"change what another follows":       subject(native.SessionServiceSubject(native.SessionCallVerbList, other.name, other.contextID)),
			"send as another":                   subject(native.RoleSendSubject(native.RoleCallerSession, other.name, other.contextID)),
			"read the mailboxes":                "$JS.API.STREAM.MSG.GET." + native.MailboxStream,
			"read the log":                      "$JS.API.STREAM.MSG.GET." + bus.Stream,
			"read a record":                     "$JS.API.STREAM.MSG.GET.KV_" + topology.SessionRecordsBucket,
			"make a consumer":                   "$JS.API.CONSUMER.CREATE." + native.MailboxStream + ".mine",
			"make a consumer of another's mail": "$JS.API.CONSUMER.CREATE." + native.MailboxStream + ".mine." + mailbox,
			"make a durable consumer":           "$JS.API.CONSUMER.DURABLE.CREATE." + native.MailboxStream + ".mine",
			"send as Dispatch":                  contracts.DispatchIssueSubject(project, project+"-1", "comment.created"),
			"send as GitHub":                    contracts.GithubSubject("example", "example", "pr.1.comment"),
			"instruct another project's agent":  subject(native.AgentInputSubject("other", other.name, native.AgentInputInstruction)),
			"wake another project's daemon":     contracts.LegionWakeSubject("other"),
		} {
			if reach.publishes(t, to) {
				t.Errorf("the session can %s: the servers took what it sent on %s", what, to)
			}
		}
		if last := s.lastInMailbox(t, mailbox); !strings.Contains(last, theirs) {
			t.Errorf("the mailbox of the other session holds %q at last, want %s", last, theirs)
		}
	})

	t.Run("nothing else comes in", func(t *testing.T) {
		for _, from := range []string{
			mailbox,
			subject(native.SessionLiveSubject(other.name, other.contextID)),
			subject(native.SessionServiceReplyPrefix(other.name, other.contextID)) + ".1",
			subject(native.RoleServiceReplyPrefix(native.RoleCallerSession, other.name, other.contextID)) + ".1",
			contracts.LegacyAgentSubject(other.name),
		} {
			if _, err := reach.session.SubscribeSync(from); err != nil {
				t.Fatal(err)
			}
			flushAll(t, reach.session)
			reach.requireRefusal(t, "Subscription", from)
		}
		s.awaitCopied(t, other, mailbox)
	})

	t.Run("a login with fan-out's rights writes the same mail", func(t *testing.T) {
		const planted = "planted"
		writer := s.requireIn(t, s.sessions[0], program{kind: config.NATSFanout, user: natscred.FanoutUser, inbox: natsgrant.FanoutInbox})
		if err := ask(t, writer, mailbox, planted); err != nil {
			t.Fatalf("the write to the other's mailbox ends with %v, so the refusals above show nothing", err)
		}
		if last := s.lastInMailbox(t, mailbox); last != planted {
			t.Errorf("the mailbox of the other session holds %q at last, want %q", last, planted)
		}
	})

	if len(me.mail) != 0 {
		t.Errorf("%s gets one more message: %+v", me.name, <-me.mail)
	}
}
