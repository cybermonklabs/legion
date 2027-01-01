package codegraphbases

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"

	"cloud.google.com/go/storage"
	"google.golang.org/api/option"
	googlehttp "google.golang.org/api/transport/http"
)

// MaxStoreRequests bounds one object read: the successful responses its reopens may
// use without the progress that LimitStoreRequests describes, and the attempts of each
// request of a manifest or database read, a metadata read, a listing page or a bucket
// role marker read.
const MaxStoreRequests = 3

// ErrStoreRequestLimit means an object read got its limit of successful responses
// without finishing, as when the store ends each response early.
var ErrStoreRequestLimit = errors.New("object read request limit reached")

const storeProgressRefill = 1 << 20

type storeRequestBudget struct{}

type storeReadBudget struct {
	responses atomic.Int32
	reached   atomic.Int64
}

func (b *storeReadBudget) reach(offset int64) {
	for {
		reached := b.reached.Load()
		if offset <= reached || b.reached.CompareAndSwap(reached, offset) {
			return
		}
	}
}

// LimitStoreRequests gives one object read a response budget: through a client from
// NewClient, the read and all its reopens and retries accept at most a few successful
// responses, and the next request fails with ErrStoreRequestLimit without being sent.
// Error responses and transport failures do not spend the budget; the client's retry
// policy and the caller's deadline still bound them. A response that delivers at least
// 1 MiB of object bytes past the furthest byte that the read's earlier responses
// delivered gives its place in the budget back, so a long download that breaks now and
// then still finishes, and a read that makes less progress than that still ends.
func LimitStoreRequests(ctx context.Context) context.Context {
	budget := new(storeReadBudget)
	budget.responses.Store(MaxStoreRequests)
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
	budget, limited := req.Context().Value(storeRequestBudget{}).(*storeReadBudget)
	if limited && budget.responses.Load() <= 0 {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, fmt.Errorf("%w: %d responses each delivered less than %d MiB of new object bytes", ErrStoreRequestLimit, MaxStoreRequests, storeProgressRefill>>20)
	}
	res, err := t.next.RoundTrip(req)
	if err != nil || res.StatusCode < 200 || res.StatusCode >= 300 {
		return res, err
	}
	if limited {
		budget.responses.Add(-1)
		offset := responseOffset(res)
		res.Body = &progressBody{ReadCloser: res.Body, budget: budget, offset: offset, from: max(offset, budget.reached.Load())}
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

func responseOffset(res *http.Response) int64 {
	if res.StatusCode != http.StatusPartialContent {
		return 0
	}
	first, _, _ := strings.Cut(strings.TrimPrefix(res.Header.Get("Content-Range"), "bytes "), "-")
	offset, err := strconv.ParseInt(first, 10, 64)
	if err != nil || offset < 0 {
		return 0
	}
	return offset
}

type progressBody struct {
	io.ReadCloser
	budget       *storeReadBudget
	offset, from int64
	refilled     bool
}

func (b *progressBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.offset += int64(n)
	b.budget.reach(b.offset)
	if !b.refilled && b.offset-b.from >= storeProgressRefill {
		b.refilled = true
		b.budget.responses.Add(1)
	}
	return n, err
}
