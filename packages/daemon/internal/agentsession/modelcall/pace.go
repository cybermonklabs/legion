package modelcall

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agentloop"
)

type PaceKey struct{ Host, Model string }

type Quota struct {
	Host            string `yaml:"host"`
	Model           string `yaml:"model"`
	TokensPerMinute int    `yaml:"tokens_per_minute"`
}

type PaceStore interface {
	ReservePace(context.Context, string, string, float64) (time.Duration, error)
	SettlePace(context.Context, string, string, float64) error
}

type Pacer struct {
	store PaceStore
	rates map[PaceKey]int
}

func NewPacer(store PaceStore, quotas []Quota) (*Pacer, error) {
	if len(quotas) == 0 {
		return nil, nil
	}
	if store == nil {
		return nil, errors.New("harness.model_quotas needs a shared pacing store")
	}
	p := &Pacer{store: store, rates: make(map[PaceKey]int, len(quotas))}
	for _, row := range quotas {
		key := PaceKey{strings.ToLower(row.Host), row.Model}
		if key.Host == "" || strings.ContainsAny(key.Host, "/?#@ \t\n") || key.Model == "" || row.TokensPerMinute <= 0 || p.rates[key] != 0 {
			return nil, fmt.Errorf("harness.model_quotas: invalid or duplicate quota for host %q model %q", row.Host, row.Model)
		}
		p.rates[key] = row.TokensPerMinute
	}
	return p, nil
}

// Reservation is owned by one call, which settles it once with observed use.
// A zero Until means the deployment has no configured quota.
type Reservation struct {
	Until          time.Time
	pacer          *Pacer
	key            PaceKey
	estimate, rate int
}

func (p *Pacer) Reserve(ctx context.Context, key PaceKey, estimate int) (Reservation, error) {
	if p == nil || p.rates[key] == 0 {
		return Reservation{}, nil
	}
	rate := p.rates[key]
	delay, err := p.store.ReservePace(ctx, key.Host, key.Model, paceSeconds(estimate, rate))
	if err != nil {
		return Reservation{}, fmt.Errorf("reserve model quota: %w", err)
	}
	return Reservation{Until: time.Now().Add(delay), pacer: p, key: key, estimate: estimate, rate: rate}, nil
}

func (r Reservation) Settle(ctx context.Context, actual int) error {
	if r.pacer == nil || actual == r.estimate {
		return nil
	}
	return r.pacer.store.SettlePace(ctx, r.key.Host, r.key.Model, paceSeconds(actual-r.estimate, r.rate))
}

func paceSeconds(tokens, rate int) float64 { return 60 * float64(tokens) / float64(rate) }

// Invoke meters the serialized request just before the provider transport sends it.
func (c Client) Invoke(ctx context.Context, req agentloop.CallRequest) (result agentloop.CallResult, err error) {
	call := c.Model
	if call == nil {
		call = agentloop.Call
	}
	if c.OnWait != nil {
		onWait := req.OnWait
		req.OnWait = func(until time.Time) {
			if onWait != nil {
				onWait(until)
			}
			c.OnWait(ctx, until, "rate_limited")
		}
	}
	if c.Pacer == nil {
		return call(ctx, req)
	}
	var reserved Reservation
	defer func() {
		if reserved.pacer == nil {
			return
		}
		usage := result.AttemptUsage()
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		if settleErr := reserved.Settle(cleanup, usage.Input+usage.CacheRead+usage.CacheWrite+usage.Output); settleErr != nil {
			err = errors.Join(err, fmt.Errorf("settle model quota: %w", settleErr))
		}
	}()
	reserve := func(waitCtx context.Context, host string, tokens int) error {
		key := PaceKey{strings.ToLower(host), req.Model.ID}
		if c.Pacer.rates[key] == 0 {
			return nil
		}
		if err := waitCtx.Err(); err != nil {
			return err
		}
		// Once a reservation starts, finish reading its result even if the lease
		// is lost concurrently, so its unused allocation can be settled.
		reserveCtx, cancel := context.WithTimeout(context.WithoutCancel(waitCtx), 3*time.Second)
		defer cancel()
		reserved, err = c.Pacer.Reserve(reserveCtx, key, tokens+req.OutputTokens)
		if err != nil {
			return err
		}
		if delay := time.Until(reserved.Until); delay > 0 {
			if c.OnWait != nil {
				c.OnWait(waitCtx, reserved.Until, "pacer")
			}
			timer := time.NewTimer(time.Until(reserved.Until))
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-waitCtx.Done():
				return waitCtx.Err()
			}
			if c.OnWait != nil {
				c.OnWait(waitCtx, time.Time{}, "pacer")
			}
		}
		if c.CheckLease != nil {
			return c.CheckLease(waitCtx)
		}
		return waitCtx.Err()
	}
	if c.Model == nil {
		req.BeforeSend = func(sendCtx context.Context, host string, size int64) error {
			return reserve(sendCtx, host, int(size)/4)
		}
	} else {
		u, err := url.Parse(req.Model.Endpoint.BaseURL)
		if err != nil {
			return result, err
		}
		estimate := RequestTokens(Request{System: req.System, History: req.History, Input: req.Input, Tools: req.Tools}, req.Model.Endpoint.Kind)
		if err := reserve(ctx, u.Host, estimate); err != nil {
			return result, err
		}
	}
	return call(ctx, req)
}
