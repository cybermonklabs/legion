//go:build testhooks

package documents

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
)

type versionPassHookAnswer struct {
	Documents int `json:"documents"`
	Changed   int `json:"changed"`
	Repointed int `json:"repointed"`
	Skipped   int `json:"skipped"`
	Failed    int `json:"failed"`
}

func noLiveProcessWaited(context.Context, versions.Querier) ([]string, error) { return nil, nil }

func (s *Server) runVersionPassHook(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	pool := s.Deps.Store.Pool
	var answer versionPassHookAnswer
	var failed []string
	for {
		report, err := versions.Pass(ctx, pool, noLiveProcessWaited, store.ExecLockWait, docs.TryLockDocumentRoom, versions.DefaultPassLimits, s.Log())
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		answer.Documents += report.Documents
		answer.Changed += report.Changed
		answer.Repointed += report.Repointed
		answer.Skipped += report.Skipped
		answer.Failed += report.Failed
		failed = append(failed, report.FailedArtifacts...)
		swept, err := versions.SweepFinished(ctx, pool)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if report.OwedLeft == 0 && swept {
			routing.WriteJSON(w, http.StatusOK, answer)
			return
		}
		if report.Changed == 0 && report.Documents == 0 && report.SweepMarked == 0 {
			core.WriteError(w, r, apicode.InternalError, fmt.Sprintf(
				"the version pass stopped with work left (owed documents: %d, sweep finished: %t); the documents its calls failed: %s",
				report.OwedLeft, swept, cmp.Or(strings.Join(failed, ", "), "none")))
			return
		}
	}
}
