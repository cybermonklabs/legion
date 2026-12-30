//go:build testhooks

package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/deleteflag"
)

type documentDeleteFlagInput struct {
	Value string `json:"value"`
}

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/artifacts/_test/document-delete-flag",
	Caller:      core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:       core.SightDeploymentForAPI,
	Description: "Test hook: replace this process's document delete flag file. Set value to off, on, or project:<KEY>.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).setDocumentDeleteFlag(arg0, arg1)
	},
	TestHook:   true,
	WriteClass: core.ScopeDeploymentForAPI,
	Shape:      core.RouteShape{Status: http.StatusNoContent, Request: documentDeleteFlagInput{}},
})

func (s *server) setDocumentDeleteFlag(w http.ResponseWriter, r *http.Request) {
	path := s.Deps.DocumentDeleteFile
	if path == "" {
		core.WriteError(w, r, apicode.TestHooksOff, "this server has no document delete flag file configured")
		return
	}
	var input documentDeleteFlagInput
	if err := readDocumentDeleteFlagInput(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	value := deleteflag.Parse([]byte(input.Value)).String()
	if value == "invalid" {
		core.WriteError(w, r, apicode.InvalidBody, "value must be off, on, or project:<KEY>")
		return
	}
	if err := replaceDocumentDeleteFlag(path, value); err != nil {
		s.Log().Warn("dispatch: write the document delete test flag", "error", err)
		core.WriteError(w, r, apicode.TestHookFailed, "could not write the document delete flag file")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func readDocumentDeleteFlagInput(r *http.Request, input *documentDeleteFlagInput) error {
	if refusal := core.JsonContentTypeRefusal(r); refusal != nil {
		return refusal
	}
	r.Body = http.MaxBytesReader(core.MaxBytesDiscarder{}, r.Body, core.MaxJSONRequestBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var maxBytes *http.MaxBytesError
		if errors.As(err, &maxBytes) {
			return core.ErrJSONTooLarge
		}
		return core.InvalidJSONBody(err)
	}
	if err := json.Unmarshal(body, input); err != nil {
		return core.InvalidJSONBody(err)
	}
	if refusal := core.UnstorableJSON("", body); refusal != nil {
		return refusal
	}
	return core.RefuseUndeclaredMembers(input, body)
}

func replaceDocumentDeleteFlag(path, value string) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".document-delete-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.WriteString(value)
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(file.Name(), path)
}
