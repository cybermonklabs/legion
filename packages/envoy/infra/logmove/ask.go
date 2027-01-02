package logmove

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/natsgrant"
)

const (
	everything = ">"
	clockSkew  = time.Second
)

func requestsAbout(stream string) string { return natsgrant.LogStoresRequests + "." + stream + "." }

func (m *Move) ask(ctx context.Context, p *pair, act string) (told answer, err error) {
	subject := requestsAbout(p.Stream) + act
	waits := false
	for began := time.Now(); ; {
		told, err = askOnce(ctx, p.To, subject)
		if err == nil {
			return told, nil
		}
		err = fmt.Errorf("the service envoy-infra log-stores did not do %s: %w", act, err)
		if !passes(err) || time.Since(began) > m.ServiceGone || pause(ctx, askPause) != nil {
			return told, err
		}
		if !waits && time.Since(began) > askWait {
			waits = true
			m.Say("%s: waits: %v", p.Stream, err)
		}
	}
}

func askOnce(ctx context.Context, to Asker, subject string) (told answer, err error) {
	until := time.Now().Add(askWait)
	if end, ends := ctx.Deadline(); ends && end.Before(until) {
		until = end
	}
	body, err := json.Marshal(request{Until: until.UTC()})
	if err != nil {
		return told, err
	}
	sent := time.Now()
	raw, err := to.Ask(ctx, subject, body)
	if err != nil {
		return told, err
	}
	if err := json.Unmarshal(raw, &told); err != nil {
		return told, err
	}
	if told.Error != nil {
		return told, told.Error
	}
	told.sent = sent
	return told, nil
}

func (m *Move) serves(ctx context.Context, p *pair) error {
	told, err := m.ask(ctx, p, actReady)
	if err != nil {
		return err
	}
	if early, late := told.sent.Sub(told.Time), time.Until(told.Time); early > clockSkew || late > clockSkew {
		return fmt.Errorf("the clock of the service envoy-infra log-stores says %s, and the one of this command %s", told.Time.Format(time.RFC3339Nano), told.sent.UTC().Format(time.RFC3339Nano))
	}
	return nil
}

func (m *Move) asks(act string) func(ctx context.Context, p *pair) error {
	return func(ctx context.Context, p *pair) error {
		_, err := m.ask(ctx, p, act)
		return err
	}
}

func leftovers(ctx context.Context, old Asker, p *pair) (gone []string, messages uint64, err error) {
	switch there := p.new.State.Messages; {
	case p.old.State.Messages == 0 && there > 0:
		return []string{everything}, there, nil
	case there <= p.old.State.Messages:
		return nil, 0, nil
	}
	here, err := subjects(ctx, old, p.Stream, everything)
	if err != nil {
		return nil, 0, err
	}
	there, err := subjects(ctx, p.To, p.Stream, everything)
	if err != nil {
		return nil, 0, err
	}
	for subject, n := range there {
		if here[subject] > 0 {
			continue
		}
		exact, err := subjects(ctx, old, p.Stream, subject)
		if err != nil {
			return nil, 0, err
		}
		if exact[subject] > 0 {
			continue
		}
		gone = append(gone, subject)
		if messages += n; messages > fewMessages {
			break
		}
	}
	return gone, messages, nil
}

func (m *Move) judgeLeftovers(ctx context.Context, p *pair) error {
	gone, messages, err := leftovers(ctx, m.Old, p)
	if err != nil || len(gone) == 0 {
		return err
	}
	if messages > fewMessages {
		return p.stale(messages)
	}
	for _, subject := range gone {
		last, err := readMessage(ctx, m.Old, p.Stream, settings{"last_by_subj": subject})
		if err != nil {
			return err
		}
		if last != nil {
			return errors.New("the old store says that it has no message of " + subject + ", and it has one")
		}
	}
	m.Say("%s: the mirror has %d messages of %d subjects that the old store has no message of any more, and they are purged from it", p.Stream, messages, len(gone))
	return nil
}
