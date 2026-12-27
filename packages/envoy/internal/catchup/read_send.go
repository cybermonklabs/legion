package catchup

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (s *Service) sendStoredPage(ctx context.Context, req *bus.ServiceRequest, request listenerwire.CatchupStoredReadRequest, sid string, scope contextScope, page native.StoredReadPage, release func()) error {
	if _, err := s.copyView(ctx, s.store); err != nil {
		return err
	}
	_, err := s.sendAnswerCopy(ctx, bus.SubjectWrite{Subject: req.Reply()}, func(view passView) (bus.SubjectWrite, copyVerdict, error) {
		visible, keep, err := s.subjectVisible(ctx, s.store, scope, &visibilities{view: &view}, sid, request.Subject)
		answer := listenerwire.CatchupStoredReadAnswer{RequestID: request.RequestID}
		if err != nil {
			answer.Refusal = s.readRefusal(err, req.Subject(), request.RequestID)
		} else if !visible {
			answer.Refusal = &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalSubjectNotVisible}
		} else {
			current := page
			if keep != nil {
				current.Messages = make([]native.StoredReadItem, 0, len(page.Messages))
				for _, item := range page.Messages {
					if keep(bus.SubjectMessage{Subject: item.Subject, Sequence: item.Seq, Time: item.StoredAt, Data: item.Envelope}) {
						current.Messages = append(current.Messages, item)
					}
				}
			}
			answer.Result = &current
		}
		data, err := listenerwire.EncodeCatchup(answer)
		if err != nil {
			return bus.SubjectWrite{}, copyWait, err
		}
		release()
		return bus.SubjectWrite{Subject: req.Reply(), Data: data}, copySend, nil
	})
	return err
}

func (s *Service) sendDaemonPage(ctx context.Context, req *bus.ServiceRequest, request listenerwire.CatchupDaemonReadRequest, read pageRead, page native.StoredReadPage, heldBack uint64) error {
	_, err := s.sendAnswerCopy(ctx, bus.SubjectWrite{Subject: req.Reply()}, func(view passView) (bus.SubjectWrite, copyVerdict, error) {
		current := page
		current.Messages = make([]native.StoredReadItem, 0, len(page.Messages))
		keptBack := heldBack
		for _, item := range page.Messages {
			stored, err := s.store.MessageAt(ctx, native.MailboxStream, item.Seq)
			if err != nil {
				return bus.SubjectWrite{}, copyWait, err
			}
			if stored.Subject != item.Subject {
				return bus.SubjectWrite{}, copyWait, fmt.Errorf("mailbox item %d changed subject", item.Seq)
			}
			if read.keep == nil || read.keep(stored) {
				current.Messages = append(current.Messages, item)
			} else {
				keptBack++
			}
		}
		answer := listenerwire.CatchupDaemonReadAnswer{RequestID: request.RequestID, Result: &listenerwire.CatchupDaemonReadResult{Page: current, HeldBack: keptBack}}
		data, err := listenerwire.EncodeCatchup(answer)
		if err != nil {
			return bus.SubjectWrite{}, copyWait, err
		}
		return bus.SubjectWrite{Subject: req.Reply(), Data: data}, copySend, nil
	})
	return err
}
