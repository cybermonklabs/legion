package bus

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
)

// answerPlaces is how many messages to one request's reply subject can wait unread. A request that is
// sent again doubles its wait from a second or more, so the answers to its copies never fill it. A full
// channel loses the answer, and nats.go then ends the next read with nats.ErrSlowConsumer, even where an
// earlier answer waits.
const answerPlaces = 64

// Answers is one request's subscription to its own reply subject. It reads as a subscription of
// nats.Conn.SubscribeSync does, which makes a channel of 65,536 places, 512 KiB, each time.
type Answers struct {
	*nats.Subscription
	waiting chan *nats.Msg
}

// SubscribeAnswers subscribes to subject on conn for the answers of one request.
func SubscribeAnswers(conn *nats.Conn, subject string) (*Answers, error) {
	waiting := make(chan *nats.Msg, answerPlaces)
	sub, err := conn.ChanSubscribe(subject, waiting)
	if err != nil {
		return nil, err
	}
	// nats.go closes no channel that it did not make, and a read that waits would outlive its connection. It
	// calls the handler twice where an unsubscribe meets a drain.
	end := sync.OnceFunc(func() { close(waiting) })
	sub.SetClosedHandler(func(string) { end() })
	return &Answers{Subscription: sub, waiting: waiting}, nil
}

func (a *Answers) NextMsgWithContext(ctx context.Context) (*nats.Msg, error) {
	return a.orLeftByADrain(a.Subscription.NextMsgWithContext(ctx))
}

func (a *Answers) NextMsg(timeout time.Duration) (*nats.Msg, error) {
	return a.orLeftByADrain(a.Subscription.NextMsg(timeout))
}

// orLeftByADrain reads the answer that a drain of the connection left unread: nats.go's drain counts no
// message that waits in this channel, and so ends the subscription before it is read.
func (a *Answers) orLeftByADrain(answer *nats.Msg, err error) (*nats.Msg, error) {
	if !errors.Is(err, nats.ErrBadSubscription) {
		return answer, err
	}
	select {
	case left, ok := <-a.waiting:
		if !ok {
			return nil, err
		}
		if len(left.Data) == 0 && left.Header.Get("Status") == "503" {
			return nil, nats.ErrNoResponders
		}
		return left, nil
	default:
		return nil, err
	}
}
