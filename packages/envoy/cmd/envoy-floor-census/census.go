package main

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	belowFloorMetric   = "envoy_floor_census_listener_below_floor"
	calloutBuildMetric = "envoy_floor_census_callout_build"
	lastCompleteMetric = "envoy_floor_census_last_complete_timestamp_seconds"
)

const readLimit = time.Minute

const (
	noneNamed        = "none"
	unreadableMarker = "unreadable"
)

var listenerKinds = []string{"listener", "webhook-listener", "edge-listener"}

type listenerConnection struct {
	Server     string `json:"server"`
	CID        uint64 `json:"cid"`
	Kind       string `json:"kind"`
	User       string `json:"authorized_user"`
	Name       string `json:"name"`
	Marker     string `json:"marker"`
	Build      string `json:"build"`
	BelowFloor bool   `json:"below_floor"`
}

type calloutConnection struct {
	Server string `json:"server"`
	CID    uint64 `json:"cid"`
	Name   string `json:"name"`
	Build  string `json:"build"`
}

type serverRead struct {
	Server      string `json:"server"`
	ServerID    string `json:"server_id"`
	Total       int    `json:"total"`
	Read        int    `json:"read"`
	Complete    bool   `json:"complete"`
	Error       string `json:"error,omitempty"`
	connections []connection
}

type record struct {
	takenAt   time.Time
	complete  bool
	servers   []serverRead
	listeners []listenerConnection
	callouts  []calloutConnection
}

type census struct {
	settings settings
	pages    connzReader
	readers  *http.Client
	logger   *slog.Logger

	mu           sync.Mutex
	belowFloor   map[string]int64
	callouts     map[string]bool
	lastComplete time.Time
}

func newCensus(s settings, registry *metrics.Registry, logger *slog.Logger) *census {
	c := &census{settings: s, pages: newConnzReader(), readers: newClient(), logger: logger, belowFloor: map[string]int64{}, callouts: map[string]bool{}}
	registry.NewGaugeGroupFunc([]metrics.GaugeFamily{
		{Name: belowFloorMetric, Help: "The hub's listener connections that name no readable listener protocol marker at or above the floor, by hub and build; 0 for a build whose connections all name one"},
		{Name: calloutBuildMetric, Help: "1 for each build that a connection of the auth callout to the hub names, by hub and build"},
		{Name: lastCompleteMetric, Help: "The time of the last complete census, by hub, in Unix seconds; 0 before the first"},
	}, c.samples)
	return c
}

func (c *census) samples() [][]metrics.GaugeSample {
	c.mu.Lock()
	defer c.mu.Unlock()
	hub := [2]string{"hub", c.settings.hub}
	below := make([]metrics.GaugeSample, 0, len(c.belowFloor))
	for build, count := range c.belowFloor {
		below = append(below, metrics.GaugeSample{Labels: [][2]string{hub, {"build", build}}, Value: count})
	}
	callouts := make([]metrics.GaugeSample, 0, len(c.callouts))
	for build := range c.callouts {
		callouts = append(callouts, metrics.GaugeSample{Labels: [][2]string{hub, {"build", build}}, Value: 1})
	}
	last := metrics.GaugeSample{Labels: [][2]string{hub}}
	if !c.lastComplete.IsZero() {
		last.FloatValue = float64(c.lastComplete.UnixMilli()) / 1000
	}
	return [][]metrics.GaugeSample{below, callouts, {last}}
}

func (c *census) run(ctx context.Context) {
	ticker := time.NewTicker(c.settings.interval)
	defer ticker.Stop()
	for {
		c.take(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (c *census) take(ctx context.Context) {
	takenAt := time.Now()
	readCtx, cancel := context.WithTimeout(ctx, readLimit)
	defer cancel()
	reads := make([]serverRead, len(c.settings.servers))
	var pending sync.WaitGroup
	for i, server := range c.settings.servers {
		pending.Go(func() { reads[i] = c.read(readCtx, server) })
	}
	pending.Wait()
	if ctx.Err() != nil {
		return
	}
	r := newRecord(takenAt, reads)
	c.keep(r)
	c.log(ctx, r)
}

func (c *census) read(ctx context.Context, server hubServer) serverRead {
	var answer serverAnswer
	if c.settings.throughReaders {
		answer = askReader(ctx, c.readers, server.url)
	} else {
		answer = c.pages.read(ctx, server.url)
	}
	if answer.Error == "" && answer.Read != answer.Total {
		answer.Error = fmt.Sprintf("%d of the server's %d connections were read", answer.Read, answer.Total)
	}
	return serverRead{
		Server: server.name, ServerID: answer.ServerID, Total: answer.Total, Read: answer.Read,
		Complete: answer.Error == "", Error: answer.Error, connections: answer.Connections,
	}
}

func newRecord(takenAt time.Time, reads []serverRead) record {
	r := record{takenAt: takenAt, complete: true, servers: reads, listeners: []listenerConnection{}, callouts: []calloutConnection{}}
	answered := map[string]string{}
	for i := range reads {
		read := &reads[i]
		if earlier, twice := answered[read.ServerID]; twice && read.ServerID != "" {
			read.Complete, read.connections = false, nil
			read.Error = "it reaches the server that " + earlier + " reaches, so one server of the hub was not read"
		}
		answered[read.ServerID] = read.Server
		r.complete = r.complete && read.Complete
		for _, conn := range read.connections {
			build := bus.NamedBuild(conn.Name)
			if build == "" {
				build = noneNamed
			}
			if kind := listenerKind(conn.User); kind != "" {
				r.listeners = append(r.listeners, listenerConnection{
					Server: read.Server, CID: conn.CID, Kind: kind, User: conn.User, Name: conn.Name,
					Marker: marker(conn.Name), Build: build, BelowFloor: !bus.AtListenerProtocolFloor(conn.Name),
				})
			} else if isCallout(conn.Name) {
				r.callouts = append(r.callouts, calloutConnection{Server: read.Server, CID: conn.CID, Name: conn.Name, Build: build})
			}
		}
	}
	return r
}

func (c *census) keep(r record) {
	belowFloor, callouts := map[string]int64{}, map[string]bool{}
	for _, listener := range r.listeners {
		count := belowFloor[listener.Build]
		if listener.BelowFloor {
			count++
		}
		belowFloor[listener.Build] = count
	}
	for _, callout := range r.callouts {
		callouts[callout.Build] = true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if r.complete {
		c.belowFloor, c.callouts, c.lastComplete = belowFloor, callouts, r.takenAt
		return
	}
	for build, count := range belowFloor {
		c.belowFloor[build] = max(c.belowFloor[build], count)
	}
	maps.Copy(c.callouts, callouts)
}

func (c *census) log(ctx context.Context, r record) {
	level := slog.LevelInfo
	if !r.complete || slices.ContainsFunc(r.listeners, func(listener listenerConnection) bool { return listener.BelowFloor }) {
		level = slog.LevelWarn
	}
	c.logger.LogAttrs(ctx, level, "floor census",
		slog.String("hub", c.settings.hub),
		slog.Time("taken_at", r.takenAt.UTC()),
		slog.Bool("complete", r.complete),
		slog.Any("servers", r.servers),
		slog.Any("listeners", r.listeners),
		slog.Any("callouts", r.callouts))
}

func listenerKind(user string) string {
	kind, _, named := strings.Cut(user, "/")
	if !named || !slices.Contains(listenerKinds, kind) {
		return ""
	}
	return kind
}

func isCallout(name string) bool {
	rest, named := strings.CutPrefix(name, bus.CalloutConnectionName)
	if !named || rest == "" {
		return named
	}
	next, _ := utf8.DecodeRuneInString(rest)
	return unicode.IsSpace(next) || unicode.IsControl(next)
}

func marker(name string) string {
	version, named, err := bus.ParseListenerProtocol(name)
	switch {
	case err != nil:
		return unreadableMarker
	case !named:
		return noneNamed
	}
	return bus.ListenerProtocolMarker(version)
}
