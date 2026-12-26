//go:build e2e

package daemon

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	publicgithubtest "github.com/sjawhar/envoy/githubtest"

	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

const composedPinnedWriter = "4803fa099a4d9cf439f8814daa4d8f76bdf4ff65"

var composedContentToken = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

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
		const rolePath = "/repos/acme/widgets/contents/.legion/roles"
		if r.Method == http.MethodGet && (r.URL.Path == rolePath || strings.HasPrefix(r.URL.Path, rolePath+"/")) {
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

func composedDump(t *testing.T, name, dsn string) {
	t.Helper()
	composedPostgresTool(t, "pg_dump", dsn, "--format=custom", "--no-owner", "--no-acl", "--no-password",
		"--file", filepath.Join(composedEvidence(t), name))
}

func composedPostgresTool(t *testing.T, tool, dsn string, args ...string) {
	t.Helper()
	config, err := pgconn.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("%s: pgx refuses the test database connection", tool)
	}
	if config.Database == "" {
		t.Fatalf("%s: the test connection names no database", tool)
	}
	plain, err := testdb.DatabaseURL(dsn, config.Database)
	if err != nil {
		t.Fatalf("%s: normalize the test database connection: %v", tool, err)
	}
	resolved, err := exec.Command("python3", "-I", "-c", "import sys; print(sys.executable)").Output()
	python := strings.TrimSpace(string(resolved))
	if err != nil || !filepath.IsAbs(python) {
		t.Fatalf("%s: python3 on PATH named no interpreter by its absolute path (sys.executable %q): %v", tool, resolved, err)
	}
	if _, err := os.Stat(python); err != nil {
		t.Fatalf("%s: the interpreter python3 named: %v", tool, err)
	}
	command := exec.CommandContext(t.Context(), python, "-c", composedDumpRunner, tool,
		filepath.Join(liveCLICheckout(t), "scripts", "e2e", "lib", "loopback-dsn.py"))
	command.Args = append(command.Args, args...)
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
	for _, variable := range os.Environ() {
		if strings.HasPrefix(variable, "PG") {
			command.Env = append(command.Env, variable)
		}
	}
	command.Env = append(command.Env,
		"PGHOST="+config.Host, "PGPORT="+strconv.Itoa(int(config.Port)), "PGUSER="+config.User,
		"PGDATABASE="+config.Database, "PGPASSWORD="+config.Password,
		"LEGION_E2E_COMPOSED_DUMP_DSN="+plain)
	command.Dir = t.TempDir()
	if output, err := command.CombinedOutput(); err != nil {
		message := string(output)
		for _, secret := range []string{dsn, plain, config.Password} {
			if secret != "" {
				message = strings.ReplaceAll(message, secret, "<redacted>")
			}
		}
		t.Fatalf("run %s on the scratch database: %v: %s", tool, err, message)
	}
}

const composedDumpRunner = `
import ctypes
import os
import runpy
import sys

tool = sys.argv[1]
guard = runpy.run_path(sys.argv[2])
try:
    library = guard["libpq"]()
except guard["Refusal"]:
    sys.exit(tool + ": cannot load libpq to read the test connection")
dsn = os.environ.pop("LEGION_E2E_COMPOSED_DUMP_DSN")
message = ctypes.c_char_p()
options = library.PQconninfoParse(os.fsencode(dsn), ctypes.byref(message))
if not options:
    sys.exit(tool + ": libpq refuses the normalized test connection")
try:
    index = 0
    while options[index].keyword:
        option = options[index]
        if option.val is not None:
            if not option.envvar:
                sys.exit(tool + ": no environment variable for libpq option " + option.keyword.decode())
            value = os.fsdecode(option.val)
            os.environ[option.envvar.decode()] = value
        index += 1
finally:
    library.PQconninfoFree(options)
os.execvpe(tool, [tool, *sys.argv[3:]], os.environ)
`
