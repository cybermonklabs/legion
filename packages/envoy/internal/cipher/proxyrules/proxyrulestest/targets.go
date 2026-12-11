// packages/envoy/internal/cipher/proxyrules/proxyrulestest/targets.go
// The stand-ins of the services a judged grant's target is on (R12), beside GitHub's (github.go)
// and the Azure Resource Manager's (stands.go): Google's Compute Engine and BigQuery, and
// Tailscale's API. Each of them, and the GitHub and Azure stands, keeps a receipt of each call it
// answered as done (Receipt), which is how a check reads which resource a call reached, apart
// from what the airlock's own lines say it carried.
package proxyrulestest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

// Receipt is one call a stand answered as done: the route it took the call for, the resources
// the call reached - a GitHub repository as owner/name, an Azure resource group as its
// subscription and its name, a Google project, a Tailscale device, and each resource a call's body
// named that the stand read, such as a BigQuery job's destinationTable's project - and the status
// it answered. The JSON names are those cmd/dev-proxy-stands' receipts route answers.
type Receipt struct {
	Route     string   `json:"route"`
	Resources []string `json:"resources"`
	Status    int      `json:"status"`
}

// receipts is a stand's receipts, in the order it answered them, under a lock of its own since a
// stand answers several callers at once.
type receipts struct {
	mu   sync.Mutex
	list []Receipt
}

func (r *receipts) add(route string, status int, resources ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.list = append(r.list, Receipt{Route: route, Resources: append([]string{}, resources...), Status: status})
}

// Receipts is every call the stand answered as done, in order, as a copy of its own, and the empty
// list, never nil, for a stand that answered none.
func (r *receipts) Receipts() []Receipt {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Receipt{}, r.list...)
}

// writeJSON writes body as the answer, with status.
func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=UTF-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// GoogleAPIStand is Google's APIs a google-project target is on: Compute Engine's reads under a
// project, GET and HEAD under /compute/v1/projects/{p}, answered with the resource the path names,
// and BigQuery's jobs.insert, POST /bigquery/v2/projects/{p}/jobs, answered with a done job of
// that project. A jobs.insert's receipt names the path's project, which the job bills, and the
// project of each destinationTable its body names, which it writes: the call the airlock refuses
// under a target, since its path does not fix what it writes. It leaves every other request to the
// service's own body.
type GoogleAPIStand struct {
	receipts
	jobs atomic.Int64
}

// NewGoogleAPIStand builds one. Install it with Service.AnswerWith(stand.Answer).
func NewGoogleAPIStand() *GoogleAPIStand { return &GoogleAPIStand{} }

// Answer is Google's answer to those routes, and false for every other request.
func (g *GoogleAPIStand) Answer(w http.ResponseWriter, _ *http.Request, seen Request) bool {
	segs := strings.Split(seen.Path, "/")
	switch {
	case (seen.Method == http.MethodGet || seen.Method == http.MethodHead) && len(segs) >= 5 &&
		segs[0] == "" && segs[1] == "compute" && segs[2] == "v1" && segs[3] == "projects" && segs[4] != "":
		project := segs[4]
		writeJSON(w, http.StatusOK, map[string]any{
			"kind": "compute#resource", "id": "projects/" + project,
			"selfLink": "https://compute.googleapis.com" + seen.Path, "items": []any{},
		})
		g.add("compute.get", http.StatusOK, project)
	case seen.Method == http.MethodPost && len(segs) == 6 &&
		segs[0] == "" && segs[1] == "bigquery" && segs[2] == "v2" && segs[3] == "projects" && segs[4] != "" && segs[5] == "jobs":
		project := segs[4]
		var job struct {
			Configuration map[string]struct {
				DestinationTable *struct {
					ProjectID string `json:"projectId"`
				} `json:"destinationTable"`
			} `json:"configuration"`
		}
		_ = json.Unmarshal([]byte(seen.Body), &job)
		resources := []string{project}
		for _, kind := range []string{"query", "load", "copy"} {
			if table := job.Configuration[kind].DestinationTable; table != nil && table.ProjectID != "" && !slices.Contains(resources, table.ProjectID) {
				resources = append(resources, table.ProjectID)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"kind":         "bigquery#job",
			"jobReference": map[string]string{"projectId": project, "jobId": fmt.Sprintf("stand-in-job-%d", g.jobs.Add(1))},
			"status":       map[string]string{"state": "DONE"},
		})
		g.add("bigquery.jobs.insert", http.StatusOK, resources...)
	default:
		return false
	}
	return true
}

// TailscaleStand is Tailscale's API a tailscale-device target is on: GET /api/v2/device/{id},
// answered with that device, as Tailscale answers it. It leaves every other request to the
// service's own body.
type TailscaleStand struct {
	receipts
}

// NewTailscaleStand builds one. Install it with Service.AnswerWith(stand.Answer).
func NewTailscaleStand() *TailscaleStand { return &TailscaleStand{} }

// Answer is Tailscale's answer to a device's read, and false for every other request.
func (s *TailscaleStand) Answer(w http.ResponseWriter, _ *http.Request, seen Request) bool {
	segs := strings.Split(seen.Path, "/")
	if seen.Method != http.MethodGet || len(segs) != 5 || segs[0] != "" || segs[1] != "api" || segs[2] != "v2" || segs[3] != "device" || segs[4] == "" {
		return false
	}
	device := segs[4]
	writeJSON(w, http.StatusOK, map[string]any{
		"id": device, "nodeId": "n" + device, "name": device + ".stand-in.example",
		"addresses": []string{"100.64.0.1"}, "authorized": true,
	})
	s.add("device.get", http.StatusOK, device)
	return true
}
