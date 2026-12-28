package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testlaunch"
)

const (
	launchAdapterRoot   = "/tmp/legion-e2e-relaunch/roots/r1"
	launchAdapterLegion = "/tmp/legion-e2e-relaunch/bin/legion"
)

func launchAdapterFrame(t *testing.T, shape string) testlaunch.Command {
	t.Helper()
	path := filepath.Join("testdata", "launch-adapter", shape+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var frame testlaunch.Frame
	if err := decoder.Decode(&frame); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	if !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(frame.Header.Head) || !strings.Contains(frame.Header.Capture, "TestCaptureLaunchAdapterFrames") {
		t.Fatalf("%s names the head %q and the capture %q, want the commit it was rendered at and the command that captured it", path, frame.Header.Head, frame.Header.Capture)
	}
	if len(frame.Argv) < 2 || frame.Argv[1] != "worker-shim" || len(frame.Env) == 0 {
		t.Fatalf("%s holds the argv %q and %d environment entries, want a `legion worker-shim` start", path, frame.Argv, len(frame.Env))
	}
	return frame.Command
}

func launchAdapterScript(command testlaunch.Command) int {
	for i := 2; i < len(command.Argv); i++ {
		if command.Argv[i-2] == "/bin/sh" && command.Argv[i-1] == "-c" {
			return i
		}
	}
	return -1
}

func launchAdapterEnvAt(t *testing.T, command testlaunch.Command, name string) string {
	t.Helper()
	at := slices.IndexFunc(command.Env, func(entry string) bool { return strings.HasPrefix(entry, name+"=") })
	if at < 0 {
		t.Fatalf("the environment holds no %s", name)
	}
	return fmt.Sprintf("env[%d] (%s)", at, name)
}

func launchAdapterArgAt(t *testing.T, command testlaunch.Command, word string) int {
	t.Helper()
	at := slices.Index(command.Argv, word)
	if at < 0 {
		t.Fatalf("the argv %q holds no %s", command.Argv, word)
	}
	return at
}

func checkTheRuleAlone(t *testing.T, original, rewritten testlaunch.Command, scriptMoves int) {
	t.Helper()
	if len(rewritten.Argv) != len(original.Argv) || len(rewritten.Env) != len(original.Env) {
		t.Fatalf("the rewrite holds %d words and %d variables, want the original's %d and %d", len(rewritten.Argv), len(rewritten.Env), len(original.Argv), len(original.Env))
	}
	if rewritten.Argv[0] != launchAdapterLegion {
		t.Errorf("argv[0] is %s, want the real legion %s", rewritten.Argv[0], launchAdapterLegion)
	}
	script := launchAdapterScript(original)
	for i := 1; i < len(original.Argv); i++ {
		o, r := original.Argv[i], rewritten.Argv[i]
		switch {
		case i == script:
			if back := strings.ReplaceAll(r, launchAdapterRoot, ""); back != o {
				t.Errorf("argv[%d], the start script, is more than the original with roots put in:\n%s", i, r)
			}
			if got := strings.Count(r, launchAdapterRoot); got != scriptMoves {
				t.Errorf("the start script holds the root %d times, want %d:\n%s", got, scriptMoves, r)
			}
			for _, after := range strings.Split(r, launchAdapterRoot)[1:] {
				word := strings.FieldsFunc(after, func(c rune) bool { return strings.ContainsRune(" \t\n'\"", c) })
				if len(word) == 0 || !strings.HasPrefix(after, word[0]) || !testlaunch.PodPath(word[0]) {
					t.Errorf("the start script puts the root in front of %.40q, no pod path", after)
				}
			}
		case testlaunch.PodPath(o) && r != launchAdapterRoot+o:
			t.Errorf("argv[%d] is %q, want the pod path %s under the root", i, r, o)
		case !testlaunch.PodPath(o) && r != o:
			t.Errorf("argv[%d] is %q, want %q as it was", i, r, o)
		}
	}
	for i, entry := range original.Env {
		name, value, _ := strings.Cut(entry, "=")
		want := entry
		if testlaunch.PodPath(value) {
			want = name + "=" + launchAdapterRoot + value
		}
		if rewritten.Env[i] != want {
			t.Errorf("env[%d] is %q, want %q", i, rewritten.Env[i], want)
		}
	}
}

// The launch adapter rewrites each start command the Sandbox runtime renders by its one rule and
// nothing else, over the four shapes the runtime's TestCaptureLaunchAdapterFrames captured: a launch
// with no plugins of its own, launches that install a pair from tarball paths and from exact
// versions, and a Resume. Each row finds the rule applied, apart from the adapter's own comparison
// (checkTheRuleAlone), and names what it moved and what it kept: the boot token's file and the
// prompt under the private directory, the plugin roots, the workspace and the scratch move; the
// worker stream's, the daemon's and Envoy's URLs, the agent's executable, the home and the resumed
// session's file stay. The rows after them change the correct rewrite of a shape by one token each,
// and the comparison refuses each, at that token: a changed URL, a changed credential, a path outside
// the four prefixes moved, a token dropped and a token added, and the real legion swapped.
func TestTheLaunchAdapterRewritesOnlyThePodPathPrefixes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		shape                                                   string
		moved, kept, movedEnv, keptEnv, movedScript, keptScript []string
		scriptMoves                                             int
	}{
		{
			shape: "no-plugins",
			moved: []string{"/var/run/legion/private/g1/LEGION_BOOT_TOKEN", "/var/run/legion/private/g1/system-prompt.md", "/opt/legion/pi-envoy", "/opt/legion/pi-legion"},
			kept:  []string{"tcp://192.0.2.250:13371", "/opt/omp/bin/omp", "--extension", "@default", "30s"},
			movedEnv: []string{"LEGION_BOOT_TOKEN_FILE", "ENVOY_TOKEN_FILE", "LEGION_WORKSPACE", "XDG_STATE_HOME", "TMPDIR", "BUN_INSTALL_CACHE_DIR",
				"GOCACHE", "PATH"},
			keptEnv: []string{"LEGION_DAEMON_URL", "ENVOY_URL", "ENVOY_NATS_URL", "LEGION_ISSUE", "LEGION_ROLE", "XDG_CONFIG_HOME", "PI_SHELL_PREFIX", "GH_TOKEN"},
		},
		{
			shape: "tarball-install",
			moved: []string{"/var/run/legion/private/g1/LEGION_BOOT_TOKEN", "/legion/scratch/state/tester/legion-plugins/g1/node_modules/@sjawhar/pi-envoy",
				"/legion/scratch/state/tester/legion-plugins/g1/node_modules/@sjawhar/pi-legion"},
			kept:        []string{"tcp://192.0.2.250:13371", "/opt/omp/bin/omp", "/bin/sh", "-c", "legion-start", "0"},
			movedEnv:    []string{"LEGION_BOOT_TOKEN_FILE", "XDG_STATE_HOME", "BUN_INSTALL_CACHE_DIR"},
			keptEnv:     []string{"LEGION_DAEMON_URL", "ENVOY_URL"},
			movedScript: []string{"/legion/scratch/state/tester/legion-plugins", "/legion/scratch/state/tester/legion-plugins/g1", "/usr/local/bin/bun"},
			keptScript: []string{"/tmp/legion-e2e-pack/pi-legion/sjawhar-pi-legion-18.14.1.tgz", "/tmp/legion-e2e-pack/pi-envoy/sjawhar-pi-envoy-18.14.1.tgz",
				"/usr/bin/flock", "/node_modules/@sjawhar/pi-legion/package.json"},
			scriptMoves: 5,
		},
		{
			shape: "version-install",
			moved: []string{"/var/run/legion/private/g1/LEGION_BOOT_TOKEN", "/legion/scratch/state/tester/legion-plugins/g1/node_modules/@sjawhar/pi-envoy",
				"/legion/scratch/state/tester/legion-plugins/g1/node_modules/@sjawhar/pi-legion"},
			kept:        []string{"tcp://192.0.2.250:13371", "/opt/omp/bin/omp", "/bin/sh"},
			movedEnv:    []string{"LEGION_BOOT_TOKEN_FILE", "BUN_INSTALL_CACHE_DIR"},
			keptEnv:     []string{"LEGION_DAEMON_URL"},
			movedScript: []string{"/legion/scratch/state/tester/legion-plugins/g1", "/usr/local/bin/bun"},
			keptScript:  []string{"@sjawhar/pi-legion@9.7.0", "@sjawhar/pi-envoy@9.6.1", "/usr/bin/flock"},
			scriptMoves: 5,
		},
		{
			shape: "resume",
			moved: []string{"/var/run/legion/private/g2/LEGION_BOOT_TOKEN", "/var/run/legion/private/g2/system-prompt.md", "/opt/legion/pi-envoy"},
			kept: []string{"tcp://192.0.2.250:13371", "/opt/omp/bin/omp",
				"--resume=/home/legion/.omp/profiles/legion/agent/sessions/--legion-workspaces-sjawhar-legion-smoke-legion-208--/2026-09-23T12-00-00-000Z_0198.jsonl", "--resume-in-cwd"},
			movedEnv: []string{"LEGION_BOOT_TOKEN_FILE", "ENVOY_TOKEN_FILE", "LEGION_WORKSPACE"},
			keptEnv:  []string{"LEGION_DAEMON_URL", "LEGION_GENERATION", "OMP_SESSION_EXCLUSIVE"},
		},
	} {
		t.Run(row.shape, func(t *testing.T) {
			t.Parallel()
			original := launchAdapterFrame(t, row.shape)
			rewritten := testlaunch.Rewrite(original, launchAdapterRoot, launchAdapterLegion)
			if err := testlaunch.Compare(original, rewritten, launchAdapterRoot, launchAdapterLegion); err != nil {
				t.Fatalf("the comparison refuses the adapter's own rewrite of %s: %v", row.shape, err)
			}
			checkTheRuleAlone(t, original, rewritten, row.scriptMoves)
			for _, word := range row.moved {
				if at := launchAdapterArgAt(t, original, word); rewritten.Argv[at] != launchAdapterRoot+word {
					t.Errorf("argv[%d] is %q, want %s under the root", at, rewritten.Argv[at], word)
				}
			}
			for _, word := range row.kept {
				if at := launchAdapterArgAt(t, original, word); rewritten.Argv[at] != word {
					t.Errorf("argv[%d] is %q, want %s as it was", at, rewritten.Argv[at], word)
				}
			}
			for _, name := range row.movedEnv {
				o, r := shimwire.EnvValue(original.Env, name), shimwire.EnvValue(rewritten.Env, name)
				if !testlaunch.PodPath(o) || r != launchAdapterRoot+o {
					t.Errorf("%s=%q became %q, want the pod path under the root", name, o, r)
				}
			}
			for _, name := range row.keptEnv {
				launchAdapterEnvAt(t, original, name)
				if o, r := shimwire.EnvValue(original.Env, name), shimwire.EnvValue(rewritten.Env, name); r != o {
					t.Errorf("%s=%q became %q, want it as it was", name, o, r)
				}
			}
			script := launchAdapterScript(original)
			if (script >= 0) != (row.movedScript != nil) {
				t.Fatalf("the %s start command's argv holds a start script at %d, and the row names its words %q", row.shape, script, row.movedScript)
			}
			for _, word := range row.movedScript {
				if !strings.Contains(original.Argv[script], "'"+word+"'") && !strings.Contains(original.Argv[script], " "+word+" ") {
					t.Fatalf("the start script names no %s as a word of its own:\n%s", word, original.Argv[script])
				}
				if strings.Count(rewritten.Argv[script], launchAdapterRoot+word) != strings.Count(original.Argv[script], word) {
					t.Errorf("the start script does not name each %s under the root:\n%s", word, rewritten.Argv[script])
				}
			}
			for _, word := range row.keptScript {
				if !strings.Contains(original.Argv[script], word) || strings.Contains(rewritten.Argv[script], launchAdapterRoot+word) {
					t.Errorf("the start script moved %s, or never named it:\n%s", word, rewritten.Argv[script])
				}
			}
		})
	}

	plain := launchAdapterFrame(t, "no-plugins")
	installing := launchAdapterFrame(t, "tarball-install")
	set := func(command testlaunch.Command, name, value string) testlaunch.Command {
		env := slices.Clone(command.Env)
		env[slices.IndexFunc(env, func(entry string) bool { return strings.HasPrefix(entry, name+"=") })] = name + "=" + value
		return testlaunch.Command{Argv: command.Argv, Env: env}
	}
	setArg := func(command testlaunch.Command, at int, word string) testlaunch.Command {
		argv := slices.Clone(command.Argv)
		argv[at] = word
		return testlaunch.Command{Argv: argv, Env: command.Env}
	}
	connect := launchAdapterArgAt(t, plain, "tcp://192.0.2.250:13371")
	agent := launchAdapterArgAt(t, plain, "/opt/omp/bin/omp")
	safety := launchAdapterArgAt(t, plain, "--pod-safety")
	script := launchAdapterScript(installing)
	home := shimwire.EnvValue(plain.Env, "XDG_CONFIG_HOME")
	for _, row := range []struct {
		name     string
		original testlaunch.Command
		change   func(rewritten testlaunch.Command) testlaunch.Command
		want     testlaunch.Offence
	}{
		{
			name: "the worker stream's URL changed", original: plain,
			change: func(r testlaunch.Command) testlaunch.Command { return setArg(r, connect, "tcp://127.0.0.1:13371") },
			want:   testlaunch.Offence{At: fmt.Sprintf("argv[%d]", connect), Kind: testlaunch.Changed},
		},
		{
			name: "the daemon's URL changed", original: plain,
			change: func(r testlaunch.Command) testlaunch.Command {
				return set(r, "LEGION_DAEMON_URL", "http://192.0.2.99:13370")
			},
			want: testlaunch.Offence{At: launchAdapterEnvAt(t, plain, "LEGION_DAEMON_URL"), Kind: testlaunch.Changed},
		},
		{
			name: "a credential changed", original: plain,
			change: func(r testlaunch.Command) testlaunch.Command { return set(r, "GH_TOKEN", "ghs_another") },
			want:   testlaunch.Offence{At: launchAdapterEnvAt(t, plain, "GH_TOKEN"), Kind: testlaunch.Changed},
		},
		{
			name: "the boot token's file moved elsewhere", original: plain,
			change: func(r testlaunch.Command) testlaunch.Command {
				return set(r, "LEGION_BOOT_TOKEN_FILE", launchAdapterRoot+"/var/run/legion/private/g9/LEGION_BOOT_TOKEN")
			},
			want: testlaunch.Offence{At: launchAdapterEnvAt(t, plain, "LEGION_BOOT_TOKEN_FILE"), Kind: testlaunch.Changed},
		},
		{
			name: "the agent's executable, outside the four prefixes, moved", original: plain,
			change: func(r testlaunch.Command) testlaunch.Command {
				return setArg(r, agent, launchAdapterRoot+"/opt/omp/bin/omp")
			},
			want: testlaunch.Offence{At: fmt.Sprintf("argv[%d]", agent), Kind: testlaunch.Changed},
		},
		{
			name: "the home, outside the four prefixes, moved", original: plain,
			change: func(r testlaunch.Command) testlaunch.Command {
				return set(r, "XDG_CONFIG_HOME", launchAdapterRoot+home)
			},
			want: testlaunch.Offence{At: launchAdapterEnvAt(t, plain, "XDG_CONFIG_HOME"), Kind: testlaunch.Changed},
		},
		{
			name: "the script's flock, outside the four prefixes, moved", original: installing,
			change: func(r testlaunch.Command) testlaunch.Command {
				return setArg(r, script, strings.Replace(r.Argv[script], "/usr/bin/flock", launchAdapterRoot+"/usr/bin/flock", 1))
			},
			want: testlaunch.Offence{At: fmt.Sprintf("argv[%d], word %d of its script", script, launchAdapterScriptWord(t, installing.Argv[script], "/usr/bin/flock")),
				Kind: testlaunch.Changed},
		},
		{
			name: "a tarball the script installs changed", original: installing,
			change: func(r testlaunch.Command) testlaunch.Command {
				return setArg(r, script, strings.Replace(r.Argv[script], "sjawhar-pi-legion-18.14.1.tgz", "sjawhar-pi-legion-18.14.0.tgz", 1))
			},
			want: testlaunch.Offence{At: fmt.Sprintf("argv[%d], word %d of its script", script,
				launchAdapterScriptWord(t, installing.Argv[script], "/tmp/legion-e2e-pack/pi-legion/sjawhar-pi-legion-18.14.1.tgz")), Kind: testlaunch.Changed},
		},
		{
			name: "an argument dropped", original: plain,
			change: func(r testlaunch.Command) testlaunch.Command {
				return testlaunch.Command{Argv: slices.Delete(slices.Clone(r.Argv), safety, safety+1), Env: r.Env}
			},
			want: testlaunch.Offence{At: fmt.Sprintf("argv[%d]", safety), Kind: testlaunch.Dropped},
		},
		{
			name: "an argument added", original: plain,
			change: func(r testlaunch.Command) testlaunch.Command {
				return testlaunch.Command{Argv: slices.Insert(slices.Clone(r.Argv), safety+1, "--no-pod-safety"), Env: r.Env}
			},
			want: testlaunch.Offence{At: fmt.Sprintf("argv[%d]", safety+1), Kind: testlaunch.Added},
		},
		{
			name: "a variable dropped", original: plain,
			change: func(r testlaunch.Command) testlaunch.Command {
				at := slices.IndexFunc(r.Env, func(entry string) bool { return strings.HasPrefix(entry, "ENVOY_URL=") })
				return testlaunch.Command{Argv: r.Argv, Env: slices.Delete(slices.Clone(r.Env), at, at+1)}
			},
			want: testlaunch.Offence{At: strings.TrimSuffix(launchAdapterEnvAt(t, plain, "ENVOY_URL"), " (ENVOY_URL)"), Kind: testlaunch.Dropped},
		},
		{
			name: "a variable added", original: plain,
			change: func(r testlaunch.Command) testlaunch.Command {
				return testlaunch.Command{Argv: r.Argv, Env: append(slices.Clone(r.Env), "LEGION_SANDBOX=1")}
			},
			want: testlaunch.Offence{At: fmt.Sprintf("env[%d]", len(plain.Env)), Kind: testlaunch.Added},
		},
		{
			name: "a shell option of the script changed", original: installing,
			change: func(r testlaunch.Command) testlaunch.Command {
				return setArg(r, script, strings.Replace(r.Argv[script], "set -eu", "set -eux", 1))
			},
			want: testlaunch.Offence{At: fmt.Sprintf("argv[%d], word 2 of its script", script), Kind: testlaunch.Changed},
		},
		{
			name: "the real legion swapped", original: plain,
			change: func(r testlaunch.Command) testlaunch.Command { return setArg(r, 0, "/usr/local/bin/legion") },
			want:   testlaunch.Offence{At: "argv[0]", Kind: testlaunch.NotLegion},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			refused := row.change(testlaunch.Rewrite(row.original, launchAdapterRoot, launchAdapterLegion))
			err := testlaunch.Compare(row.original, refused, launchAdapterRoot, launchAdapterLegion)
			var offence *testlaunch.Offence
			if !errors.As(err, &offence) || *offence != row.want {
				t.Fatalf("the comparison answers %v, want the offence %q", err, row.want.Error())
			}
		})
	}
}

func launchAdapterScriptWord(t *testing.T, script, word string) int {
	t.Helper()
	at := strings.Index(script, word)
	if at < 0 {
		t.Fatalf("the start script names no %s", word)
	}
	words := 0
	inWord := false
	for _, c := range []byte(script[:at]) {
		if strings.IndexByte(" \t\n'\"`=:;()|&<>{}$\\", c) >= 0 {
			if inWord {
				words++
			}
			words++
			inWord = false
			continue
		}
		inWord = true
	}
	if inWord {
		t.Fatalf("%s does not start a word of the start script", word)
	}
	return words
}

// The diff the launch adapter writes of a launch holds no credential, whatever the launch's
// environment and argv carry: a run's own GitHub token, Envoy token, database password, the
// password of its database's URL and an OpenTelemetry exporter's bearer header, which the launcher
// hands the role process from its own environment, and a secret and a key on the shim's command
// line, as a flag's next argument and joined to the flag. The diff still says what the rewrite
// moved, of a value it shows and of one it masks, and a masked value the rewrite kept reads the
// same before and after it.
func TestTheLaunchAdapterDiffHoldsNoCredential(t *testing.T) {
	t.Parallel()
	var (
		ghToken     = "ghs_" + randomSuffix(t) + randomSuffix(t) + randomSuffix(t)
		envoyToken  = "evt_" + randomSuffix(t)
		pgPassword  = randomSuffix(t) + randomSuffix(t)
		otelBearer  = "otl_" + randomSuffix(t)
		shimSecret  = "rs_" + randomSuffix(t)
		shimKey     = "ak_" + randomSuffix(t)
		databaseURL = (&url.URL{Scheme: "postgres", User: url.UserPassword("legion", pgPassword), Host: "127.0.0.1:5432",
			Path: "/legion_test", RawQuery: "sslmode=disable"}).String()
	)
	const credentials = "GH_TOKEN, ENVOY_TOKEN, PGPASSWORD, LEGION_TEST_PG_DSN's password, OTEL_EXPORTER_OTLP_HEADERS' bearer, --registration-secret's value and --api-key's"
	frame := launchAdapterFrame(t, "no-plugins")
	safety := launchAdapterArgAt(t, frame, "--pod-safety")
	original := testlaunch.Command{
		Argv: slices.Insert(slices.Clone(frame.Argv), safety+1, "--registration-secret", shimSecret, "--api-key="+shimKey),
		Env: append(slices.Clone(frame.Env), "GH_TOKEN="+ghToken, "ENVOY_TOKEN="+envoyToken, "PGPASSWORD="+pgPassword,
			"LEGION_TEST_PG_DSN="+databaseURL, "OTEL_EXPORTER_OTLP_HEADERS=Authorization=Bearer "+otelBearer),
	}
	rewritten := testlaunch.Rewrite(original, launchAdapterRoot, launchAdapterLegion)
	if err := testlaunch.Compare(original, rewritten, launchAdapterRoot, launchAdapterLegion); err != nil {
		t.Fatalf("the comparison refuses the adapter's own rewrite: %v", err)
	}
	diff := testlaunch.NewDiff(testlaunch.Pod{Issue: "T0A1B2C3D4-1", Role: "implementer", Root: launchAdapterRoot, Private: "/tmp/legion-e2e-relaunch/private/1"}, original, rewritten)
	written, err := testlaunch.WriteDiff(t.TempDir(), diff)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(written)
	if err != nil {
		t.Fatal(err)
	}
	for _, credential := range []string{ghToken, envoyToken, pgPassword, otelBearer, shimSecret, shimKey} {
		if bytes.Contains(raw, []byte(credential)) {
			t.Errorf("the diff %s holds the credential %s; want each of %s redacted:\n%s", written, credential, credentials, raw)
		}
	}
	workspace := shimwire.EnvValue(original.Env, "LEGION_WORKSPACE")
	want := testlaunch.Change{At: launchAdapterEnvAt(t, original, "LEGION_WORKSPACE"), From: "LEGION_WORKSPACE=" + workspace, To: "LEGION_WORKSPACE=" + launchAdapterRoot + workspace}
	if !slices.Contains(diff.Changed, want) || diff.Generation != "1" || !strings.HasPrefix(filepath.Base(written), "T0A1B2C3D4-1-implementer-g1-") {
		t.Errorf("the diff %s names generation %q and the changes %+v, want generation 1 and among them %+v", written, diff.Generation, diff.Changed, want)
	}
	var kept testlaunch.Diff
	if err := json.Unmarshal(raw, &kept); err != nil {
		t.Fatalf("decode the diff %s: %v", written, err)
	}
	for _, row := range []struct {
		name  string
		moved bool
	}{{"LEGION_BOOT_TOKEN_FILE", true}, {"OTEL_EXPORTER_OTLP_HEADERS", false}} {
		at := slices.IndexFunc(original.Env, func(entry string) bool { return strings.HasPrefix(entry, row.name+"=") })
		if o, r := kept.Original.Env[at], kept.Rewritten.Env[at]; (o != r) != row.moved {
			t.Errorf("the diff %s holds %q before the rewrite and %q after it, want the two to differ only where the rewrite moved %s's value (moved: %t)",
				written, o, r, row.name, row.moved)
		}
	}
}
