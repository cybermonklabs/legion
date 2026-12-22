package api

import (
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
)

type newIssueLabelSettings struct {
	Label string `json:"label"`
}

type newIssueSettings struct {
	Label   string `json:"label"`
	Session string `json:"session"`
}

func newIssueLabelFrom(label string) (string, bool) {
	label = strings.TrimSpace(label)
	return label, itemblocks.Units16(label) <= contracts.IssueLabelMax
}

// The browser tests override the deployment setting without restarting Dispatch.
func (s *server) configuredNewIssueLabel() string {
	if label := s.newIssueOverride.Load(); label != nil {
		return *label
	}
	return s.deps.NewIssueLabel
}

func (s *server) getNewIssueSettings(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	WriteJSON(w, http.StatusOK, newIssueLabelSettings{Label: s.configuredNewIssueLabel()})
}

func (s *server) getNewIssueSettingsV1(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	// An already-open dashboard attempts a route and a send unless it sees an empty session.
	WriteJSON(w, http.StatusOK, newIssueSettings{Label: s.configuredNewIssueLabel()})
}

// The request and response use distinct types so OpenAPI can infer required fields
// for each direction independently.
type newIssueSettingsInput struct {
	Label string `json:"label" required:"true"`
}

// setNewIssueSettings overrides the label on this process. Only test servers mount it.
func (s *server) setNewIssueSettings(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	var input newIssueSettingsInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	label, valid := newIssueLabelFrom(input.Label)
	if !valid {
		writeError(w, r, apicode.InvalidBody,
			"label must be a label an issue may carry, or empty for none")
		return
	}
	s.newIssueOverride.Store(&label)
	WriteJSON(w, http.StatusOK, newIssueLabelSettings{Label: label})
}
