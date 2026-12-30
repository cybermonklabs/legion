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

// repositoryCacheSpan bounds when a kept value was the repository's state: at some instant from lo
// through hi. GitHub can answer a read from before a change for up to repositoryCacheEventWindow, so
// a read holds from that long before it started until it returned; a value a GitHub event named
// holds at the event's time.
type repositoryCacheSpan struct{ lo, hi time.Time }

func repositoryCacheReadSpan(started, returned time.Time) repositoryCacheSpan {
	return repositoryCacheSpan{lo: started.Add(-repositoryCacheEventWindow), hi: returned}
}

func repositoryCacheEventSpan(at time.Time) repositoryCacheSpan {
	return repositoryCacheSpan{lo: at, hi: at}
}

// supersededBy reports whether a change GitHub made at `at` replaces the value kept over s. same
// says the value is the change's own, and movedFrom that it is the value the change moved from. A
// value read after the change by more than GitHub's lag stays, as does one that GitHub answered
// while the change was happening and that is neither of the change's values: it can be newer.
func (s repositoryCacheSpan) supersededBy(at time.Time, same, movedFrom bool) bool {
	switch {
	case same || !at.After(s.lo):
		return false
	case movedFrom:
		return true
	default:
		return at.After(s.hi)
	}
}

// repositoryCacheChange is when a GitHub event changed a value, by GitHub's clock where the webhook
// says it and by the listener's receipt where not; received orders two changes at one time. until
// is when this daemon forgets the change.
type repositoryCacheChange struct {
	at       time.Time
	received time.Time
	until    time.Time
}

func (c repositoryCacheChange) after(other repositoryCacheChange) bool {
	return c.at.After(other.at) || c.at.Equal(other.at) && c.received.After(other.received)
}

func (c repositoryCacheChange) forgotten(cutoff time.Time) bool {
	return !cutoff.Before(c.until)
}

func pruneRepositoryCacheChanges[Key comparable, Change interface{ forgotten(time.Time) bool }](changes map[Key]Change, cutoff time.Time) {
	maps.DeleteFunc(changes, func(_ Key, change Change) bool { return change.forgotten(cutoff) })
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

// repositoryCacheNotice is one notice on the cache subject: a push of branch, or a rename, transfer
// or default branch edit of the repository with GitHub ID id.
type repositoryCacheNotice struct {
	repo     ghrepo.Repository
	branch   string
	id       uint64
	delivery string
	issued   time.Time
}

func decodeRepositoryCacheNotice(subject string, data []byte) (repositoryCacheNotice, bool) {
	envelope, err := listenerwire.DecodeEnvelope(data)
	if err != nil || envelope.Source != "github" || envelope.Topic != subject ||
		subject != listenerwire.GitHubRepositoryCacheSubject {
		return repositoryCacheNotice{}, false
	}
	var change listenerwire.GitHubRepositoryCacheChange
	if json.Unmarshal([]byte(envelope.Payload), &change) != nil {
		return repositoryCacheNotice{}, false
	}
	repo, err := ghrepo.Parse("repository cache event", change.Repository)
	if err != nil {
		return repositoryCacheNotice{}, false
	}
	notice := repositoryCacheNotice{repo: repo, delivery: envelope.SourceEventID, issued: time.UnixMilli(envelope.IssuedAt)}
	switch {
	case change.Branch != "" && change.RepositoryID == "":
		notice.branch = change.Branch
	case change.Branch == "":
		id, err := strconv.ParseUint(change.RepositoryID, 10, 64)
		if err != nil || id == 0 {
			return repositoryCacheNotice{}, false
		}
		notice.id = id
	default:
		return repositoryCacheNotice{}, false
	}
	return notice, true
}

// repositoryCacheEvent takes a live notice: the entry it names is due for a GitHub read, and where
// the daemon kept the entry it asks Dispatch for the value the notice is about.
func (w *workflowRuntime) repositoryCacheEvent(msg *nats.Msg) {
	notice, ok := decodeRepositoryCacheNotice(msg.Subject, msg.Data)
	if !ok {
		return
	}
	facts := w.repositoryCacheFacts()
	switch {
	case notice.branch != "" && w.roleFiles != nil:
		held := facts != nil && w.roleFiles.holdsHead(notice.repo, notice.branch)
		w.roleFiles.invalidateHead(notice.repo, notice.branch)
		if held {
			facts.learn(notice)
		}
	case notice.id != 0 && w.defaultBranches != nil:
		held := facts != nil && w.defaultBranches.holds(notice.repo, notice.id)
		w.defaultBranches.invalidate(notice.repo, notice.id)
		if held {
			facts.learn(notice)
		}
	}
}

// repositoryCacheRetained takes a notice from the project's durable consumer, which can be one the
// live subscription missed. It leaves the entry's expiry alone and asks Dispatch for the value.
func (w *workflowRuntime) repositoryCacheRetained(subject string, data []byte) {
	facts := w.repositoryCacheFacts()
	notice, ok := decodeRepositoryCacheNotice(subject, data)
	if facts == nil || !ok {
		return
	}
	if notice.branch != "" && w.roleFiles != nil && w.roleFiles.holdsHead(notice.repo, notice.branch) ||
		notice.id != 0 && w.defaultBranches != nil && w.defaultBranches.holds(notice.repo, notice.id) {
		facts.learn(notice)
	}
}
