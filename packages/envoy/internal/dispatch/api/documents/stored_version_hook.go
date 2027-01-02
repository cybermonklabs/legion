//go:build testhooks

package documents

import (
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type storedVersionInput struct {
	Markdown     *string `json:"markdown" required:"true"`
	YjsUpdateV1  []byte  `json:"yjs_update_v1_b64,omitempty"`
	TaskProgress *string `json:"task_progress,omitempty" enum:"counted,uncounted"`
}

type storedVersionAnswer struct {
	Version model.Version `json:"version"`
}

func (s *Server) seedStoredVersion(w http.ResponseWriter, r *http.Request) {
	artifact, err := documentkit.Of(s.Server).LoadArtifactRowForRequest(r.Context(), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if artifact.Kind != "doc" {
		core.WriteError(w, r, apicode.NotDocument, "artifact is not a document")
		return
	}
	var input storedVersionInput
	if err := core.DecodeJSONTestHook(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if input.Markdown == nil {
		core.WriteError(w, r, apicode.InvalidBody,
			`want {markdown: the text the version stores, yjs_update_v1_b64: a document's whole Yjs state in base64, or absent, task_progress: "counted", "uncounted", or absent}`)
		return
	}
	progress := docs.SeedCounted
	if input.TaskProgress != nil {
		progress = docs.SeedTaskProgress(*input.TaskProgress)
	}
	var answer storedVersionAnswer
	_, err = s.Deps.Docs.SeedStoredVersionForTest(r.Context(), artifact.ID, *input.Markdown, input.YjsUpdateV1, progress, func(tx pgx.Tx, version model.Version) error {
		answer.Version = version
		return core.HandOver(w, r, tx, core.WriteAnswer{Status: http.StatusOK, Body: answer})
	})
	switch {
	case errors.Is(err, docs.ErrSeedMarkdownUncounted), errors.Is(err, docs.ErrSeedTreeRefused), errors.Is(err, docs.ErrSeedTaskProgress):
		core.WriteError(w, r, apicode.InvalidBody, err.Error())
	case errors.Is(err, docs.ErrSeedTreeOverContent):
		core.WriteError(w, r, apicode.PreconditionFailed, err.Error())
	case err != nil:
		s.WriteHandlerError(w, r, err)
	default:
		routing.WriteJSON(w, http.StatusOK, answer)
	}
}
