package intake

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

type unexpectedMessage struct{ t testing.TB }

var _ jetstream.Msg = unexpectedMessage{}

var errUnexpectedCall = errors.New("the fake delivery refused a call its row does not expect")

func (m unexpectedMessage) fail(call string) {
	m.t.Helper()
	m.t.Errorf("the handling called %s on the delivery, which this row does not expect of it", call)
}

func (m unexpectedMessage) Metadata() (*jetstream.MsgMetadata, error) {
	m.t.Helper()
	m.fail("Metadata()")
	return nil, errUnexpectedCall
}

func (m unexpectedMessage) Data() []byte {
	m.t.Helper()
	m.fail("Data()")
	return nil
}

func (m unexpectedMessage) Headers() nats.Header {
	m.t.Helper()
	m.fail("Headers()")
	return nil
}

func (m unexpectedMessage) Subject() string {
	m.t.Helper()
	m.fail("Subject()")
	return ""
}

func (m unexpectedMessage) Reply() string {
	m.t.Helper()
	m.fail("Reply()")
	return ""
}

func (m unexpectedMessage) Ack() error {
	m.t.Helper()
	m.fail("Ack()")
	return errUnexpectedCall
}

func (m unexpectedMessage) DoubleAck(context.Context) error {
	m.t.Helper()
	m.fail("DoubleAck()")
	return errUnexpectedCall
}

func (m unexpectedMessage) Nak() error {
	m.t.Helper()
	m.fail("Nak()")
	return errUnexpectedCall
}

func (m unexpectedMessage) NakWithDelay(delay time.Duration) error {
	m.t.Helper()
	m.fail(fmt.Sprintf("NakWithDelay(%s)", delay))
	return errUnexpectedCall
}

func (m unexpectedMessage) InProgress() error {
	m.t.Helper()
	m.fail("InProgress()")
	return errUnexpectedCall
}

func (m unexpectedMessage) Term() error {
	m.t.Helper()
	m.fail("Term()")
	return errUnexpectedCall
}

func (m unexpectedMessage) TermWithReason(reason string) error {
	m.t.Helper()
	m.fail(fmt.Sprintf("TermWithReason(%q)", reason))
	return errUnexpectedCall
}
