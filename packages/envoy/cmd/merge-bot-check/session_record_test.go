package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// The merge-bot session's record is artifact merge-bot-record-json of INFRA-7964. A run finds it among
// the issue's artifacts, and reads the SHA-256 and the bytes of its newest version.
func TestSessionRecordFromDispatch(t *testing.T) {
	t.Parallel()
	const good = `{"train_merges":{"2026-12-09":["2026-12-09T10:00:00Z"]}}`
	const source = "the merge-bot session's record, artifact merge-bot-record-json of INFRA-7964"
	for _, tc := range []struct {
		name, slug, body, listed, newest string
		status                           int
		unset                            bool
		want, also                       string
	}{
		{name: "present", slug: "merge-bot-record-json", body: good},
		{name: "missing", slug: "other-json", body: good, want: "issue INFRA-7964 holds no artifact merge-bot-record-json, the merge-bot session's record"},
		{name: "no-version", slug: "merge-bot-record-json", newest: "null", want: source + " has no version"},
		{name: "refused", slug: "merge-bot-record-json", body: good, status: http.StatusNotFound, want: source + ", was not read: Dispatch issue INFRA-7964: HTTP 404"},
		{name: "unreadable-json", slug: "merge-bot-record-json", body: "{", want: source + " version 2:", also: "is not JSON"},
		{name: "unknown-key", slug: "merge-bot-record-json", body: `{"train_merges":{},"passed":["s1"]}`, want: source + " version 2:", also: "passed is a key the shape does not hold"},
		{name: "digest-differs", slug: "merge-bot-record-json", body: good, listed: sha256Hex("other"),
			want: source + " version 2 has SHA-256 " + sha256Hex(good) + ", not " + sha256Hex("other") + " as Dispatch lists it"},
		{name: "dispatch-url-unset", slug: "merge-bot-record-json", body: good, unset: true, want: "DISPATCH_URL is unset, so " + source + ", was not read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer dispatch-token" {
					t.Errorf("read %s without the Dispatch token", r.URL)
				}
				switch r.URL.Path {
				case "/api/v2/issues/INFRA-7964":
					if tc.status != 0 {
						http.Error(w, "not found", tc.status)
						return
					}
					_, _ = fmt.Fprintf(w, `{"key":"INFRA-7964","artifacts":[{"id":"spec-1","slug":"spec","kind":"doc","latest_version":null},`+
						`{"id":"rec-1","slug":%q,"kind":"file","latest_version":%s}]}`, tc.slug, cmp.Or(tc.newest, "2"))
				case "/api/v2/artifacts/rec-1":
					if r.URL.RawQuery != "version=2" {
						t.Errorf("read %s, not version 2 of the artifact", r.URL)
					}
					_, _ = fmt.Fprintf(w, `{"id":"rec-1","slug":%q,"kind":"file","latest_version":2,"selected_version":{"number":2,"sha256":%q}}`,
						tc.slug, cmp.Or(tc.listed, sha256Hex(tc.body)))
				case "/api/v2/artifacts/rec-1/versions/2":
					_, _ = w.Write([]byte(tc.body))
				default:
					t.Errorf("unexpected read %s", r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			c := &apiClient{http: server.Client(), dispatch: server.URL, dispatchToken: "dispatch-token"}
			if tc.unset {
				c.dispatch = ""
			}
			o := options{recordIssue: "INFRA-7964", recordArtifact: "merge-bot-record-json"}
			session, source, err := c.readSessionRecord(t.Context(), o)
			if tc.want == "" {
				want := sessionRecordSource{Issue: "INFRA-7964", Artifact: "merge-bot-record-json", Version: 2, SHA256: sha256Hex(good)}
				if err != nil || string(session.TrainMerges["2026-12-09"]) != `["2026-12-09T10:00:00Z"]` || source != want {
					t.Fatalf("read %+v from %+v, error %v; want the train's merges of 2026-12-09 from %+v", session, source, err, want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), tc.also) {
				t.Fatalf("error %v, want one that names %q and %q", err, tc.want, tc.also)
			}
		})
	}
}

// --session FILE is a test override: it is read in place of Dispatch, which is not asked.
func TestSessionRecordOverrideReadsNoDispatch(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "session.json")
	if err := os.WriteFile(path, []byte(`{"train_merges":{"2026-12-10":[]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("--session read Dispatch: %s", r.URL)
		http.NotFound(w, r)
	}))
	defer server.Close()
	c := &apiClient{http: server.Client(), dispatch: server.URL}
	o := options{session: path, recordIssue: "INFRA-7964", recordArtifact: "merge-bot-record-json"}
	session, source, err := c.readSessionRecord(t.Context(), o)
	if err != nil || string(session.TrainMerges["2026-12-10"]) != "[]" || source != (sessionRecordSource{File: path}) {
		t.Fatalf("read %+v from %+v, error %v; want the train's merges of 2026-12-10 from %s", session, source, err, path)
	}
}

// The merge-bot session's record holds the train's merges alone: writer reads it, and the v155
// build-shadow keys are no part of its shape, so a record that holds one is unreadable.
func TestSessionRecordHoldsTrainMergesAlone(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"passed", "failed", "merged_stack"} {
		path := filepath.Join(t.TempDir(), "session.json")
		if err := os.WriteFile(path, []byte(`{"train_merges":{},"`+key+`":null}`), 0o600); err != nil {
			t.Fatal(err)
		}
		c := &apiClient{}
		if _, _, err := c.readSessionRecord(t.Context(), options{session: path}); err == nil || !strings.Contains(err.Error(), key+" is a key the shape does not hold") {
			t.Errorf("a record with %s reads with error %v, want one naming the key", key, err)
		}
	}
}
