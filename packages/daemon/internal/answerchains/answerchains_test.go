package answerchains_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/answerchains"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/omplaunch"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// noChain is an overlay that sets a setting other than the chains.
const noChain = "modelRoles:\n  default: anthropic/claude-opus-5-5\n"

// chainOverlay is an overlay that sets the one fallback chain name to selectors.
func chainOverlay(name string, selectors ...string) string {
	var body strings.Builder
	body.WriteString("retry:\n  fallbackChains:\n    " + name + ":\n")
	for _, selector := range selectors {
		body.WriteString("      - " + selector + "\n")
	}
	return body.String()
}

// writeOverlay writes body to name under dir, making the directories it needs, and returns its
// path.
func writeOverlay(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// fixture is one test's pinned Oh My Pi, env, what the daemon's getenv answers (the binary as
// LEGION_OMP_PATH, and no HOME), and home, the read's home: a directory of the test's own, with the
// binary's natives linked into it.
type fixture struct {
	omp, home string
	env       map[string]string
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	omp := testbin.OMP(t)
	home := t.TempDir()
	testbin.OMPHome(t, omp, home)
	return fixture{omp: omp, home: home, env: map[string]string{
		"LEGION_OMP_PATH": omp, "PATH": "/usr/local/bin:/usr/bin:/bin", "TMPDIR": t.TempDir(), "LANG": "C.UTF-8",
	}}
}

func (f fixture) getenv(name string) string { return f.env[name] }

// resolver is a Resolver over the fixture's Oh My Pi, started with the plain starter, whose lines
// log takes as JSON.
func (f fixture) resolver(log *testlog.Buffer, operator []string, roleFiles map[claim.Role][]string) answerchains.Resolver {
	return answerchains.Resolver{
		Operator: operator, RoleFiles: roleFiles,
		Read: answerchains.Read("", f.getenv, f.home, procgroup.NoReaper),
		Log:  slog.New(slog.NewJSONHandler(log, nil)),
	}
}

// printed is the value the pinned Oh My Pi itself prints for list, run as the read runs it.
func (f fixture) printed(t *testing.T, list []string) json.RawMessage {
	t.Helper()
	return printedChains(t, f.omp, "/", append(minimal(f.getenv, f.home), "PI_CONFIG_FILES="+strings.Join(list, ":")))
}

// refusal is the last `error:` line of the pinned Oh My Pi's refusal of list, run as the read
// runs it.
func (f fixture) refusal(t *testing.T, list []string) string {
	t.Helper()
	stdout, stderr, err := ompRun(t, f.omp, "/", append(minimal(f.getenv, f.home), "PI_CONFIG_FILES="+strings.Join(list, ":")))
	if err == nil {
		t.Fatalf("Oh My Pi printed %s for %q, want a refusal", stdout, list)
	}
	lines := strings.Split(stderr+"\n"+stdout, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); strings.HasPrefix(line, "error:") {
			return line
		}
	}
	t.Fatalf("Oh My Pi refused %q (%v) with no error line:\n%s%s", list, err, stdout, stderr)
	return ""
}

// minimal is the environment the read runs with: PATH, TMPDIR and LANG from getenv, and HOME set
// to home.
func minimal(getenv func(string) string, home string) []string {
	env := []string{"HOME=" + home}
	for _, name := range []string{"PATH", "TMPDIR", "LANG"} {
		if value := getenv(name); value != "" {
			env = append(env, name+"="+value)
		}
	}
	return env
}

// ompRun runs omp's `config get retry.fallbackChains --json` in dir under env alone.
func ompRun(t *testing.T, omp, dir string, env []string) (stdout, stderr string, err error) {
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), omp, "config", "get", "retry.fallbackChains", "--json")
	cmd.Dir, cmd.Env = dir, env
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	return out.String(), errOut.String(), err
}

// printedChains is the value omp prints for retry.fallbackChains in dir under env alone, which
// must exit 0.
func printedChains(t *testing.T, omp, dir string, env []string) json.RawMessage {
	t.Helper()
	stdout, stderr, err := ompRun(t, omp, dir, env)
	if err != nil {
		t.Fatalf("Oh My Pi under %q: %v\n%s%s", env, err, stdout, stderr)
	}
	var printed struct {
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal([]byte(stdout), &printed); err != nil {
		t.Fatalf("Oh My Pi printed %q: %v", stdout, err)
	}
	return printed.Value
}

// tokens is raw's JSON tokens in order, so two values are alike only when they hold the same
// members, with the same values, in the same order.
func tokens(t *testing.T, raw json.RawMessage) []json.Token {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var all []json.Token
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			return all
		}
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		all = append(all, token)
	}
}

// members is the names of the members of raw, a JSON object, in order.
func members(t *testing.T, raw json.RawMessage) []string {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		t.Fatalf("%s is no JSON object", raw)
	}
	var names []string
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		names = append(names, token.(string))
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
	}
	return names
}

// requireChains fails unless want, what Oh My Pi printed for the whole list, holds a chain under
// each of names, and got is the same value, member for member and in Oh My Pi's order.
func requireChains(t *testing.T, got, want json.RawMessage, names ...string) {
	t.Helper()
	printed := members(t, want)
	for _, name := range names {
		if !slices.Contains(printed, name) {
			t.Fatalf("Oh My Pi printed %s for the whole list, which holds no chain %q", want, name)
		}
	}
	if got == nil {
		t.Fatalf("Chains answered no chain, want what Oh My Pi printed for the whole list: %s", want)
	}
	if !reflect.DeepEqual(tokens(t, got), tokens(t, want)) {
		t.Fatalf("Chains answered %s, want what Oh My Pi printed for the whole list, member for member and in its order: %s", got, want)
	}
}

// logLines is each line log took, decoded.
func logLines(t *testing.T, log *testlog.Buffer) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, line := range strings.Split(log.String(), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		lines = append(lines, record)
	}
	return lines
}

// oneLine is the one line log took, which must be a warning naming role.
func oneLine(t *testing.T, log *testlog.Buffer, role claim.Role) map[string]any {
	t.Helper()
	lines := logLines(t, log)
	if len(lines) != 1 {
		t.Fatalf("the log took %d lines, want one:\n%s", len(lines), log.String())
	}
	if lines[0]["level"] != "WARN" || lines[0]["role"] != string(role) {
		t.Fatalf("the log line %v is no warning naming the %s", lines[0], role)
	}
	return lines[0]
}

// (1a) A role whose own overlay holds a chain is answered that chain, under the operator's overlay.
func TestTheAnswerIsTheChainOfTheRolesOwnOverlay(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	dir := t.TempDir()
	operator := writeOverlay(t, dir, "operator.yml", noChain)
	own := writeOverlay(t, dir, "implementer.yml", chainOverlay("default", "anthropic/claude-opus-5-5", "openai/gpt-5"))
	var log testlog.Buffer
	r := f.resolver(&log, []string{operator}, map[claim.Role][]string{claim.RoleImplementer: {own}})

	got := r.Chains(testwait.Context(t), "ACME-1", "ACME-7", claim.RoleImplementer)
	requireChains(t, got, f.printed(t, []string{operator, own}), "default")
	if lines := logLines(t, &log); len(lines) != 0 {
		t.Errorf("the log took %v, want nothing", lines)
	}
}

// (1b) A role under an arm whose overlay adds a chain key is answered the arm's key beside the
// role's own, over the arms Arms answers for the question's tree, issue and role.
func TestAnArmsOverlayAddsItsChainKeyToTheRoles(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	dir := t.TempDir()
	own := writeOverlay(t, dir, "implementer.yml", chainOverlay("default", "anthropic/claude-opus-5-5", "openai/gpt-5"))
	arm := writeOverlay(t, dir, "slow-arm.yml", chainOverlay("slow", "openai/gpt-5", "anthropic/claude-opus-5-5"))
	var log testlog.Buffer
	r := f.resolver(&log, nil, map[claim.Role][]string{claim.RoleImplementer: {own}})
	var asked []string
	r.Arms = func(_ context.Context, tree, issue string, role claim.Role) (experiment.Arms, error) {
		asked = append(asked, tree, issue, string(role))
		return experiment.Arms{Variants: []runtime.Variant{{Experiment: "fallbacks", Name: "slow", ConfigFiles: []string{arm}}}}, nil
	}

	got := r.Chains(testwait.Context(t), "ACME-1", "ACME-7", claim.RoleImplementer)
	requireChains(t, got, f.printed(t, []string{own, arm}), "default", "slow")
	if want := []string{"ACME-1", "ACME-7", "implementer"}; !slices.Equal(asked, want) {
		t.Errorf("Arms was asked %q, want %q", asked, want)
	}
}

// (1c) An operator overlay and the role's own overlay that each set another chain key both reach
// the answer.
func TestTheOperatorsChainKeyAndTheRolesBothReachTheAnswer(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	dir := t.TempDir()
	operator := writeOverlay(t, dir, "operator.yml", chainOverlay("smol", "anthropic/claude-haiku-4-5", "openai/gpt-5-mini"))
	own := writeOverlay(t, dir, "implementer.yml", chainOverlay("default", "anthropic/claude-opus-5-5", "openai/gpt-5"))
	var log testlog.Buffer
	r := f.resolver(&log, []string{operator}, map[claim.Role][]string{claim.RoleImplementer: {own}})

	got := r.Chains(testwait.Context(t), "ACME-1", "ACME-7", claim.RoleImplementer)
	requireChains(t, got, f.printed(t, []string{operator, own}), "smol", "default")
}

// (2a) An overlay of the list this process cannot read, which Oh My Pi refuses too, answers no
// chain, reads nothing, and logs one line naming the role and that file.
func TestAnOverlayTheDaemonCannotReadAnswersNoChainAndLogsTheRoleAndTheFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		unreadable func(t *testing.T, dir string) string
	}{
		{"a path that does not exist", func(_ *testing.T, dir string) string { return filepath.Join(dir, "missing.yml") }},
		{"a file of mode 000", func(t *testing.T, dir string) string {
			if os.Geteuid() == 0 {
				t.Skip("root opens a file of mode 000")
			}
			file := writeOverlay(t, dir, "locked.yml", chainOverlay("slow", "openai/gpt-5"))
			if err := os.Chmod(file, 0); err != nil {
				t.Fatal(err)
			}
			return file
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			dir := t.TempDir()
			own := writeOverlay(t, dir, "implementer.yml", chainOverlay("default", "anthropic/claude-opus-5-5", "openai/gpt-5"))
			bad := tc.unreadable(t, dir)
			f.refusal(t, []string{own, bad})
			var log testlog.Buffer
			r := f.resolver(&log, nil, map[claim.Role][]string{claim.RoleImplementer: {own, bad}})
			reads, read := 0, r.Read
			r.Read = func(ctx context.Context, overlays []string) (json.RawMessage, error) {
				reads++
				return read(ctx, overlays)
			}

			if got := r.Chains(testwait.Context(t), "ACME-1", "ACME-7", claim.RoleImplementer); got != nil {
				t.Fatalf("Chains answered %s, want no chain", got)
			}
			if reads != 0 {
				t.Errorf("Chains read the chains %d times, want none before a file it cannot read", reads)
			}
			if line := oneLine(t, &log, claim.RoleImplementer); line["file"] != bad || line["error"] == nil {
				t.Errorf("the log line %v names no file %s and its error", line, bad)
			}
		})
	}
}

// (2b) UnreadableRoles names the role and each file of the same layout once, an arm's copy of a
// file included, with the boot line that names both, and names no role whose files are all
// readable.
func TestUnreadableRolesNamesTheRoleAndTheFileAndNoRoleWhoseFilesAreReadable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	operator := writeOverlay(t, dir, "operator.yml", noChain)
	own := writeOverlay(t, dir, "implementer.yml", chainOverlay("default", "anthropic/claude-opus-5-5"))
	planner := writeOverlay(t, dir, "planner.yml", chainOverlay("default", "openai/gpt-5"))
	missing := filepath.Join(dir, "missing.yml")
	roleFiles := map[claim.Role][]string{claim.RoleImplementer: {own, missing}, claim.RolePlanner: {planner}}
	want := []string{"implementer " + missing}
	if os.Geteuid() != 0 {
		locked := writeOverlay(t, dir, "locked.yml", chainOverlay("slow", "openai/gpt-5"))
		if err := os.Chmod(locked, 0); err != nil {
			t.Fatal(err)
		}
		roleFiles[claim.RoleImplementer] = append(roleFiles[claim.RoleImplementer], locked)
		want = append(want, "implementer "+locked)
	}
	declared := []runtime.Variant{{Experiment: "fallbacks", Name: "slow", ConfigFiles: []string{missing}, Roles: []claim.Role{claim.RoleImplementer}}}

	got := answerchains.UnreadableRoles([]string{operator}, roleFiles, []claim.Role{claim.RoleImplementer, claim.RolePlanner}, declared)
	var named []string
	for _, u := range got {
		named = append(named, string(u.Role)+" "+u.File)
		if u.Err == nil {
			t.Errorf("%s of the %s is named with no error", u.File, u.Role)
			continue
		}
		if line := answerchains.BootLine(u); !strings.Contains(line, "the "+string(u.Role)) || !strings.Contains(line, u.File) || !strings.Contains(line, u.Err.Error()) {
			t.Errorf("BootLine(%+v) = %q, which does not name the role, the file and the error", u, line)
		}
	}
	if !slices.Equal(named, want) {
		t.Errorf("UnreadableRoles named %q, want %q", named, want)
	}
}

// (2c) A list Oh My Pi refuses, here for an overlay that is no valid YAML, answers no chain and
// logs the role, the list and Oh My Pi's own error line.
func TestAListOhMyPiRefusesAnswersNoChainAndLogsItsErrorLine(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	dir := t.TempDir()
	own := writeOverlay(t, dir, "implementer.yml", chainOverlay("default", "anthropic/claude-opus-5-5", "openai/gpt-5"))
	broken := writeOverlay(t, dir, "broken.yml", "retry: [unclosed\n  fallbackChains: {\n")
	list := []string{own, broken}
	why := f.refusal(t, list)
	var log testlog.Buffer
	r := f.resolver(&log, nil, map[claim.Role][]string{claim.RoleImplementer: list})

	if got := r.Chains(testwait.Context(t), "ACME-1", "ACME-7", claim.RoleImplementer); got != nil {
		t.Fatalf("Chains answered %s, want no chain", got)
	}
	line := oneLine(t, &log, claim.RoleImplementer)
	if logged, _ := line["error"].(string); !strings.Contains(logged, why) {
		t.Errorf("the log line's error %q does not hold Oh My Pi's error line %q", logged, why)
	}
	if line["overlays"] != strings.Join(list, ":") {
		t.Errorf("the log line %v names no list %s", line, strings.Join(list, ":"))
	}
}

// (2d) No overlay at all, or overlays that set no chain, for which Oh My Pi prints `{}`, answer no
// chain and log nothing.
func TestNoOverlayOrOverlaysWithoutAChainAnswerNoChain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		overlays func(t *testing.T, dir string) (operator, own []string)
	}{
		{"no overlay at all", func(*testing.T, string) (operator, own []string) { return nil, nil }},
		{"overlays with no chain", func(t *testing.T, dir string) (operator, own []string) {
			return []string{writeOverlay(t, dir, "operator.yml", noChain)},
				[]string{writeOverlay(t, dir, "implementer.yml", "retry:\n  enabled: true\n")}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			operator, own := tc.overlays(t, t.TempDir())
			if printed := f.printed(t, slices.Concat(operator, own)); string(printed) != "{}" {
				t.Fatalf("Oh My Pi printed %s for the list, want {}", printed)
			}
			var log testlog.Buffer
			r := f.resolver(&log, operator, map[claim.Role][]string{claim.RoleImplementer: own})

			if got := r.Chains(testwait.Context(t), "ACME-1", "ACME-7", claim.RoleImplementer); got != nil {
				t.Fatalf("Chains answered %s, want no chain", got)
			}
			if lines := logLines(t, &log); len(lines) != 0 {
				t.Errorf("the log took %v, want nothing", lines)
			}
		})
	}
}

// The read takes none of the daemon's own settings: the test process's PI_CONFIG_FILES,
// PI_CODING_AGENT_DIR and OMP_PROFILE name settings that hold chains, which Oh My Pi handed those
// variables reads (the read's home holds the profile OMP_PROFILE names), and its XDG_CONFIG_HOME
// names a config home that holds one too; a list with no chain still answers none.
func TestTheReadTakesNoneOfTheDaemonsOwnSettings(t *testing.T) {
	// Not parallel: t.Setenv.
	omp := testbin.OMP(t)
	home := t.TempDir()
	testbin.OMPHome(t, omp, home)
	dir := t.TempDir()
	daemonOverlay := writeOverlay(t, dir, "daemon.yml", chainOverlay("default", "anthropic/claude-opus-5-5"))
	configHome := t.TempDir()
	writeOverlay(t, configHome, "omp/agent/config.yml", chainOverlay("smol", "openai/gpt-5-mini"))
	agentDir := t.TempDir()
	writeOverlay(t, agentDir, "config.yml", chainOverlay("slow", "openai/gpt-5"))
	writeOverlay(t, home, ".omp/profiles/daemon/agent/config.yml", chainOverlay("plan", "openai/gpt-5"))
	daemons := []string{"PI_CONFIG_FILES=" + daemonOverlay, "XDG_CONFIG_HOME=" + configHome, "PI_CODING_AGENT_DIR=" + agentDir, "OMP_PROFILE=daemon"}
	for _, pair := range append(daemons, "HOME="+t.TempDir(), "LEGION_OMP_PATH="+omp) {
		name, value, _ := strings.Cut(pair, "=")
		t.Setenv(name, value)
	}
	own := writeOverlay(t, dir, "implementer.yml", noChain)

	if handed := printedChains(t, omp, "/", append(minimal(os.Getenv, home), daemons...)); len(members(t, handed)) == 0 {
		t.Fatalf("Oh My Pi handed the daemon's settings printed %s, want the chains they hold", handed)
	}
	if printed := printedChains(t, omp, "/", append(minimal(os.Getenv, home), "PI_CONFIG_FILES="+own)); string(printed) != "{}" {
		t.Fatalf("Oh My Pi printed %s for the list alone, want {}", printed)
	}
	var log testlog.Buffer
	r := answerchains.Resolver{
		RoleFiles: map[claim.Role][]string{claim.RoleImplementer: {own}},
		Read:      answerchains.Read("", os.Getenv, home, procgroup.NoReaper),
		Log:       slog.New(slog.NewJSONHandler(&log, nil)),
	}
	if got := r.Chains(testwait.Context(t), "ACME-1", "ACME-7", claim.RoleImplementer); got != nil {
		t.Fatalf("Chains answered %s, want no chain: the daemon's own settings reached the read", got)
	}
	if lines := logLines(t, &log); len(lines) != 0 {
		t.Errorf("the log took %v, want nothing", lines)
	}
}

// The daemon's HOME does not reach the read: a chain in the default profile's settings under the
// test process's HOME (`$HOME/.omp/agent/config.yml`), which Oh My Pi reads under that HOME, is no
// part of the answer, while the same chain in an overlay of the list is.
func TestTheDaemonsHomeDoesNotReachTheRead(t *testing.T) {
	// Not parallel: t.Setenv.
	f := newFixture(t)
	daemonHome := t.TempDir()
	testbin.OMPHome(t, f.omp, daemonHome)
	chain := chainOverlay("default", "anthropic/claude-opus-5-5", "openai/gpt-5")
	writeOverlay(t, daemonHome, ".omp/agent/config.yml", chain)
	t.Setenv("HOME", daemonHome)
	dir := t.TempDir()
	without := writeOverlay(t, dir, "implementer.yml", noChain)
	with := writeOverlay(t, dir, "implementer-chain.yml", chain)
	getenv := func(name string) string {
		if name == "HOME" {
			return os.Getenv(name)
		}
		return f.getenv(name)
	}
	if there := printedChains(t, f.omp, "/", append(minimal(f.getenv, daemonHome), "PI_CONFIG_FILES="+without)); !slices.Contains(members(t, there), "default") {
		t.Fatalf("Oh My Pi under the daemon's HOME printed %s, want the chain of its settings", there)
	}
	var log testlog.Buffer
	r := answerchains.Resolver{
		RoleFiles: map[claim.Role][]string{claim.RoleImplementer: {without}, claim.RolePlanner: {with}},
		Read:      answerchains.Read("", getenv, f.home, procgroup.NoReaper),
		Log:       slog.New(slog.NewJSONHandler(&log, nil)),
	}

	if got := r.Chains(testwait.Context(t), "ACME-1", "ACME-7", claim.RoleImplementer); got != nil {
		t.Fatalf("Chains answered %s, want no chain: the daemon's HOME reached the read", got)
	}
	got := r.Chains(testwait.Context(t), "ACME-1", "ACME-8", claim.RolePlanner)
	requireChains(t, got, f.printed(t, []string{with}), "default")
	if lines := logLines(t, &log); len(lines) != 0 {
		t.Errorf("the log took %v, want nothing", lines)
	}
}

// The read takes no project settings from the daemon's working directory, which Oh My Pi reads
// when it is started there.
func TestTheReadTakesNoProjectSettingsFromTheDaemonsWorkingDirectory(t *testing.T) {
	// Not parallel: t.Chdir.
	f := newFixture(t)
	project := t.TempDir()
	writeOverlay(t, project, ".omp/config.yml", chainOverlay("default", "anthropic/claude-opus-5-5"))
	t.Chdir(project)
	own := writeOverlay(t, t.TempDir(), "implementer.yml", noChain)
	list := append(minimal(f.getenv, f.home), "PI_CONFIG_FILES="+own)

	if there := printedChains(t, f.omp, project, list); !slices.Contains(members(t, there), "default") {
		t.Fatalf("Oh My Pi started in the project printed %s, want its chain", there)
	}
	if printed := f.printed(t, []string{own}); string(printed) != "{}" {
		t.Fatalf("Oh My Pi printed %s for the list alone, want {}", printed)
	}
	var log testlog.Buffer
	r := f.resolver(&log, nil, map[claim.Role][]string{claim.RoleImplementer: {own}})
	if got := r.Chains(testwait.Context(t), "ACME-1", "ACME-7", claim.RoleImplementer); got != nil {
		t.Fatalf("Chains answered %s, want no chain: the daemon's working directory reached the read", got)
	}
}

// (4) The read starts through the starter it is given and no other way: one Chains call starts
// exactly one command through it, `/bin/sh -c "exec <fragment> config get retry.fallbackChains
// --json"` in the root directory, whose environment is PI_CONFIG_FILES, HOME the home Read is
// given, the daemon's PATH, TMPDIR and LANG, and nothing else getenv would answer, its HOME
// included.
func TestTheReadStartsOneCommandThroughTheStarterItIsGiven(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	dir := t.TempDir()
	own := writeOverlay(t, dir, "implementer.yml", chainOverlay("default", "anthropic/claude-opus-5-5", "openai/gpt-5"))
	daemons := map[string]string{
		"PI_CONFIG_FILES": writeOverlay(t, dir, "daemon.yml", chainOverlay("smol", "openai/gpt-5-mini")), "OMP_PROFILE": "daemon",
		"PI_CODING_AGENT_DIR": t.TempDir(), "XDG_CONFIG_HOME": t.TempDir(), "LEGION_DAEMON_SECRET": "hush", "HOME": t.TempDir(),
	}
	getenv := func(name string) string {
		if value, ok := daemons[name]; ok {
			return value
		}
		return f.getenv(name)
	}
	var started []*exec.Cmd
	record := func(cmd *exec.Cmd) (func(), error) {
		started = append(started, cmd)
		return procgroup.NoReaper(cmd)
	}
	var log testlog.Buffer
	r := answerchains.Resolver{
		RoleFiles: map[claim.Role][]string{claim.RoleImplementer: {own}},
		Read:      answerchains.Read("", getenv, f.home, record),
		Log:       slog.New(slog.NewJSONHandler(&log, nil)),
	}

	got := r.Chains(testwait.Context(t), "ACME-1", "ACME-7", claim.RoleImplementer)
	requireChains(t, got, f.printed(t, []string{own}), "default")
	if len(started) != 1 {
		t.Fatalf("one Chains call started %d commands through its starter, want one", len(started))
	}
	fragment, err := omplaunch.ResolveInvocation("", getenv)
	if err != nil {
		t.Fatal(err)
	}
	cmd := started[0]
	if want := []string{"/bin/sh", "-c", "exec " + fragment + " config get retry.fallbackChains --json"}; cmd.Path != "/bin/sh" || !slices.Equal(cmd.Args, want) {
		t.Errorf("the read started %s %q, want /bin/sh %q", cmd.Path, cmd.Args, want)
	}
	if cmd.Dir != "/" {
		t.Errorf("the read ran in %q, want the root directory", cmd.Dir)
	}
	want := []string{"HOME=" + f.home, "LANG=C.UTF-8", "PATH=" + f.env["PATH"], "PI_CONFIG_FILES=" + own, "TMPDIR=" + f.env["TMPDIR"]}
	if env := slices.Sorted(slices.Values(cmd.Env)); !slices.Equal(env, want) {
		t.Errorf("the read ran under %q, want %q", env, want)
	}
}

// An arms read that fails answers no chain, as a launch whose arms read fails starts no agent,
// reads nothing, and logs one line naming the role and the error.
func TestAnArmsReadThatFailsAnswersNoChain(t *testing.T) {
	t.Parallel()
	own := writeOverlay(t, t.TempDir(), "implementer.yml", chainOverlay("default", "anthropic/claude-opus-5-5"))
	var log testlog.Buffer
	r := answerchains.Resolver{
		RoleFiles: map[claim.Role][]string{claim.RoleImplementer: {own}},
		Arms: func(context.Context, string, string, claim.Role) (experiment.Arms, error) {
			return experiment.Arms{}, errors.New("the store is unreachable")
		},
		Read: func(context.Context, []string) (json.RawMessage, error) {
			t.Error("Chains read the chains after its arms read failed")
			return nil, nil
		},
		Log: slog.New(slog.NewJSONHandler(&log, nil)),
	}

	if got := r.Chains(testwait.Context(t), "ACME-1", "ACME-7", claim.RoleImplementer); got != nil {
		t.Fatalf("Chains answered %s, want no chain", got)
	}
	if line := oneLine(t, &log, claim.RoleImplementer); line["error"] != "the store is unreachable" {
		t.Errorf("the log line %v names no arms read error", line)
	}
}

// Read refuses output that is not the JSON object Oh My Pi prints for the key, and a value that
// is no JSON object.
func TestReadRefusesOutputThatIsNoChainsObject(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, prints, reason string }{
		{"output that is no JSON", "not json", "printed no JSON object"},
		{"another key", `{"key":"retry.modelFallback","value":{}}`, `printed the key "retry.modelFallback"`},
		{"a value that is a list", `{"key":"retry.fallbackChains","value":["anthropic/claude-opus-5-5"]}`, "printed a value that is no JSON object"},
		{"no value", `{"key":"retry.fallbackChains"}`, "printed a value that is no JSON object"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			standIn := filepath.Join(t.TempDir(), "omp")
			if err := execfile.Write(standIn, []byte("#!/bin/sh\necho '"+tc.prints+"'\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			env := map[string]string{"LEGION_OMP_PATH": standIn, "PATH": "/usr/bin:/bin"}
			read := answerchains.Read("", func(name string) string { return env[name] }, t.TempDir(), procgroup.NoReaper)
			if value, err := read(testwait.Context(t), nil); err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Errorf("Read = %s, %v; want a refusal holding %q", value, err, tc.reason)
			}
		})
	}
}

// Read makes its home, mode 0700, where it is missing, and runs Oh My Pi under it; it refuses an
// empty or relative home, and then starts nothing.
func TestReadMakesItsHomeAndRefusesOneThatIsNotAbsolute(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	standIn := filepath.Join(dir, "omp")
	script := "#!/bin/sh\ntouch " + filepath.Join(dir, "ran") + "\nprintf '{\"key\":\"retry.fallbackChains\",\"value\":{\"%s\":[]}}' \"$HOME\"\n"
	if err := execfile.Write(standIn, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"LEGION_OMP_PATH": standIn, "PATH": "/usr/bin:/bin", "HOME": t.TempDir()}
	getenv := func(name string) string { return env[name] }

	for _, home := range []string{"", "engine/home"} {
		value, err := answerchains.Read("", getenv, home, procgroup.NoReaper)(testwait.Context(t), nil)
		if err == nil || !strings.Contains(err.Error(), "is no absolute directory") {
			t.Errorf("Read under the home %q = %s, %v; want a refusal of the home", home, value, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a read under a home that is not absolute started Oh My Pi (%v)", err)
	}

	home := filepath.Join(dir, "engine", "home")
	value, err := answerchains.Read("", getenv, home, procgroup.NoReaper)(testwait.Context(t), nil)
	if want := `{"` + home + `":[]}`; err != nil || string(value) != want {
		t.Fatalf("Read = %s, %v; want %s, Oh My Pi run under the home it is given", value, err, want)
	}
	if info, err := os.Stat(home); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Errorf("the read's home is %v, %v; want a directory of mode 0700", info, err)
	}
}
