package main

import (
	"context"
	"log/slog"
	"strings"
	"sync/atomic"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/cipher/closer"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/login/people/rights"
)

const listUnread = "list_unread"

type lossPredicates map[int64]func(string, []string) bool

type dispatchLosses struct {
	store   people.Store
	access  *people.Access
	read    people.AuthorityReader
	latest  atomic.Pointer[lossPredicates]
	unread  map[int64]bool
	failing bool
}

func newDispatchLosses(store people.Store, keys accesswire.Keys) *dispatchLosses {
	return &dispatchLosses{store: store, access: &people.Access{Keys: keys, CutOn: store.CutOn}, read: func(ctx context.Context, tx pgx.Tx) (people.Authorities, error) {
		held, err := (sessionlist.Store{Schema: store.Schema}).ReadHeld(ctx, tx)
		if err != nil {
			return people.Authorities{}, err
		}
		legacy, err := (sessionpath.Store{Schema: store.Schema}).ReadLegacy(ctx, tx)
		if err != nil {
			return people.Authorities{}, err
		}
		authorities := people.Authorities{Held: make([]people.Authority, 0, len(held)), Legacy: legacy}
		for _, row := range held {
			kind, identity, _ := strings.Cut(row.List.Identity, ":")
			subject := rights.Subject{Scope: row.List.Access, Granted: row.List.Projects}
			switch kind {
			case "person":
				subject.Person = identity
			case "service":
				subject.Service = identity
			}
			authorities.Held = append(authorities.Held, people.Authority{Session: row.Session, ID: row.ID, Subject: subject})
		}
		return authorities, nil
	}}
}

func (l *cutLooks) resolveBy(losses *dispatchLosses) { l.losses = losses }

func (d *dispatchLosses) resolve(ctx context.Context, open []ends.Row, label func(string, string) string) (people.Resolution, error) {
	var rows []ends.Row
	for _, row := range open {
		if people.IsCutKind(row.Kind) {
			rows = append(rows, row)
		}
	}
	if len(rows) == 0 {
		d.latest.Store(nil)
		return people.Resolution{}, nil
	}
	resolved, err := d.store.Resolve(ctx, rows, d.access, d.read, label, natscallout.IsPersonLabel)
	if err != nil {
		d.latest.Store(nil)
		return people.Resolution{}, err
	}
	predicates := make(lossPredicates, len(resolved.Rows))
	for _, row := range resolved.Rows {
		predicates[row.Row.Number] = row.Holds
	}
	d.latest.Store(&predicates)
	return resolved, nil
}

func (d *dispatchLosses) holds(number int64) func(closer.Connection) bool {
	return func(conn closer.Connection) bool {
		current := d.latest.Load()
		if current == nil {
			return false
		}
		predicate := (*current)[number]
		return predicate != nil && predicate(conn.User, conn.Labels)
	}
}

func (l *cutLooks) logLosses(open []ends.Row, err error) {
	d := l.losses
	if d == nil {
		return
	}
	counted := map[int64]bool{}
	if err != nil {
		for _, row := range open {
			if people.IsCutKind(row.Kind) && row.Age >= rowOverdue {
				counted[row.Number] = true
				if !d.unread[row.Number] {
					l.metrics.overdue.Inc([2]string{"reason", listUnread})
				}
			}
		}
		if !d.failing {
			slog.Warn("broker: Dispatch losses remain open because their current authority cannot be read", "error", err)
		}
	} else if d.failing {
		slog.Info("broker: Dispatch losses can be resolved again")
	}
	d.unread, d.failing = counted, err != nil
}
