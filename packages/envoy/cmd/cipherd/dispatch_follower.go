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

func newDispatchFollower(access *people.Access, login *loginDatabase, client *projectaccess.Client, cut *connectionCut, registry *metrics.Registry) *people.Follower {
	if access == nil {
		return nil
	}
	store := people.Store{Pool: login.Pool, Schema: login.Schema, Cuts: ends.Store{Pool: login.Pool, Schema: login.Schema}, CutOn: access.CutOn}
	if cut != nil {
		store.StartCuts = cut.looks.begin
		cut.looks.begins = make(chan chan struct{})
		cut.looks.resolveBy(newDispatchLosses(store, access))
	}
	return &people.Follower{Store: store, Keys: access.Keys, Ask: askForAccessList(client), Clock: clock.Real(), Log: slog.Default(),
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

const accessListState = "Dispatch's access list"

func startDispatchFollower(ctx context.Context, follower *people.Follower, login *loginDatabase) {
	if follower == nil {
		slog.Info(accessListState, "state", "off", "detail", config.NATSAccessKeysVariable+" is unset, so no session is judged by Dispatch's list")
		return
	}
	slog.Info(accessListState, "state", "on", "cut", follower.Store.CutOn)
	go func() {
		select {
		case <-login.ready:
			follower.Run(ctx)
		case <-ctx.Done():
		}
	}()
}

func logListReadWithoutAHub(access *people.Access) {
	if access == nil {
		slog.Info(accessListState, "state", "off", "detail", config.NATSAccessKeysVariable+" is unset, so a listener that asks this copy can serve a session whose person Dispatch's list refuses")
		return
	}
	slog.Info(accessListState, "state", "read", "detail", "BROKER_NATS_URLS is unset, so this copy judges a listener's question by the list that the copies at the hub apply, and asks Dispatch for none")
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
