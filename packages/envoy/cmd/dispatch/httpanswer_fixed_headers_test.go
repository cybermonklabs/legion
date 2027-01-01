package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/httpanswer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type filesThatFail struct {
	files.Store
	open func(context.Context) error
}

func (f *filesThatFail) Get(ctx context.Context, _ string) (*files.Object, error) {
	return nil, f.open(ctx)
}

// TestAFixedAnswerCarriesEachHeaderOfAnOrdinaryRefusal asks for one stored file with one personal
// token three times: its store refuses the file, panics, and answers after the read's bound. The
// refusal's headers are the layers' own work, so each must stand on the fixed 500 and the fixed 503
// with the same values, but for those that describe one answer alone.
func TestAFixedAnswerCarriesEachHeaderOfAnOrdinaryRefusal(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedBackfillFile(t, database)
	token := auth.RandomToken("dsp_", 32)
	var file string
	if err := database.Pool.QueryRow(t.Context(), `
		with token as (
			insert into agent_tokens (owner, name, token_hash, prefix, scopes)
			values ('alice', 'fixed answers', sha256(convert_to($1::text, 'UTF8')), substr($1::text, 5, 8), '{person}')
		), emptied as (
			update artifact_versions set content = null
		)
		select id from artifacts where slug = 'notes-bin'`, token).Scan(&file); err != nil {
		t.Fatalf("seed the token and the file's version: %v", err)
	}
	stored := &filesThatFail{}
	fake := clocktest.New(time.Now())
	router := routerFor(t, resolveWith(t, nil), routes.AppContextOptions{Store: database, Files: stored})
	handler := dispatchHandler(router, metrics.New(), database, nil, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{}, nil, nil, "", nil, issuers{}, nil)
	server := newHTTPServer(handler, nil, httpanswer.Options{Clock: fake, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	get := func(path string, open func(context.Context) error) *http.Response {
		stored.open = open
		request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		server.Handler.ServeHTTP(response, request)
		answer := response.Result()
		_ = answer.Body.Close()
		return answer
	}
	ofOneAnswer := []string{"Cache-Control", "Content-Length", "Content-Type", "Retry-After", "Vary"}
	for _, row := range []struct {
		version string
		layers  []string
	}{
		{"v1", []string{"Deprecation", "Dispatch-Caller", "Dispatch-Token-Expires", "Link"}},
		{"v2", []string{"Dispatch-Caller", "Dispatch-Token-Expires", "Link"}},
	} {
		path := "/api/" + row.version + "/artifacts/" + file + "/versions/1"
		refusal := get(path, func(context.Context) error { return errors.New("the store is away") })
		if refusal.StatusCode < http.StatusBadRequest {
			t.Fatalf("GET %s, whose store refuses the file, answered %d, want a refusal", path, refusal.StatusCode)
		}
		for _, name := range row.layers {
			if values := refusal.Header.Values(name); len(values) != 1 {
				t.Fatalf("the refusal of GET %s carries %s %q, want one value", path, name, values)
			}
		}
		for _, fixed := range []struct {
			status int
			open   func(context.Context) error
		}{
			{http.StatusInternalServerError, func(context.Context) error { panic("the store broke") }},
			{http.StatusServiceUnavailable, func(ctx context.Context) error {
				fake.Advance(core.FileOpenReadBound)
				<-ctx.Done()
				return context.Cause(ctx)
			}},
		} {
			answer := get(path, fixed.open)
			if answer.StatusCode != fixed.status {
				t.Errorf("GET %s answered %d, want the fixed %d", path, answer.StatusCode, fixed.status)
			}
			if got := answer.Header.Get("Cache-Control"); got != "no-store" {
				t.Errorf("the fixed %d of GET %s carries Cache-Control %q, want no-store", fixed.status, path, got)
			}
			for name, want := range refusal.Header {
				if got := answer.Header.Values(name); !slices.Contains(ofOneAnswer, name) && !slices.Equal(got, want) {
					t.Errorf("the fixed %d of GET %s carries %s %q, want the refusal's %q", fixed.status, path, name, got, want)
				}
			}
		}
	}
}
