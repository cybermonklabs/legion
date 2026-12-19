//go:build e2e

package daemon

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	publicgithubtest "github.com/sjawhar/envoy/githubtest"

	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

const composedPinnedWriter = "4803fa099a4d9cf439f8814daa4d8f76bdf4ff65"

var composedContentToken = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// composedRig reuses the actual public-admission rig, not ownerStepsRig's seeded fixture.
// Only agents/runtime, the listener and GitHub's external API are stood in for. Git is real.
//
// board is a scratch Dispatch its caller already started. With nil, the rig starts the Dispatch
// of the checkout under test.
func composedRig(t *testing.T, board *scratchDispatch) *personHandoverRig {
	t.Helper()
	nats := os.Getenv(liveNATSURLEnv)
	if nats == "" {
		t.Fatal("the composed-workflows driver requires its real NATS server")
	}
	if board == nil {
		board = startScratchDispatchOn(t, scratchDispatchOptions{root: liveCLICheckout(t), natsURL: nats,
			log: evidenceFile(t, filepath.Join(composedEvidence(t), "dispatch.log"))})
	}
	rig := newProjectRigOn(t, board, nats, "ACME", "acme/widgets", 4)
	repository := githubtest.GitRepository(t, "acme", "widgets", "main")
	rig.github = publicgithubtest.Server(t, publicgithubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if repository.Handler(w, r) {
			return
		}
		// The architect that admission launches reads its repository's role file, which this
		// repository does not hold.
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/widgets/contents/.legion/roles/") {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/graphql" {
			_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":null}}}`)
			return
		}
		if r.Method == http.MethodGet && (strings.HasSuffix(r.URL.Path, "/pulls") || strings.HasSuffix(r.URL.Path, "/branches/main/protection/required_status_checks")) {
			if strings.HasSuffix(r.URL.Path, "/pulls") {
				_, _ = io.WriteString(w, `[]`)
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
			return
		}
		publicgithubtest.Unexpected(t, w, r)
	}})
	listener := httptest.NewServer(newNoticeListener())
	t.Cleanup(listener.Close)
	rig.cfg.EnvoyURL = listener.URL
	rig.daemonLog = evidenceFile(t, filepath.Join(composedEvidence(t), "daemon.log"))
	rig.boot()
	return rig
}

func composedEvidence(t *testing.T) string {
	t.Helper()
	dir := os.Getenv("LEGION_E2E_COMPOSED_EVIDENCE")
	if dir == "" {
		t.Fatal("LEGION_E2E_COMPOSED_EVIDENCE is required")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// Keep actual response shapes, with credentials, run-local addresses and the host's name removed.
// Captures contain only the neutral ACME project created by the test, never a deployed service.
func composedCapture(t *testing.T, name string, value any, replacements ...string) {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var decoded any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	host, err := os.Hostname()
	if err != nil {
		host = ""
	}
	var clean func(any) any
	clean = func(value any) any {
		switch value := value.(type) {
		case map[string]any:
			for key, child := range value {
				switch strings.ToLower(key) {
				case "token":
					if token, ok := child.(string); ok && composedContentToken.MatchString(token) {
						value[key] = clean(token)
					} else {
						value[key] = "<redacted>"
					}
				case "secret", "boot_token", "authorization", "database_url", "postgres_dsn", "dsn":
					value[key] = "<redacted>"
				default:
					value[key] = clean(child)
				}
			}
		case []any:
			for i, child := range value {
				value[i] = clean(child)
			}
		case string:
			if strings.HasPrefix(value, "postgres://") || strings.HasPrefix(value, "postgresql://") {
				return "<redacted connection>"
			}
			for i := 0; i+1 < len(replacements); i += 2 {
				value = strings.ReplaceAll(value, replacements[i], replacements[i+1])
			}
			if tmp := os.Getenv("TMPDIR"); tmp != "" {
				value = strings.ReplaceAll(value, tmp, "<scratch>")
			}
			if host != "" {
				value = strings.ReplaceAll(value, host, "<host>")
			}
			return value
		}
		return value
	}
	body, err = json.MarshalIndent(clean(decoded), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(composedEvidence(t), name), append(body, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

func composedHTTP(t *testing.T, r *personHandoverRig, name, method, path string, body any, want int) []byte {
	t.Helper()
	status, answer := dispatchAnswerAs(t, r.baseURL, method, path, body, asPerson)
	if status != want {
		t.Fatalf("%s %s: %d %s, want %d", method, path, status, answer, want)
	}
	composedCapture(t, name, map[string]any{"method": method, "path": path, "status": status, "body": json.RawMessage(answer)}, r.baseURL, "http://dispatch.example", r.d.base, "http://daemon.example")
	return answer
}
