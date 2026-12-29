package main

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ratelimit"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

type senderLimit struct {
	perMinute int
	burst     int
	counts    *ratelimit.Keyed
	now       func() time.Time
}

func newSenderLimit(perMinute, burst int, now func() time.Time) *senderLimit {
	return &senderLimit{
		perMinute: perMinute,
		burst:     burst,
		counts:    ratelimit.NewKeyed(ratelimit.Limit{Every: time.Minute / time.Duration(perMinute), Burst: burst}),
		now:       now,
	}
}

func parseSenderLimit(lookup func(string) string) (*senderLimit, error) {
	rawRate := strings.TrimSpace(lookup(bus.SenderMessagesPerMinuteEnvVar))
	rawBurst := strings.TrimSpace(lookup(bus.SenderMessageBurstEnvVar))
	perMinute := 0
	if rawRate != "" {
		parsed, err := strconv.Atoi(rawRate)
		if err != nil || parsed < 0 || parsed > bus.MaxSenderMessagesPerMinute {
			return nil, fmt.Errorf("invalid %s %q: want a whole number of messages a minute from 0 to %d, or unset for no limit",
				bus.SenderMessagesPerMinuteEnvVar, rawRate, bus.MaxSenderMessagesPerMinute)
		}
		perMinute = parsed
	}
	if perMinute == 0 {
		if rawBurst != "" {
			return nil, fmt.Errorf("%s is %q, but %s sets no limit: set a rate, or unset the burst",
				bus.SenderMessageBurstEnvVar, rawBurst, bus.SenderMessagesPerMinuteEnvVar)
		}
		return nil, nil
	}
	burst := perMinute
	if rawBurst != "" {
		parsed, err := strconv.Atoi(rawBurst)
		if err != nil || parsed < 1 {
			return nil, fmt.Errorf("invalid %s %q: want a whole number of messages at once from 1 up, or unset for the rate",
				bus.SenderMessageBurstEnvVar, rawBurst)
		}
		burst = parsed
	}
	return newSenderLimit(perMinute, burst, time.Now), nil
}

func describeSenderLimit(l *senderLimit) string {
	if l == nil {
		return "listener sender limit: none"
	}
	return fmt.Sprintf("listener sender limit: %s a minute, %d at once, for each agent session in this process", quantity(l.perMinute, "message", "messages"), l.burst)
}

func (l *senderLimit) take(r *http.Request, item contracts.Envelope) (*senderCharge, *senderRefusal) {
	if l == nil || item.Source != "agent" {
		return nil, nil
	}
	if daemonCaller(r) {
		return nil, nil
	}
	sender := strings.TrimSpace(item.SourceSession)
	if caller, ok := brokerCaller(r); ok && caller.Session != "" {
		sender = caller.Session
	}
	if sender == "" {
		return nil, nil
	}
	now := l.now()
	giveBackAt, ok := l.counts.TakeAt(sender, now)
	if !ok {
		return nil, &senderRefusal{
			sender:            sender,
			perMinute:         l.perMinute,
			burst:             l.burst,
			retryAfterSeconds: ratelimit.RetryAfterSeconds(l.counts.WaitAt(sender, now)),
		}
	}
	return &senderCharge{sender: sender, giveBack: func() { giveBackAt(l.now()) }}, nil
}

func (l *senderLimit) admit(w http.ResponseWriter, r *http.Request, record *requestRecord, item contracts.Envelope) (*senderCharge, bool) {
	charge, refusal := l.take(r, item)
	if refusal != nil {
		record.refuseSenderRateLimited(w, refusal)
		return nil, false
	}
	record.charge = charge
	return charge, true
}

type senderCharge struct {
	sender   string
	giveBack func()
	woken    bool
	spent    bool
	forgiven bool
}

func (c *senderCharge) woke() {
	if c != nil {
		c.woken = true
	}
}

func (c *senderCharge) stored() {
	if c != nil {
		c.spent = true
	}
}

func (c *senderCharge) forgive() {
	if c != nil {
		c.forgiven = true
	}
}

func (c *senderCharge) published(ack bus.StoredAck, err error) {
	switch {
	case mayHaveStored(err):
		c.stored()
	case errors.Is(err, bus.ErrSubjectNotDeployed):
		c.forgive()
	case err != nil:
	case ack.Duplicate && !ack.Resent:
		c.forgive()
	default:
		c.stored()
	}
}

func (c *senderCharge) keepFailed(err error) {
	c.published(bus.StoredAck{}, err)
	if keepUnanswered(err) {
		c.forgive()
	}
}

func (c *senderCharge) counted() string {
	if c != nil && (c.spent || c.woken && !c.forgiven) {
		return c.sender
	}
	return ""
}

func (c *senderCharge) settle() {
	if c != nil && c.counted() == "" {
		c.giveBack()
	}
}

type senderRefusal struct {
	sender            string
	perMinute         int
	burst             int
	retryAfterSeconds int
}

func (r *senderRefusal) answer() listenerwire.SenderRateLimited {
	return listenerwire.SenderRateLimited{
		Error: fmt.Sprintf("Your sending is rate limited. This message was not sent. This listener lets one session send %s a minute and %d at once. You can send it again after %s.",
			quantity(r.perMinute, "message", "messages"), r.burst, quantity(r.retryAfterSeconds, "second", "seconds")),
		Reason:            string(outcomeSenderRateLimited),
		RetryAfterSeconds: r.retryAfterSeconds,
		MessagesPerMinute: r.perMinute,
		Burst:             r.burst,
	}
}

func quantity(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}
