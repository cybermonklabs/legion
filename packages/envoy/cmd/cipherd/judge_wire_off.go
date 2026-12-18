//go:build cipherd_no_judge

package main

import (
	"context"
	"log/slog"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

// wireJudge, in a broker built with the tag cipherd_no_judge, links no judge: this build is the
// model-free control of the final broker predicate (cmd/cipher's
// TestTheFinalBrokerPredicateRejectsTheAdditiveBroker), made only by that test and never shipped,
// so it authorizes no contraction. It turns no judge on, and logs the same line a broker with no
// judge settings logs.
func wireJudge(_ context.Context, cfg config.Config, _ *requests.Machine) {
	switch {
	case cfg.JudgeRemote():
		slog.Info("model judge", "state", "remote", "detail", "BROKER_API_ACCOUNTS names the caller judge, so cipher-judge, a program of its own, decides each request whose every key needing a decision is a judge key, and the broker holds such a request for it")
	default:
		slog.Info("model judge", "state", "off", "detail", "this build links no in-process judge (cipherd_no_judge)")
	}
}
