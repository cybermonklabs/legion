package cipherclient

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/leasetime"
)

// PodRenewConfig is the renewal of one enrollment's lease.
type PodRenewConfig struct {
	Broker       PodBroker
	Session      ProofSigner
	EnrollmentID string
	// TokenFile is read again before each renewal, and "" sends no pod token. TokenSetting names
	// the setting that names it.
	TokenFile    string
	TokenSetting string
	Model        leasetime.Model
	Clock        clock.Clock
	// Retrying takes each failed renewal before its wait.
	Retrying func(PodRenewal)
}

// PodRenewal is a failed renewal, made again after Wait.
type PodRenewal struct {
	Err error
	// TokenUnread is a token file that could not be read, and nothing was sent.
	TokenUnread bool
	Wait        time.Duration
}

// PodRenewalRefused is a renewal the broker refused for good.
type PodRenewalRefused struct {
	Answer BrokerAnswer
	Err    error
}

func (e *PodRenewalRefused) Error() string { return e.Err.Error() }

func (e *PodRenewalRefused) Unwrap() error { return e.Err }

// RenewPodLease renews the lease at a third of what is left of it, and after a failure after a
// backoff, until ctx ends, when it answers nil, or the broker refuses a renewal for good, when it
// answers a PodRenewalRefused.
func RenewPodLease(ctx context.Context, cfg PodRenewConfig) error {
	backoff := cfg.Model.BackoffInitial
	for {
		var token string
		var tokenErr error
		if cfg.TokenFile != "" {
			token, tokenErr = ReadPodToken(cfg.TokenFile, cfg.TokenSetting)
		}
		var expires time.Time
		err := tokenErr
		if err == nil {
			expires, err = cfg.Broker.RenewPodEnrollment(ctx, cfg.Session, cfg.EnrollmentID, token)
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			wait := backoff
			if answer, ok := cfg.Broker.Answer(err); ok {
				if answer.Final {
					return &PodRenewalRefused{Answer: answer, Err: err}
				}
				if answer.Code == issuerUnavailable {
					wait = max(wait, answer.RetryAfter)
				}
			}
			if cfg.Retrying != nil {
				cfg.Retrying(PodRenewal{Err: err, TokenUnread: tokenErr != nil, Wait: wait})
			}
			if cfg.Clock.Sleep(ctx, wait) != nil {
				return nil
			}
			backoff = cfg.Model.NextBackoff(backoff)
			continue
		}
		backoff = cfg.Model.BackoffInitial
		lease := expires.Sub(cfg.Clock.Now())
		if lease <= 0 {
			lease = cfg.Model.Unit
		}
		if cfg.Clock.Sleep(ctx, leasetime.RenewAfter(lease)) != nil {
			return nil
		}
	}
}
