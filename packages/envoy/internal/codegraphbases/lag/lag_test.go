package lag

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const (
	lagRepo   = "github.com/example/widgets"
	lagRepoID = 101
	lagBranch = "release/main"
	lagPath   = "/repositories/101/"
	base      = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	merged    = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	head      = "cccccccccccccccccccccccccccccccccccccccc"
	fork      = "dddddddddddddddddddddddddddddddddddddddd"
)

var lagAt = time.Date(2026, 4, 15, 12, 0, 0, 0, time.UTC)

type activityRow struct {
	Ref       string    `json:"ref"`
	Kind      string    `json:"activity_type"`
	Before    string    `json:"before"`
	After     string    `json:"after"`
	Timestamp time.Time `json:"timestamp"`
}

func update(kind, before, after string, age time.Duration) activityRow {
	return activityRow{"refs/heads/" + lagBranch, kind, before, after, lagAt.Add(-age)}
}

func lagTestClient(t *testing.T, token string, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/example/widgets" {
			checkLagRequest(t, r, token)
			writeLagJSON(t, w, map[string]int64{"id": lagRepoID})
			return
		}
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	return NewClientForURL(token, server.URL+"/")
}

func checkLagRequest(t *testing.T, r *http.Request, token string) {
	t.Helper()
	wantAuth := ""
	if token != "" {
		wantAuth = "Bearer " + token
	}
	if r.Method != http.MethodGet || r.Header.Get("Authorization") != wantAuth {
		t.Errorf("unexpected method or authorization for %s", r.URL)
	}
	if r.URL.Path == lagPath+"activity" {
		q := r.URL.Query()
		if q.Get("ref") != "refs/heads/"+lagBranch || q.Get("direction") != "desc" || q.Has("activity_type") || q.Has("time_period") {
			t.Errorf("activity query = %s, want all ref updates in descending order", q)
		}
	}
}

func writeLagJSON(t *testing.T, w http.ResponseWriter, body any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(body); err != nil {
		t.Errorf("write fake GitHub response: %v", err)
	}
}

func TestBehindTracksRefUpdates(t *testing.T) {
	const day = 24 * time.Hour
	cases := []struct {
		name        string
		updates     []activityRow
		comparisons map[string]string
		want        time.Duration
	}{
		{
			name:    "idle branch still at base",
			updates: []activityRow{update("branch_creation", strings.Repeat("0", 40), base, 60*day)},
		},
		{
			name:        "base descends from the cutoff tip",
			updates:     []activityRow{update("push", merged, head, 10*time.Minute), update("pr_merge", fork, merged, 3*time.Hour)},
			comparisons: map[string]string{merged: "ahead", head: "behind"},
			want:        10 * time.Minute,
		},
		{
			name:        "merge queue started lag before a later push",
			updates:     []activityRow{update("push", merged, head, 2*time.Hour), update("merge_queue_merge", base, merged, 3*time.Hour)},
			comparisons: map[string]string{merged: "behind", head: "behind"},
			want:        3 * time.Hour,
		},
		{
			name:        "recent force push on a long idle branch",
			updates:     []activityRow{update("force_push", base, fork, 20*time.Minute), update("push", merged, base, 60*day)},
			comparisons: map[string]string{fork: "diverged"},
			want:        20 * time.Minute,
		},
		{
			name:        "force push followed by a long idle interval",
			updates:     []activityRow{update("force_push", base, fork, 60*day)},
			comparisons: map[string]string{fork: "diverged"},
			want:        60 * day,
		},
		{
			name:        "a recent reset to the base cannot clear the cutoff",
			updates:     []activityRow{update("force_push", fork, base, 10*time.Minute), update("force_push", base, fork, 2*time.Hour)},
			comparisons: map[string]string{fork: "diverged"},
			want:        2 * time.Hour,
		},
		{
			name:        "push at the cutoff changes its tip",
			updates:     []activityRow{update("push", base, head, time.Hour)},
			comparisons: map[string]string{head: "behind"},
			want:        time.Hour,
		},
		{
			name:    "future activity does not change the answer at as-of",
			updates: []activityRow{update("push", base, head, -time.Minute), update("pr_merge", merged, base, 4*time.Hour)},
		},
		{
			name:        "the before ref proves a recent push from the cutoff tip",
			updates:     []activityRow{update("push", base, head, 15*time.Minute)},
			comparisons: map[string]string{head: "behind"},
			want:        15 * time.Minute,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			const token = "fixture-token"
			client := lagTestClient(t, token, func(w http.ResponseWriter, r *http.Request) {
				checkLagRequest(t, r, token)
				if r.URL.Path == lagPath+"activity" {
					writeLagJSON(t, w, tc.updates)
					return
				}
				for tip, status := range tc.comparisons {
					if r.URL.Path == lagPath+"compare/"+tip+"..."+base {
						writeLagJSON(t, w, map[string]string{"status": status})
						return
					}
				}
				t.Errorf("unexpected GitHub request %s", r.URL)
				http.NotFound(w, r)
			})
			if got, err := client.Behind(t.Context(), lagRepo, lagRepoID, lagBranch, base, lagAt); err != nil || got != tc.want {
				t.Fatalf("Behind = %v, %v, want %v", got, err, tc.want)
			}
		})
	}
}

func TestBehindPaginatesUntilCutoffIsProved(t *testing.T) {
	for _, tc := range []struct {
		name         string
		first        activityRow
		second       []activityRow
		secondStatus int
		want         time.Duration
		wantError    bool
	}{
		{"cutoff on next page", update("force_push", fork, base, 10*time.Minute), []activityRow{update("force_push", base, fork, 2*time.Hour)}, http.StatusOK, 2 * time.Hour, false},
		{"next page unavailable", update("force_push", fork, base, 10*time.Minute), nil, http.StatusForbidden, 0, true},
		{"next page empty", update("force_push", fork, base, 10*time.Minute), []activityRow{}, http.StatusOK, 0, true},
		{"cutoff already proved", update("push", merged, base, 2*time.Hour), nil, http.StatusForbidden, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := lagTestClient(t, "fixture-token", func(w http.ResponseWriter, r *http.Request) {
				checkLagRequest(t, r, "fixture-token")
				switch r.URL.Path {
				case lagPath + "activity":
					switch cursor := r.URL.Query().Get("after"); cursor {
					case "":
						next := *r.URL
						q := next.Query()
						q.Set("after", "next/cursor+text")
						next.RawQuery = q.Encode()
						w.Header().Set("Link", fmt.Sprintf(`<%s>; rel="next"`, &next))
						writeLagJSON(t, w, []activityRow{tc.first})
					case "next/cursor+text":
						if tc.secondStatus != http.StatusOK {
							http.Error(w, `{"message":"permission denied"}`, tc.secondStatus)
							return
						}
						writeLagJSON(t, w, tc.second)
					default:
						t.Errorf("unexpected activity cursor %q", cursor)
						http.NotFound(w, r)
					}
				case lagPath + "compare/" + fork + "..." + base:
					writeLagJSON(t, w, map[string]string{"status": "diverged"})
				default:
					t.Errorf("unexpected GitHub request %s", r.URL)
					http.NotFound(w, r)
				}
			})
			got, err := client.Behind(t.Context(), lagRepo, lagRepoID, lagBranch, base, lagAt)
			if (err != nil) != tc.wantError || got != tc.want {
				t.Fatalf("Behind = %v, %v, want %v, want error=%t", got, err, tc.want, tc.wantError)
			}
		})
	}
}

func TestBehindRefusesUnprovedLag(t *testing.T) {
	for _, tc := range []struct {
		name       string
		updates    []activityRow
		comparison string
	}{
		{"empty activity", []activityRow{}, ""},
		{"incomplete history before an incompatible root", []activityRow{update("push", merged, head, 3*time.Hour)}, "behind"},
		{"compare unavailable", []activityRow{update("push", base, head, 3*time.Hour)}, ""},
		{"unrecognized comparison", []activityRow{update("push", base, head, 3*time.Hour)}, "unknown"},
		{"deleted branch", []activityRow{update("branch_deletion", base, strings.Repeat("0", 40), time.Minute), update("push", merged, base, 3*time.Hour)}, ""},
		{"ref history has a gap", []activityRow{update("push", fork, base, time.Minute), update("push", merged, base, 3*time.Hour)}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := lagTestClient(t, "fixture-token", func(w http.ResponseWriter, r *http.Request) {
				checkLagRequest(t, r, "fixture-token")
				switch {
				case r.URL.Path == lagPath+"activity":
					writeLagJSON(t, w, tc.updates)
				case tc.comparison != "" && strings.HasPrefix(r.URL.Path, lagPath+"compare/"):
					writeLagJSON(t, w, map[string]string{"status": tc.comparison})
				default:
					http.NotFound(w, r)
				}
			})
			if got, err := client.Behind(t.Context(), lagRepo, lagRepoID, lagBranch, base, lagAt); err == nil {
				t.Fatalf("Behind = %v, want error", got)
			}
		})
	}
}

func TestBehindRefusesForeignActivityLinks(t *testing.T) {
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("followed activity link or redirect to a different origin")
		http.NotFound(w, r)
	}))
	t.Cleanup(foreign.Close)
	for _, kind := range []string{"link", "redirect"} {
		t.Run(kind, func(t *testing.T) {
			client := lagTestClient(t, "fixture-token", func(w http.ResponseWriter, r *http.Request) {
				if kind == "redirect" {
					http.Redirect(w, r, foreign.URL+r.URL.RequestURI(), http.StatusFound)
					return
				}
				w.Header().Set("Link", fmt.Sprintf(`<%s%sactivity?after=next>; rel="next"`, foreign.URL, lagPath))
				writeLagJSON(t, w, []activityRow{update("push", base, head, 10*time.Minute)})
			})
			if got, err := client.Behind(t.Context(), lagRepo, lagRepoID, lagBranch, base, lagAt); err == nil {
				t.Fatalf("Behind = %v, want error", got)
			}
		})
	}
}
