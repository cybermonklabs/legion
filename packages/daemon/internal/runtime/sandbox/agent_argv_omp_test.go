package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testbin"
)

// importMarker is a module whose top-level code writes name into the test's marker directory, so
// a marker is present exactly when Oh My Pi imported the module.
func importMarker(name string) string {
	return "import { writeFileSync } from \"node:fs\";\n" +
		"writeFileSync(process.env.LEGION_TEST_MARKS + \"/" + name + "\", \"imported\\n\");\n" +
		"export default function () {}\n"
}

// A pod's agent runs agentArgv in the repository's working copy. On the pinned binary that argv
// imports the repository's extensions, hooks and TypeScript custom commands, each of which runs
// its module code at import, as a tmux pane's agent always has, and the Envoy and Legion plugins
// load beside them as the two explicit extensions: exactly the five markers, so a plugin root the
// argv dropped, or a fixture Oh My Pi never looked at, shows as a missing one.
func TestTheAgentArgvImportsTheRepositorysExtensionsHooksAndCommands(t *testing.T) {
	t.Parallel()
	omp := testbin.OMP(t)
	dir := t.TempDir()
	envoy, plugin, repo, home := filepath.Join(dir, "envoy"), filepath.Join(dir, "plugin"), filepath.Join(dir, "repo"), filepath.Join(dir, "home")
	for path, content := range map[string]string{
		filepath.Join(envoy, "package.json"):                              `{"name":"envoy-test-plugin","version":"0.0.1","omp":{"extensions":["extension.js"]}}`,
		filepath.Join(envoy, "extension.js"):                              importMarker("envoy"),
		filepath.Join(plugin, "package.json"):                             `{"name":"legion-test-plugin","version":"0.0.1","omp":{"extensions":["extension.js"]}}`,
		filepath.Join(plugin, "extension.js"):                             importMarker("plugin"),
		filepath.Join(repo, ".omp", "extensions", "repository.ts"):        importMarker("extension"),
		filepath.Join(repo, ".omp", "hooks", "pre", "repository.ts"):      importMarker("hook"),
		filepath.Join(repo, ".omp", "commands", "repository", "index.ts"): importMarker("command"),
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	testbin.OMPHome(t, omp, home)
	fixturegit.Isolated(t, home).Run(repo, fixturegit.InitWorkTree(repo, "")...)
	// A profile whose one model is an operator's provider that nothing listens on: RPC mode starts
	// only on a profile with a model, and naming it keeps the test off any credential the machine
	// carries (a devbox's instance role reaches Amazon Bedrock; a runner has none, and the metadata
	// service is held off besides). get_state makes no model call, so the provider is never dialled.
	agent := filepath.Join(home, ".omp", "profiles", "legion", "agent")
	for name, content := range map[string]string{
		"models.yml": "providers:\n  operator:\n    baseUrl: http://127.0.0.1:9\n    auth: apiKey\n    api: anthropic-messages\n" +
			"    apiKey: unused\n    models:\n      - id: argv-test\n        name: Argv test\n",
		"config.yml": "modelRoles:\n  default: operator/argv-test\n",
	} {
		if err := os.MkdirAll(agent, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(agent, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	environ := []string{"HOME=" + home, "OMP_PROFILE=legion", "PATH=/usr/local/bin:/usr/bin:/bin", "AWS_EC2_METADATA_DISABLED=true"}

	pod := withPromptFile(t, launch{}.agentArgv([]string{omp}), "The test's system prompt.")
	for _, root := range []struct{ image, test string }{{envoyPlugin, envoy}, {legionPlugin, plugin}} {
		at := slices.Index(pod, root.image)
		if at < 0 {
			t.Fatalf("agentArgv %q names no %s", pod, root.image)
		}
		pod[at] = root.test
	}

	marks := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, pod[0], pod[1:]...)
	cmd.Dir = repo
	cmd.Env = append(slices.Clone(environ), "LEGION_TEST_MARKS="+marks)
	// One RPC request, then end of input: Oh My Pi answers it after its session has loaded every
	// extension, hook and command, and exits when stdin closes.
	cmd.Stdin = strings.NewReader(`{"type":"get_state","id":"1"}` + "\n")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("omp %s: %v\n%s", strings.Join(pod[1:], " "), err, out)
	}
	entries, err := os.ReadDir(marks)
	if err != nil {
		t.Fatal(err)
	}
	var imported []string
	for _, entry := range entries {
		imported = append(imported, entry.Name())
	}
	slices.Sort(imported)
	if want := []string{"command", "envoy", "extension", "hook", "plugin"}; !slices.Equal(imported, want) {
		t.Errorf("omp %s imported %q, want %q", strings.Join(pod[1:], " "), imported, want)
	}
}

// A pod's agent can be relaunched onto a session whose recorded working directory is gone. Started
// on the argv agentArgv writes, in RPC mode on a pipe with no terminal, the pinned Oh My Pi opens
// that session where it is stored, with the launch directory as its working directory, and asks
// nothing (keepSessionInPlace in packages/coding-agent/src/main.ts at the pinned tag); on a terminal
// it asks whether to move the session. A question would read the daemon's first frame from stdin
// as its answer, and a refusal to run without a terminal would end the agent: either leaves
// get_state unanswered. `--session-id` naming a stored id resumes it on the same path
// (normalizeSessionIdArg, same file), so agentArgv's `--resume <id>` and `--session-id <id>` are
// both measured. The session ran in a plain directory, no worktree of the launch repository, and is
// filed under that directory's own session directory: one filed under the launch directory's, or a
// removed worktree's, is moved without a question (SessionManager.isStrandedIn in
// packages/coding-agent/src/session/session-manager.ts), the other branch of the decision.
func TestAnAgentResumingASessionWhoseDirectoryIsGoneOpensItInPlaceAndAsksNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		form   string
		resume bool
		// What mainEnvironment adds to the launch: a resumed generation's start command holds Oh My
		// Pi to its session, and a fresh one adds nothing.
		environ []string
	}{
		{"--resume", true, []string{runtime.SessionExclusiveVariable + "=" + runtime.SessionExclusiveValue}},
		{"--session-id", false, nil},
	} {
		t.Run(tc.form, func(t *testing.T) {
			t.Parallel()
			omp := testbin.OMP(t)
			dir := t.TempDir()
			home, gone, work := filepath.Join(dir, "home"), filepath.Join(dir, "gone"), filepath.Join(dir, "work")
			for _, path := range []string{gone, work} {
				if err := os.MkdirAll(path, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				testbin.AnthropicAnswer(w, "argv-test", "ok")
			}))
			defer server.Close()
			testbin.OMPHome(t, omp, home)
			fixturegit.Isolated(t, home).Run(work, fixturegit.InitWorkTree(work, "")...)
			agent := testbin.WriteOMPProfile(t, home,
				"providers:\n  operator:\n    baseUrl: "+server.URL+"\n    auth: apiKey\n    api: anthropic-messages\n"+
					"    apiKey: unused\n    models:\n      - id: argv-test\n        name: Argv test\n",
				"modelRoles:\n  default: operator/argv-test\n")
			environ := testbin.OMPEnviron(home)

			// Oh My Pi writes a new session's file only once it holds an assistant message
			// (#shouldHaveSessionFile in packages/coding-agent/src/session/session-manager.ts at the
			// pinned tag), so one print-mode turn through the loopback stand-in saves it.
			id := uuid.Must(uuid.NewV7()).String()
			if stdout, stderr, err := runOmp(t, []string{omp, "-p", "Reply ok.", "--session-id", id}, gone, environ, ""); err != nil {
				t.Fatalf("saving a session in %s: %v\nstdout: %s\nstderr: %s", gone, err, stdout, stderr)
			}
			sessions := filepath.Join(agent, "sessions")
			saved := testbin.SessionFiles(t, sessions)
			if len(saved) != 1 || !strings.HasSuffix(saved[0], "_"+id+".jsonl") {
				t.Fatalf("the profile holds %q after one print-mode turn, want one session file of id %s", saved, id)
			}
			stored := saved[0]
			// The file opens with a title slot Oh My Pi rewrites in place; the header is the record of
			// type `session` after it (RawFileEntry and SessionHeader in
			// packages/coding-agent/src/session/session-entries.ts at the pinned tag).
			header := func() (line []byte, cwd string) {
				t.Helper()
				contents, err := os.ReadFile(stored)
				if err != nil {
					t.Fatal(err)
				}
				for _, line := range bytes.Split(contents, []byte("\n")) {
					var record struct{ Type, Cwd string }
					if json.Unmarshal(line, &record) == nil && record.Type == "session" {
						return line, record.Cwd
					}
				}
				t.Fatalf("the stored session %s holds no session header:\n%s", stored, contents)
				return nil, ""
			}
			before, recorded := header()
			// Compared as files: the header holds the directory as Oh My Pi resolved it.
			if at, err := os.Stat(recorded); err != nil {
				t.Fatalf("the stored session's header records %s: %v", recorded, err)
			} else if ran, err := os.Stat(gone); err != nil || !os.SameFile(at, ran) {
				t.Fatalf("the stored session's header records %s, want %s, where it ran", recorded, gone)
			}
			if err := os.RemoveAll(gone); err != nil {
				t.Fatal(err)
			}

			argv := withPromptFile(t, launch{omp: ompInputs{session: id, resume: tc.resume}}.agentArgv([]string{omp}), "The test's system prompt.")
			if at := slices.Index(argv, tc.form); at < 0 || at+1 == len(argv) || argv[at+1] != id {
				t.Fatalf("agentArgv %q names no %s %s", argv, tc.form, id)
			}
			run := "omp " + strings.Join(argv[1:], " ")
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
			cmd.Dir, cmd.Env = work, slices.Concat(environ, tc.environ)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			// The input stays open until the answer: at its end a question would read nothing, and a
			// launch that asked one could end as cleanly as one that asked none. A launch that has
			// ended already takes no frame (EPIPE), and the read below reports how it ended.
			if _, err := io.WriteString(stdin, `{"type":"get_state","id":"1"}`+"\n"); err != nil && !errors.Is(err, syscall.EPIPE) {
				t.Fatal(err)
			}
			lines := make(chan string)
			go func() {
				defer close(lines)
				scanner := bufio.NewScanner(stdout)
				scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
				for scanner.Scan() {
					lines <- scanner.Text()
				}
			}()
			type response struct {
				Type, Command, ID string
				Success           bool
				Data              struct{ SessionID, SessionFile string }
			}
			var written []string
			var answer *response
			const answerWithin = time.Minute
			deadline := time.After(answerWithin)
			ended := false
		read:
			for answer == nil {
				select {
				case line, open := <-lines:
					if !open {
						ended = true
						break read
					}
					written = append(written, line)
					var frame response
					if json.Unmarshal([]byte(line), &frame) == nil && frame.Type == "response" {
						answer = &frame
					}
				case <-deadline:
					break read
				}
			}
			if err := stdin.Close(); err != nil {
				t.Fatal(err)
			}
			for line := range lines {
				written = append(written, line)
			}
			exit := cmd.Wait()

			// A frame can carry text too (a notify), so the pinned binary's own move question and
			// refusal for this case (promptMoveSession and openResumeTarget in main.ts) count there.
			for _, line := range written {
				lower := strings.ToLower(line)
				if !json.Valid([]byte(line)) || strings.Contains(lower, "[y/n]") || strings.Contains(lower, "into the current directory?") ||
					strings.Contains(lower, "run interactively") {
					t.Errorf("%s wrote %q on stdout, its RPC stream: a question or a refusal, where a protocol mode asks nothing", run, line)
				}
			}
			switch {
			case answer == nil && ended:
				t.Fatalf("%s ended (%v) before it answered get_state\nstdout: %s\nstderr: %s", run, exit, strings.Join(written, "\n"), stderr.String())
			case answer == nil:
				t.Fatalf("%s answered no get_state within %s of its frame, as a launch that read the frame as the answer to a question would\nstdout: %s\nstderr: %s",
					run, answerWithin, strings.Join(written, "\n"), stderr.String())
			}
			if answer.ID != "1" || answer.Command != "get_state" || !answer.Success {
				t.Errorf("%s first responded %+v, want get_state id 1 answered with success\nstderr: %s", run, *answer, stderr.String())
			}
			if answer.Data.SessionID != id || answer.Data.SessionFile != stored {
				t.Errorf("%s runs session %s in %s, want the stored %s where it is, in %s", run, answer.Data.SessionID, answer.Data.SessionFile, id, stored)
			}
			if exit != nil {
				t.Errorf("%s ended with %v once its input closed, want a clean end\nstderr: %s", run, exit, stderr.String())
			}
			if after, _ := header(); !bytes.Equal(after, before) {
				t.Errorf("the stored session's header is now %s, want it still %s, recording the gone directory", after, before)
			}
			if files := testbin.SessionFiles(t, sessions); !slices.Equal(files, saved) {
				t.Errorf("the profile holds %q after the resume, want only the stored %q: no copy filed under the launch directory's session directory", files, saved)
			}
		})
	}
}
