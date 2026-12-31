package main

import (
	"bytes"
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

// The merge-bot session's record is artifact merge-bot-record-json of INFRA-7964, read as dispatch
// doc-read reads an uploaded file: the issue's artifacts, then the bytes of the newest version.
func TestSessionRecordFromDispatch(t *testing.T) {
	t.Parallel()
	const good = `{"groups":[{"stagings":[{"id":"s1","commit":"c1","result":"passed"}],"members":[],"counted":true}],"train_merges":{"2026-12-09":[]}}`
	const source = "the merge-bot session's record, artifact merge-bot-record-json of INFRA-7964"
	for _, tc := range []struct {
		name, slug, body, listed string
		status                   int
		unset                    bool
		want, also               string
	}{
		{name: "present", slug: "merge-bot-record-json", body: good},
		{name: "missing", slug: "other-json", body: good, want: "issue INFRA-7964 holds no artifact merge-bot-record-json, the merge-bot session's record"},
		{name: "refused", slug: "merge-bot-record-json", body: good, status: http.StatusNotFound, want: source + ", was not read: Dispatch issue INFRA-7964: HTTP 404"},
		{name: "unreadable-json", slug: "merge-bot-record-json", body: "{", want: source + " version 2:", also: "is not JSON"},
		{name: "unknown-key", slug: "merge-bot-record-json", body: `{"groups":[],"causes":[]}`, want: source + " version 2:", also: "causes is a key the shape does not hold"},
		{name: "v155-shape", slug: "merge-bot-record-json", body: `{"passed":["s1"],"train_merges":{}}`, want: source + " version 2:", also: "passed is a key the shape does not hold"},
		{name: "group-without-counted", slug: "merge-bot-record-json", body: `{"groups":[{"stagings":[],"members":[]}]}`, want: source + " version 2:",
			also: "groups[0].counted is absent"},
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
				case "/api/v1/issues/INFRA-7964":
					if tc.status != 0 {
						http.Error(w, "not found", tc.status)
						return
					}
					listed := tc.listed
					if listed == "" {
						listed = sha256Hex(tc.body)
					}
					_, _ = fmt.Fprintf(w, `{"key":"INFRA-7964","artifacts":[{"id":"spec-1","slug":"spec","kind":"doc","versions":[]},`+
						`{"id":"rec-1","slug":%q,"kind":"file","versions":[{"number":2,"sha256":%q},{"number":1,"sha256":%q}]}]}`, tc.slug, listed, sha256Hex("old"))
				case "/api/v1/artifacts/rec-1/versions/2":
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
				if err != nil || len(session.Groups) != 1 || len(session.Groups[0].Stagings) != 1 || session.Groups[0].Stagings[0].ID != "s1" || source != want {
					t.Fatalf("read %+v from %+v, error %v; want one group of staging s1 from %+v", session, source, err, want)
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
	if err := os.WriteFile(path, []byte(`{"groups":[{"stagings":[{"id":"s9","commit":"c9"}],"members":[],"counted":false,"reason":"no_result"}]}`), 0o600); err != nil {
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
	if err != nil || len(session.Groups) != 1 || len(session.Groups[0].Stagings) != 1 || session.Groups[0].Stagings[0].ID != "s9" || source != (sessionRecordSource{File: path}) {
		t.Fatalf("read %+v from %+v, error %v; want one group of staging s9 from %s", session, source, err, path)
	}
}

// build-shadow runs without --session: it reads the session's record from Dispatch, and a read that
// cannot be made is UNKNOWN naming the issue and the artifact.
func TestBuildShadowReadsTheSessionsRecordFromDispatch(t *testing.T) {
	t.Setenv("DISPATCH_URL", "")
	args := []string{"build-shadow", "--repo", "cybermonklabs/legion", "--since", "2026-12-24T09:00:00Z", "--until", "2026-12-24T12:00:00Z",
		"--cluster", "build-cluster", "--project", "build-project", "--namespace", "builds-ns", "--principal", "dispatch@example.com",
		"--objects", stubObjects, "--query-dir", t.TempDir()}
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), args, &stdout, &stderr)
	const want = "UNKNOWN: DISPATCH_URL is unset, so the merge-bot session's record, artifact merge-bot-record-json of INFRA-7964, was not read"
	if code != 3 || !strings.Contains(stderr.String(), want) {
		t.Fatalf("exit %d, stderr %q; want 3 naming %q", code, &stderr, want)
	}
}
