package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/login/people"
)

func newDispatchFollower(cfg config.NATSCallout, login *loginDatabase, client *projectaccess.Client, cut *connectionCut) *people.Follower {
	if cfg.AccessKeys == nil {
		return nil
	}
	store := people.Store{Pool: login.Pool, Schema: login.Schema}
	if cut != nil {
		store.Pool, store.CutOn, store.StartCuts = cut.looks.ends.Pool, true, cut.looks.begin
	}
	store.Cuts = ends.Store{Pool: store.Pool, Schema: store.Schema}
	if cut != nil {
		cut.looks.begins = make(chan chan struct{})
		cut.looks.resolveBy(newDispatchLosses(store, *cfg.AccessKeys))
	}
	return &people.Follower{Store: store, Keys: *cfg.AccessKeys, Ask: client.AccessList, Clock: clock.Real(), Log: slog.Default()}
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
