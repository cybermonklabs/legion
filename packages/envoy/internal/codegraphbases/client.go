package codegraphbases

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"

	"cloud.google.com/go/storage"
	"google.golang.org/api/option"
	googlehttp "google.golang.org/api/transport/http"
)

// NewClient creates a Cloud Storage client that checks the response generation on pinned media reads.
func NewClient(ctx context.Context, options ...option.ClientOption) (*storage.Client, error) {
	endpoint := "https://storage.googleapis.com/storage/v1/"
	defaults := []option.ClientOption{option.WithScopes(storage.ScopeFullControl)}
	if emulator := os.Getenv("STORAGE_EMULATOR_HOST"); emulator != "" {
		if !strings.Contains(emulator, "://") {
			emulator = "http://" + emulator
		}
		endpoint = strings.TrimRight(emulator, "/") + "/storage/v1/"
		defaults = []option.ClientOption{option.WithoutAuthentication()}
	}
	defaults = append(defaults, option.WithEndpoint(endpoint))
	httpClient, endpoint, err := googlehttp.NewClient(ctx, append(defaults, options...)...)
	if err != nil {
		return nil, err
	}
	transport := httpClient.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	checked := *httpClient
	checked.Transport = generationTransport{next: transport}
	return storage.NewClient(ctx, option.WithEndpoint(endpoint), option.WithHTTPClient(&checked), storage.WithJSONReads())
}

type generationTransport struct {
	next http.RoundTripper
}

func (t generationTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := t.next.RoundTrip(req)
	if err != nil || res.StatusCode < 200 || res.StatusCode >= 300 {
		return res, err
	}
	query := req.URL.Query()
	expected := query.Get("generation")
	if req.Method == http.MethodGet && query.Get("alt") == "media" && expected != "" {
		if actual := res.Header.Get("X-Goog-Generation"); actual != expected {
			_ = res.Body.Close()
			return nil, fmt.Errorf("%w: media response generation %q, expected %s", ErrObjectIntegrity, actual, expected)
		}
	}
	return res, nil
}
