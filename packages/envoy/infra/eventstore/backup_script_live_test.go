//go:build clickhouselive

package eventstore_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/eventstore"
)

const (
	listedOne   = backupPrefix + "20270101T000001Z.tar"
	listedTwo   = backupPrefix + "20270101T000002Z.tar"
	listedThree = backupPrefix + "20270101T000003Z.tar"
	listedFour  = backupPrefix + "20270101T000004Z.tar"
)

func TestTheBackupScriptUsesAListingPageOnlyIfThePageIsWhole(t *testing.T) {
	t.Parallel()
	binary, wget := liveTools(t)
	tools := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(tools, "clickhouse"),
		[]byte("#!/bin/sh\nif [ \"$1\" = client ]; then exit 0; fi\nexec \"$EVENTSTORE_CLICKHOUSE\" \"$@\"\n"), 0o755))
	wgetPath, err := exec.LookPath(wget)
	require.NoError(t, err)
	require.NoError(t, os.Symlink(wgetPath, filepath.Join(tools, "wget")))
	script := filepath.Join(t.TempDir(), eventstore.BackupScriptFile)
	require.NoError(t, os.WriteFile(script, []byte(eventstore.BackupScript()), 0o644))
	three := `{"items": [{"name": "` + listedOne + `"}, {"name": "` + listedTwo + `"}, {"name": "` + listedThree + `"}], "nextPageToken": "2"}`
	for _, c := range []struct {
		name    string
		pages   map[string]string
		fails   bool
		read    []string
		deleted []string
	}{{
		name: "an empty page's token leads to the next page",
		pages: map[string]string{
			"":        `{"nextPageToken": "a/b c+d"}`,
			"a/b c+d": `{"items": [{"name": "` + listedOne + `"}, {"name": "` + listedTwo + `"}, {"name": "` + listedThree + `"}]}`,
		},
		read:    []string{"", "a/b c+d"},
		deleted: []string{listedOne},
	}, {
		name:  "a page token of another type ends the run",
		pages: map[string]string{"": three, "2": `{"items": [{"name": "` + listedFour + `"}], "nextPageToken": 7}`},
		fails: true,
		read:  []string{"", "2"},
	}, {
		name:  "a valid name and a bad item after it end the run",
		pages: map[string]string{"": three, "2": `{"items": [{"name": "` + listedFour + `"}, {"name": 7}]}`},
		fails: true,
		read:  []string{"", "2"},
	}, {
		name: "a name holding a newline or a tab stays one name",
		pages: map[string]string{
			"": `{"items": [{"name": "` + listedOne + `"}, {"name": "` + listedTwo + `\n` + listedThree + `"}, {"name": "` + backupPrefix + `\nname\t` + listedThree + `"}, {"name": "` + listedTwo + `\t` + listedThree + `"}]}`,
		},
		read: []string{""},
	}, {
		name: "a name holding a newline and a tab is not the page token",
		pages: map[string]string{
			"":  `{"items": [{"name": "` + listedOne + `"}, {"name": "` + backupPrefix + `\npage\t2"}]}`,
			"2": `{"items": [{"name": "` + listedTwo + `"}, {"name": "` + listedThree + `"}]}`,
		},
		read: []string{""},
	}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			objects := "/storage/v1/b/" + backupBucket + "/o"
			var mu sync.Mutex
			var read, deleted []string
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch {
				case r.URL.Path == "/token" && r.Header.Get("Metadata-Flavor") == "Google":
					writeJSON(w, map[string]any{"access_token": bucketToken, "expires_in": 3599, "token_type": "Bearer"})
				case r.Header.Get("Authorization") != "Bearer "+bucketToken:
					http.Error(w, "no token", http.StatusUnauthorized)
				case r.Method == http.MethodGet && r.URL.Path == objects && r.URL.Query().Get("prefix") == backupPrefix:
					token := r.URL.Query().Get("pageToken")
					read = append(read, token)
					page, ok := c.pages[token]
					if !ok {
						http.Error(w, "no such page", http.StatusNotFound)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, page)
				case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, objects+"/"):
					deleted = append(deleted, strings.TrimPrefix(r.URL.Path, objects+"/"))
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("the stand-in JSON API serves no %s %s", r.Method, r.URL)
					http.Error(w, "no such call", http.StatusNotImplemented)
				}
			}))
			t.Cleanup(api.Close)
			cmd := exec.CommandContext(t.Context(), "bash", script)
			cmd.Env = append(os.Environ(),
				"PATH="+tools+":"+os.Getenv("PATH"),
				"EVENTSTORE_CLICKHOUSE="+binary,
				eventstore.BackupHostEnv+"=127.0.0.1",
				eventstore.BackupPortEnv+"=9000",
				eventstore.BackupClientConfigEnv+"="+os.DevNull,
				eventstore.BackupURLEnv+"="+api.URL+"/"+backupBucket+"/"+backupPrefix,
				eventstore.BackupStorageAPIEnv+"="+api.URL+"/storage/v1",
				eventstore.BackupTokenURLEnv+"="+api.URL+"/token",
				eventstore.BackupBucketEnv+"="+backupBucket,
				eventstore.BackupPrefixEnv+"="+backupPrefix,
				eventstore.BackupKeepEnv+"=2",
			)
			out, err := cmd.CombinedOutput()
			if c.fails {
				require.Error(t, err, "%s", out)
				require.NotContains(t, string(out), "DELETE", "the run deletes nothing")
			} else {
				require.NoError(t, err, "%s", out)
			}
			mu.Lock()
			defer mu.Unlock()
			require.Equal(t, c.read, read, "the pages the run read: %s", out)
			require.Equal(t, c.deleted, deleted, "the objects the run deleted: %s", out)
		})
	}
}
