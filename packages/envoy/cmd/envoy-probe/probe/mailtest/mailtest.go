// Package mailtest is a stand-in for the read service and fan-out: it keeps the topic list and the
// mailbox of one session in memory and answers that session's calls, for tests of the probe that run
// without the two services.
package mailtest

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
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
	list    *mailrules.List
	lists   uint64
	moves   uint64
	isMoved bool
	moved   []string
	refused map[string]string
	lost    *mailrules.Gap
	copies  []native.SessionMailCopy
	gaps    []native.SessionMailPageGap
	place   uint64
	handled *native.SessionHandled
}

// New is a service with no list of session and no mail for it.
func New(t testing.TB, session string) *Service {
	return &Service{t: t, session: session, refused: map[string]string{}}
}

// Follows stores a list of topics.
func (s *Service) Follows(topics ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writes(mailrules.List{TopicList: mailrules.TopicList{Topics: slices.Clone(topics)}, LogID: logID, ListID: listID(1), Kind: "list", CameBy: s.moves})
}

// Moves brings the session to the native path with the topics that it had on the other one. No list
// stands after it: the first whole list of the session takes these topics in.
func (s *Service) Moves(topics ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.moves++
	s.isMoved, s.moved = true, slices.Clone(topics)
	if s.list != nil {
		s.list.BeforeMove = true
	}
}

// Refuses lets the session follow no topic of this name, for reason.
func (s *Service) Refuses(topic, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refused[topic] = reason
}

// LosesList loses the stored list. The answer that stores the next one names a gap in the mail since since.
func (s *Service) LosesList(gapID string, since time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.list = nil
	s.lost = &mailrules.Gap{ID: gapID, Kind: native.SessionMailGapKindLost, Session: s.session, MailboxID: mailboxID, LastLost: 1, Since: since.UnixMilli()}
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

func (s *Service) writes(list mailrules.List) {
	s.lists++
	list.Name, list.WriteID = s.lists, fmt.Sprintf("%032x", s.lists)
	s.list = &list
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
		State: native.HeartbeatMailStateKnown, MailboxID: mailboxID, LogID: logID, ListSeq: mailrules.HeartbeatListSequence(s.list), ListWrite: mailrules.HeartbeatListWrite(s.list),
		Newest: map[string]uint64{s.session: uint64(len(s.copies))}, TakenOff: map[string][]string{}, Gaps: len(s.gaps) > 0,
	}
	mail.ListRead = mail.ListSeq != nil
	return mail
}

// Answers answers the call that subject names, list, mail, receipt or refuse. It reports false for any other,
// a heartbeat among them, which the caller answers with Mail. Each of them has to state the rights of the
// session in one header, without which the read service refuses the call.
func (s *Service) Answers(subject string, header nats.Header, body []byte) (answer []byte, known bool) {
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
	case native.SessionCallVerbRefuse:
		var r native.SessionRefuseRequest
		if r, err = native.DecodeSessionRefuseRequest(body); err == nil {
			answer, err = native.EncodeSessionRefuseAnswer(native.SessionCallAnswer[native.SessionRefuseResult]{RequestID: r.RequestID, Result: &native.SessionRefuseResult{Status: native.SessionRefuseStatusRefused}})
		}
	default:
		return nil, false
	}
	if err != nil {
		s.t.Errorf("answer %s on %s: %v", body, subject, err)
	}
	if stated := header.Values(native.RoleAuthorityHeader); len(stated) != 1 {
		s.t.Errorf("the call on %s states the rights %d times, want once", subject, len(stated))
	}
	return answer, true
}

func (s *Service) states(r native.SessionListRequest, contextID string) *native.SessionListResult {
	change := mailrules.ListChange{
		LastWrite: r.LastWrite, CameBy: r.CameBy, Add: r.Add, Remove: r.Remove, Saved: r.Saved, Whole: r.Whole, Start: r.Start,
		NewSession: r.NewSession, End: r.End != "", ListID: r.End,
	}
	if r.Base != nil {
		change.Base, change.BaseWrite = &mailrules.LogPosition{LogID: r.Base.LogID, LogSeq: r.Base.ListSeq}, r.Base.Write
	}
	facts := mailrules.ListFacts{
		Current: s.list, LogID: logID, NewListID: listID(s.lists + 1), AllSlicesPlaced: true, At: time.Now().UnixMilli(),
		OldTopics: s.moved, FirstAfterMove: s.isMoved, CameBy: s.moves, ContextID: contextID, BaseLost: s.lost != nil, Gap: s.lost,
	}
	if s.list != nil {
		facts.LastWrite = s.list.WriteID
	}
	var verdicts []mailrules.TopicVerdict
	for _, topic := range slices.Concat(r.Add, s.moved) {
		verdicts = append(verdicts, mailrules.TopicVerdict{Topic: topic, Reason: s.refused[topic]})
	}
	d := mailrules.ChangeList(facts, change, verdicts)
	if d.Write {
		s.writes(*d.List)
	}
	result := &native.SessionListResult{Status: d.Status}
	switch d.Status {
	case native.SessionListStatusNoList:
		result.LastWrite, result.CameBy = d.LastWrite, d.CameBy
		return result
	case native.SessionListStatusEnded:
		return result
	case native.SessionListStatusChanged:
		result.ContextID = cmp.Or(d.ContextID, contextID)
	case native.SessionListStatusStored:
		s.isMoved, s.moved, result.Added = false, nil, d.Added
		for _, refusal := range d.Refused {
			result.Refused = append(result.Refused, native.SessionTopicRefusal(refusal))
		}
	default:
		s.t.Errorf("the list takes no change: %s", d.Status)
	}
	if d.Gap != nil {
		s.lost = nil
		result.Gap = &native.SessionMailPageGap{GapID: d.Gap.ID, Kind: d.Gap.Kind, Session: d.Gap.Session, MailboxID: d.Gap.MailboxID, LastLost: d.Gap.LastLost, Since: uint64(d.Gap.Since)}
		s.gaps = append(s.gaps, *result.Gap)
	}
	result.List = &native.SessionList{
		SessionListBase: native.SessionListBase{LogID: logID, ListSeq: s.list.Name, Write: s.list.WriteID},
		ListID:          s.list.ListID, Topics: s.list.Topics, TakenOff: map[string][]string{}, CameBy: s.list.CameBy,
	}
	return result
}

func listID(n uint64) string { return fmt.Sprintf("list-%d", n) }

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
