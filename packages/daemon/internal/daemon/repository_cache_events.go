package daemon

import (
	"encoding/json"
	"maps"
	"strconv"
	"time"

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
	recovery bool
}

func (event repositoryCacheEvent) needsRecheck(started time.Time, answer string) bool {
	return started.Before(event.until) && (event.previous == "" || event.previous == answer)
}

func (event repositoryCacheEvent) schedulesRecheck(started, retryAt time.Time, answer string, checkedRecovery bool) bool {
	return event.needsRecheck(started, answer) &&
		(!event.recovery || !checkedRecovery && retryAt.Before(event.until))
}

type repositoryCacheRecoveryRecheck struct {
	at    time.Time
	until time.Time
}

func (recheck repositoryCacheRecoveryRecheck) due(now time.Time) bool {
	return !now.Before(recheck.at) && now.Before(recheck.until)
}

func pruneRepositoryCacheEvents[Key comparable](events map[Key]repositoryCacheEvent, cutoff time.Time) {
	maps.DeleteFunc(events, func(_ Key, event repositoryCacheEvent) bool {
		return !cutoff.Before(event.until)
	})
}

func (w *workflowRuntime) repositoryCacheEvent(subject string, data []byte, seen *repositoryCacheDeliveries, recovery bool) {
	envelope, err := listenerwire.DecodeEnvelope(data)
	if err != nil || envelope.Source != "github" || envelope.Topic != subject ||
		subject != listenerwire.GitHubRepositoryCacheSubject {
		return
	}
	var change listenerwire.GitHubRepositoryCacheChange
	if json.Unmarshal([]byte(envelope.Payload), &change) != nil {
		return
	}
	repo, err := ghrepo.Parse("repository cache event", change.Repository)
	if err != nil || seen.duplicate(envelope.SourceEventID) {
		return
	}
	switch {
	case change.Branch != "" && change.RepositoryID == "" && w.roleFiles != nil:
		w.roleFiles.markHead(repo, change.Branch, recovery)
	case change.Branch == "" && w.defaultBranches != nil:
		if id, err := strconv.ParseUint(change.RepositoryID, 10, 64); err == nil && id != 0 {
			w.defaultBranches.mark(repo, id, recovery)
		}
	}
}
