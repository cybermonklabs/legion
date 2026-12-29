package main

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/closer"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	identityboot "github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	lookEvery  = 2 * time.Second
	lookLate   = 4 * time.Second
	rowOverdue = 8 * time.Second

	hubPart = "hub"

	kindUnknown = "kind_unknown"

	endsPoolSize = 3

	cutSignedIn = "broker: the login that cuts NATS connections signed in"
	cutOfOne    = "broker: cut a NATS connection"
)

type cutMetrics struct {
	overdue, late, unlabelled *metrics.Counter
	lastLook                  atomic.Int64
}

func newCutMetrics(registry *metrics.Registry) *cutMetrics {
	m := &cutMetrics{
		overdue: registry.NewCounter("broker_nats_cut_overdue_total",
			"Ended rights whose connections at the hub were not known to be gone 8 seconds after a look first found the end, each counted once by each auth "+
				"process, by reason: server_silent (a server of BROKER_NATS_SERVER_NAMES gave no whole list of its connections in time), "+
				"server_unnamed (an unconfigured server answered), connection_stays (a connection was still listed), "+
				"kind_unknown (a newer release wrote an unknown end), and list_unread (current Dispatch authority could not be read)."),
		late: registry.NewCounter("broker_nats_cut_looks_late_total",
			"Looks for the connections of ended rights that began more than 4 seconds after any auth process was last done with one, by part: hub (the ends are read, and the hub's servers are asked)."),
		unlabelled: registry.NewCounter("broker_nats_cut_unlabelled_total",
			"Connections of a session or of a service that carried no label at the hub, so that nothing told whose they were, and that were asked to end with the first ended right."),
	}
	for _, reason := range []closer.State{closer.ServerSilent, closer.ServerUnnamed, closer.ConnectionStays} {
		m.overdue.Declare([2]string{"reason", string(reason)})
	}
	m.overdue.Declare([2]string{"reason", kindUnknown})
	m.overdue.Declare([2]string{"reason", listUnread})
	part := [2]string{"part", hubPart}
	m.late.Declare(part)
	m.unlabelled.Declare()
	registry.NewGaugeSetFunc("broker_nats_cut_last_look_timestamp_seconds",
		"When any auth process was last done with a look for the connections of ended rights, by part (hub), as this process last read it; 0 until it has read one.",
		func() []metrics.GaugeSample {
			return []metrics.GaugeSample{{Labels: [][2]string{part}, Value: m.lastLook.Load()}}
		})
	return m
}

type cutLooks struct {
	ends         ends.Store
	lists        sessionlist.Store
	losses       *dispatchLosses
	servers      []string
	label        func(kind, id string) string
	ask          func(ctx context.Context, rows []closer.Row, inquiries ...closer.Inquiry) (closer.Report, error)
	clock        clock.Clock
	metrics      *cutMetrics
	overdue      map[int64]bool
	unknown      map[int64]bool
	unheld       string
	listsFailing bool
	begins       chan chan struct{}
	unbegun      []chan struct{}
}

func (l *cutLooks) look(ctx context.Context) error {
	last, since, err := l.ends.LastLook(ctx, hubPart)
	if err != nil {
		return err
	}
	if !last.IsZero() {
		l.metrics.lastLook.Store(last.Unix())
	}
	if since > lookLate {
		l.metrics.late.Inc([2]string{"part", hubPart})
	}
	readAt := l.clock.Now()
	open, err := l.ends.Open(ctx)
	if err != nil {
		return err
	}
	for _, begun := range l.unbegun {
		close(begun)
	}
	l.unbegun = nil
	var resolved people.Resolution
	if l.losses != nil {
		var lossesErr error
		resolved, lossesErr = l.losses.resolve(ctx, open, l.label)
		l.logLosses(open, lossesErr)
	}
	open = l.withoutUnknown(open)
	looks, listsErr := l.lists.OpenLooks(ctx)
	if len(open)+len(resolved.Rows)+len(looks) > 0 {
		report, err := l.askAbout(ctx, open, resolved, readAt, l.inquiries(looks))
		if err != nil {
			return err
		}
		if listsErr == nil {
			listsErr = l.answerLooks(ctx, report)
		}
	}
	l.logLists(listsErr)
	return l.ends.Looked(ctx, hubPart)
}

func (l *cutLooks) withoutUnknown(open []ends.Row) []ends.Row {
	var known, late []ends.Row
	counted := map[int64]bool{}
	for _, row := range open {
		switch {
		case natscallout.IsLabelKind(row.Kind):
			known = append(known, row)
		case l.unknown[row.Number]:
			counted[row.Number] = true
		case l.losses != nil && people.IsCutKind(row.Kind):
		case row.Age >= rowOverdue:
			counted[row.Number] = true
			late = append(late, row)
			l.metrics.overdue.Inc([2]string{"reason", kindUnknown})
		}
	}
	l.unknown = counted
	if len(late) > 0 {
		slog.Warn("broker: a newer release ended rights of a kind that this one does not know, so their NATS connections are not cut until that release runs again",
			"ends", len(late), "first", late[0].Number, "kind", late[0].Kind)
	}
	return known
}

func (l *cutLooks) inquiries(looks []sessionlist.Look) []closer.Inquiry {
	var inquiries []closer.Inquiry
	for _, look := range looks {
		first, second := look.Owed(l.servers)
		inquiries = append(inquiries, closer.Inquiry{Look: look.Generation, Question: int(sessionlist.First), Session: look.Session, Servers: first})
		if len(second) > 0 {
			inquiries = append(inquiries, closer.Inquiry{Look: look.Generation, Question: int(sessionlist.Second), Session: look.Session, Servers: second})
		}
	}
	return inquiries
}

func (l *cutLooks) answerLooks(ctx context.Context, report closer.Report) error {
	type question struct {
		look  string
		asked sessionlist.Question
	}
	present, absent := map[string]bool{}, map[question][]string{}
	for _, reply := range report.Replies {
		if reply.Present {
			present[reply.Look] = true
			continue
		}
		q := question{reply.Look, sessionlist.Question(reply.Question)}
		absent[q] = append(absent[q], reply.Server)
	}
	for look := range present {
		if err := l.lists.EndLook(ctx, look); err != nil {
			return err
		}
	}
	for q, servers := range absent {
		if err := l.lists.Absent(ctx, q.look, q.asked, servers); err != nil {
			return err
		}
	}
	if len(report.Unnamed) > 0 || len(report.Unheld) == len(l.servers) {
		return nil
	}
	return l.lists.FinishLooks(ctx, l.servers)
}

func (l *cutLooks) logLists(err error) {
	switch {
	case err != nil && !l.listsFailing:
		slog.Warn("broker: the looks for sessions that ask for another list of projects failed, so until one succeeds each waits for the end of the list that it holds", "error", err)
	case err == nil && l.listsFailing:
		slog.Info("broker: sessions that ask for another list of projects are looked for again")
	}
	l.listsFailing = err != nil
}

func (l *cutLooks) askAbout(ctx context.Context, open []ends.Row, resolved people.Resolution, readAt time.Time, inquiries []closer.Inquiry) (closer.Report, error) {
	rows := make([]closer.Row, 0, len(open)+len(resolved.Rows))
	for _, row := range open {
		rows = append(rows, closer.Row{Number: row.Number, Label: l.label(row.Kind, row.Record), Cause: row.Cause, Age: row.Age, ReadAt: readAt})
	}
	for _, row := range resolved.Rows {
		rows = append(rows, closer.Row{Number: row.Row.Number, Cause: row.Row.Cause, Age: row.Row.Age, ReadAt: readAt, Holds: l.losses.holds(row.Row.Number)})
	}
	asked := l.clock.Now()
	report, err := l.ask(ctx, rows, inquiries...)
	if err != nil {
		return closer.Report{}, err
	}
	took := l.clock.Now().Sub(asked)
	var finished, lossesFinished []int64
	counted, first := map[int64]bool{}, map[closer.State][]int64{}
	for i, row := range rows {
		state := report.States[i]
		switch {
		case state == closer.Finished && row.Holds != nil:
			lossesFinished = append(lossesFinished, row.Number)
		case state == closer.Finished:
			finished = append(finished, row.Number)
		case l.overdue[row.Number]:
			counted[row.Number] = true
		case state != closer.Waiting && row.Age+took >= rowOverdue:
			counted[row.Number] = true
			first[state] = append(first[state], row.Number)
			l.metrics.overdue.Inc([2]string{"reason", string(state)})
		}
	}
	l.overdue = counted
	l.log(report, first)
	if len(finished) > 0 {
		if err := l.ends.Finish(ctx, finished); err != nil {
			return report, err
		}
	}
	if len(lossesFinished) > 0 {
		return report, l.losses.store.FinishCuts(ctx, resolved, lossesFinished)
	}
	return report, nil
}

func (l *cutLooks) log(report closer.Report, overdue map[closer.State][]int64) {
	for state, numbers := range overdue {
		slog.Warn("broker: the NATS connections of ended rights are not known to be gone 8 seconds after the find", "reason", string(state), "ends", len(numbers), "first", numbers[0],
			"silent", report.Silent, "unnamed", report.Unnamed, "without_a_connection", report.Unheld, "dial_error", report.DialErr)
	}
	unheld := strings.Join(report.Unheld, ",")
	switch {
	case unheld == l.unheld:
	case unheld == "":
		slog.Info("broker: the login that cuts NATS connections has a connection to each server of the hub")
	default:
		slog.Warn("broker: the login that cuts NATS connections has no connection to some servers of the hub, and asks them over the others", "servers", unheld, "dial_error", report.DialErr)
	}
	l.unheld = unheld
}

func (l *cutLooks) tell(cut closer.Cut) {
	if cut.Unlabelled {
		l.metrics.unlabelled.Inc()
	}
	var causes []string
	numbers := make([]int64, len(cut.Rows))
	for i, row := range cut.Rows {
		numbers[i] = row.Number
		if !slices.Contains(causes, row.Cause) {
			causes = append(causes, row.Cause)
		}
	}
	line := []any{"server", cut.Server, "connection", cut.Connection, "user", cut.User, "cause", strings.Join(causes, ","), "ends", numbers,
		"pending_bytes", cut.PendingBytes, "unlabelled", cut.Unlabelled}
	if cut.Err != nil {
		slog.Info(cutOfOne, append(line, "outcome", "not_cut", "error", cut.Err)...)
		return
	}
	slog.Info(cutOfOne, append(line, "outcome", "cut")...)
}

type connectionCut struct {
	looks  *cutLooks
	closer *closer.Closer
	login  *loginDatabase
}

func newConnectionCut(cfg config.NATSCallout, login *loginDatabase, pool *pgxpool.Pool, registry *metrics.Registry) (*connectionCut, error) {
	looks := &cutLooks{
		ends: ends.Store{Pool: pool, Schema: login.Schema}, lists: sessionlist.Store{Pool: pool, Schema: login.Schema},
		servers: cfg.ServerNames, clock: clock.Real(), metrics: newCutMetrics(registry),
	}
	signIn, _ := natscred.ConnectionCut(natscred.ServiceFile(cfg.ServiceTokenFile, natscred.ServiceTokenFileEnvVar))
	services := make([]string, len(cfg.Services))
	for i, entry := range cfg.Services {
		services[i] = entry.Name()
	}
	hub, err := closer.New(closer.Options{
		URL: strings.Join(cfg.URLs, ","), Login: []nats.Option{signIn, nats.CustomInboxPrefix(natsgrant.ConnectionCutInbox), nats.Name("envoy-broker-connection-cut")},
		Servers: cfg.ServerNames, Services: services, Clock: clock.Real(),
		SignedIn: func(server string) { slog.Info(cutSignedIn, "server", server) },
		Cut:      looks.tell,
	})
	if err != nil {
		return nil, fmt.Errorf("the cut of NATS connections: %w", err)
	}
	looks.ask = hub.Look
	return &connectionCut{looks: looks, closer: hub, login: login}, nil
}

func (c *connectionCut) run(ctx context.Context) {
	var holding sync.WaitGroup
	defer holding.Wait()
	holding.Go(func() { c.closer.Run(ctx) })
	select {
	case <-c.login.ready:
	case <-ctx.Done():
		return
	}
	c.looks.label, _ = c.login.connectionLabel()
	c.looks.run(ctx)
}

func (l *cutLooks) run(ctx context.Context) {
	failing := false
	for {
		next := l.clock.Now().Add(lookEvery)
		looking, cancel := l.clock.WithTimeout(ctx, lookLate)
		err := l.look(looking)
		cancel()
		switch {
		case ctx.Err() != nil:
			return
		case err != nil && !failing:
			slog.Error("broker: a look for the NATS connections of ended rights failed, so none is cut until one succeeds", "error", err)
		case err == nil && failing:
			slog.Info("broker: the NATS connections of ended rights are cut again")
		}
		failing = err != nil
		if !l.awaitNext(ctx, next) {
			return
		}
	}
}

func (l *cutLooks) awaitNext(ctx context.Context, next time.Time) bool {
	timer := l.clock.NewTimer(next.Sub(l.clock.Now()))
	defer timer.Stop()
	select {
	case begun := <-l.begins:
		l.unbegun = append(l.unbegun, begun)
	case <-timer.C():
	case <-ctx.Done():
		return false
	}
	return true
}

func endRoutes(cfg config.NATSCallout, login *loginDatabase) api.NATSEnds {
	return api.NATSEnds{
		Store: ends.Store{Pool: login.Pool, Schema: login.Schema}, On: cfg.ServerNames != nil,
		Account: func(text string) (identity.Account, bool, error) {
			account, err := identityboot.ParseAccount("account", text, text)
			return account, identityboot.IsPodKind(account.Kind), err
		},
	}
}
