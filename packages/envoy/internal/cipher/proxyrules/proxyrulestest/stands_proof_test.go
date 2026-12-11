package proxyrulestest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestModelStandPerKeyRepliesFailuresAndBarriers(t *testing.T) {
	t.Parallel()
	stand := NewModelStand(ModelOptions{
		Answer: ModelAnswer{
			Text: `{"verdict":"grant","purpose":"ordinary","reason":"default"}`,
			PerKey: map[string]ModelKeyAnswer{
				"KEY_FAIL": {Status: http.StatusServiceUnavailable, Text: "unavailable"},
				"KEY_HELD": {Text: `{"verdict":"deny","purpose":"ordinary","reason":"held-key"}`, Barrier: "hold-k2"},
			},
		},
	})
	svc, err := NewService(ServiceOptions{Plain: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	svc.AnswerWith(stand.Answer)

	// callKey sends one model call naming keys and answers its status and body. It answers a
	// failure as its error rather than failing t, since the barrier row calls it on a goroutine of
	// its own.
	callKey := func(ctx context.Context, keys ...string) (int, string, error) {
		items := make([]map[string]string, 0, len(keys))
		for _, k := range keys {
			items = append(items, map[string]string{"name": k, "guidance": "grant " + k})
		}
		userJSON, err := json.Marshal(map[string]any{"keys": items, "reason": "check"})
		if err != nil {
			return 0, "", err
		}
		body, err := json.Marshal(map[string]any{
			"model": "m", "max_tokens": 1024, "stream": true,
			"messages": []map[string]any{{"role": "user", "content": string(userJSON)}},
		})
		if err != nil {
			return 0, "", err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, svc.URL()+"/v1/messages", strings.NewReader(string(body)))
		if err != nil {
			return 0, "", err
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, "", err
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			return resp.StatusCode, "", fmt.Errorf("read the answer's body: %w", err)
		}
		return resp.StatusCode, string(raw), nil
	}

	// Default key and combined multi-key call both use the top-level reply.
	if code, body, err := callKey(testwait.Context(t), "KEY_OK"); err != nil || code != http.StatusOK || !strings.Contains(body, "default") {
		t.Fatalf("KEY_OK = %d %q, %v; want 200 default", code, body, err)
	}
	if code, body, err := callKey(testwait.Context(t), "KEY_OK", "KEY_HELD"); err != nil || code != http.StatusOK || !strings.Contains(body, "default") {
		t.Fatalf("combined call = %d %q, %v; want 200 default", code, body, err)
	}
	// Per-key HTTP failure status.
	if code, body, err := callKey(testwait.Context(t), "KEY_FAIL"); err != nil || code != http.StatusServiceUnavailable || !strings.Contains(body, "unavailable") {
		t.Fatalf("KEY_FAIL = %d %q, %v; want 503 unavailable", code, body, err)
	}
	// Per-key barrier holds until released.
	type heldResult struct {
		code int
		body string
		err  error
	}
	done := make(chan heldResult, 1)
	go func() {
		code, body, err := callKey(testwait.Context(t), "KEY_HELD")
		done <- heldResult{code, body, err}
	}()
	testwait.Until(t, "KEY_HELD waiting at barrier", func() (struct{}, bool) {
		st := stand.Barriers().Status("hold-k2")
		return struct{}{}, st.Waiting == 1 && st.Arrivals == 1 && !st.Released
	})
	stand.Barriers().Release("hold-k2")
	got := testwait.Receive(t, "KEY_HELD response after release", done)
	if got.err != nil || got.code != http.StatusOK || !strings.Contains(got.body, "held-key") {
		t.Fatalf("KEY_HELD = %d %q, %v; want 200 held-key", got.code, got.body, got.err)
	}
}

func TestDispatchAndDirectoryStandsAreMutable(t *testing.T) {
	t.Parallel()
	dispatch := NewDispatchStand(DispatchOptions{
		Projects: map[string]DispatchProject{
			"PRIV": {Visibility: "private", Owner: "owner@example.test", VisibleBy: map[string]bool{"owner@example.test": true}},
		},
		People: map[string]DispatchPerson{
			"owner@example.test": {MemberKind: "full"},
		},
	})
	dispatchSvc, err := NewService(ServiceOptions{Plain: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(dispatchSvc.Close)
	dispatchSvc.AnswerWith(dispatch.Answer)

	getAuth := func(rawURL string) (int, string) {
		req, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, rawURL, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer test-token")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read the answer's body: %v", err)
		}
		return resp.StatusCode, string(raw)
	}

	if code, body := getAuth(dispatchSvc.URL() + "/api/v1/access/projects/PRIV?person=owner@example.test"); code != http.StatusOK || !strings.Contains(body, `"visible":true`) {
		t.Fatalf("visible project = %d %s", code, body)
	}
	dispatch.SetProjects(map[string]DispatchProject{
		"PRIV": {Visibility: "private", Owner: "owner@example.test", VisibleBy: map[string]bool{"owner@example.test": false}},
	})
	if code, body := getAuth(dispatchSvc.URL() + "/api/v1/access/projects/PRIV?person=owner@example.test"); code != http.StatusOK || !strings.Contains(body, `"visible":false`) {
		t.Fatalf("denied project = %d %s", code, body)
	}
	dispatch.SetAccessFailStatus(http.StatusServiceUnavailable)
	if code, _ := getAuth(dispatchSvc.URL() + "/api/v1/access/projects/PRIV?person=owner@example.test"); code != http.StatusServiceUnavailable {
		t.Fatalf("failing project access = %d; want 503", code)
	}

	dir := NewDirectoryStand(DirectoryOptions{
		Groups: map[string][]string{"ops@example.test": {"alice@example.test"}},
	})
	dirSvc, err := NewService(ServiceOptions{Plain: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(dirSvc.Close)
	dirSvc.AnswerWith(dir.Answer)

	groupURL := dirSvc.URL() + "/admin/directory/v1/groups/" + url.PathEscape("ops@example.test") + "/members"
	if code, body := getAuth(groupURL); code != http.StatusOK || !strings.Contains(body, "alice@example.test") {
		t.Fatalf("directory read = %d %s", code, body)
	}
	dir.SetFailStatus(http.StatusServiceUnavailable)
	if code, _ := getAuth(groupURL); code != http.StatusServiceUnavailable {
		t.Fatalf("failing directory = %d; want 503", code)
	}
}

func TestGoogleStandMintBarrierHoldsUntilReleased(t *testing.T) {
	t.Parallel()
	google := NewGoogleStand(GoogleOptions{})
	google.SetBarrier("mint-hold")
	svc, err := NewService(ServiceOptions{Plain: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	svc.AnswerWith(google.Answer)

	done := make(chan int, 1)
	go func() {
		form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"rt-1"}}
		req, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, svc.URL()+"/token", strings.NewReader(form.Encode()))
		if err != nil {
			t.Error(err)
			done <- 0
			return
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Error(err)
			done <- 0
			return
		}
		defer resp.Body.Close()
		done <- resp.StatusCode
	}()
	testwait.Until(t, "google mint waiting at barrier", func() (struct{}, bool) {
		return struct{}{}, google.Barriers().Status("mint-hold").Waiting == 1
	})
	google.Barriers().Release("mint-hold")
	if code := testwait.Receive(t, "google mint status", done); code != http.StatusOK {
		t.Fatalf("google mint = %d; want 200", code)
	}
}
