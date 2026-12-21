package ghselect

import (
	"encoding/json"
	"net/http"
)

const noRepositoryRemedy = "This request names no repository, so Cipher chooses no App for it. Name a GitHub profile for it: `agent-secrets <PROFILE>=GH_TOKEN -- gh …`"

// Refusal is the selection's HTTP response body. The route supplies its code.
type Refusal struct {
	Code         string   `json:"code"`
	Reason       string   `json:"reason"`
	Policies     []string `json:"policies"`
	Apps         []string `json:"apps,omitempty"`
	Repositories []string `json:"repositories"`
	RequestType  []string `json:"request_type"`
	Revision     int64    `json:"revision,string"`
	Remedy       string   `json:"remedy,omitempty"`
}

func (r *Refusal) Error() string { return "Cipher selected no GitHub App: " + r.Reason }

func (r Refusal) MarshalJSON() ([]byte, error) {
	type wire Refusal
	if r.Code == "" {
		r.Code = "GITHUB_APP_NOT_SELECTED"
	}
	if r.Policies == nil {
		r.Policies = []string{}
	}
	if r.Repositories == nil {
		r.Repositories = []string{}
	}
	if r.RequestType == nil {
		r.RequestType = []string{}
	}
	if r.Reason != "several" {
		r.Apps = nil
	}
	if r.Reason != "invalid-request" || len(r.Repositories) != 0 {
		r.Remedy = ""
	}
	return json.Marshal(wire(r))
}

func (r *Refusal) WriteHTTP(w http.ResponseWriter, code string) {
	body := *r
	body.Code = code
	writeForbidden(w, body)
}

// FixedRefusal is a refusal by a fixed rule, before the selection.
type FixedRefusal struct {
	Code   string
	Reason string
}

func (r *FixedRefusal) Error() string {
	return "a restricted member cannot use a GitHub App credential"
}

func (r *FixedRefusal) WriteHTTP(w http.ResponseWriter) {
	writeForbidden(w, struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}{Code: r.Code, Error: r.Error()})
}

func writeForbidden(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(body)
}
