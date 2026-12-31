package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestReadsOneECSTaskARNFromItsOwnMetadata(t *testing.T) {
	const id = "arn:aws:ecs:us-west-2:123456789012:task/example-cluster/cd189a933e5849daa93386466019ab50"
	const metadata = "http://169.254.170.2/v4/fixture-container"
	for _, tc := range []struct {
		name, body, want string
	}{
		{"native cluster ARN", `{"Cluster":"arn:aws:ecs:us-west-2:123456789012:cluster/example-cluster","TaskARN":"` + id + `","Containers":[{"Name":"broker"}]}`, id},
		{"short cluster name", `{"Cluster":"example-cluster","TaskARN":"` + id + `"}`, id},
		{"no task ARN", `{"Cluster":"example-cluster","Containers":[{"TaskARN":"` + id + `"}]}`, ""},
		{"other cluster", `{"Cluster":"other-cluster","TaskARN":"` + id + `"}`, ""},
		{"different account", `{"Cluster":"arn:aws:ecs:us-west-2:012345678901:cluster/example-cluster","TaskARN":"` + id + `"}`, ""},
		{"ambiguous task", `{"Cluster":"example-cluster","TaskARN":"bad","TaskARN":"` + id + `"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.Host != "169.254.170.2" || r.URL.RequestURI() != "/v4/fixture-container/task" {
					t.Errorf("metadata request was %s %s%s", r.Method, r.Host, r.URL.RequestURI())
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(fixture.Close)
			client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				if addr != "169.254.170.2:80" {
					t.Errorf("metadata request dialed %s", addr)
				}
				return (&net.Dialer{}).DialContext(ctx, network, fixture.Listener.Addr().String())
			}}}
			got, err := readECSTaskARN(t.Context(), client, metadata)
			if got != tc.want || (err == nil) != (tc.want != "") {
				t.Errorf("task metadata = %q, %v, want %q", got, err, tc.want)
			}
		})
	}
}
