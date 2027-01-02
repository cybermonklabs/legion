//go:build testhooks

package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
)

func (s *server) forgetDatabase(w http.ResponseWriter, r *http.Request) {
	s.RunTestHookEverywhere(w, r, core.TestHookCall{Hook: core.HookForgetDatabase})
}
