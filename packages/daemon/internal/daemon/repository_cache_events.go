package daemon

import (
	"encoding/json"
	"maps"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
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

func (w *workflowRuntime) watchRepositoryCache(conn *nats.Conn) {
	if w.roleFiles == nil && w.defaultBranches == nil && w.cacheNotes.Load() == nil {
		return
	}
	subject := listenerwire.GitHubRepositoryCacheSubject
	// arch: receives id=listener-daemon-repository-cache at="Legion daemon"
	if _, err := conn.Subscribe(subject, w.repositoryCacheEvent); err != nil {
		w.log.Warn("workflow: repository cache events unavailable; recheck on demand", "subject", subject, "error", err)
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
	if notes := w.cacheNotes.Load(); notes != nil && (change.Branch != "" || change.RepositoryID != "") {
		(*notes).NoteRepositoryChange(repo, change.Branch)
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

// noteRepositoryCachesOf hands push notices to the runtime's repository caches where it
// has them. The daemon calls it before it subscribes, so a notice at boot reaches them.
func (w *workflowRuntime) noteRepositoryCachesOf(rt runtime.Runtime) {
	if caches, ok := rt.(runtime.RepositoryCacheNotifier); ok {
		w.noteRepositoryCaches(caches)
	}
}

// noteRepositoryCaches passes each push notice to the repository caches, which fetch on
// it instead of on a fixed timer.
func (w *workflowRuntime) noteRepositoryCaches(notes runtime.RepositoryCacheNotifier) {
	w.cacheNotes.Store(&notes)
}
