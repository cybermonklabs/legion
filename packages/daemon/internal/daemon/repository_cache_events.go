package daemon

import (
	"encoding/json"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

const (
	repositoryCacheEventWindow    = 30 * time.Second
	repositoryCacheRecheckWait    = 3 * time.Second
	repositoryCacheUnresolvedWait = 5 * time.Minute
	deletedRepositoryHead         = "0000000000000000000000000000000000000000"
)

type repositoryCacheEvent struct {
	until              time.Time
	sequence           uint64
	previous, expected string
	repository         string
	repositoryID       uint64
	confirmed          string
}

func (event repositoryCacheEvent) keepSuccessor(prior repositoryCacheEvent) repositoryCacheEvent {
	successor := prior.expected
	if successor == "" {
		successor = prior.confirmed
	}
	if successor != "" && event.expected != "" && event.expected != successor &&
		event.expected == prior.previous && event.previous != "" && event.previous != successor &&
		event.repositoryID == prior.repositoryID && strings.EqualFold(event.repository, prior.repository) {
		event.expected, event.previous = successor, prior.previous
	}
	return event
}

func (event repositoryCacheEvent) recheckAt(started, now time.Time, answer string, retried bool) time.Time {
	if event.expected != "" {
		if answer == event.expected {
			return time.Time{}
		}
		if retried {
			return now.Add(repositoryCacheUnresolvedWait)
		}
		return now.Add(repositoryCacheRecheckWait + time.Nanosecond)
	}
	if !started.Before(event.until) || event.previous != "" && event.previous != answer {
		return time.Time{}
	}
	if retried {
		return event.until
	}
	return now.Add(repositoryCacheRecheckWait)
}

func (event repositoryCacheEvent) reportUnresolved(log *slog.Logger, repo, branch, answer string, at time.Time) {
	if log != nil {
		log.Warn("GitHub repository cache hint remains unresolved", "repository", repo, "ref", branch,
			"sequence", event.sequence, "expected", event.expected, "answer", answer, "eligible_at", at)
	}
}

func (w *workflowRuntime) repositoryCacheEvent(subject string, data []byte, sequence uint64, seen *repositoryCacheDeliveries) {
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
	event := repositoryCacheEvent{sequence: sequence, previous: change.Before}
	switch {
	case change.Branch != "" && change.RepositoryID == "" && w.roleFiles != nil:
		event.expected = change.After
		w.roleFiles.invalidateHead(repo, change.Branch, event)
	case change.Branch == "" && w.defaultBranches != nil:
		if id, err := strconv.ParseUint(change.RepositoryID, 10, 64); err == nil && id != 0 {
			event.expected, event.repository, event.repositoryID = change.DefaultBranch, repo.String(), id
			w.defaultBranches.invalidate(repo, id, event)
		}
	}
}

const repositoryCacheDeliveriesKept = 4096

type repositoryCacheDeliveries struct {
	ids   map[string]struct{}
	order []string
	next  int
}

func (d *repositoryCacheDeliveries) duplicate(id string) bool {
	if id == "" {
		return false
	}
	if _, ok := d.ids[id]; ok {
		return true
	}
	if d.ids == nil {
		d.ids = make(map[string]struct{}, repositoryCacheDeliveriesKept)
	}
	if len(d.order) < repositoryCacheDeliveriesKept {
		d.order = append(d.order, id)
	} else {
		delete(d.ids, d.order[d.next])
		d.order[d.next] = id
		d.next = (d.next + 1) % len(d.order)
	}
	d.ids[id] = struct{}{}
	return false
}
