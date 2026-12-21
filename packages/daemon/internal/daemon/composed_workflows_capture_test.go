//go:build e2e

package daemon

// This file is also the test-only overlay for the pinned producer. It uses that producer's
// unchanged Dispatch and daemon code. No progress, claim, plan or scheduler table is seeded.

import (
	"encoding/json"
	"fmt"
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

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

const composedPinnedWriter = "4803fa099a4d9cf439f8814daa4d8f76bdf4ff65"

var composedContentToken = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// composedRig reuses the actual public-admission rig, not ownerStepsRig's seeded fixture.
// Only agents/runtime, the listener and GitHub's external API are stood in for. Git is real.
//
// board is a scratch Dispatch its caller already started. With nil, the rig starts the Dispatch
// of the checkout under test, with only the options the pinned producer's scratch helper has too.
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
	rig.github = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if repository.Handler(w, r) {
			return
		}
		// The architect that admission launches reads its repository's role file, which this
		// repository does not hold. The answer is written here rather than by answerRoleFileRead,
		// which the pinned producer's archive, where this file also compiles, does not have.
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
		githubtest.Unexpected(t, w, r)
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

// TestComposedWorkflowsCaptureWriter is compiled in the requested producer's archive with this
// file alone overlaid. It refuses every form that producer could not write.
func TestComposedWorkflowsCaptureWriter(t *testing.T) {
	// Not parallel: a live proof on the one NATS server LEGION_E2E_NATS_URL names: it writes Dispatch's
	// and the daemon's logs, its captures and its database dumps into the one directory
	// LEGION_E2E_COMPOSED_EVIDENCE names, which a proof beside it would share.
	producer := os.Getenv("LEGION_E2E_COMPOSED_WRITER")
	if producer == "" {
		t.Skip("scripts/e2e/composed-workflows.sh --capture-writer supplies the producer")
	}
	if producer != composedPinnedWriter {
		t.Fatalf("unsupported capture producer %s", producer)
	}
	forms := strings.Split(os.Getenv("LEGION_E2E_COMPOSED_FORMS"), ",")
	if forms[0] == "" {
		t.Fatal("capture requires an explicit form")
	}
	seen := map[string]bool{}
	for _, form := range forms {
		if (form != "ordinary-child" && form != "held-parent") || seen[form] {
			t.Fatalf("unavailable or duplicate producer form %q", form)
		}
		seen[form] = true
	}
	r := composedRig(t, nil)
	for _, form := range forms {
		t.Run(form, func(t *testing.T) {
			outer := r.t
			r.t, r.d.t = t, t
			defer func() { r.t, r.d.t = outer, outer }()
			parentTitle, childTitle := "Service boundary", "Parser implementation"
			if form == "held-parent" {
				parentTitle, childTitle = "Queue tuning", "Storage encoding"
			}
			parent := r.create(asSession, parentTitle, map[string]any{"labels": []string{"legion"}})
			grant := r.admit(parent.Key)
			r.ready(parent.Key)
			// This writer runs only in the pinned producer's archive.
			status, answer := r.d.request(http.MethodPost, "/legion/v1/gates/register", map[string]any{
				"grantId": grant(), "issue": parent.Key, "artifactId": parent.PrimaryArtifactID, "version": 1,
			}, false)
			if status != http.StatusOK {
				t.Fatalf("register the historical parent gate: %d %s", status, answer)
			}
			settled(t, r.d, "record the historical parent gate closed", func(s api.State) bool {
				gate := s.Issues[parent.Key].DesignGate
				return gate != nil && gate.ApprovedVersion == nil
			})
			operations := []string{
				"POST /api/v1/issues (project ACME, labels [legion], actor session-smoke)",
				"PATCH /api/v1/issues/" + parent.Key + " (status todo, person smoke)",
				"POST /legion/v1/claims/register (actual launched architect's boot token)",
				"POST /legion/v1/claims/ready (registered architect)",
				"POST /legion/v1/gates/register (issue " + parent.Key + ", artifact " + parent.PrimaryArtifactID + ", version 1)",
			}
			approval := "POST /api/v1/artifacts/" + parent.PrimaryArtifactID + "/reviews (state approved, person smoke)"
			if form == "held-parent" {
				r.approve(parent.PrimaryArtifactID)
				operations = append(operations, approval)
				settled(t, r.d, "parent's ordinary planning start", func(s api.State) bool { return s.Issues[parent.Key].Phase == phase.Planning })
			}
			child := r.create(asPerson, childTitle, map[string]any{"parent": parent.Key, "labels": []string{"legion"}})
			r.setStatus(child.Key, "backlog")
			operations = append(operations,
				"POST /api/v1/issues (parent "+parent.Key+", labels [legion], person smoke)",
				"PATCH /api/v1/issues/"+child.Key+" (status backlog, person smoke)")
			if form == "ordinary-child" {
				r.approve(parent.PrimaryArtifactID)
				operations = append(operations, approval)
			}
			status, answer = r.d.request(http.MethodPost, "/legion/v1/waves/release", map[string]any{"grantId": grant(), "issues": []string{child.Key}}, false)
			if status != http.StatusOK {
				t.Fatalf("release child: %d %s", status, answer)
			}
			operations = append(operations, "POST /legion/v1/waves/release (issues ["+child.Key+"], actual architect grant)")
			state, raw := settled(t, r.d, "actual released child and parent boundary", func(s api.State) bool {
				childState, ok := s.Issues[child.Key]
				if !ok || childState.Tree != parent.Key {
					return false
				}
				if form == "held-parent" {
					return s.Issues[parent.Key].Phase == phase.AwaitingChildren
				}
				return childState.Phase != ""
			})
			if state.Issues[child.Key].Tree != parent.Key {
				t.Fatal("child lost its ordinary source tree")
			}
			composedCapture(t, form+"-state.json", json.RawMessage(raw), r.baseURL, "http://dispatch.example", r.d.base, "http://daemon.example")
			composedHTTP(t, r, form+"-events.json", http.MethodGet, "/api/v1/issues/"+child.Key+"/events", nil, http.StatusOK)
			composedDump(t, form+"-daemon.dump", r.cfg.PostgresDSN)
			composedDump(t, form+"-dispatch.dump", r.scratch.database)
			composedCapture(t, form+"-operations.json", map[string]any{
				"producer": producer, "form": form, "parent": parent.Key, "child": child.Key,
				"operations": operations,
				"release":    json.RawMessage(answer), "complete": true,
			})
			fmt.Printf("captured %s from unchanged producer %s\n", form, producer)
		})
	}
}

// Dumps are full runtime evidence outside the repository. pg_dump takes its own consistent
// snapshot; it never writes the producer's database. The connection is isolated test input and
// is passed through the child's private environment, never an argument or a capture.
func composedDump(t *testing.T, name, dsn string) {
	t.Helper()
	config, err := pgconn.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("capture %s: pgx refuses the test database connection", name)
	}
	if config.Database == "" {
		t.Fatalf("capture %s: the test connection names no database", name)
	}
	// Database returns a pool URL, while scratch Dispatch uses PlainDatabase. This shared
	// normalization removes pool-only keys from either without moving the connection.
	plain, err := testdb.DatabaseURL(dsn, config.Database)
	if err != nil {
		t.Fatalf("capture %s: normalize the test database connection: %v", name, err)
	}
	// This file cannot import hosttool: it also compiles inside the pinned producer's archive,
	// which has no packages/envoy/hosttool.
	resolved, err := exec.Command("python3", "-I", "-c", "import sys; print(sys.executable)").Output()
	python := strings.TrimSpace(string(resolved))
	if err != nil || !filepath.IsAbs(python) {
		t.Fatalf("capture %s: python3 on PATH named no interpreter by its absolute path (sys.executable %q): %v", name, python, err)
	}
	if _, err := os.Stat(python); err != nil {
		t.Fatalf("capture %s: the interpreter python3 named: %v", name, err)
	}
	command := exec.CommandContext(t.Context(), python, "-c", composedDumpRunner,
		filepath.Join(liveCLICheckout(t), "scripts", "e2e", "lib", "loopback-dsn.py"),
		"--format=custom", "--no-owner", "--no-acl", "--no-password",
		"--file", filepath.Join(composedEvidence(t), name))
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
		t.Fatalf("capture %s with pg_dump: %v: %s", name, err, message)
	}
}

// Reuse the loopback guard's libpq loader and option metadata, not another URI grammar.
// Each keyword goes to the environment variable libpq declares for it, including SSL and
// options. A keyword with no environment representation is refused, never silently dropped.
// The normalized DSN is removed before pg_dump starts, and credential values mask its output.
const composedDumpRunner = `
import ctypes
import os
import runpy
import sys

guard = runpy.run_path(sys.argv[1])
try:
    library = guard["libpq"]()
except guard["Refusal"]:
    sys.exit("pg_dump: cannot load libpq to read the test connection")
dsn = os.environ.pop("LEGION_E2E_COMPOSED_DUMP_DSN")
message = ctypes.c_char_p()
options = library.PQconninfoParse(os.fsencode(dsn), ctypes.byref(message))
if not options:
    sys.exit("pg_dump: libpq refuses the normalized test connection")
try:
    index = 0
    while options[index].keyword:
        option = options[index]
        if option.val is not None:
            if not option.envvar:
                sys.exit("pg_dump: no environment variable for libpq option " + option.keyword.decode())
            value = os.fsdecode(option.val)
            os.environ[option.envvar.decode()] = value
        index += 1
finally:
    library.PQconninfoFree(options)
os.execvpe("pg_dump", ["pg_dump", *sys.argv[2:]], os.environ)
`
