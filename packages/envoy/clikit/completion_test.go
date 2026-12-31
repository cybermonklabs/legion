package clikit_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func TestCompleteReadStaysInBounds(t *testing.T) {
	var requests atomic.Int32
	var lastQuery atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		lastQuery.Store(r.URL.RawQuery)
		switch r.URL.Path {
		case "/slow":
			select {
			case <-r.Context().Done():
			case <-time.After(10 * time.Second):
			}
		case "/fail":
			http.Error(w, "no", http.StatusInternalServerError)
		case "/moved":
			http.Redirect(w, r, "/names", http.StatusFound)
		default:
			names := make([]string, 30)
			for i := range names {
				names[i] = fmt.Sprintf("name-%02d", i)
			}
			_ = json.NewEncoder(w).Encode(names)
		}
	}))
	defer server.Close()
	decode := func(body []byte) ([]string, error) {
		var names []string
		return names, json.Unmarshal(body, &names)
	}
	complete := func(method, path string) ([]string, time.Duration) {
		request := func(ctx context.Context, prefix string) (*http.Request, error) {
			return http.NewRequestWithContext(ctx, method, server.URL+path+"?prefix="+prefix, nil)
		}
		fn := clikit.CompleteRead(&clikit.Settings{}, &http.Client{}, request, decode)
		cmd := &cobra.Command{}
		cmd.SetContext(context.Background())
		start := time.Now()
		values, directive := fn(cmd, nil, "na")
		if directive != cobra.ShellCompDirectiveNoFileComp {
			t.Errorf("%s %s: directive %v", method, path, directive)
		}
		return values, time.Since(start)
	}
	values, _ := complete(http.MethodGet, "/names")
	if len(values) != 20 || values[0] != "name-00" || lastQuery.Load() != "limit=20&prefix=na" {
		t.Fatalf("candidates = %q, query = %v", values, lastQuery.Load())
	}
	if values, took := complete(http.MethodGet, "/slow"); values != nil || took > 3*time.Second {
		t.Fatalf("slow server: %q after %s, want none within the 2 s bound", values, took)
	}
	if values, _ := complete(http.MethodGet, "/fail"); values != nil {
		t.Fatalf("failed answer: %q", values)
	}
	before := requests.Load()
	if values, _ := complete(http.MethodGet, "/moved"); values != nil || requests.Load() != before+1 {
		t.Fatalf("redirect: %q after %d requests, want none and one request", values, requests.Load()-before)
	}
	before = requests.Load()
	if values, _ := complete(http.MethodPost, "/names"); values != nil || requests.Load() != before {
		t.Fatalf("a write request completed %q with %d requests, want none sent", values, requests.Load()-before)
	}
	if !strings.HasPrefix(server.URL, "http://") {
		t.Fatal(server.URL)
	}
}
