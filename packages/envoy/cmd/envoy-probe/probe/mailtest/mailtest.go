// Package mailtest is a stand-in for the read service and fan-out: it keeps the topic list and the
// mailbox of one session in memory and answers that session's calls, for tests of the probe that run
// without the two services.
package mailtest

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	logID     = "log-1"
	mailboxID = "mailboxes-1"
)

// Service serves one session.
type Service struct {
	t       testing.TB
	session string

	mu      sync.Mutex
	list    *native.SessionList
	lists   uint64
	copies  []native.SessionMailCopy
	gaps    []native.SessionMailPageGap
	place   uint64
	handled *native.SessionHandled
}

// New is a service with no list of session and no mail for it.
func New(t testing.TB, session string) *Service {
	return &Service{t: t, session: session}
}

// Follows stores a list of topics, as the move of a session to the native path does.
func (s *Service) Follows(topics ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writes(topics)
}

// Topics is the stored list.
func (s *Service) Topics() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.list == nil {
		return nil
	}
	return slices.Clone(s.list.Topics)
}

// Handled is the number of the last message up to which the session has confirmed all.
func (s *Service) Handled() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.place
}

func (s *Service) writes(topics []string) {
	s.lists++
	s.list = &native.SessionList{
		SessionListBase: native.SessionListBase{LogID: logID, ListSeq: s.lists, Write: fmt.Sprintf("%032x", s.lists)},
		ListID:          "list-1", Topics: slices.Clone(topics), TakenOff: map[string][]string{},
	}
}

// Stores puts a message whose text is body into the mailbox and returns its live text for a session
// that is connected under contextID.
func (s *Service) Stores(body, contextID string) (nats.Header, []byte) {
	s.t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	seq := uint64(len(s.copies)) + 1
	c := native.SessionMailCopy{
		Session: s.session, Seq: seq, Before: seq - 1, LogID: logID, LogSeq: 10 * seq, ListSeq: max(1, s.lists), MessageID: fmt.Sprintf("%064x", 0xabc000+seq),
		Kind: native.SessionMailCopyKindMessage, FirstAt: uint64(time.Now().UnixMilli()), PublicationDigest: fmt.Sprintf("%064x", 0xdef000+seq), Publisher: "agent",
		MentionDedupeKeys: map[string]string{}, OriginSubject: "notifications.agent." + s.session, Body: body,
	}
	s.copies = append(s.copies, c)
	headers, raw, err := native.EncodeSessionLiveCopy(native.SessionLiveCopy{MailboxID: mailboxID, SessionMailCopy: c})
	if err != nil {
		s.t.Errorf("encode the live text of %s: %v", body, err)
	}
	header := nats.Header(headers.Map())
	header.Set(native.HeaderNatsStream, native.MailboxStream)
	header.Set(native.HeaderNatsSubject, native.SessionMailboxPrefix+s.session+"."+contextID)
	header.Set(native.HeaderNatsSequence, native.FormatSequence(seq))
	header.Set(native.HeaderNatsLastSequence, "0")
	return header, raw
}

// Loses reports a gap in the session's mail until the session has confirmed it.
func (s *Service) Loses(gapID string, since time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gaps = append(s.gaps, native.SessionMailPageGap{GapID: gapID, Kind: native.SessionMailGapKindLost, Session: s.session, MailboxID: mailboxID, LastLost: 1, Since: uint64(since.UnixMilli())})
}

// Mail is what the answer to a heartbeat says of the session's mail.
func (s *Service) Mail() *native.HeartbeatMail {
	s.mu.Lock()
	defer s.mu.Unlock()
	mail := &native.HeartbeatMail{
		State: native.HeartbeatMailStateKnown, MailboxID: mailboxID, LogID: logID, ListRead: s.list != nil,
		Newest: map[string]uint64{s.session: uint64(len(s.copies))}, TakenOff: map[string][]string{}, Gaps: len(s.gaps) > 0,
	}
	if s.list != nil {
		mail.ListSeq, mail.ListWrite = new(s.list.ListSeq), s.list.Write
	}
	return mail
}

// Answers answers the call that subject names, list, mail or receipt. It reports false for any other,
// a heartbeat among them, which the caller answers with Mail.
func (s *Service) Answers(subject string, body []byte) (answer []byte, known bool) {
	s.t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	var err error
	parts := strings.Split(subject, ".")
	switch verb, contextID := parts[3], parts[len(parts)-1]; verb {
	case native.SessionCallVerbList:
		var r native.SessionListRequest
		if r, err = native.DecodeSessionListRequest(body); err == nil {
			answer, err = native.EncodeSessionListAnswer(native.SessionCallAnswer[native.SessionListResult]{RequestID: r.RequestID, Result: s.states(r, contextID)})
		}
	case native.SessionCallVerbMail:
		var r native.SessionMailRequest
		if r, err = native.DecodeSessionMailRequest(body); err == nil {
			answer, err = native.EncodeSessionMailAnswer(native.SessionCallAnswer[native.SessionMailPage]{RequestID: r.RequestID, Result: s.page(r)})
		}
	case native.SessionCallVerbReceipt:
		var r native.SessionReceiptRequest
		if r, err = native.DecodeSessionReceiptRequest(body); err == nil {
			answer, err = native.EncodeSessionReceiptAnswer(native.SessionCallAnswer[native.SessionPlaces]{RequestID: r.RequestID, Result: s.confirms(r)})
		}
	default:
		return nil, false
	}
	if err != nil {
		s.t.Errorf("answer %s on %s: %v", body, subject, err)
	}
	return answer, true
}

func (s *Service) states(r native.SessionListRequest, contextID string) *native.SessionListResult {
	switch {
	case r.End != "":
		s.list = nil
		return &native.SessionListResult{Status: native.SessionListStatusEnded}
	case s.list == nil && !r.Whole:
		return &native.SessionListResult{Status: native.SessionListStatusNoList}
	case s.list != nil && (r.Base == nil || *r.Base != s.list.SessionListBase):
		return &native.SessionListResult{Status: native.SessionListStatusChanged, List: s.list, ContextID: contextID}
	}
	var topics []string
	if s.list != nil {
		topics = s.list.Topics
	}
	topics = slices.DeleteFunc(slices.Concat(topics, r.Add), func(t string) bool { return slices.Contains(r.Remove, t) })
	slices.Sort(topics)
	s.writes(slices.Compact(topics))
	return &native.SessionListResult{Status: native.SessionListStatusStored, List: s.list}
}

func (s *Service) at(seq uint64) native.SessionPlace {
	return native.SessionPlace{Seq: seq, LogID: logID, LogSeq: 10 * seq}
}

func (s *Service) page(r native.SessionMailRequest) *native.SessionMailPage {
	p := &native.SessionMailPage{MailboxID: mailboxID, LogID: logID, Gaps: slices.Clone(s.gaps), Through: map[string]native.SessionPlace{}}
	after, named := r.After[s.session]
	if !named {
		after, p.HostHandled = s.place, s.handled
	}
	for _, c := range s.copies[after:] {
		c.HandledElsewhere = "no"
		p.Copies = append(p.Copies, c)
	}
	p.Through[s.session] = s.at(uint64(len(s.copies)))
	return p
}

func (s *Service) confirms(r native.SessionReceiptRequest) *native.SessionPlaces {
	s.place = max(s.place, r.Places[s.session].Seq)
	if r.Handled != nil {
		s.handled = r.Handled
	}
	s.gaps = slices.DeleteFunc(s.gaps, func(g native.SessionMailPageGap) bool {
		return slices.Contains(r.Gaps, native.SessionGapID{Session: g.Session, GapID: g.GapID})
	})
	return &native.SessionPlaces{MailboxID: mailboxID, LogID: logID, Places: map[string]native.SessionPlace{s.session: s.at(s.place)}}
}
