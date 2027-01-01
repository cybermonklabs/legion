package api

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/github"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

const socketsGauge = "envoy_dispatch_sockets"

func (s *server) registerInstruments(registry *metrics.Registry) {
	if registry == nil {
		return
	}
	s.GitHubSnippetWaitSeconds = github.RegisterSnippetWaitSeconds(registry)
	registry.NewGaugeSetFunc(socketsGauge,
		"Open WebSocket connections by kind: live, the GET /ws/live sockets from their upgrade to their close, a refused one waiting for its page's close reply included; document, the document sockets from their upgrade to their close, a refused one included",
		s.openSockets)
	s.EventRelay.Count(registry)
}

func (s *server) openSockets() []metrics.GaugeSample {
	samples := []metrics.GaugeSample{{Labels: [][2]string{{"kind", "live"}}, Value: s.UpgradedLiveSockets.Load()}}
	if documents, ok := s.Deps.Docs.(interface{ DocumentSockets() int64 }); ok {
		samples = append(samples, metrics.GaugeSample{Labels: [][2]string{{"kind", "document"}}, Value: documents.DocumentSockets()})
	}
	return samples
}
