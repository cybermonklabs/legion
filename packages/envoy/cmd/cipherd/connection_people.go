package main

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/login/people"
)

type dispatchLosses struct {
	store people.Store
	keys  accesswire.Keys
	read  people.AuthorityReader
}

func newDispatchLosses(store people.Store, keys accesswire.Keys, colleague func(string) bool) *dispatchLosses {
	return &dispatchLosses{store: store, keys: keys, read: func(context.Context, pgx.Tx) (people.Authorities, error) { return people.Authorities{}, nil }}
}

func (l *cutLooks) resolveBy(losses *dispatchLosses) {}
