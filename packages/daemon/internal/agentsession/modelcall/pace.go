package modelcall

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/sjawhar/envoy/clock"
)

// Quota is one entry of harness.model_quotas: the tokens a minute that one model takes at one
// host, across every driver on the log.
type Quota struct {
	Host            string `yaml:"host"`
	Model           string `yaml:"model"`
	TokensPerMinute int    `yaml:"tokens_per_minute"`
}

// Quotas are a deployment's token quotas.
type Quotas []Quota

// Validate refuses a quota with no host or model, a tokens_per_minute below 1, or a host and model
// listed twice.
func (q Quotas) Validate() error {
	seen := make(map[PaceKey]bool, len(q))
	for _, quota := range q {
		key := PaceKey{Host: quota.Host, Model: quota.Model}
		switch {
		case quota.Host == "" || quota.Model == "":
			return errors.New("harness.model_quotas: a quota needs a host and a model")
		case quota.TokensPerMinute < 1:
			return fmt.Errorf("harness.model_quotas: %s at %s needs a positive tokens_per_minute", quota.Model, quota.Host)
		case seen[key]:
			return fmt.Errorf("harness.model_quotas: %s at %s is listed twice", quota.Model, quota.Host)
		}
		seen[key] = true
	}
	return nil
}

// PaceKey names a quota: the host a route's requests go to (its base URL's host and port) and the
// model's ID.
type PaceKey struct{ Host, Model string }

// PaceStore keeps each quota's theoretical arrival time where every driver on the log reads and
// moves the same one: Pace moves it by cost and answers how long a request must wait, and Repace
// moves it by delta. sessionlog.PG is one.
type PaceStore interface {
	Pace(ctx context.Context, host, model string, cost time.Duration) (time.Duration, error)
	Repace(ctx context.Context, host, model string, delta time.Duration) error
}

// Pacer holds model calls to their quotas by the generic cell rate algorithm, with a minute's
// tokens as its burst: a request reserves its estimated tokens before it goes and waits until its
// reservation is due, and settles the difference once its real token count is known.
type Pacer struct {
	store PaceStore
	rates map[PaceKey]float64
	clock clock.Clock
}

// NewPacer paces the quotas in store. A route with no quota is not paced. A nil clk is the real
// clock.
func NewPacer(store PaceStore, quotas Quotas, clk clock.Clock) *Pacer {
	if clk == nil {
		clk = clock.Real()
	}
	rates := make(map[PaceKey]float64, len(quotas))
	for _, q := range quotas {
		rates[PaceKey{Host: q.Host, Model: q.Model}] = float64(q.TokensPerMinute) / 60
	}
	return &Pacer{store: store, rates: rates, clock: clk}
}

// Reservation is estimated tokens taken from a quota. Until is when its request may go, zero when
// at once or when no quota covers the route.
type Reservation struct {
	Until    time.Time
	pacer    *Pacer
	key      PaceKey
	estimate int
}

// Reserve takes estimate tokens from key's quota.
func (p *Pacer) Reserve(ctx context.Context, key PaceKey, estimate int) (Reservation, error) {
	if p == nil || estimate <= 0 {
		return Reservation{}, nil
	}
	rate, ok := p.rates[key]
	if !ok {
		return Reservation{}, nil
	}
	wait, err := p.store.Pace(ctx, key.Host, key.Model, tokensTime(estimate, rate))
	if err != nil {
		return Reservation{}, err
	}
	r := Reservation{pacer: p, key: key, estimate: estimate}
	if wait > 0 {
		r.Until = p.clock.Now().Add(wait)
	}
	return r, nil
}

// Settle gives the quota back the tokens the reservation took beyond actual, or takes those it
// took too few: a request's input and output tokens once it answered, or 0 when its caller gave up
// before it went or it failed with no usage.
func (r Reservation) Settle(ctx context.Context, actual int) error {
	if r.pacer == nil || actual == r.estimate {
		return nil
	}
	rate := r.pacer.rates[r.key]
	return r.pacer.store.Repace(ctx, r.key.Host, r.key.Model, tokensTime(actual, rate)-tokensTime(r.estimate, rate))
}

// wait holds the caller until the reservation is due, or until ctx ends.
func (r Reservation) wait(ctx context.Context) error {
	if r.Until.IsZero() {
		return nil
	}
	timer := r.pacer.clock.NewTimerAt(r.Until)
	defer timer.Stop()
	select {
	case <-timer.C():
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func tokensTime(tokens int, rate float64) time.Duration {
	return time.Duration(float64(tokens) / rate * float64(time.Second))
}

// paceKey is the quota key of route: its base URL's host and its model's ID.
func paceKey(route Route) PaceKey {
	host := route.Model.Endpoint.BaseURL
	if u, err := url.Parse(host); err == nil && u.Host != "" {
		host = u.Host
	}
	return PaceKey{Host: host, Model: route.Model.ID}
}
