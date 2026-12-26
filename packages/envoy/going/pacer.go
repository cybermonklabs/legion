package going

import (
	"context"
	"fmt"
	"time"

	"golang.org/x/time/rate"

	"github.com/sjawhar/envoy/agentloop"
)

// ErrQuotaPastDeadline is an agent model call a Pacer cannot pace inside its context's time.
// It wraps context.DeadlineExceeded; the agent waits and makes its step again (going/agent).
var ErrQuotaPastDeadline = fmt.Errorf("going: the quota cannot pace this call inside the time left: %w", context.DeadlineExceeded)

// Pacer paces one process's model calls to its share of the chat model's tokens a minute
// (DISPATCH_CHAT_TOKENS_PER_MINUTE or DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE, whichever answerer
// runs): one rate.Limiter of the share's tokens a second with a burst of a minute's share. Each
// HTTP attempt draws the estimate of what it sends before it is made (Paced), and each model call
// that ended is charged the tokens it spent past what its attempts drew (Owe), so the calls stay
// within the share where they spend more than their estimates. The agent process uses this pacer;
// server callers share modelpace instead. A nil Pacer paces nothing.
type Pacer struct {
	limiter *rate.Limiter
	now     func() time.Time
}

// AgentTokensPerMinute is the agent process's floor(3Q/4) of the chat deployment's quota Q.
// The server takes floor(Q/4), leaving any indivisible remainder unused.
// A positive share is at least one token; zero means no quota.
func AgentTokensPerMinute(quota int) int {
	return chatQuotaShare(quota, 3)
}

// ServerTokensPerMinute is the server callers' shared floor(Q/4) of the chat deployment's quota.
// A positive share is at least one token; zero means no quota.
func ServerTokensPerMinute(quota int) int {
	return chatQuotaShare(quota, 1)
}

func chatQuotaShare(quota, quarters int) int {
	if quota <= 0 {
		return 0
	}
	return max(quota/4*quarters+quota%4*quarters/4, 1)
}

// NewPacer paces calls to the already-computed allowance tokensPerMinute, with a burst of one
// minute's allowance. It reads the time from now, or time.Now where now is nil. An allowance of
// zero or fewer tokens returns nil, which paces nothing.
func NewPacer(tokensPerMinute int, now func() time.Time) *Pacer {
	if tokensPerMinute <= 0 {
		return nil
	}
	if now == nil {
		now = time.Now
	}
	return &Pacer{limiter: rate.NewLimiter(rate.Limit(float64(tokensPerMinute)/60), tokensPerMinute), now: now}
}

// Charge is what a Pacer did with one HTTP attempt of a model call (Paced): the estimate it
// charged it, the tokens it drew from the share for it, at most a minute's share, how long it
// held it, and the error it refused it with, where the attempt is not made, keeps no reservation,
// and is charged and draws nothing.
type Charge struct {
	Tokens, Drawn int
	Held          time.Duration
	Err           error
}

// Paced is model with the pacing taken in its endpoint's Token, which agentloop calls before
// every HTTP attempt, the retry included: each attempt is charged estimate's tokens, of which the
// pacer draws at most a minute's share, and charged is told what the pacer did with it (Charge).
// A nil Pacer holds no attempt, and still tells charged each attempt's estimate, as charged and as
// drawn, so a caller whose deployment names no quota still says what the pacer would have
// reserved.
func (p *Pacer) Paced(model agentloop.Model, estimate func() int, charged func(Charge)) agentloop.Model {
	token := model.Endpoint.Token
	model.Endpoint.Token = func(ctx context.Context) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		tokens := estimate()
		held, err := p.wait(ctx, tokens)
		if err != nil {
			charged(Charge{Held: held, Err: err})
			return "", err
		}
		charged(Charge{Tokens: tokens, Drawn: p.draws(tokens), Held: held})
		return token(ctx)
	}
	return model
}

// Owe charges the share, as a model call ends, the tokens the call spent past those its HTTP
// attempts drew: the limiter's tokens go below none, a minute's share at most a reservation, and
// the next calls wait the debt out. A call that spent no more than it drew, tokens of none or
// fewer, owes nothing, and so does a nil Pacer.
func (p *Pacer) Owe(tokens int) {
	if p == nil {
		return
	}
	now := p.now()
	for burst := p.limiter.Burst(); tokens > 0; tokens -= burst {
		p.limiter.ReserveN(now, min(tokens, burst))
	}
}

func (p *Pacer) draws(tokens int) int {
	if p == nil {
		return tokens
	}
	return min(tokens, p.limiter.Burst())
}

// PerMinute is the pacer's share of tokens a minute, the limiter's burst (NewPacer), which the
// agent's start line and each short answer's steps line name; 0 for a nil Pacer, whose quota of
// none paces nothing.
func (p *Pacer) PerMinute() int {
	if p == nil {
		return 0
	}
	return p.limiter.Burst()
}

func (p *Pacer) delay(now time.Time, tokens int) (*rate.Reservation, time.Duration, bool) {
	reservation := p.limiter.ReserveN(now, p.draws(tokens))
	if !reservation.OK() {
		return nil, 0, false
	}
	return reservation, reservation.DelayFrom(now), true
}

func (p *Pacer) wait(ctx context.Context, tokens int) (time.Duration, error) {
	if p == nil {
		return 0, nil
	}
	now := p.now()
	reservation, wait, ok := p.delay(now, tokens)
	if !ok {
		return 0, ErrQuotaPastDeadline
	}
	if wait <= 0 {
		return 0, nil
	}
	if deadline, has := ctx.Deadline(); has && now.Add(wait).After(deadline) {
		reservation.CancelAt(now)
		return 0, ErrQuotaPastDeadline
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		ended := p.now()
		reservation.CancelAt(ended)
		return ended.Sub(now), ctx.Err()
	case <-timer.C:
		return p.now().Sub(now), nil
	}
}
