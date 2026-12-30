package daemon

import (
	"encoding/json"
	"log/slog"
	"maps"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

const repositoryCacheEventWindow = 30 * time.Second
const repositoryCacheRecheckWait = 3 * time.Second

// GitHub can deliver the webhook before its API reflects the change. Keep the
// event long enough to bound the lifetime of an answer that may be old.
type repositoryCacheEvent struct {
	until    time.Time
	previous string
}

func (event repositoryCacheEvent) needsRecheck(started time.Time, answer string) bool {
	return started.Before(event.until) && (event.previous == "" || event.previous == answer)
}

func pruneRepositoryCacheEvents[Key comparable](events map[Key]repositoryCacheEvent, cutoff time.Time) {
	maps.DeleteFunc(events, func(_ Key, event repositoryCacheEvent) bool {
		return !cutoff.Before(event.until)
	})
}

// A value learned from a GitHub event orders against reads by when the event happened. GitHub can
// answer a read from before a change for up to repositoryCacheEventWindow, so a read is taken to
// describe the repository as of that long before it started.
func repositoryCacheReadAsOf(started time.Time) time.Time {
	return started.Add(-repositoryCacheEventWindow)
}

// repositoryCacheValue is the value an event named: at is when the event happened, by the listener's
// clock, and until is when this daemon forgets it.
type repositoryCacheValue[V any] struct {
	value V
	at    time.Time
	until time.Time
}

func pruneRepositoryCacheValues[Key comparable, V any](values map[Key]repositoryCacheValue[V], cutoff time.Time) {
	maps.DeleteFunc(values, func(_ Key, value repositoryCacheValue[V]) bool {
		return !cutoff.Before(value.until)
	})
}

func (w *workflowRuntime) watchRepositoryCache(conn *nats.Conn) {
	if w.roleFiles == nil && w.defaultBranches == nil {
		return
	}
	subject := listenerwire.GitHubRepositoryCacheSubject
	if _, err := conn.Subscribe(subject, w.repositoryCacheEvent); err != nil {
		logger := w.log
		if logger == nil {
			logger = slog.Default()
		}
		logger.Warn("workflow: repository cache events unavailable; recheck on demand", "subject", subject, "error", err)
	}
}

func (w *workflowRuntime) repositoryCacheEvent(msg *nats.Msg) {
	envelope, err := listenerwire.DecodeEnvelope(msg.Data)
	if err != nil || envelope.Source != "github" || envelope.Topic != msg.Subject ||
		msg.Subject != listenerwire.GitHubRepositoryCacheSubject {
		return
	}
	var change listenerwire.GitHubRepositoryCacheChange
	if json.Unmarshal([]byte(envelope.Payload), &change) != nil {
		return
	}
	repo, err := ghrepo.Parse("repository cache event", change.Repository)
	if err != nil {
		return
	}
	switch {
	case change.Branch != "" && change.RepositoryID == "" && w.roleFiles != nil:
		w.roleFiles.invalidateHead(repo, change.Branch)
	case change.Branch == "" && w.defaultBranches != nil:
		if id, err := strconv.ParseUint(change.RepositoryID, 10, 64); err == nil && id != 0 {
			w.defaultBranches.invalidate(repo, id)
		}
	}
}
