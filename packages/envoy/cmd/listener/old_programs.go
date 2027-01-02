package main

import (
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/listener/answer"
	"github.com/sjawhar/envoy/internal/listener/callers"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/refusal"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	subscribeRoute = "/v1/interests/subscribe"

	oldProgramsMetric = "envoy_listener_old_programs_total"

	oldProgramRefusal = "this agent's Envoy plugin is too old: it registers with the Envoy listener, which no longer delivers messages. " +
		"In Oh My Pi, install pi-envoy " + nativeRelease + " or newer and restart the agent. " +
		"In Claude Code and Codex, the program envoy-agent beside the agent receives its messages"

	nativeRelease = "49.0.0"
)

type oldPrograms struct {
	asked  *metrics.Counter
	logger *logging.Logger
}

func newOldPrograms(met *metrics.Registry, logger *logging.Logger) *oldPrograms {
	asked := met.NewCounter(oldProgramsMetric, "Registrations of programs too old to receive messages, each refused with the release to install")
	asked.Declare()
	return &oldPrograms{asked: asked, logger: logger}
}

func (o *oldPrograms) ahead(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != subscribeRoute {
			next.ServeHTTP(w, r)
			return
		}
		o.asked.Inc()
		o.logger.Warn("listener: refused the registration of a program too old to receive messages",
			slog.String("remote", callers.Peer(r)), slog.String("user_agent", callers.Text(r.UserAgent())))
		answer.JSON(w, http.StatusConflict, listenerwire.APIError{Code: refusal.PathTooOld.String(), Error: oldProgramRefusal})
	})
}
