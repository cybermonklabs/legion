package main

import (
	"context"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/login/people"
)

func newDispatchFollower(cfg config.NATSCallout, login *loginDatabase, client *projectaccess.Client, cut *connectionCut) *people.Follower {
	return &people.Follower{Store: people.Store{Pool: login.Pool, Schema: login.Schema, Cuts: ends.Store{Pool: login.Pool, Schema: login.Schema}, CutOn: true,
		StartCuts: func(context.Context, []int64) error { return nil }}}
}

func (l *cutLooks) run(ctx context.Context) { <-ctx.Done() }
