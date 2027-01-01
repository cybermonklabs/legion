package codegraphbases

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync/atomic"

	"cloud.google.com/go/storage"
	"google.golang.org/api/option"
	googlehttp "google.golang.org/api/transport/http"
)

// MaxStoreRequests bounds one object read: the successful responses its reopens may
// use, and the attempts of a metadata read, a listing page or a bucket role marker read.
const MaxStoreRequests = 3

// ErrStoreRequestLimit means an object read got its limit of successful responses
// without finishing, as when the store ends each response early.
var ErrStoreRequestLimit = errors.New("object read request limit reached")

type storeRequestBudget struct{}

// LimitStoreRequests gives one object read a response budget: through a client from
// NewClient, the read and all its reopens and retries accept at most a few successful
// responses, and the next request fails with ErrStoreRequestLimit without being sent.
// Error responses and transport failures do not spend the budget; the client's retry
// policy and the caller's deadline still bound them.
func LimitStoreRequests(ctx context.Context) context.Context {
	budget := new(atomic.Int32)
	budget.Store(MaxStoreRequests)
	return context.WithValue(ctx, storeRequestBudget{}, budget)
}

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
	budget, limited := req.Context().Value(storeRequestBudget{}).(*atomic.Int32)
	if limited && budget.Load() <= 0 {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, fmt.Errorf("%w: %d responses did not finish the read", ErrStoreRequestLimit, MaxStoreRequests)
	}
	res, err := t.next.RoundTrip(req)
	if err != nil || res.StatusCode < 200 || res.StatusCode >= 300 {
		return res, err
	}
	if limited {
		budget.Add(-1)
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
