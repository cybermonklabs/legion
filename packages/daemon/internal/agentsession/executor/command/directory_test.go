package command

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

type directoryRecorder struct {
	Commander
	runs atomic.Int32
}

func (c *directoryRecorder) Run(context.Context, Run) error {
	c.runs.Add(1)
	return nil
}

func (*directoryRecorder) Reconcile(context.Context, Reconcile) (Reconciliation, error) {
	return Reconciliation{Missing: []string{"lost"}}, nil
}

func TestTheDirectoryKeepsAClientUntilItFails(t *testing.T) {
	ctx := t.Context()
	var a, b directoryRecorder
	serve := func(c Commander) *httptest.Server {
		h, err := Handler(c, "tok")
		if err != nil {
			t.Fatal(err)
		}
		s := httptest.NewServer(h)
		t.Cleanup(s.Close)
		return s
	}
	first, second := serve(&a), serve(&b)
	url := first.URL
	lookups := 0
	d := NewDirectory(func(_ context.Context, id string) (sessionlog.Executor, error) {
		lookups++
		return sessionlog.Executor{ID: id, URL: url, Token: "tok"}, nil
	}, first.Client())
	c, err := d.Cached(ctx, "exec")
	if err != nil {
		t.Fatal(err)
	}
	if again, err := d.Cached(ctx, "exec"); err != nil || again != c || lookups != 1 {
		t.Fatalf("second Cached: same client %t, %v, %d lookups; want same client, no error, one lookup", again == c, err, lookups)
	}
	if err := c.Run(ctx, Run{}); err != nil || a.runs.Load() != 1 {
		t.Fatalf("Run through first client: %v, server A ran %d calls", err, a.runs.Load())
	}
	first.Close()
	if err := c.Run(ctx, Run{}); !errors.Is(err, ErrUnreachable) {
		t.Fatalf("Run after closing A: %v; want ErrUnreachable", err)
	}
	url = second.URL
	c, err = d.Cached(ctx, "exec")
	if err != nil || lookups != 2 {
		t.Fatalf("Cached after closing A: %v, %d lookups; want no error, two lookups", err, lookups)
	}
	if err := c.Run(ctx, Run{}); err != nil || b.runs.Load() != 1 {
		t.Fatalf("Run through replacement client: %v, server B ran %d calls", err, b.runs.Load())
	}
}

func TestTheDirectoryRebuildsAClientWhenTheTokenChanges(t *testing.T) {
	ctx := t.Context()
	var c directoryRecorder
	one, err := Handler(&c, "one")
	if err != nil {
		t.Fatal(err)
	}
	two, err := Handler(&c, "two")
	if err != nil {
		t.Fatal(err)
	}
	var rotated atomic.Bool
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rotated.Load() {
			two.ServeHTTP(w, r)
			return
		}
		one.ServeHTTP(w, r)
	}))
	defer s.Close()
	lookups := 0
	d := NewDirectory(func(_ context.Context, id string) (sessionlog.Executor, error) {
		lookups++
		token := "one"
		if rotated.Load() {
			token = "two"
		}
		return sessionlog.Executor{ID: id, URL: s.URL, Token: token}, nil
	}, s.Client())
	old, err := d.Cached(ctx, "exec")
	if err != nil {
		t.Fatal(err)
	}
	rotated.Store(true)
	current, err := d.Current(ctx, "exec")
	if err != nil {
		t.Fatal(err)
	}
	if err := old.Run(ctx, Run{}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("Run with the old token: %v; want ErrUnauthorized", err)
	}
	if got, err := current.Reconcile(ctx, Reconcile{}); err != nil || len(got.Missing) != 1 || got.Missing[0] != "lost" {
		t.Fatalf("Reconcile with the new token: %+v, %v; want call lost marked missing", got, err)
	}
	if got, err := d.Cached(ctx, "exec"); err != nil || got != current || lookups != 2 {
		t.Fatalf("Cached after the old client failed: same as Current %t, %v, %d lookups; want same client, no error, two lookups", got == current, err, lookups)
	}
	rotated.Store(false)
	if err := current.Kill(ctx, Kill{}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("Kill with a retired token: %v; want ErrUnauthorized", err)
	}
	replacement, err := d.Cached(ctx, "exec")
	if err != nil || lookups != 3 {
		t.Fatalf("Cached after unauthorized: %v, %d lookups; want a third lookup and no error", err, lookups)
	}
	if err := replacement.Run(ctx, Run{}); err != nil {
		t.Fatalf("Run through replacement client: %v", err)
	}
}

// The Directory drops the client of an executor no command used for its idle time, at the next
// lookup, and keeps one in use. Control: a Directory that keeps every client it built holds the
// idle executor's client after another lookup.
func TestTheDirectoryDropsAnIdleClient(t *testing.T) {
	t.Parallel()
	d := NewDirectory(func(_ context.Context, id string) (sessionlog.Executor, error) {
		return sessionlog.Executor{ID: id, URL: "http://127.0.0.1:1", Token: "tok"}, nil
	}, nil)
	d.idle = 50 * time.Millisecond
	for _, id := range []string{"retired", "busy"} {
		if _, err := d.Cached(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	for range 3 {
		time.Sleep(30 * time.Millisecond)
		if _, err := d.Cached(t.Context(), "busy"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Cached(t.Context(), "new"); err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, kept := d.clients["retired"]; kept || d.clients["busy"] == nil || d.clients["new"] == nil {
		t.Fatalf("the Directory keeps %v; want busy and new, and not the idle retired", d.clients)
	}
}
