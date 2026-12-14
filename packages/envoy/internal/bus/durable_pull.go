// A pull of one durable pull consumer's messages with pull requests of its own (BindPull,
// DurablePull.Fetch): the pull webhook intake's processor makes of its delivery and pending
// durables.

package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
)

type durablePullRequest struct {
	Expires  time.Duration `json:"expires,omitempty"`
	Batch    int           `json:"batch"`
	MaxBytes int           `json:"max_bytes,omitempty"`
	NoWait   bool          `json:"no_wait,omitempty"`
}

// pendingMessagesHeader is the header of a pull request's 409 status that counts the messages of
// its batch the server will not deliver.
const pendingMessagesHeader = "Nats-Pending-Messages"

// DurablePull is a pull of one durable pull consumer's messages through pull requests of its own,
// `$JS.API.CONSUMER.MSG.NEXT.<stream>.<durable>`, each answered on a reply inbox of its own
// (Fetch). BindPull binds it from the consumer's info.
type DurablePull struct {
	conn *nats.Conn
	next string
}

// BindPull binds a pull on conn of the durable consumer info describes, for subject, the subject
// its caller takes from the consumer. The stream and the durable are info's, which the caller has
// read, so the bind sends nothing. It refuses, before any pull request, the two durables nats.go's
// PullSubscribe refuses to bind from the same info (nats.go@v1.55.0 js.go, processConsInfo): one
// whose filter is not empty and is not subject, nats.ErrSubjectMismatch, and a push consumer, one
// with a deliver subject, nats.ErrPullSubscribeToPushConsumer.
func BindPull(conn *nats.Conn, info *nats.ConsumerInfo, subject string) (DurablePull, error) {
	if conn == nil {
		return DurablePull{}, nats.ErrBadSubscription
	}
	if filter := info.Config.FilterSubject; filter != "" && filter != subject {
		return DurablePull{}, fmt.Errorf("%w: the durable %s of %s filters %s, not %s", nats.ErrSubjectMismatch, info.Name, info.Stream, filter, subject)
	}
	if deliver := info.Config.DeliverSubject; deliver != "" {
		return DurablePull{}, fmt.Errorf("%w: the durable %s of %s delivers to %s", nats.ErrPullSubscribeToPushConsumer, info.Name, info.Stream, deliver)
	}
	return DurablePull{conn: conn, next: jsAPI("CONSUMER.MSG.NEXT", info.Stream, info.Name)}, nil
}

// Fetch pulls up to batch messages within maxBytes from the durable using a fresh reply inbox per
// request. On replicated JetStream consumers (Replicas > 1), nats-server queues user deliveries
// behind Raft quorum before writing them to the inbox, but writes 409 Batch Completed and 409
// Message Size Exceeds MaxBytes immediately ahead of those replicated deliveries. Legacy nats.go
// Subscription.Fetch aborts on that early 409 with zero messages and discards the in-flight batch,
// and its shared wildcard inbox also lets a trailing 409 leak across fetches. Fetch isolates each
// request's inbox and uses Nats-Pending-Messages to keep reading until every assigned delivery
// arrives.
func (p DurablePull) Fetch(ctx context.Context, batch, maxBytes int) ([]*nats.Msg, error) {
	if batch < 1 || maxBytes < 0 {
		return nil, nats.ErrInvalidArg
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	waitCtx, cancelWait := context.WithCancel(ctx)
	var disconnected atomic.Bool
	statusChanged := p.conn.StatusChanged()
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		select {
		case <-waitCtx.Done():
		case <-statusChanged:
			disconnected.Store(true)
			cancelWait()
		}
		p.conn.RemoveStatusListener(statusChanged)
	}()
	// The watcher is joined before Fetch returns, so no listener of this call outlives it.
	defer func() {
		cancelWait()
		<-watched
	}()

	attempt := func(noWait bool) ([]*nats.Msg, bool, error) {
		inbox := p.conn.NewInbox()
		ch := make(chan *nats.Msg, batch+4)
		sub, err := p.conn.ChanSubscribeWithContext(waitCtx, inbox, ch)
		if err != nil {
			return nil, false, err
		}
		defer func() { _ = sub.Unsubscribe() }()

		expires := 5 * time.Second
		if deadline, ok := waitCtx.Deadline(); ok {
			ttl := time.Until(deadline)
			if ttl <= 0 {
				return nil, false, waitCtx.Err()
			}
			margin := min(time.Duration(float64(ttl)*0.1), 5*time.Second)
			expires = ttl - margin
			if expires <= 0 {
				expires = ttl
			}
		}

		req, err := json.Marshal(durablePullRequest{
			Expires:  expires,
			Batch:    batch,
			MaxBytes: maxBytes,
			NoWait:   noWait,
		})
		if err != nil {
			return nil, false, err
		}
		if err := p.conn.PublishMsgWithContext(waitCtx, &nats.Msg{Subject: p.next, Reply: inbox, Data: req}); err != nil {
			return nil, false, err
		}

		msgs := make([]*nats.Msg, 0, batch)
		target := batch
		for len(msgs) < target {
			select {
			case msg, ok := <-ch:
				if !ok {
					return msgs, false, nats.ErrBadSubscription
				}
				if status := msg.Header.Get("Status"); len(msg.Data) == 0 && status != "" {
					switch status {
					case "100":
						continue
					case "503":
						return msgs, false, nats.ErrNoResponders
					case "404", "408":
						if noWait && len(msgs) == 0 {
							return nil, true, nil
						}
						if len(msgs) > 0 {
							return msgs, false, nil
						}
						return nil, false, nats.ErrTimeout
					case "409":
						descr := msg.Header.Get("Description")
						lower := strings.ToLower(descr)
						switch {
						case strings.Contains(lower, "batch completed"):
							if assigned, ok := assignedCount(msg, batch); ok && assigned < target {
								target = assigned
							}
							if len(msgs) >= target {
								return msgs, false, nil
							}
							continue
						case strings.Contains(lower, "message size exceeds maxbytes"):
							if assigned, ok := assignedCount(msg, batch); ok {
								if assigned == 0 {
									return nil, false, fmt.Errorf("nats: %s", descr)
								}
								if assigned < target {
									target = assigned
								}
								if len(msgs) >= target {
									return msgs, false, nil
								}
								continue
							}
							if len(msgs) > 0 {
								return msgs, false, nil
							}
							return nil, false, fmt.Errorf("nats: %s", descr)
						case strings.Contains(lower, "consumer deleted"):
							return msgs, false, nats.ErrConsumerDeleted
						case strings.Contains(lower, "leadership change"):
							return msgs, false, nats.ErrConsumerLeadershipChanged
						default:
							return msgs, false, fmt.Errorf("nats: %s", descr)
						}
					default:
						return msgs, false, fmt.Errorf("nats: %s", msg.Header.Get("Description"))
					}
				}
				msgs = append(msgs, msg)
			case <-waitCtx.Done():
				return msgs, false, waitCtx.Err()
			}
		}
		return msgs, false, nil
	}

	msgs, retryWaiting, err := attempt(batch > 1)
	if retryWaiting && len(msgs) == 0 && err == nil && waitCtx.Err() == nil {
		msgs, _, err = attempt(false)
	}
	if len(msgs) > 0 {
		return msgs, nil
	}
	if disconnected.Load() {
		return nil, nats.ErrFetchDisconnected
	}
	if err == nil && errors.Is(waitCtx.Err(), context.Canceled) {
		return nil, context.Canceled
	}
	return nil, err
}

// assignedCount is how many of batch's messages a 409 status says the server assigned the request,
// batch less the Nats-Pending-Messages it names, and false where it names none it can read.
func assignedCount(msg *nats.Msg, batch int) (int, bool) {
	raw := msg.Header.Get(pendingMessagesHeader)
	if raw == "" {
		return 0, false
	}
	pending, err := strconv.Atoi(raw)
	if err != nil || pending < 0 || pending > batch {
		return 0, false
	}
	return batch - pending, true
}
