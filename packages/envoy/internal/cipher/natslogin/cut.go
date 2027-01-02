package natslogin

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

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/closer"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/signinlist"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// The times of the cut: a look begins every LookEvery and has LookLate, which is also how long after a part of the
// cut was done it counts as late, and a row that is open RowOverdue after its find counts as overdue.
const (
	LookEvery  = 2 * time.Second
	LookLate   = 4 * time.Second
	RowOverdue = 8 * time.Second
)

// The log lines by which the cut is followed.
const (
	CutSignedIn        = "broker: the login that cuts NATS connections signed in"
	CutUnnamed         = "broker: the login that cuts NATS connections signed in at a server that the setting does not name, so no connection is cut there and no end counts as done"
	CutOfOne           = "broker: cut a NATS connection"
	CutAsksTodaysAlone = "broker: the login that cuts NATS connections asks today's servers alone, so each ended right stays open until no login from before its end can be left on the new ones"
)

const kindUnknown = "kind_unknown"

// parts are those of which each look reads when they were last done, whichever process does them.
var parts = []string{ends.PartHub, ends.PartCopy}

type cutMetrics struct {
	overdue, late, unlabelled *metrics.Counter
	lastDone                  map[string]*atomic.Int64
}

func newCutMetrics(registry *metrics.Registry) *cutMetrics {
	m := &cutMetrics{
		overdue: registry.NewCounter("broker_nats_cut_overdue_total",
			"Ended rights whose connections at the hub were not known to be gone 8 seconds after a look first found the end, each counted once by each auth "+
				"process, by reason: server_silent (a server of BROKER_NATS_SERVER_NAMES or BROKER_NATIVE_NATS_SERVER_NAMES gave no whole list of its connections in time), "+
				"server_unnamed (a server answered that its set's setting does not name), connection_stays (a connection was still listed) and "+
				"kind_unknown (a newer release wrote the end, and this one does not know what it ends)."),
		late: registry.NewCounter("broker_nats_cut_looks_late_total",
			"Looks for the connections of ended rights that began more than 4 seconds after any auth process was last done with a part of the cut, by part: "+
				"hub (the ends are read, and the hub's servers are asked) and copy (the broker copies the ends of its own database to where a look reads them)."),
		unlabelled: registry.NewCounter("broker_nats_cut_unlabelled_total",
			"Connections of a session or of a service that carried no label at the hub, so that nothing told whose they were, and that were asked to end with the first ended right."),
		lastDone: map[string]*atomic.Int64{},
	}
	for _, reason := range []closer.State{closer.ServerSilent, closer.ServerUnnamed, closer.ConnectionStays} {
		m.overdue.Declare([2]string{"reason", string(reason)})
	}
	m.overdue.Declare([2]string{"reason", kindUnknown})
	for _, part := range parts {
		m.late.Declare([2]string{"part", part})
		m.lastDone[part] = &atomic.Int64{}
	}
	m.unlabelled.Declare()
	registry.NewGaugeSetFunc("broker_nats_cut_last_look_timestamp_seconds",
		"When any auth process was last done with a part of the cut of ended rights, by part (hub, copy), as this process last read it; 0 until it has read one.",
		func() []metrics.GaugeSample {
			samples := make([]metrics.GaugeSample, len(parts))
			for i, part := range parts {
				samples[i] = metrics.GaugeSample{Labels: [][2]string{{"part", part}}, Value: m.lastDone[part].Load()}
			}
			return samples
		})
	return m
}

// cutSet is one set of servers that share their routes: the name of each, and the question to all of them.
type cutSet struct {
	servers []string
	ask     func(ctx context.Context, rows []closer.Row, inquiries ...closer.Inquiry) (closer.Report, error)
}

type cutLooks struct {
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
	// begun is whether the last look asked a server at least about the open rows, or found none open.
	begun bool
}

func (l *cutLooks) look(ctx context.Context) error {
	for _, part := range parts {
		last, since, err := l.ends.LastLook(ctx, part)
		if err != nil {
			return err
		}
		if !last.IsZero() {
			l.metrics.lastDone[part].Store(last.Unix())
		}
		if since > LookLate {
			l.metrics.late.Inc([2]string{"part", part})
		}
	}
	open, err := l.ends.Open(ctx)
	if err != nil {
		return err
	}
	open = l.withoutUnknown(open)
	l.begun = len(open) == 0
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
	return l.ends.Looked(ctx, ends.PartHub)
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
		case row.Age >= RowOverdue:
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
	l.begun = l.begun || len(report.Unheld) < len(l.servers())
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
		case state != closer.Waiting && row.Age+took >= RowOverdue:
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
		slog.Info(CutOfOne, append(line, "outcome", "not_cut", "error", cut.Err)...)
		return
	}
	slog.Info(CutOfOne, append(line, "outcome", "cut")...)
}

// CutOptions are what the cut of one program works with.
type CutOptions struct {
	Login *Login
}

// Cut ends the connections at the hub whose right has ended.
type Cut struct {
	looks   *cutLooks
	closers []*closer.Closer
	login   *Database
	waits   *lookWaits
	list    *signinlist.List
}

// NewCut is the cut at each set of servers that the settings of the login name. It signs in nowhere yet: Run does.
func NewCut(options CutOptions) (*Cut, error) {
	login, cfg := options.Login, options.Login.options.NATS
	schema := login.Database.Schema
	looks := &cutLooks{
		ends:  ends.Store{Pool: login.Ends, Schema: schema, OtherServers: cfg.NativeURLs != nil && cfg.NativeServerNames == nil},
		lists: sessionlist.Store{Pool: login.Ends, Schema: schema}, clock: clock.Real(), metrics: newCutMetrics(login.options.Registry),
	}
	cut := &Cut{looks: looks, login: login.Database, waits: newLookWaits(), list: login.SignInList}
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
			SignedIn: func(server string) { slog.Info(CutSignedIn, "server", server) },
			Unnamed:  func(server string) { slog.Warn(CutUnnamed, "setting", set.setting, "server", server) },
			Cut:      looks.tell,
		})
		if err != nil {
			return nil, fmt.Errorf("the cut of NATS connections: %w", err)
		}
		cut.closers, looks.sets = append(cut.closers, hub), append(looks.sets, cutSet{servers: set.servers, ask: hub.Look})
	}
	if looks.ends.OtherServers {
		slog.Info(CutAsksTodaysAlone, "unset", config.NativeNATSServerNamesVariable, "open_for", ends.LastsElsewhere.String())
	}
	return cut, nil
}

// Run signs in at the hub, and looks for the connections of ended rights every LookEvery until ctx ends.
func (c *Cut) Run(ctx context.Context) {
	var holding sync.WaitGroup
	defer holding.Wait()
	for _, hub := range c.closers {
		holding.Go(func() { hub.Run(ctx) })
	}
	select {
	case <-c.login.Ready():
	case <-ctx.Done():
		return
	}
	c.looks.label, _ = c.login.Label()
	if c.list != nil {
		holding.Go(func() { c.list.Run(ctx, c.waits.wait) })
	}
	on, failing := c.looks.clock, false
	for {
		next := on.Now().Add(LookEvery)
		waiting := c.waits.take()
		looking, cancel := on.WithTimeout(ctx, LookLate)
		err := c.looks.look(looking)
		cancel()
		c.waits.settle(waiting, err == nil && c.looks.begun)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil && !failing:
			slog.Error("broker: a look for the NATS connections of ended rights failed, so none is cut until one succeeds", "error", err)
		case err == nil && failing:
			slog.Info("broker: the NATS connections of ended rights are cut again")
		}
		failing = err != nil
		if c.waits.sleep(ctx, on, next.Sub(on.Now())) != nil {
			return
		}
	}
}
