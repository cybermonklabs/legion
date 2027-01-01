//go:build testhooks

package platform

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

type slowWriteInput struct {
	Method       string `json:"method" required:"true"`
	Path         string `json:"path" required:"true"`
	DelayMS      int64  `json:"delay_ms"`
	RefuseNotice bool   `json:"refuse_notice"`
}

type slowWriteArm struct {
	delay        time.Duration
	refuseNotice bool
	released     chan struct{}
}

func (s *Server) armSlowWrite(w http.ResponseWriter, r *http.Request) {
	var input slowWriteInput
	if err := core.DecodeJSONTestHook(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if (input.Method != http.MethodPost && input.Method != http.MethodPatch) || !strings.HasPrefix(input.Path, "/") ||
		input.DelayMS < 0 || input.DelayMS > contracts.IdempotencyRunLimit.Milliseconds() {
		core.WriteError(w, r, apicode.InvalidBody,
			"want {method: POST or PATCH, path: a request path, delay_ms: 0 to disarm, at most the keyed handler's limit}")
		return
	}
	if input.RefuseNotice {
		key, ownPrefix := strings.CutPrefix(input.Path, "/api/v2/issues/")
		key, notice := strings.CutSuffix(key, "/notice-comments")
		if input.Method != http.MethodPost || !ownPrefix || !notice || key == "" || strings.Contains(key, "/") {
			core.WriteError(w, r, apicode.InvalidBody, "refuse_notice takes only POST /api/v2/issues/<key>/notice-comments")
			return
		}
	}
	route := input.Method + " " + input.Path
	s.Hooks.SlowWritesArming.Lock()
	held, armed := s.Hooks.SlowWrites.Load(route)
	if input.DelayMS == 0 && !input.RefuseNotice {
		if armed {
			s.Hooks.SlowWrites.Delete(route)
			close(held.(*slowWriteArm).released)
		}
	} else {
		released := make(chan struct{})
		if armed {
			released = held.(*slowWriteArm).released
		}
		s.Hooks.SlowWrites.Store(route, &slowWriteArm{delay: time.Duration(input.DelayMS) * time.Millisecond, refuseNotice: input.RefuseNotice, released: released})
	}
	s.Hooks.SlowWritesArming.Unlock()
	routing.WriteJSON(w, http.StatusOK, core.TestHookOK{OK: true})
}

func (s *Server) SlowedByTestHook(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		route := r.Method + " " + r.URL.Path
		if held, armed := s.Hooks.SlowWrites.Load(route); armed {
			arm := held.(*slowWriteArm)
			if !s.waitSlowWrite(r.Context(), arm) {
				core.WriteError(w, r, apicode.SlowWriteCutOff,
					"the slow-write test hook's wait was cut off before the handler ran")
				return
			}
			if arm.refuseNotice {
				core.WriteError(w, r, apicode.ActorSessionMismatch, "the slow-write test hook refuses this notice")
				return
			}
		}
		handler(w, r)
	}
}

func (s *Server) waitSlowWrite(ctx context.Context, arm *slowWriteArm) bool {
	timer := s.Clock().NewTimer(arm.delay)
	defer timer.Stop()
	select {
	case <-timer.C():
		return true
	case <-arm.released:
		return true
	case <-ctx.Done():
		return false
	}
}

func SlowWriteLayerCodes() []apicode.Code { return []apicode.Code{apicode.SlowWriteCutOff} }

func (s *Server) Slowed(handler http.HandlerFunc) http.HandlerFunc {
	if !s.Deps.TestHooks.Enabled {
		return handler
	}
	return (&Server{Server: s.Server}).SlowedByTestHook(handler)
}
