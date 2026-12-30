package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/metrics"
)

func newDispatchFollower(cfg config.NATSCallout, login *loginDatabase, client *projectaccess.Client, cut *connectionCut, registry *metrics.Registry) *people.Follower {
	if cfg.AccessKeys == nil {
		return nil
	}
	store := people.Store{Pool: login.Pool, Schema: login.Schema, Cuts: ends.Store{Pool: login.Pool, Schema: login.Schema}}
	if cut != nil {
		store.CutOn, store.StartCuts = true, cut.looks.begin
		cut.looks.begins = make(chan chan struct{})
		cut.looks.resolveBy(newDispatchLosses(store, *cfg.AccessKeys))
	}
	return &people.Follower{Store: store, Keys: *cfg.AccessKeys, Ask: askForAccessList(client), Clock: clock.Real(), Log: slog.Default(),
		Metrics: people.NewMetrics(registry)}
}

func askForAccessList(client *projectaccess.Client) func(context.Context, accesswire.Question) (accesswire.Answer, error) {
	return func(ctx context.Context, question accesswire.Question) (accesswire.Answer, error) {
		answer, err := client.AccessList(ctx, question)
		for _, failed := range []struct {
			as    error
			cause people.Cause
		}{
			{projectaccess.ErrListLocked, people.Locked},
			{projectaccess.ErrListUnavailable, people.Unavailable},
			{projectaccess.ErrListRefused, people.Unavailable},
			{projectaccess.ErrListMalformed, people.BadAnswer},
			{dispatchread.ErrBrokerRefused, people.IdentityRefused},
		} {
			if errors.Is(err, failed.as) {
				return answer, fmt.Errorf("%w: %w", failed.cause, err)
			}
		}
		return answer, err
	}
}

func startDispatchFollower(ctx context.Context, follower *people.Follower, login *loginDatabase) {
	if follower == nil {
		slog.Info("Dispatch's access list", "state", "off", "detail", config.NATSAccessKeysVariable+" is unset, so no session is judged by Dispatch's list")
		return
	}
	slog.Info("Dispatch's access list", "state", "on", "cut", follower.Store.CutOn)
	go func() {
		select {
		case <-login.ready:
			follower.Run(ctx)
		case <-ctx.Done():
		}
	}()
}

func (l *cutLooks) begin(ctx context.Context, _ []int64) error {
	begun := make(chan struct{})
	select {
	case l.begins <- begun:
	case <-ctx.Done():
		return fmt.Errorf("no look for connections to cut took up the new rows: %w", ctx.Err())
	}
	select {
	case <-begun:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("no look for connections to cut found the new rows: %w", ctx.Err())
	}
}
