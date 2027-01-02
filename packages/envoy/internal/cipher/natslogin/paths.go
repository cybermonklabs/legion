package natslogin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/metrics"
)

// RefuseSettings refuses settings of the sessions' mail paths that do not go together.
func RefuseSettings(paths config.NATSSessionPaths) error {
	rules := paths.Rules
	var faults []string
	switch rules.Offer {
	case sessionpath.Restoring:
		return nil
	case sessionpath.Offered:
		if paths.Install == "" {
			faults = append(faults, config.NATSSessionProfilesVariable+" offers native, and "+config.NATSNativeInstallVariable+" does not say which versions can run it")
		}
	case sessionpath.NotOffered:
		if len(rules.OfferedTo) > 0 {
			faults = append(faults, config.NATSNativeSessionsVariable+" names sessions, and "+config.NATSSessionProfilesVariable+" does not offer native")
		}
	}
	if paths.EndsOldPath && rules.NewSessions != sessionpath.Native {
		faults = append(faults, config.NATSSessionProfilesVariable+" is native, which ends the old path, and "+config.NATSNewSessionPathVariable+" is not native")
	}
	if rules.NewSessions == sessionpath.Native && (rules.Offer != sessionpath.Offered || len(rules.OfferedTo) > 0) {
		faults = append(faults, config.NATSNewSessionPathVariable+" is native, and native is not offered to every session")
	}
	if len(faults) == 0 {
		return nil
	}
	return errors.New("the settings of the sessions' mail paths do not go together: " + strings.Join(faults, "; "))
}

// Paths are the sessions' mail paths and lists of projects, read and written by the rules that a program was started with.
type Paths struct {
	Store sessionpath.Store
	Lists sessionlist.Store
	Rules sessionpath.Rules
	// Install says which versions of the listener can run native.
	Install string
	// EndsOldPath says that the old path ends for each copy of the service.
	EndsOldPath bool
	metrics     *natscallout.Metrics
}

// PrepareSignIn prepares, on each connection of a pool, the statements of a sign-in over the tables in schema.
func PrepareSignIn(schema string) func(context.Context, *pgx.Conn) error {
	return func(ctx context.Context, conn *pgx.Conn) error {
		if err := logindb.PrepareWrites(ctx, conn); err != nil {
			return err
		}
		if err := (sessionpath.Store{Schema: schema}).PrepareAdmit(ctx, conn); err != nil {
			return err
		}
		return sessionlist.Store{Schema: schema}.PrepareHold(ctx, conn)
	}
}

// NewPaths are the paths and lists in schema. looks says whether the connections of ended rights are cut, so that a list
// is kept for the cut to read.
func NewPaths(pool *pgxpool.Pool, schema string, settings config.NATSSessionPaths, looks bool, metrics *natscallout.Metrics) Paths {
	writes := logindb.NewWrites(pool)
	return Paths{
		Store: sessionpath.Store{Pool: pool, Schema: schema, Writes: writes}, Lists: sessionlist.Store{Pool: pool, Schema: schema, Looks: looks, Writes: writes},
		Rules: settings.Rules, Install: settings.Install, EndsOldPath: settings.EndsOldPath, metrics: metrics,
	}
}

const (
	// SessionLeftMessage is the log's line on a session that is left on the old path.
	SessionLeftMessage = "session mail paths: a session is left on the old path"
	// OldPathEndedMessage is the log's line once the old path has ended.
	OldPathEndedMessage = "session mail paths: the old path has ended on this stack, for each copy of the service"
)

// EndOldPath ends the old path for each copy of the service, where the settings say so. It refuses while a session is left
// on it, and the log names each one. by says which start asked.
func (p Paths) EndOldPath(ctx context.Context, by string, log *slog.Logger) error {
	if !p.EndsOldPath {
		return nil
	}
	left, err := p.Store.EndOldPath(ctx, by)
	if err != nil {
		return fmt.Errorf("%s is native, and the old path cannot be ended: %w", config.NATSSessionProfilesVariable, err)
	}
	for _, session := range left {
		can, next := "has not said what it can run", "start or update its program, then move it"
		switch {
		case slices.Contains(session.Programs, sessionpath.Native):
			can, next = "can run native", "move it"
		case session.Programs != nil:
			can, next = "can run only legacy", "update its program, then move it"
		}
		switch {
		case session.Path != sessionpath.Legacy:
			next = "start a release that knows its path: this one can neither move nor end it"
		case !session.NativeCanName():
			next = "end it: native cannot name it"
		}
		log.Error(SessionLeftMessage, "session", session.Session, "path", string(session.Path), "behind_it", session.Holder,
			"program", can, "to_do", next, "last_connected", session.UsedAt.UTC().Format(time.RFC3339), "was_moved_back", session.MovedBack)
	}
	if len(left) > 0 {
		return fmt.Errorf("%s is native, and %d sessions are left on the old path: the log names each one and what to do with it. Do that, then start again", config.NATSSessionProfilesVariable, len(left))
	}
	log.Info(OldPathEndedMessage)
	return nil
}

func (p Paths) reading(ctx context.Context, read natscallout.Read) func(error) error {
	counted, ended := p.metrics.Reading(ctx, read), sessionpath.Reading(ctx, clock.Real(), p.Store.Pool)
	return func(err error) error {
		if errors.Is(err, sessionpath.ErrUnknownPath) {
			counted(natscallout.BadRow, nil)
			return err
		}
		counted(natscallout.ReadOK, err)
		return ended(err)
	}
}

// WatchPool shows in the metrics how busy pool is. It is the login's own pool where the paths have none.
func WatchPool(registry *metrics.Registry, pool, login *pgxpool.Pool) {
	name := "paths"
	if pool == login {
		name = "login"
	}
	registry.NewGaugeGroupFunc([]metrics.GaugeFamily{
		{Name: "broker_nats_path_pool_connections", Help: "Database connections of the pool that reads the sessions' mail paths, by pool (paths, login) and state (busy, idle, opening)."},
		{Name: "broker_nats_path_pool_waits_total", Counter: true, Help: "Reads and writes over the pool that reads the sessions' mail paths that found no free connection, by pool and " +
			"result: served (a connection came free or opened in time) and gave_up (the time ended or the caller left first)."},
	}, func() [][]metrics.GaugeSample {
		stat := pool.Stat()
		sample := func(label, word string, value int64) metrics.GaugeSample {
			return metrics.GaugeSample{Labels: [][2]string{{"pool", name}, {label, word}}, Value: value}
		}
		return [][]metrics.GaugeSample{
			{sample("state", "busy", int64(stat.AcquiredConns())), sample("state", "idle", int64(stat.IdleConns())), sample("state", "opening", int64(stat.ConstructingConns()))},
			{sample("result", "served", stat.EmptyAcquireCount()), sample("result", "gave_up", stat.CanceledAcquireCount())},
		}
	})
}

// Tell answers which path a token request gets.
func (p Paths) Tell(ctx context.Context, r sessionpath.TokenRequest) (sessionpath.Told, error) {
	reading := p.reading(ctx, natscallout.ReadPath)
	told, err := p.Store.Tell(ctx, p.Rules, r)
	return told, reading(err)
}

// Standing is ask, a read of the Store, under the rules, and counted.
func (p Paths) Standing(ask func(context.Context, sessionpath.Rules, sessionpath.Login) (sessionpath.Standing, error)) func(context.Context, sessionpath.Login) (sessionpath.Standing, error) {
	return func(ctx context.Context, l sessionpath.Login) (sessionpath.Standing, error) {
		if p.Rules.Offer == sessionpath.Restoring {
			return ask(ctx, p.Rules, l)
		}
		reading := p.reading(ctx, natscallout.ReadPath)
		standing, err := ask(ctx, p.Rules, l)
		return standing, reading(err)
	}
}

// HoldList keeps the list of projects that a session signs in with, and answers its id and the projects that differ.
func (p Paths) HoldList(ctx context.Context, session string, list sessionlist.List, lasts time.Duration) (string, []string, error) {
	reading := p.reading(ctx, natscallout.ReadProjectList)
	id, differs, err := p.Lists.Hold(ctx, session, list, lasts)
	return id, differs, reading(err)
}

// ListDiffers answers the projects by which list differs from the one that the session's connections hold.
func (p Paths) ListDiffers(ctx context.Context, session string, list sessionlist.List) ([]string, error) {
	reading := p.reading(ctx, natscallout.ReadProjectList)
	differs, err := p.Lists.Differs(ctx, session, list)
	return differs, reading(err)
}

// AtTheHub decides the path of a sign-in at the hub.
func (p Paths) AtTheHub(ctx context.Context, login sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
	if p.Rules.Offer == sessionpath.Restoring {
		return p.Store.Admit(ctx, p.Rules, login)
	}
	reading := p.reading(ctx, natscallout.ReadPath)
	admission, refused, err := p.Store.Admit(ctx, p.Rules, login)
	return admission, refused, reading(err)
}

// Log logs the rules.
func (p Paths) Log() {
	offers := map[sessionpath.Offer]string{sessionpath.NotOffered: "legacy", sessionpath.Offered: "legacy,native", sessionpath.Restoring: "restore"}
	newSessions := p.Rules.NewSessions
	if newSessions == "" {
		newSessions = sessionpath.Legacy
	}
	profiles := offers[p.Rules.Offer]
	if p.EndsOldPath {
		profiles = "native"
	}
	slog.Info("session mail paths", "profiles", profiles, "named_sessions", len(p.Rules.OfferedTo), "new_sessions", string(newSessions))
}

// Sweep deletes, at once and then at each every until ctx ends, the rows that count no more.
func (p Paths) Sweep(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	cuts, failing := ends.Store{Pool: p.Store.Pool, Schema: p.Store.Schema}, false
	for {
		sweeping, cancel := context.WithTimeout(ctx, time.Minute)
		err := errors.Join(p.Store.Sweep(sweeping), p.Lists.Sweep(sweeping), cuts.Sweep(sweeping))
		cancel()
		switch {
		case ctx.Err() != nil:
			return
		case err != nil && !failing:
			slog.Warn("broker: delete the mail paths and the lists of projects that count as none, and the ends of paths whose connections were cut a day ago", "error", err)
		case err == nil && failing:
			slog.Info("broker: the mail paths, the lists of projects and the ends of paths that count no more are deleted again")
		}
		failing = err != nil
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
