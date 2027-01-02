package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/closer"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	identityboot "github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	lookEvery  = 2 * time.Second
	lookLate   = 4 * time.Second
	rowOverdue = 8 * time.Second

	// lostNamesLate leaves the most of a look for the hub while the broker's own database hangs.
	lostNamesLate = time.Second

	rightsAtOnce = 10_000
	rightsLate   = lostNamesLate / 4

	hubPart = "hub"

	kindUnknown = "kind_unknown"

	endsPoolSize       = 3
	connectionsOfALook = 1

	cutSignedIn = "broker: the login that cuts NATS connections signed in"
	cutUnnamed  = "broker: the login that cuts NATS connections signed in at a server that the setting does not name, so no connection is cut there and no end counts as done"
	cutOfOne    = "broker: cut a NATS connection"

	cutAsksTodaysAlone = "broker: the login that cuts NATS connections asks today's servers alone, so each ended right stays open until no login from before its end can be left on the new ones"
)

type cutMetrics struct {
	overdue, late, unlabelled *metrics.Counter
	lastLook                  atomic.Int64
}

func newCutMetrics(registry *metrics.Registry) *cutMetrics {
	m := &cutMetrics{
		overdue: registry.NewCounter("broker_nats_cut_overdue_total",
			"Ended rights whose connections at the hub were not known to be gone 8 seconds after a look first found the end, each counted once by each auth "+
				"process, by reason: server_silent (a server of BROKER_NATS_SERVER_NAMES or BROKER_NATIVE_NATS_SERVER_NAMES gave no whole list of its connections in time), "+
				"server_unnamed (a server answered that its set's setting does not name), connection_stays (a connection was still listed) and "+
				"kind_unknown (a newer release wrote the end, and this one does not know what it ends)."),
		late: registry.NewCounter("broker_nats_cut_looks_late_total",
			"Looks for the connections of ended rights that began more than 4 seconds after any auth process was last done with one, by part: hub (the ends are read, and the hub's servers are asked)."),
		unlabelled: registry.NewCounter("broker_nats_cut_unlabelled_total",
			"Connections of a session or of a service that carried no label at the hub, so that nothing told whose they were, and that were asked to end with the first ended right."),
	}
	for _, reason := range []closer.State{closer.ServerSilent, closer.ServerUnnamed, closer.ConnectionStays} {
		m.overdue.Declare([2]string{"reason", string(reason)})
	}
	m.overdue.Declare([2]string{"reason", kindUnknown})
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

// cutSet is one set of servers that share their routes: the name of each, and the question to all of them.
type cutSet struct {
	servers []string
	ask     func(ctx context.Context, rows []closer.Row, inquiries ...closer.Inquiry) (closer.Report, error)
}

type cutLooks struct {
	rights       *oauthstore.Store
	ends         ends.Store
	lists        sessionlist.Store
	sets         []cutSet
	label        func(kind, id string) string
	clock        clock.Clock
	metrics      *cutMetrics
	overdue      map[int64]bool
	unknown      map[int64]bool
	unheld       string
	listsFailing bool
	endsFailing  bool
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
	endsErr := l.writeEnded(ctx)
	l.logEnded(endsErr)
	open, unfound, err := l.ends.Open(ctx)
	if err != nil {
		return err
	}
	if unfound > 0 {
		slog.Warn("broker: more ends wait than one look can find, so the newest have their NATS connections cut first and the others wait for the next looks", "ends", unfound)
	}
	open = l.withoutUnknown(open)
	looks, listsErr := l.lists.OpenLooks(ctx)
	if len(open)+len(looks) > 0 {
		report, err := l.askAbout(ctx, open, l.inquiries(looks))
		if err != nil {
			return err
		}
		if listsErr == nil {
			listsErr = l.answerLooks(ctx, report)
		}
	}
	l.logLists(listsErr)
	if endsErr != nil {
		return nil
	}
	return l.ends.Looked(ctx, hubPart)
}

// writeEnded writes the end of each token that a loss of access ended and of each right that was revoked.
// It forgets them only after that, so a process that stops in between leaves them to the next look, and a
// row that stands two times does no harm. Of a large backlog of rights it writes the newest first, in
// portions that each stay written, and leaves to the next looks what does not fit into rightsLate.
func (l *cutLooks) writeEnded(ctx context.Context) error {
	ctx, cancel := l.clock.WithTimeout(ctx, lostNamesLate)
	defer cancel()
	rightsErr := l.writeRevoked(ctx)
	return errors.Join(rightsErr, l.writeLost(ctx))
}

func (l *cutLooks) writeRevoked(ctx context.Context) error {
	began := l.clock.Now()
	for {
		written, err := l.rights.HandOnEndedRights(ctx, rightsAtOnce, func(ctx context.Context, rights []oauthstore.EndedRight) error {
			ended := make([]ends.End, len(rights))
			for i, right := range rights {
				ended[i] = ends.End{Kind: right.Kind, Record: right.Record, Cause: right.Cause}
			}
			return l.writeAll(ctx, ended)
		})
		if err != nil || written < rightsAtOnce || l.clock.Now().Sub(began) >= rightsLate {
			return err
		}
	}
}

func (l *cutLooks) writeLost(ctx context.Context) error {
	lost, err := l.rights.UnwrittenEnds(ctx)
	if err != nil || len(lost) == 0 {
		return err
	}
	losses := make([]string, len(lost))
	var ended []ends.End
	for i, loss := range lost {
		losses[i] = loss.Loss
		for _, token := range loss.Tokens {
			ended = append(ended, ends.End{Kind: "token", Record: token, Cause: "access_lost"})
		}
	}
	if err := l.writeAll(ctx, ended); err != nil {
		return err
	}
	return l.rights.EndsWritten(ctx, losses)
}

func (l *cutLooks) writeAll(ctx context.Context, ended []ends.End) error {
	return logindb.InTx(ctx, l.ends.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) (bool, error) {
		return true, l.ends.WriteAll(ctx, tx, ended)
	})
}

func (l *cutLooks) logEnded(err error) {
	switch {
	case err != nil && !l.endsFailing:
		slog.Error("broker: the tokens, credentials and bindings that ended could not be read or written down for the cut of their NATS connections, so those connections stay until that succeeds", "error", err)
	case err == nil && l.endsFailing:
		slog.Info("broker: the NATS connections of tokens, credentials and bindings that end are cut again")
	}
	l.endsFailing = err != nil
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

func (l *cutLooks) servers() []string {
	var servers []string
	for _, set := range l.sets {
		servers = append(servers, set.servers...)
	}
	return servers
}

func (l *cutLooks) inquiries(looks []sessionlist.Look) []closer.Inquiry {
	var inquiries []closer.Inquiry
	for _, look := range looks {
		first, second := look.Owed(l.servers())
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
	if l.ends.OtherServers || len(report.Unnamed) > 0 || slices.ContainsFunc(l.sets, func(set cutSet) bool { return set.unasked(report) }) {
		return nil
	}
	return l.lists.FinishLooks(ctx, l.servers())
}

// unasked is whether the login had no connection to any server of the set, so that nobody there could say
// that it is not named.
func (s cutSet) unasked(report closer.Report) bool {
	return !slices.ContainsFunc(s.servers, func(server string) bool { return !slices.Contains(report.Unheld, server) })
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

func (l *cutLooks) askAbout(ctx context.Context, open []ends.Row, inquiries []closer.Inquiry) (closer.Report, error) {
	rows := make([]closer.Row, len(open))
	for i, row := range open {
		rows[i] = closer.Row{Number: row.Number, Label: l.label(row.Kind, row.Record), Cause: row.Cause, Age: row.Age}
	}
	asked := l.clock.Now()
	report, err := l.askSets(ctx, rows, inquiries)
	if err != nil {
		return closer.Report{}, err
	}
	took := l.clock.Now().Sub(asked)
	var finished []int64
	counted, first := map[int64]bool{}, map[closer.State][]int64{}
	for i, row := range rows {
		state := report.States[i]
		switch {
		case state == closer.Finished:
			finished = append(finished, row.Number)
		case open[i].Answered:
			// The servers that the settings named before have answered for it, so it is asked about again only
			// because the settings have changed, and a server that says nothing yet is no fault.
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
	if len(finished) == 0 {
		return report, nil
	}
	return report, l.ends.Finish(ctx, finished)
}

// askSets asks the sets at the same time, so that one that is away holds up no cut on another.
func (l *cutLooks) askSets(ctx context.Context, rows []closer.Row, inquiries []closer.Inquiry) (closer.Report, error) {
	reports, errs := make([]closer.Report, len(l.sets)), make([]error, len(l.sets))
	var asking sync.WaitGroup
	for i, set := range l.sets {
		asking.Go(func() { reports[i], errs[i] = set.ask(ctx, rows, inquiries...) })
	}
	asking.Wait()
	if err := errors.Join(errs...); err != nil {
		return closer.Report{}, err
	}
	return joinReports(reports), nil
}

// statesInOrder is the order in which the closer decides on the state of a row. Of the states that several sets
// give a row the first stands, so it is finished only where each set says so.
var statesInOrder = []closer.State{closer.ServerSilent, closer.ServerUnnamed, closer.ConnectionStays, closer.Waiting, closer.Finished}

func joinReports(reports []closer.Report) closer.Report {
	joined := reports[0]
	for _, report := range reports[1:] {
		for row, state := range report.States {
			if slices.Index(statesInOrder, state) < slices.Index(statesInOrder, joined.States[row]) {
				joined.States[row] = state
			}
		}
		joined.Silent = slices.Concat(joined.Silent, report.Silent)
		joined.Unnamed = slices.Concat(joined.Unnamed, report.Unnamed)
		joined.Unheld = slices.Concat(joined.Unheld, report.Unheld)
		joined.Replies = slices.Concat(joined.Replies, report.Replies)
		joined.DialErr = errors.Join(joined.DialErr, report.DialErr)
	}
	return joined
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
		slog.Warn("broker: the login that cuts NATS connections has no connection to some servers of the hub, and asks each over the others of its set, where it has one there", "servers", unheld, "dial_error", report.DialErr)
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
	looks   *cutLooks
	closers []*closer.Closer
	login   *loginDatabase
}

func newConnectionCut(cfg config.NATSCallout, login *loginDatabase, pool *pgxpool.Pool, rights *oauthstore.Store, registry *metrics.Registry) (*connectionCut, error) {
	looks := &cutLooks{
		rights: rights, ends: ends.Store{Pool: pool, Schema: login.Schema, OtherServers: cfg.NativeURLs != nil && cfg.NativeServerNames == nil}, lists: sessionlist.Store{Pool: pool, Schema: login.Schema},
		clock: clock.Real(), metrics: newCutMetrics(registry),
	}
	cut := &connectionCut{looks: looks, login: login}
	signIn, _ := natscred.ConnectionCut(natscred.ServiceFile(cfg.ServiceTokenFile, natscred.ServiceTokenFileEnvVar))
	services := make([]string, len(cfg.Services))
	for i, entry := range cfg.Services {
		services[i] = entry.Name()
	}
	for _, set := range []struct {
		urls, servers []string
		setting       string
	}{{cfg.URLs, cfg.ServerNames, config.NATSServerNamesVariable}, {cfg.NativeURLs, cfg.NativeServerNames, config.NativeNATSServerNamesVariable}} {
		if set.servers == nil {
			continue
		}
		hub, err := closer.New(closer.Options{
			URL: strings.Join(set.urls, ","), Login: []nats.Option{signIn, nats.CustomInboxPrefix(natsgrant.ConnectionCutInbox), nats.Name("envoy-broker-connection-cut")},
			Servers: set.servers, Services: services, Clock: clock.Real(),
			SignedIn: func(server string) { slog.Info(cutSignedIn, "server", server) },
			Unnamed:  func(server string) { slog.Warn(cutUnnamed, "setting", set.setting, "server", server) },
			Cut:      looks.tell,
		})
		if err != nil {
			return nil, fmt.Errorf("the cut of NATS connections: %w", err)
		}
		cut.closers, looks.sets = append(cut.closers, hub), append(looks.sets, cutSet{servers: set.servers, ask: hub.Look})
	}
	if looks.ends.OtherServers {
		slog.Info(cutAsksTodaysAlone, "unset", config.NativeNATSServerNamesVariable, "open_for", ends.LastsElsewhere.String())
	}
	return cut, nil
}

func (c *connectionCut) run(ctx context.Context) {
	var holding sync.WaitGroup
	defer holding.Wait()
	for _, hub := range c.closers {
		holding.Go(func() { hub.Run(ctx) })
	}
	select {
	case <-c.login.ready:
	case <-ctx.Done():
		return
	}
	c.looks.label, _ = c.login.connectionLabel()
	on, failing := c.looks.clock, false
	for {
		next := on.Now().Add(lookEvery)
		looking, cancel := on.WithTimeout(ctx, lookLate)
		err := c.looks.look(looking)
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
		if on.Sleep(ctx, next.Sub(on.Now())) != nil {
			return
		}
	}
}

func endRoutes(cfg config.NATSCallout, identities identityboot.Settings, login *loginDatabase) api.NATSEnds {
	return api.NATSEnds{
		Store: ends.Store{Pool: login.Pool, Schema: login.Schema}, On: cfg.ServerNames != nil,
		Account: func(text string) (identity.Account, bool, error) {
			account, err := identities.ParseNATSAccount("account", text, text)
			return account, identityboot.IsPodKind(account.Kind), err
		},
	}
}
