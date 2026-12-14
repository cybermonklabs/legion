package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestForwardMergesUsesCallLocalTimeoutAndDecodesAnswers(t *testing.T) {
	const (
		baseSHA  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		fromSHA  = "1111111111111111111111111111111111111111"
		toSHA    = "2222222222222222222222222222222222222222"
		conflict = "3333333333333333333333333333333333333333"
	)

	t.Run("timeout isolation and caller deadline preservation", func(t *testing.T) {
		var deadlines []time.Duration
		transport := BearerTransport(dispatchToken, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			assertBearer(t, r)
			if dl, ok := r.Context().Deadline(); ok {
				deadlines = append(deadlines, time.Until(dl))
			}
			body := `{"kind":"agent"}`
			if strings.HasPrefix(r.URL.Path, "/api/v2/repositories/") {
				body = `{"read":true,"base":"` + baseSHA + `","from":"` + fromSHA + `","to":"` + toSHA + `","forward_merge_only":true,"conflict_merges":[]}`
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     "200 OK",
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    r,
			}, nil
		}))
		client := New("http://dispatch.example", transport)

		if _, err := client.ForwardMerges(context.Background(), "acme/widgets", "main", fromSHA, toSHA); err != nil {
			t.Fatalf("ForwardMerges: %v", err)
		}
		if client.timeout != requestTimeout {
			t.Fatalf("shared HTTPClient.timeout mutated to %v, want %v", client.timeout, requestTimeout)
		}
		shortCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if _, err := client.ForwardMerges(shortCtx, "acme/widgets", "main", fromSHA, toSHA); err != nil {
			t.Fatalf("ForwardMerges with short deadline: %v", err)
		}
		if _, err := client.Whoami(context.Background()); err != nil {
			t.Fatalf("Whoami after ForwardMerges: %v", err)
		}
		if len(deadlines) != 3 {
			t.Fatalf("recorded %d deadlines, want 3", len(deadlines))
		}
		if deadlines[0] < 5*time.Minute || deadlines[0] > forwardMergeTimeout+time.Second {
			t.Fatalf("ForwardMerges deadline = %v, want ~%v", deadlines[0], forwardMergeTimeout)
		}
		if deadlines[1] > 2*time.Second+100*time.Millisecond {
			t.Fatalf("caller shorter deadline = %v, want <= 2s", deadlines[1])
		}
		if deadlines[2] > requestTimeout+time.Second {
			t.Fatalf("ordinary Whoami deadline = %v, want <= %v", deadlines[2], requestTimeout)
		}
	})

	t.Run("decodes both carry rules, not-read and rejects malformed or 404 answers", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			status      int
			reply       string
			want        ForwardMergeAnswer
			wantCarries bool
			wantErr     bool
			want404     bool
		}{
			{
				name:        "a clean merge of the base",
				status:      http.StatusOK,
				reply:       `{"read":true,"base":"` + baseSHA + `","from":"` + fromSHA + `","to":"` + toSHA + `","forward_merge_only":true,"base_merges_only":true,"conflict_merges":[]}`,
				want:        ForwardMergeAnswer{Read: true, Base: baseSHA, From: fromSHA, To: toSHA, ForwardMergeOnly: true, BaseMergesOnly: true, ConflictMerges: []string{}},
				wantCarries: true,
			},
			{
				name:        "a merge of the base that resolved a conflict",
				status:      http.StatusOK,
				reply:       `{"read":true,"base":"` + baseSHA + `","from":"` + fromSHA + `","to":"` + toSHA + `","forward_merge_only":false,"base_merges_only":true,"conflict_merges":["` + conflict + `"]}`,
				want:        ForwardMergeAnswer{Read: true, Base: baseSHA, From: fromSHA, To: toSHA, BaseMergesOnly: true, ConflictMerges: []string{conflict}},
				wantCarries: true,
			},
			{
				name:        "a Dispatch whose answer predates base_merges_only, on a clean merge",
				status:      http.StatusOK,
				reply:       `{"read":true,"base":"` + baseSHA + `","from":"` + fromSHA + `","to":"` + toSHA + `","forward_merge_only":true,"conflict_merges":[]}`,
				want:        ForwardMergeAnswer{Read: true, Base: baseSHA, From: fromSHA, To: toSHA, ForwardMergeOnly: true, ConflictMerges: []string{}},
				wantCarries: true,
			},
			{
				name:   "an ordinary commit among the merges",
				status: http.StatusOK,
				reply:  `{"read":true,"base":"` + baseSHA + `","from":"` + fromSHA + `","to":"` + toSHA + `","forward_merge_only":false,"base_merges_only":false,"conflict_merges":[]}`,
				want:   ForwardMergeAnswer{Read: true, Base: baseSHA, From: fromSHA, To: toSHA, ConflictMerges: []string{}},
			},
			{
				name:   "not read with reason",
				status: http.StatusOK,
				reply:  `{"read":false,"base":"` + baseSHA + `","from":"` + fromSHA + `","to":"` + toSHA + `","forward_merge_only":false,"base_merges_only":false,"conflict_merges":null,"reason":"worker timed out"}`,
				want:   ForwardMergeAnswer{Read: false, Base: baseSHA, From: fromSHA, To: toSHA, Reason: "worker timed out"},
			},
			{
				name:    "malformed read omitting inventory",
				status:  http.StatusOK,
				reply:   `{"read":true,"base":"` + baseSHA + `","from":"` + fromSHA + `","to":"` + toSHA + `","forward_merge_only":true,"conflict_merges":null}`,
				wantErr: true,
			},
			{
				name:    "older Dispatch without route returns 404 Error",
				status:  http.StatusNotFound,
				reply:   `{"code":"NOT_FOUND","error":"no route for GET /api/v2/repositories/acme/widgets/forward-merge"}`,
				wantErr: true,
				want404: true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodGet || r.URL.Path != "/api/v2/repositories/acme/widgets/forward-merge" {
						t.Errorf("request = %s %s, want GET /api/v2/repositories/acme/widgets/forward-merge", r.Method, r.URL.Path)
					}
					if q := r.URL.Query(); q.Get("base") != "main" || q.Get("from") != fromSHA || q.Get("to") != toSHA {
						t.Errorf("query = %v, want base=main from=%s to=%s", q, fromSHA, toSHA)
					}
					assertBearer(t, r)
					writeJSONStatus(t, w, tc.status, json.RawMessage(tc.reply))
				}))
				defer server.Close()

				got, err := New(server.URL, BearerTransport(dispatchToken, nil)).ForwardMerges(context.Background(), "acme/widgets", "main", fromSHA, toSHA)
				if tc.wantErr {
					if err == nil {
						t.Fatalf("ForwardMerges = %+v, nil; want error", got)
					}
					if tc.want404 {
						var refusal *Error
						if !errors.As(err, &refusal) || refusal.Status != http.StatusNotFound {
							t.Fatalf("err = %v, want 404 *Error", err)
						}
					}
					return
				}
				if err != nil || !reflect.DeepEqual(got, tc.want) || got.Carries() != tc.wantCarries {
					t.Fatalf("ForwardMerges = %+v (carries=%t), %v; want %+v (carries=%t)", got, got.Carries(), err, tc.want, tc.wantCarries)
				}
			})
		}
	})
}
