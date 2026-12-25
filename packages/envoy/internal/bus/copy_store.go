package bus

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// CopyTooLargeError is the size refusal of a copy that StoreCopy or StartCopy stores again: the
// store, with every header it writes, is Size bytes, past MaxPayload. WithoutOrigin is the size it
// would take without its Envoy-Origin-Subject header, so a caller tells a copy that only that header
// takes past the max (OriginTooLarge) from one past it without the header. It unwraps to
// ErrTooLarge. It is the refusal of that copy alone: StoreCopy and StartCopy return it for nothing
// else.
type CopyTooLargeError struct {
	Size, WithoutOrigin, MaxPayload int64
}

// Error names the bound the copy fails without its origin header where it fails one, as a store
// without the header would be answered, and names the header only where it alone refuses the copy.
func (e *CopyTooLargeError) Error() string {
	if !e.OriginTooLarge() {
		return fmt.Sprintf("%s: a message of %d bytes, its headers included, against the server's max payload of %d bytes", ErrTooLarge, e.WithoutOrigin, e.MaxPayload)
	}
	return fmt.Sprintf("%s: a message of %d bytes, its headers included, against the server's max payload of %d bytes, which only its %s header takes past that payload: without the header it takes %d bytes",
		ErrTooLarge, e.Size, e.MaxPayload, native.HeaderOriginSubject, e.WithoutOrigin)
}

func (e *CopyTooLargeError) Unwrap() error { return ErrTooLarge }

// OriginTooLarge reports whether the copy fits the max payload without its Envoy-Origin-Subject
// header.
func (e *CopyTooLargeError) OriginTooLarge() bool { return e.WithoutOrigin <= e.MaxPayload }

// StoreCopy stores item on subject again, through publish, under msgID with the headers of keep:
// the origin keep names, and its keep and receipt headers. It measures the store, those headers
// included, against the client's max payload before it publishes, and answers a store past it, or
// a size refusal of publish's own, with *CopyTooLargeError.
func (c *Client) StoreCopy(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep Keep,
	publish func(context.Context, string, contracts.Envelope, string, Keep) (StoredAck, error)) (StoredAck, error) {
	sizes, err := c.measureCopy(item, msgID, keep)
	if err != nil {
		return StoredAck{}, err
	}
	ack, err := publish(ctx, subject, item, msgID, keep)
	return ack, sizes.refusal(err)
}

// StartCopy starts the forward of item to subject through start, as StoreCopy stores a copy, and
// returns the forward's wait. It answers a forward past the max payload, or a size refusal of
// start's or of its wait's own, with *CopyTooLargeError.
func (c *Client) StartCopy(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep Keep, timeout time.Duration,
	start func(context.Context, string, contracts.Envelope, string, time.Duration, Keep) (func() (StoredAck, error), error)) (func() (StoredAck, error), error) {
	sizes, err := c.measureCopy(item, msgID, keep)
	if err != nil {
		return nil, err
	}
	wait, err := start(ctx, subject, item, msgID, timeout, keep)
	if err != nil {
		return nil, sizes.refusal(err)
	}
	return func() (StoredAck, error) {
		ack, err := wait()
		return ack, sizes.refusal(err)
	}, nil
}

type copySizes struct {
	data, size, withoutOrigin int64
}

func copySizesOf(item contracts.Envelope, msgID string, keep Keep) (copySizes, bool) {
	data, ok := encodedBytes(item)
	if !ok {
		return copySizes{}, false
	}
	size := data + int64(MessageBytes(&nats.Msg{Header: forwardHeader(msgID, keep)}))
	keep.Origin = ""
	return copySizes{data: data, size: size, withoutOrigin: data + int64(MessageBytes(&nats.Msg{Header: forwardHeader(msgID, keep)}))}, true
}

func (c *Client) measureCopy(item contracts.Envelope, msgID string, keep Keep) (copySizes, error) {
	sizes, ok := copySizesOf(item, msgID, keep)
	if !ok || c == nil {
		return sizes, nil
	}
	return sizes, sizes.past(c.payloadLimit())
}

func (s copySizes) past(maxPayload int64) error {
	if maxPayload <= 0 || s.size <= maxPayload {
		return nil
	}
	return &CopyTooLargeError{Size: s.size, WithoutOrigin: s.withoutOrigin, MaxPayload: maxPayload}
}

func (s copySizes) refusal(err error) error {
	var refused *MessageTooLargeError
	if !errors.As(err, &refused) {
		return err
	}
	return &CopyTooLargeError{Size: s.size, WithoutOrigin: s.withoutOrigin, MaxPayload: refused.MaxPayload}
}
