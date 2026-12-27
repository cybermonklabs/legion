package catchup

import (
	"context"
	"log/slog"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsversion"
)

const (
	hubCheckLine    = "catch-up's hub check"
	hubCheckPasses  = "passes"
	passSkippedLine = "catch-up starts no collection pass while it serves nothing"
)

type hubCheck struct {
	turn                        chan struct{}
	gate                        *bus.HubGate
	refused                     atomic.Bool
	pinned                      *bus.Client
	storeChanged, answerChanged <-chan struct{}
}

func (s *Service) checkHub(ctx context.Context) bool {
	select {
	case s.hub.turn <- struct{}{}:
	case <-ctx.Done():
		return s.causeHolds(servingHubCheck)
	}
	defer func() { <-s.hub.turn }()
	s.mu.Lock()
	store, answer, pinned := s.store, s.answer, s.pinnedClient
	s.mu.Unlock()
	if store == nil || answer == nil {
		return false
	}
	if pinned != nil && !pinned.Connected() {
		pinned = nil
	}
	connections := [3]hubConnection{{kind: "pinned"}, {kind: "storage"}, {kind: "answering"}}
	var fresh bool
	var reads []hubConnection
	var err error
	for {
		fresh = s.hub.gate == nil || s.hub.pinned != pinned || happened(s.hub.storeChanged) || happened(s.hub.answerChanged)
		if fresh {
			s.hub.storeChanged, s.hub.answerChanged, s.hub.pinned = store.ConnectionChanged(), answer.ConnectionChanged(), pinned
			if pinned != nil {
				s.hub.gate = s.hubGate(natsversion.ServiceCatchUp, pinned, store, answer)
			} else {
				s.hub.gate = s.hubGate(natsversion.ServiceCatchUp, store, answer)
			}
		}
		reads = connections[:]
		if pinned == nil {
			reads = reads[1:]
		}
		err = s.hub.gate.ServingWithBuilds(ctx, func(i int, build natsversion.HubBuild, err error) {
			reads[i].build, reads[i].err = build, err
		})
		if err == nil || pinned == nil || ctx.Err() != nil || !pinEnded(ctx, pinned) {
			break
		}
		pinned = nil
	}
	if err != nil && ctx.Err() != nil {
		s.hub.gate = nil
		return s.causeHolds(servingHubCheck)
	}
	held := s.causeHolds(servingHubCheck)
	reason := ""
	if err != nil {
		reason = err.Error()
	}
	s.hub.refused.Store(err != nil)
	s.setServing(servingHubCheck, err == nil, reason)
	if fresh || held != (err == nil) {
		s.logHubCheck(reads, err)
	}
	return err == nil
}

// pinEnded reports whether pinned, which never reconnects, has ended. nats.go closes a socket
// before it tells the client, so a pin that the gate refused as closed can still read as connected:
// HubBuild answers at once for a socket that stands, and for a closed one once the client was told.
func pinEnded(ctx context.Context, pinned *bus.Client) bool {
	if pinned.Connected() {
		_, _ = pinned.HubBuild(ctx)
	}
	return !pinned.Connected()
}

type hubConnection struct {
	kind  string
	build natsversion.HubBuild
	err   error
}

func (s *Service) logHubCheck(connections []hubConnection, verdict error) {
	attrs := make([]any, 0, 2*len(connections)+2)
	for _, c := range connections {
		if c.err != nil {
			attrs = append(attrs, slog.Group(c.kind, "error", c.err.Error()))
			continue
		}
		attrs = append(attrs, slog.Group(c.kind, "version", c.build.Version, "git_commit", c.build.GitCommit))
	}
	if verdict != nil {
		s.logger.Warn(hubCheckLine, append(attrs, "verdict", verdict.Error())...)
		return
	}
	s.logger.Info(hubCheckLine, append(attrs, "verdict", hubCheckPasses)...)
}

func (s *Service) watchHub(ctx context.Context, client *bus.Client) {
	changed := client.ConnectionChanged()
	for {
		select {
		case <-changed:
		case <-ctx.Done():
			return
		}
		changed = client.ConnectionChanged()
		if client.Connected() {
			s.checkHub(ctx)
		}
	}
}

// mayWork reports whether the replica may take work now: the hub check passes (checkHub) and it
// serves. It is asked before the replica takes a request from its queue, answers on an endpoint
// or starts a collection pass.
func (s *Service) mayWork(ctx context.Context) bool {
	return s.checkHub(ctx) && s.serving()
}

// happened reports whether changed, a client's connection-event channel, has closed.
func happened(changed <-chan struct{}) bool {
	select {
	case <-changed:
		return true
	default:
		return false
	}
}
