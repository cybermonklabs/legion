package probe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/buildversion"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
)

type listenerSession struct {
	id     string
	http   *http.Client
	passes *sync.Mutex

	landed    bool
	retry     uint64
	resume    *resumePoint
	topic     string
	asksTopic bool
	movedAway func(ctx context.Context)
}

func (n *nativeSession) onListener(client *http.Client) *listenerSession {
	return &listenerSession{id: n.id, http: client, passes: &sync.Mutex{}, resume: &resumePoint{}, topic: n.topic, movedAway: n.asksForItsPath}
}

func (n *nativeSession) asksForItsPath(ctx context.Context) {
	ask, cancel := context.WithTimeout(ctx, tradeTimeout)
	defer cancel()
	token, err := n.client.Token(ask)
	if err == nil {
		n.client.Drop(token)
		token, err = n.client.Token(ask)
	}
	if err == nil {
		err = n.signedIn(ask, token)
	}
	if err != nil && ctx.Err() == nil {
		n.log.Warn("envoy-probe: the broker has not said which path the third session is on", "session", n.id, "error", err)
	}
}

func (p *Probe) dialListenersHub(ctx context.Context, s *listenerSession, options ...bus.DialOption) (*nats.Conn, error) {
	conn, err := bus.DialContext(ctx, pluginName, p.settings.NATSURLs, p.lookup, options...)
	if err != nil {
		return nil, fmt.Errorf("dial the hub %s names: %w", NATSURLsSetting, err)
	}
	subject := bus.DeliverSubject(s.id)
	if _, err := conn.Subscribe(subject, func(msg *nats.Msg) {
		p.handleFrame(frame{
			header: msg.Header, data: msg.Data, mailPath: MailPathLegacy, resume: s.resume,
			reply: func(word string) error { return conn.Publish(msg.Reply, []byte(word)) },
		})
	}); err != nil {
		conn.Close()
		return nil, fmt.Errorf("subscribe %s: %w", subject, err)
	}
	flushCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	if err := conn.FlushWithContext(flushCtx); err != nil {
		conn.Close()
		return nil, fmt.Errorf("flush the subscription of %s: %w", subject, err)
	}
	return conn, nil
}

func (p *Probe) receiveFromListener(ctx context.Context) {
	for {
		err := p.stayOnListener(ctx)
		if ctx.Err() != nil {
			return
		}
		delay := retryDelay()
		p.log.Warn("envoy-probe: the session of "+NativeSessionSetting+" gets no mail on the listener's path; connecting again in "+delay.String(),
			"session", p.third.id, "error", err)
		_ = p.clock.Sleep(ctx, delay)
	}
}

func (p *Probe) stayOnListener(ctx context.Context) error {
	option, keeper := natscred.Session(p.native.client)
	conn, err := p.dialListenersHub(ctx, p.third, bus.WithCredential(option, keeper))
	if err != nil {
		return err
	}
	defer conn.Close()
	p.mu.Lock()
	p.third.landed, p.third.retry, p.third.asksTopic = false, 0, false
	p.mu.Unlock()
	ticker := time.NewTicker(p.heartbeat)
	defer ticker.Stop()
	for !conn.IsClosed() {
		p.third.passes.Lock()
		p.registerSession(ctx, p.third)
		p.third.passes.Unlock()
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
	return errors.New("the connection to the hub has ended")
}

func (p *Probe) registerSession(ctx context.Context, s *listenerSession) bool {
	delivery := &listenerwire.SubscribeDelivery{Consumer: true, Epoch: p.epoch}
	topics := []string{}
	p.mu.Lock()
	if s.resume != nil {
		delivery.Resume = s.resume.point()
	}
	if s.asksTopic {
		topics = append(topics, s.topic)
	}
	p.mu.Unlock()
	callCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	response, err := p.post(callCtx, s.http, subscribeRoute, listenerwire.SubscribeRequest{
		SessionID: s.id, Topics: topics, Capabilities: []string{}, Title: sessionTitle,
		Plugin: pluginName, PluginVersion: buildversion.String(), ClientInstanceID: p.instance, Delivery: delivery,
	})
	if err != nil {
		p.log.Warn("envoy-probe: the registration was not answered; "+p.notLanded(ctx, s), "session", s.id, "error", err)
		return false
	}
	defer drain(response)
	if response.StatusCode != http.StatusOK {
		text := answerText(response)
		p.log.Warn("envoy-probe: the registration was refused; "+p.notLanded(ctx, s), "session", s.id,
			"status", response.StatusCode, "answer", text)
		var refusal listenerwire.DeliveryRefusal
		if s.movedAway != nil && json.Unmarshal([]byte(text), &refusal) == nil && refusal.Reason == listenerwire.CodePathElsewhere {
			s.movedAway(ctx)
		}
		return false
	}
	var answer listenerwire.SubscribeResponse
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
		p.log.Warn("envoy-probe: the registration's answer could not be read; "+p.notLanded(ctx, s), "session", s.id, "error", err)
		return false
	}
	p.mu.Lock()
	if s.resume != nil && answer.Delivery != nil {
		s.resume.answered(answer.Delivery.StreamID, answer.Delivery.ConsumerStart)
	}
	s.landed, s.retry = true, 0
	follows := s.topic == "" || slices.Contains(answer.Topics, s.topic)
	asks := !follows && !s.asksTopic
	s.asksTopic = s.asksTopic || asks
	p.mu.Unlock()
	if s.topic != "" {
		p.native.saysTopics(MailPathLegacy, answer.Topics, "")
	}
	if asks {
		return p.registerSession(ctx, s)
	}
	return true
}

func (p *Probe) notLanded(ctx context.Context, s *listenerSession) string {
	p.mu.Lock()
	s.landed = false
	p.mu.Unlock()
	return p.armRetry(ctx, s, "registering")
}

func (p *Probe) armRetry(ctx context.Context, s *listenerSession, doing string) string {
	p.mu.Lock()
	stopping, pending := ctx.Err() != nil, s.retry != 0
	var n uint64
	if !stopping && !pending {
		p.retries++
		n, s.retry = p.retries, p.retries
	}
	p.mu.Unlock()
	switch {
	case stopping:
		return doing + " it no more, as the probe stops"
	case pending:
		return doing + " again at its pending retry"
	}
	delay := retryDelay()
	p.afterRetry(delay, func() { p.retryPass(ctx, s, n) })
	return doing + " again in " + delay.String()
}
