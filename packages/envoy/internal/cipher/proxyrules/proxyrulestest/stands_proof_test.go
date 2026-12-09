package proxyrulestest

import (
	"context"
	"encoding/json"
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

	callKey := func(ctx context.Context, keys ...string) (int, string) {
		items := make([]map[string]string, 0, len(keys))
		for _, k := range keys {
			items = append(items, map[string]string{"name": k, "guidance": "grant " + k})
		}
		userJSON, _ := json.Marshal(map[string]any{"keys": items, "reason": "check"})
		body, _ := json.Marshal(map[string]any{
			"model": "m", "max_tokens": 1024, "stream": true,
			"messages": []map[string]any{{"role": "user", "content": string(userJSON)}},
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, svc.URL()+"/v1/messages", strings.NewReader(string(body)))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(raw)
	}

	// Default key and combined multi-key call both use the top-level reply.
	if code, body := callKey(testwait.Context(t), "KEY_OK"); code != http.StatusOK || !strings.Contains(body, "default") {
		t.Fatalf("KEY_OK = %d %q; want 200 default", code, body)
	}
	if code, body := callKey(testwait.Context(t), "KEY_OK", "KEY_HELD"); code != http.StatusOK || !strings.Contains(body, "default") {
		t.Fatalf("combined call = %d %q; want 200 default", code, body)
	}
	// Per-key HTTP failure status.
	if code, body := callKey(testwait.Context(t), "KEY_FAIL"); code != http.StatusServiceUnavailable || !strings.Contains(body, "unavailable") {
		t.Fatalf("KEY_FAIL = %d %q; want 503 unavailable", code, body)
	}
	// Per-key barrier holds until released.
	type heldResult struct {
		code int
		body string
	}
	done := make(chan heldResult, 1)
	go func() {
		code, body := callKey(testwait.Context(t), "KEY_HELD")
		done <- heldResult{code, body}
	}()
	testwait.Until(t, "KEY_HELD waiting at barrier", func() (struct{}, bool) {
		st := stand.Barriers().Status("hold-k2")
		return struct{}{}, st.Waiting == 1 && st.Arrivals == 1 && !st.Released
	})
	stand.Barriers().Release("hold-k2")
	got := testwait.Receive(t, "KEY_HELD response after release", done)
	if got.code != http.StatusOK || !strings.Contains(got.body, "held-key") {
		t.Fatalf("KEY_HELD = %d %q; want 200 held-key", got.code, got.body)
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
		raw, _ := io.ReadAll(resp.Body)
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
