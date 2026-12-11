// packages/envoy/internal/cipher/proxyrules/proxyrulestest/targets_test.go
//
// The stand-ins of the services a judged grant's target is on (targets.go, and the GitHub and
// Azure stands' routes for it) answer as those services do and leave a receipt of each call they
// answered as done, naming the resource it reached.
package proxyrulestest

import (
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

// standCall makes one call of method to path on service, with body where one is given and the
// credential in Authorization where one is given, and answers its status and body.
func standCall(t *testing.T, service *Service, method, path, credential, body string) (int, string) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	request, err := http.NewRequestWithContext(t.Context(), method, service.URL()+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	if credential != "" {
		request.Header.Set("Authorization", "Bearer "+credential)
	}
	answer, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer answer.Body.Close()
	read, err := io.ReadAll(answer.Body)
	if err != nil {
		t.Fatal(err)
	}
	return answer.StatusCode, string(read)
}

// TestTheGitHubStandTakesALoginOnEachRepositoryOfItsAccount: a login token of GitHubOptions.Logins
// reaches every repository of its account, so the stand writes with it on o/a and on o/b alike -
// a commit status, a review, an invitation of a collaborator and an issue comment - and answers
// POST /graphql to it, leaving a receipt of each naming the repository it wrote to; it answers a
// repository of another account 404 and a credential it does not know 401, leaving no receipt.
func TestTheGitHubStandTakesALoginOnEachRepositoryOfItsAccount(t *testing.T) {
	const login = "ghl_standin_login_of_o"
	service := newService(t, ServiceOptions{Plain: true})
	stand := NewGitHubStand(GitHubOptions{Logins: map[string]string{login: "o"}})
	service.AnswerWith(stand.Answer)
	for _, row := range []struct {
		method, path, credential, body string
		status                         int
	}{
		{http.MethodPost, "/repos/o/a/statuses/" + GitHubCommitSHA, login, `{"state":"success","context":"ci"}`, http.StatusCreated},
		{http.MethodPost, "/repos/o/b/pulls/7/reviews", login, `{"event":"APPROVE"}`, http.StatusOK},
		{http.MethodPut, "/repos/o/b/collaborators/ada", login, "", http.StatusCreated},
		{http.MethodPost, "/repos/o/a/issues/3/comments", login, `{"body":"done"}`, http.StatusCreated},
		{http.MethodPost, "/graphql", login, `{"query":"mutation { addComment }"}`, http.StatusOK},
		{http.MethodGet, "/repos/o/b", login, "", http.StatusOK},
		{http.MethodPost, "/repos/z/a/issues/3/comments", login, `{"body":"done"}`, http.StatusNotFound},
		{http.MethodPost, "/repos/o/a/issues/3/comments", "ghl_nobody", `{"body":"done"}`, http.StatusUnauthorized},
		{http.MethodPost, "/graphql", "ghl_nobody", `{"query":"{ viewer { login } }"}`, http.StatusUnauthorized},
	} {
		if status, body := standCall(t, service, row.method, row.path, row.credential, row.body); status != row.status {
			t.Errorf("%s %s with %s = %d %q; want %d", row.method, row.path, row.credential, status, body, row.status)
		}
	}
	want := []Receipt{
		{Route: "statuses", Resources: []string{"o/a"}, Status: http.StatusCreated},
		{Route: "reviews", Resources: []string{"o/b"}, Status: http.StatusOK},
		{Route: "collaborators", Resources: []string{"o/b"}, Status: http.StatusCreated},
		{Route: "comments", Resources: []string{"o/a"}, Status: http.StatusCreated},
		{Route: "graphql", Resources: []string{"o"}, Status: http.StatusOK},
	}
	if got := stand.Receipts(); !reflect.DeepEqual(got, want) {
		t.Errorf("receipts = %+v; want %+v", got, want)
	}
}

// TestTheGoogleAPIStandAnswersComputeReadsAndJobsInsert: the Google API stand answers a Compute
// Engine read under a project and BigQuery's jobs.insert, whose receipt names the path's project
// and its destinationTable's, and leaves every other request to the service's own body.
func TestTheGoogleAPIStandAnswersComputeReadsAndJobsInsert(t *testing.T) {
	service := newService(t, ServiceOptions{Plain: true, Body: "the service's own body"})
	stand := NewGoogleAPIStand()
	service.AnswerWith(stand.Answer)
	if status, body := standCall(t, service, http.MethodGet, "/compute/v1/projects/p-a/zones", "", ""); status != http.StatusOK || !strings.Contains(body, `"projects/p-a"`) {
		t.Errorf("GET a Compute read of p-a = %d %q; want 200 naming projects/p-a", status, body)
	}
	insert := `{"configuration":{"query":{"query":"select 1","destinationTable":{"projectId":"p-b","datasetId":"d","tableId":"t"}}}}`
	if status, body := standCall(t, service, http.MethodPost, "/bigquery/v2/projects/p-a/jobs", "", insert); status != http.StatusOK || !strings.Contains(body, `"projectId":"p-a"`) {
		t.Errorf("POST jobs.insert on p-a = %d %q; want 200 and a job of p-a", status, body)
	}
	if _, body := standCall(t, service, http.MethodPost, "/compute/v1/projects/p-a/zones/z/instances", "", "{}"); !strings.Contains(body, "the service's own body") {
		t.Errorf("a Compute insert = %q; want the service's own body, since the stand answers reads alone", body)
	}
	want := []Receipt{
		{Route: "compute.get", Resources: []string{"p-a"}, Status: http.StatusOK},
		{Route: "bigquery.jobs.insert", Resources: []string{"p-a", "p-b"}, Status: http.StatusOK},
	}
	if got := stand.Receipts(); !reflect.DeepEqual(got, want) {
		t.Errorf("receipts = %+v; want %+v", got, want)
	}
}

// TestTheAzureResourceStandAnswersReadsUnderAResourceGroup: the Azure resource stand answers a GET
// of a resource group, and of anything under one, leaving a receipt naming the group in lower
// case, as Azure compares it; its subscription reads leave none.
func TestTheAzureResourceStandAnswersReadsUnderAResourceGroup(t *testing.T) {
	service := newService(t, ServiceOptions{Plain: true})
	stand := NewAzureResourceStand(AzureResourceOptions{})
	service.AnswerWith(stand.Answer)
	group := "/subscriptions/" + stand.Subscription() + "/resourceGroups/RG-A"
	if status, body := standCall(t, service, http.MethodGet, group, "", ""); status != http.StatusOK || !strings.Contains(body, `"name":"RG-A"`) {
		t.Errorf("GET %s = %d %q; want 200 and the group", group, status, body)
	}
	if status, body := standCall(t, service, http.MethodGet, group+"/providers/Microsoft.Compute/virtualMachines", "", ""); status != http.StatusOK || !strings.Contains(body, `"value":[]`) {
		t.Errorf("GET under %s = %d %q; want 200 and an empty list", group, status, body)
	}
	if status, _ := standCall(t, service, http.MethodGet, "/subscriptions/"+stand.Subscription()+"/resourcegroups", "", ""); status != http.StatusOK {
		t.Errorf("GET the subscription's groups = %d; want 200", status)
	}
	want := []Receipt{
		{Route: "resource-group.get", Resources: []string{stand.Subscription() + "/rg-a"}, Status: http.StatusOK},
		{Route: "resource-group.get", Resources: []string{stand.Subscription() + "/rg-a"}, Status: http.StatusOK},
	}
	if got := stand.Receipts(); !reflect.DeepEqual(got, want) {
		t.Errorf("receipts = %+v; want %+v", got, want)
	}
}

// TestTheTailscaleStandAnswersADevice: the Tailscale stand answers GET /api/v2/device/{id} with
// that device and a receipt naming it, and leaves every other request to the service's own body.
func TestTheTailscaleStandAnswersADevice(t *testing.T) {
	service := newService(t, ServiceOptions{Plain: true, Body: "the service's own body"})
	stand := NewTailscaleStand()
	service.AnswerWith(stand.Answer)
	if status, body := standCall(t, service, http.MethodGet, "/api/v2/device/d-a", "", ""); status != http.StatusOK || !strings.Contains(body, `"id":"d-a"`) {
		t.Errorf("GET device d-a = %d %q; want 200 and the device", status, body)
	}
	if _, body := standCall(t, service, http.MethodPost, "/api/v2/device/d-a/tags", "", `{"tags":["tag:x"]}`); !strings.Contains(body, "the service's own body") {
		t.Errorf("POST a device's tags = %q; want the service's own body", body)
	}
	want := []Receipt{{Route: "device.get", Resources: []string{"d-a"}, Status: http.StatusOK}}
	if got := stand.Receipts(); !reflect.DeepEqual(got, want) {
		t.Errorf("receipts = %+v; want %+v", got, want)
	}
}
