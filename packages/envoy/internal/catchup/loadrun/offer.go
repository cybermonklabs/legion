//go:build catchupload

package loadrun

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	mathrand "math/rand/v2"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func randomID() string {
	var bytes [16]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(bytes[:])
}

// Scheduling uses the preceding offered instant, never an answer's arrival, so a slow service
// cannot lower the demand that the run reports.
func poisson(ctx context.Context, start, end time.Time, rate float64, send func(time.Time)) {
	at := start
	for rate > 0 {
		at = at.Add(time.Duration(mathrand.ExpFloat64() / rate * float64(time.Second)))
		if !at.Before(end) || !waitUntil(ctx, at) {
			return
		}
		send(at)
	}
}

func (l *Load) offerFor(t *testing.T, duration time.Duration, measured bool) {
	t.Helper()
	start := time.Now()
	if measured {
		start = l.Report.Started
	}
	end := start.Add(duration)
	ctx := testnats.Context(t)
	var arrivals, requests sync.WaitGroup
	for _, offer := range l.Report.Parameters.Offers {
		if offer.Kind == "register" {
			arrivals.Add(1)
			go func() {
				defer arrivals.Done()
				next := 0
				clients := l.clients["register"]
				poisson(ctx, start, end, offer.PerSecond, func(at time.Time) {
					for next < len(clients) && clients[next].used {
						next++
					}
					if next == len(clients) {
						t.Error("first-registration arrivals exhausted their pre-created sessions")
						return
					}
					c := clients[next]
					next++
					requests.Add(1)
					go func() {
						defer requests.Done()
						answer := c.request(ctx, at)
						if measured {
							answer.Second = int(at.Sub(start) / time.Second)
							l.mu.Lock()
							l.Report.Requests = append(l.Report.Requests, answer)
							l.mu.Unlock()
						}
					}()
				})
			}()
			continue
		}
		for _, c := range l.clients[offer.Kind] {
			arrivals.Add(1)
			go func() {
				defer arrivals.Done()
				poisson(ctx, start, end, offer.PerSecond/float64(offer.Contexts), func(at time.Time) {
					requests.Add(1)
					go func() {
						defer requests.Done()
						answer := c.request(ctx, at)
						if measured {
							answer.Second = int(at.Sub(start) / time.Second)
							l.mu.Lock()
							l.Report.Requests = append(l.Report.Requests, answer)
							l.mu.Unlock()
						}
					}()
				})
			}()
		}
	}
	if l.Report.Parameters.Producers > 0 {
		arrivals.Add(1)
		go func() {
			defer arrivals.Done()
			js, err := l.operator.JetStream()
			if err != nil {
				t.Error(err)
				return
			}
			clients := l.clients["session"]
			next := 0
			poisson(ctx, start, end, l.Report.Parameters.Producers, func(at time.Time) {
				c := clients[next%len(clients)]
				next++
				requests.Add(1)
				go func() {
					defer requests.Done()
					_, err := js.Publish(c.subject, []byte(`{"load":true}`))
					if measured {
						l.mu.Lock()
						l.Report.ProducerOffered++
						if err == nil {
							l.Report.ProducerStored++
						} else {
							l.Report.ProducerErrors = append(l.Report.ProducerErrors, err.Error())
						}
						l.mu.Unlock()
					}
				}()
			})
		}()
	}
	arrivals.Wait()
	requests.Wait()
	waitUntil(ctx, end)
}

func (c *client) request(parent context.Context, offered time.Time) Request {
	result := Request{ID: randomID(), Kind: c.kind, Context: c.sid + "." + c.cid, OfferedAt: offered, SentAt: time.Now()}
	ctx, cancel := context.WithTimeout(parent, 35*time.Second)
	defer cancel()
	var refusal *listenerwire.CatchupRefusal
	result.SentAt = time.Now()
	var err error
	switch {
	case c.registration:
		c.registerMu.Lock()
		if c.used {
			err = fmt.Errorf("first-registration context %s was offered more than once", c.cid)
		} else {
			c.used = true
			err = c.register(ctx, nil)
		}
		c.registerMu.Unlock()
	case c.changeSubject != "":
		var body []byte
		body, err = listenerwire.EncodeCatchup(listenerwire.CatchupFollowRequest{RequestID: result.ID, Change: randomID(), Topics: []string{c.changeSubject}})
		if err == nil {
			var answer []byte
			answer, err = c.send(ctx, "follow", body)
			if err == nil {
				if denied, decodeErr := native.DecodeContextRefusal(answer); decodeErr == nil {
					refusal = &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalCode(denied.Refused), RetryAfterMs: &denied.RetryAfterMs}
				} else if _, decodeErr := native.DecodeContextCommitAnswer(answer); decodeErr != nil {
					err = decodeErr
				}
			}
		}
	case c.kind == "daemon":
		after := uint64(0)
		var body []byte
		body, err = listenerwire.EncodeCatchup(listenerwire.CatchupDaemonReadRequest{RequestID: result.ID, SessionID: c.sid, ContextID: c.cid, StreamID: c.streamID, AfterSeq: &after, Max: 1})
		if err == nil {
			message, sendErr := c.conn.RequestWithContext(ctx, c.requestSubject, body)
			err = sendErr
			if err == nil {
				answer, decodeErr := listenerwire.DecodeCatchup[listenerwire.CatchupDaemonReadAnswer](message.Data)
				err, refusal = decodeErr, answer.Refusal
			}
		}
	default:
		after := uint64(0)
		var body []byte
		body, err = listenerwire.EncodeCatchup(listenerwire.CatchupStoredReadRequest{RequestID: result.ID, Subject: c.subject, StreamID: c.streamID, AfterSeq: &after, Max: 1})
		if err == nil {
			message, sendErr := c.conn.RequestWithContext(ctx, c.requestSubject, body)
			err = sendErr
			if err == nil {
				answer, decodeErr := listenerwire.DecodeCatchup[listenerwire.CatchupStoredReadAnswer](message.Data)
				err, refusal = decodeErr, answer.Refusal
			}
		}
	}
	result.AnsweredAt = time.Now()
	result.LatencySeconds = result.AnsweredAt.Sub(result.OfferedAt).Seconds()
	result.Outcome = "admitted"
	if err != nil {
		result.Outcome, result.Refusal, result.Error = "error", "transport_or_codec", err.Error()
	} else if refusal != nil {
		result.Outcome, result.Refusal = "refused", string(refusal.Code)
		if refusal.RetryAfterMs != nil {
			result.RetryAfterMs = *refusal.RetryAfterMs
		}
		if refusal.Code == listenerwire.CatchupRefusalUnavailable {
			result.Outcome = "unavailable"
		}
	}
	return result
}

func (c *client) send(ctx context.Context, verb string, body []byte) ([]byte, error) {
	subject, err := native.SessionServiceSubject(verb, c.sid, c.cid)
	if err != nil {
		return nil, err
	}
	answer, err := c.conn.RequestWithContext(ctx, subject, body)
	if err != nil {
		return nil, err
	}
	return answer.Data, nil
}

func (c *client) register(ctx context.Context, topics []string) error {
	if topics == nil {
		topics = []string{}
	}
	projects := c.projects
	if projects == nil {
		projects = []string{"INFRA"}
	}
	request := listenerwire.CatchupRegisterRequest{RequestID: randomID(), Change: randomID(), Scope: "person", Projects: projects, Topics: topics}
	for {
		body, err := listenerwire.EncodeCatchup(request)
		if err != nil {
			return err
		}
		answer, err := c.send(ctx, "register", body)
		if err != nil {
			return err
		}
		if challenge, err := native.DecodeContextChallenge(answer); err == nil {
			request.Acknowledges, request.Change, request.RequestID = &challenge.Challenge, randomID(), randomID()
			continue
		}
		if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterResult](answer); err == nil {
			return nil
		}
		return fmt.Errorf("registration answered %s", answer)
	}
}
