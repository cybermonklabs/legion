package censusfixture

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"testing"
)

func TestHTTPFixtureEnforcesAtomicJobClaimAndUIDDeletion(t *testing.T) {
	fixture, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Close()
	call := func(method, path, body string) int {
		t.Helper()
		request, err := http.NewRequest(method, fixture.BrokerURL+path, bytes.NewBufferString(body))
		if err != nil {
			t.Fatal(err)
		}
		response, err := fixture.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		_, _ = io.Copy(io.Discard, response.Body)
		return response.StatusCode
	}
	path := "/apis/batch/v1/namespaces/census/jobs"
	if code := call("POST", path, `{"metadata":{"name":"nats-census-read"},"spec":{}}`); code != 201 {
		t.Fatalf("first claim HTTP %d", code)
	}
	if code := call("POST", path, `{"metadata":{"name":"nats-census-read"},"spec":{}}`); code != 409 {
		t.Fatalf("competing claim HTTP %d", code)
	}
	if code := call("DELETE", path+"/nats-census-read", `{"preconditions":{"uid":"replaced"},"propagationPolicy":"Foreground"}`); code != 409 {
		t.Fatalf("foreign UID delete HTTP %d", code)
	}
	if code := call("DELETE", path+"/nats-census-read", `{"preconditions":{"uid":"job-1"},"propagationPolicy":"Foreground"}`); code != 200 {
		t.Fatalf("owner UID delete HTTP %d", code)
	}
	if effects := fixture.Effects(); effects.Jobs != 1 || effects.Deletes != 1 {
		t.Fatalf("effects %+v", effects)
	}
}

func TestHTTPFixtureIAMChecksIdentityAndAudience(t *testing.T) {
	fixture, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Close()
	for _, tc := range []struct {
		account, audience, token string
		email                    bool
		want                     int
	}{{fixture.ReaderServiceAccount, fixture.BrokerAudience, "not-a-secret-sts", true, 200}, {fixture.ReaderServiceAccount, "wrong", "not-a-secret-sts", true, 400}, {fixture.ReaderServiceAccount, fixture.BrokerAudience, "not-a-secret-sts", false, 400}, {"foreign@example.iam.gserviceaccount.com", fixture.BrokerAudience, "not-a-secret-sts", true, 403}, {fixture.ReaderServiceAccount, fixture.BrokerAudience, "foreign", true, 403}} {
		body, _ := json.Marshal(map[string]any{"audience": tc.audience, "includeEmail": tc.email})
		request, err := http.NewRequest("POST", "https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/"+tc.account+":generateIdToken", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+tc.token)
		response, err := fixture.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, response.Body)
		response.Body.Close()
		if response.StatusCode != tc.want {
			t.Fatalf("IAM %s email=%t HTTP %d want %d", tc.account, tc.email, response.StatusCode, tc.want)
		}
	}
}
