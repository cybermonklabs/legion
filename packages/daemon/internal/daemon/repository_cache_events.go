package daemon

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
)

const (
	repositoryCacheEventWindow  = 30 * time.Second
	repositoryCacheRecheckWait  = 3 * time.Second
	repositoryCachePendingLimit = 32
)

type repositoryCacheEvent struct {
	until              time.Time
	sequence           uint64
	previous, expected string
	repository         string
	repositoryID       uint64
	pending            *repositoryCacheTransitions
}

type repositoryCacheTransition struct{ before, after string }

type repositoryCacheTransitions struct{ steps []repositoryCacheTransition }

func (event repositoryCacheEvent) withPending(prior repositoryCacheEvent, now time.Time) repositoryCacheEvent {
	if event.expected == "" {
		return event
	}
	incoming := repositoryCacheTransition{before: event.previous, after: event.expected}
	var steps []repositoryCacheTransition
	if prior.pending != nil && now.Before(prior.until) && prior.repositoryID == event.repositoryID &&
		strings.EqualFold(prior.repository, event.repository) {
		older := prior.pending.steps
		steps = slices.Clone(older[max(0, len(older)-repositoryCachePendingLimit+1):])
	}
	steps = append(steps, incoming)
	event.pending = &repositoryCacheTransitions{steps: steps}
	if len(steps) == 1 {
		return event
	}
	successors := make(map[string]repositoryCacheTransition, len(steps))
	for _, step := range steps {
		if step.before != "" && step.before != step.after {
			successors[step.before] = step
		}
	}
	tip := incoming
	for range steps {
		next, ok := successors[tip.after]
		if !ok {
			event.previous, event.expected = tip.before, tip.after
			return event
		}
		tip = next
	}
	// A cycle can follow a force-push or another change back to an earlier value.
	return event
}

func repositoryCacheTransient(err error) bool {
	var answer *githubrest.Answer
	if errors.As(err, &answer) {
		return answer.Status >= http.StatusInternalServerError
	}
	var networkError net.Error
	return errors.As(err, &networkError)
}

func (event repositoryCacheEvent) settled() repositoryCacheEvent {
	event.expected, event.until, event.pending = "", time.Time{}, nil
	return event
}

func (event repositoryCacheEvent) recheckAt(started, now time.Time, answer string, retried, waitsForNotice bool) time.Time {
	if event.expected != "" {
		if !retried && waitsForNotice {
			return now.Add(repositoryCacheRecheckWait + time.Nanosecond)
		}
		return time.Time{}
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
