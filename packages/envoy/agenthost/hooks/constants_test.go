package hooks

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agenthost/hooks/dispatchhttp"
	"github.com/sjawhar/envoy/testcheckout"
)

func readRepoFile(t *testing.T, parts ...string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(append([]string{testcheckout.RepositoryRoot(t)}, parts...)...))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func packageVersion(t *testing.T, parts ...string) string {
	t.Helper()
	var manifest struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(readRepoFile(t, parts...), &manifest); err != nil || manifest.Version == "" {
		t.Fatalf("%s holds no version: %v", filepath.Join(parts...), err)
	}
	return manifest.Version
}

func TestUserAgentsCarryThePackageVersions(t *testing.T) {
	claude := packageVersion(t, "packages", "claude-envoy", "package.json")
	codex := packageVersion(t, "packages", "claude-envoy", "codex", "package.json")
	client := packageVersion(t, "packages", "envoy-client", "package.json")
	for _, row := range []struct{ name, got, want string }{
		{"claudeHooksUserAgent", claudeHooksUserAgent, "claude-envoy-hooks/" + claude},
		{"answersUserAgent", answersUserAgent, "claude-envoy-hooks/" + claude},
		{"codexHooksUserAgent", codexHooksUserAgent, "codex-envoy-hooks/" + codex},
		{"dispatchhttp.DefaultUserAgent", dispatchhttp.DefaultUserAgent, "dispatch-client/" + client},
	} {
		if row.got != row.want {
			t.Errorf("%s is %q; the package manifests make it %q", row.name, row.got, row.want)
		}
	}
}

func TestCodexHookTimeoutsMatchHooksJSON(t *testing.T) {
	var manifest struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command string  `json:"command"`
				Timeout float64 `json:"timeout"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(readRepoFile(t, "packages", "claude-envoy", "codex", "hooks", "hooks.json"), &manifest); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		event, mode string
		got         time.Duration
	}{
		{"SessionStart", "session-start", sessionStartHookTimeout},
		{"SessionEnd", "session-end", sessionEndHookTimeout},
	} {
		bun := regexp.MustCompile(`codex-hook\.js" ` + row.mode + `$`)
		goHook := regexp.MustCompile(`\bhook ` + row.mode + `\b.*--host codex\b`)
		var timeouts []float64
		for _, group := range manifest.Hooks[row.event] {
			for _, hook := range group.Hooks {
				if bun.MatchString(hook.Command) || goHook.MatchString(hook.Command) {
					timeouts = append(timeouts, hook.Timeout)
				}
			}
		}
		if len(timeouts) != 1 {
			t.Errorf("codex/hooks/hooks.json names %d %s hooks", len(timeouts), row.mode)
			continue
		}
		if want := time.Duration(timeouts[0] * float64(time.Second)); row.got != want {
			t.Errorf("the %s hook timeout is %s; codex/hooks/hooks.json makes it %s", row.mode, row.got, want)
		}
	}
}

func TestTranscriptSourcesLimitMatchesTheContract(t *testing.T) {
	source := string(readRepoFile(t, "packages", "contracts", "src", "transcript-sources.ts"))
	match := regexp.MustCompile(`TRANSCRIPT_SOURCES_LIMITS = \{ sessions: (\d+),`).FindStringSubmatch(source)
	if match == nil {
		t.Fatal("contracts/src/transcript-sources.ts no longer sets TRANSCRIPT_SOURCES_LIMITS.sessions as this test reads it")
	}
	if got := strings.TrimSpace(match[1]); got != strconv.Itoa(sourcesLimit) {
		t.Errorf("sourcesLimit is %d; TRANSCRIPT_SOURCES_LIMITS.sessions is %s", sourcesLimit, got)
	}
}
