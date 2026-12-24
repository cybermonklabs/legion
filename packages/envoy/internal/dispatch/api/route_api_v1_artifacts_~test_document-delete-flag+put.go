package api

import (
	"net/http"
	"os"
	"path/filepath"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/deleteflag"
)

type documentDeleteFlagInput struct {
	Value string `json:"value"`
}

var _ = declareRoute(routeDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/artifacts/_test/document-delete-flag",
	Auth:        authAny,
	Sight:       sightDeployment,
	Description: "Test hook: replace this process's document delete flag file. Set value to off, on, or project:<KEY>.",
	Handler:     (*server).setDocumentDeleteFlag,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusNoContent, Request: documentDeleteFlagInput{}},
})

func (s *server) setDocumentDeleteFlag(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	path := s.deps.DocumentDeleteFile
	if path == "" {
		writeError(w, r, apicode.TestHooksOff, "this server has no document delete flag file configured")
		return
	}
	var input documentDeleteFlagInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	value := deleteflag.Parse([]byte(input.Value)).String()
	if value == "invalid" {
		writeError(w, r, apicode.InvalidBody, "value must be off, on, or project:<KEY>")
		return
	}
	if err := replaceDocumentDeleteFlag(path, value); err != nil {
		s.log().Warn("dispatch: write the document delete test flag", "error", err)
		writeError(w, r, apicode.TestHookFailed, "could not write the document delete flag file")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func replaceDocumentDeleteFlag(path, value string) error {
	// A concurrent reader must not see a partially written flag.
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
