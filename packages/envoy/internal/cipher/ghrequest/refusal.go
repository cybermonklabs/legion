package ghrequest

import (
	"encoding/json"
	"net/http"
)

// Refusal is the decision's HTTP response body. The route supplies its code.
type Refusal struct {
	Code         string   `json:"code"`
	Reason       string   `json:"reason"`
	Policies     []string `json:"policies"`
	Repositories []string `json:"repositories"`
	RequestType  []string `json:"request_type"`
	Revision     int64    `json:"revision,string"`
}

func (r *Refusal) Error() string { return "Cipher refused the GitHub request: " + r.Reason }

func (r Refusal) MarshalJSON() ([]byte, error) {
	type wire Refusal
	if r.Code == "" {
		r.Code = "GITHUB_REQUEST_NOT_ALLOWED"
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
	return json.Marshal(wire(r))
}

func (r *Refusal) WriteHTTP(w http.ResponseWriter, code string) {
	body := *r
	body.Code = code
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(body)
}
