package catchup

import (
	"context"
	"log/slog"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsversion"
)

// The line each run of the hub check logs, the verdict it logs for one that passes, and the line
// the collection logs for a pass it does not start while the replica may take no work (mayWork).
const (
	hubCheckLine    = "catch-up's hub check"
	hubCheckPasses  = "passes"
	passSkippedLine = "catch-up starts no collection pass while it serves nothing"
)

// hubCheck is the replica's hub check: the shared hub check (bus.HubGate) of the connections
// the replica holds open, and what its gate was made over. A gate keeps the verdict of a connection
// while it stays on the server it read, so the check makes the gate again at each connection event,
// and so reads anew the server a reconnect or a new dial reaches, whatever its server ID. One check
// runs at a time, the one whose entry turn holds.
type hubCheck struct {
	turn    chan struct{}
	gate    *bus.HubGate
	refused atomic.Bool
	// pinned is the pinned client the gate checks, nil while none stands, and storeChanged and
	// answerChanged the connection events of the storage and answering clients the gate was made
	// before.
	pinned                      *bus.Client
	storeChanged, answerChanged <-chan struct{}
}

// checkHub asks the hub check whether the replica may serve, and reports whether it passes: the
// gate's verdict over the storage and answering connections, and over the pinned connection while
// one stands, since a pinned connection that has closed leaves the check until its new dial. A
// refusal, natsversion.ErrHubUnread among them, stops the replica serving (servingHubCheck), and a
// check that passes lets it serve again. Each run that reads the servers again, at a connection
// event, logs each connection's build and the verdict. A check that ctx ended before it could read,
// or while another check ran, answers the verdict in force.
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
	fresh := s.hub.gate == nil || s.hub.pinned != pinned || happened(s.hub.storeChanged) || happened(s.hub.answerChanged)
	if fresh {
		s.hub.storeChanged, s.hub.answerChanged, s.hub.pinned = store.ConnectionChanged(), answer.ConnectionChanged(), pinned
		if pinned != nil {
			s.hub.gate = s.hubGate(natsversion.ServiceCatchUp, pinned, store, answer)
		} else {
			s.hub.gate = s.hubGate(natsversion.ServiceCatchUp, store, answer)
		}
	}
	err := s.hub.gate.Serving(ctx)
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
		s.logHubCheck(ctx, []hubConnection{{"pinned", pinned}, {"storage", store}, {"answering", answer}}, err)
	}
	return err == nil
}

// hubConnection is one connection the hub check reads, by the name its log gives it; a nil client
// is one the check did not read.
type hubConnection struct {
	kind   string
	client *bus.Client
}

// logHubCheck logs a run of the hub check: the version and git_commit each connection's server
// named, as the gate read them, or why none could be read, and the verdict. It reads no server
// that is not connected now, since the gate's own read has waited for each.
func (s *Service) logHubCheck(ctx context.Context, connections []hubConnection, verdict error) {
	now, cancel := context.WithCancel(ctx)
	cancel()
	attrs := make([]any, 0, 2*len(connections)+2)
	for _, c := range connections {
		if c.client == nil {
			continue
		}
		build, err := c.client.HubBuild(now)
		if err != nil {
			attrs = append(attrs, slog.Group(c.kind, "error", err.Error()))
			continue
		}
		attrs = append(attrs, slog.Group(c.kind, "version", build.Version, "git_commit", build.GitCommit))
	}
	if verdict != nil {
		s.logger.Warn(hubCheckLine, append(attrs, "verdict", verdict.Error())...)
		return
	}
	s.logger.Info(hubCheckLine, append(attrs, "verdict", hubCheckPasses)...)
}

// watchHub checks the hub again (checkHub) once client, the storage or the answering client, is
// connected again after a connection event, until ctx ends, so a replica that takes no request
// meanwhile still stops serving on a server the check refuses.
func (s *Service) watchHub(ctx context.Context, client *bus.Client) {
	for {
		changed := client.ConnectionChanged()
		select {
		case <-changed:
		case <-ctx.Done():
			return
		}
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
