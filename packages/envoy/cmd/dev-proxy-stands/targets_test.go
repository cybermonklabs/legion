// packages/envoy/cmd/dev-proxy-stands/targets_test.go
//
// The stands a judged grant's target is on (R12), as this command serves them: the GitHub stand
// takes the login token the report names for an account on each repository of that account, and
// the GitHub, Resource Manager, google-api and tailscale stands each serve their receipts at the
// route the report names.
package main

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
)

// TestTheTargetStandsServeTheirReceipts: the report names a login token of each installed
// account, which the github-tls stand takes on two repositories of that account; a Compute Engine
// read under a project at google-api, a device read at tailscale and a resource group read at the
// microsoft stand's Resource Manager are each answered; and each of those stands' receipts route
// answers the receipt of each call, naming the resource it reached. A stand that keeps none has no
// receipts route in the report.
func TestTheTargetStandsServeTheirReceipts(t *testing.T) {
	t.Parallel()
	out := startStands(t, "--dir", t.TempDir(), "--installation", "o=7")
	login := out.GitHubLogins["o"]
	if login == "" || len(out.GitHubLogins) != 1 {
		t.Fatalf("the report names the logins %v; want one of the account o", out.GitHubLogins)
	}
	client := trustingTheStands(t, out.CACertFile)
	for _, c := range []struct {
		stand, method, path, token string
		want                       int
	}{
		{standGitHubTLS, http.MethodPost, "/repos/o/a/statuses/" + out.GitHubCommitSHA, login, http.StatusCreated},
		{standGitHubTLS, http.MethodPost, "/repos/o/b/issues/1/comments", login, http.StatusCreated},
		{standGoogleAPI, http.MethodGet, "/compute/v1/projects/p-a/zones", "", http.StatusOK},
		{standTailscale, http.MethodGet, "/api/v2/device/d-a", "", http.StatusOK},
		{standMicrosoft, http.MethodGet, "/subscriptions/s/resourceGroups/rg-a", "", http.StatusOK},
	} {
		if status, body := callGitHub(t, client, out.Stands[c.stand].URL, c.method, c.path, c.token); status != c.want {
			t.Errorf("%s %s at the %s stand answered %d %s; want %d", c.method, c.path, c.stand, status, body, c.want)
		}
	}
	for stand, want := range map[string][]proxyrulestest.Receipt{
		standGitHubTLS: {
			{Route: "statuses", Resources: []string{"o/a"}, Status: http.StatusCreated},
			{Route: "comments", Resources: []string{"o/b"}, Status: http.StatusCreated},
		},
		standGoogleAPI: {{Route: "compute.get", Resources: []string{"p-a"}, Status: http.StatusOK}},
		standTailscale: {{Route: "device.get", Resources: []string{"d-a"}, Status: http.StatusOK}},
		standMicrosoft: {{Route: "resource-group.get", Resources: []string{"s/rg-a"}, Status: http.StatusOK}},
	} {
		url := out.Stands[stand].Receipts
		if url != out.RecordsURL+"/receipts/"+stand {
			t.Errorf("the %s stand's receipts route is %q; want it on the recording server", stand, url)
			continue
		}
		var got []proxyrulestest.Receipt
		getJSON(t, url, &got)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("the %s stand's receipts = %+v; want %+v", stand, got, want)
		}
	}
	if receipts := out.Stands[standS].Receipts; receipts != "" {
		t.Errorf("the s stand's receipts route is %q; want none, since it keeps no receipt", receipts)
	}
}
