package catchup

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/calls"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/presence"
)

const (
	verbReport    = "report"
	verbGiveAgain = "give_again"
	verbSetPlace  = "set_place"

	operatorCallsAtOnce = 20
	stoppedWithin       = 900 * time.Millisecond
)

var requestIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

type operatorRequest struct {
	RequestID string `json:"request_id"`
	Session   string `json:"session"`
	Mailbox   string `json:"mailbox"`
	Since     int64  `json:"since"`
}

type operatorAnswer struct {
	RequestID string           `json:"request_id"`
	Result    any              `json:"result,omitzero"`
	Refusal   *operatorRefusal `json:"refusal,omitzero"`
}

type operatorRefusal struct {
	Code         string `json:"code"`
	RetryAfterMs int64  `json:"retry_after_ms,omitzero"`
}

type operatorCall struct {
	verb, subject string
	check         func(operatorRequest) error
	carryOut      func(context.Context, *logins, operatorRequest) (result any, status string, err error)
}

func (s *Service) operatorCalls() (served []servedCall) {
	turns := newFewCalls(operatorCallsAtOnce)
	for _, call := range []operatorCall{
		{verbReport, native.CatchupOperatorReportSubject, operatorRequest.namesSession, s.carryOutReport},
		{verbGiveAgain, native.CatchupOperatorGiveAgainSubject, operatorRequest.namesMail, s.carryOutGiveAgain},
		{verbSetPlace, native.CatchupOperatorSetPlaceSubject, operatorRequest.namesSession, s.carryOutSetPlace},
	} {
		served = append(served, s.inTime(call.verb, call.subject, turns, func(ctx context.Context, p *logins, msg *nats.Msg) string {
			return s.serveOperator(ctx, p, msg, call)
		}))
	}
	return served
}

func (r operatorRequest) namesSession() error {
	if !native.ValidNativeSessionID(r.Session) {
		return errors.New("it names no session")
	}
	return nil
}

func (r operatorRequest) namesMail() error {
	switch {
	case r.Mailbox != "" && !native.ValidNativeSessionID(r.Mailbox):
		return errors.New("its mailbox is no session's")
	case r.Since < 1 || r.Since > native.JSONSequenceMax:
		return errors.New("it says no time from which on the mail goes out again")
	}
	return r.namesSession()
}

func (s *Service) serveOperator(ctx context.Context, p *logins, msg *nats.Msg, call operatorCall) (outcome string) {
	refuses := func(err error) {
		s.sayAtTimes("bad_request", "catch-up refuses a call", "call", call.verb, "error", err)
	}
	if !strings.HasPrefix(msg.Reply, natsgrant.CatchupOperatorInbox+".") {
		refuses(errors.New("its reply address is not one of the operator's"))
		return outcomeNoReplyAddress
	}
	var request operatorRequest
	err := json.Unmarshal(msg.Data, &request)
	if !requestIDPattern.MatchString(request.RequestID) {
		refuses(errors.Join(err, errors.New("it has no request id")))
		return outcomeNoRequestID
	}
	if err == nil {
		err = call.check(request)
	}
	answer := operatorAnswer{RequestID: request.RequestID}
	if err != nil {
		refuses(err)
		answer.Refusal = &operatorRefusal{Code: native.SessionCallRefusalBadRequest}
		outcome = answer.Refusal.Code
	} else if answer.Result, outcome, err = call.carryOut(ctx, p, request); err != nil {
		after, _ := calls.Wait(err)
		answer.Result, answer.Refusal = nil, &operatorRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: after.Milliseconds()}
		outcome = answer.Refusal.Code
	}
	body, err := json.Marshal(answer)
	if err != nil || p.answer.Publish(msg.Reply, body) != nil {
		return outcomeNotSent
	}
	return outcome
}

func (s *Service) carryOutReport(ctx context.Context, p *logins, request operatorRequest) (any, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	stopped := s.stopsMail(ctx, p)
	report, err := unlessEnded(ctx, func() (calls.Report, error) {
		return s.calls.Report(ctx, p.conns(), request.Session, stopped)
	}, nil)
	return report, report.Status, err
}

func (s *Service) stopsMail(ctx context.Context, p *logins) lists.Case {
	ctx, cancel := clock.WithShownTimeout(s.clock, ctx, stoppedWithin)
	defer cancel()
	switch err := s.refusesMail(ctx, p); {
	case errors.Is(err, stores.ErrRecordsSettings):
		return lists.StoreSettings
	case err != nil:
		return calls.BuildRefused
	case !s.knowsEnd(ctx, p.answer, p.answer.connection()):
		return calls.NoConnectionEnd
	}
	return ""
}

func (s *Service) carryOutGiveAgain(ctx context.Context, p *logins, request operatorRequest) (any, string, error) {
	if err := s.askGate(ctx, p); err != nil {
		return nil, "", err
	}
	given, err := unlessEnded(ctx, func() (calls.Given, error) {
		return s.calls.GiveAgain(ctx, p.conns(), calls.GiveAgainRequest{
			RequestID: request.RequestID, Session: request.Session, Mailbox: request.Mailbox, Since: request.Since,
		})
	}, nil)
	return given, given.Status, err
}

func (s *Service) carryOutSetPlace(ctx context.Context, p *logins, request operatorRequest) (any, string, error) {
	if err := s.askGate(ctx, p); err != nil {
		return nil, "", err
	}
	set, err := unlessEnded(ctx, func() (calls.PlaceSet, error) { return s.calls.SetPlace(ctx, p.conns(), request.Session) }, nil)
	return set, set.Status, err
}

func (s *Service) heardOf(ctx context.Context, sid string) (calls.Heard, error) {
	heard, known, err := s.heard(ctx, sid)
	if err != nil {
		return calls.Heard{}, err
	}
	return programsOf(heard, known, s.clock.Now()), nil
}

func programsOf(heard presence.Seen, absenceKnown bool, now time.Time) calls.Heard {
	out := calls.Heard{
		AbsenceKnown: absenceKnown, Last: heard.Last,
		Stopped: !heard.Last.IsZero() && !slices.ContainsFunc(heard.Entries, func(entry presence.PresenceEntry) bool { return !entry.StoredAt.Before(heard.Last) }),
	}
	for _, entry := range heard.Entries {
		if entry.Age(now) > session.LiveWindow {
			continue
		}
		program := calls.Program{}
		if record := entry.Record; record != nil && record.Mail != nil {
			program = calls.Program{ReadsMail: true, MailboxID: record.Mail.MailboxID, AtHost: record.Mail.AtHost}
		}
		out.Programs = append(out.Programs, program)
	}
	return out
}
