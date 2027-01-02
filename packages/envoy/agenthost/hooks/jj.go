package hooks

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/agenthost/hooks/kit"
)

const (
	jjChainTimeoutVariable = "CLAUDE_ENVOY_JJ_CHAIN_TIMEOUT_MS"
	jjChainTimeoutMs       = 3000
	jjRevertTrailerLine    = `trailers.any(|t| t.key() == "Legion-Role")`
)

var (
	attributionOverlay = regexp.MustCompile(`^omp-attribution-.*\.toml$`)
	paneIssueKey       = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,9}-[0-9]+$`)
	stepRolePattern    = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	jsNotEmailSpace    = `\t\n\v\f\r \x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}\p{Cc}"'\\`
	paneEmail          = regexp.MustCompile(`^[^` + jsNotEmailSpace + `@]+@[^` + jsNotEmailSpace + `]+$`)
	podRoleNames       = []string{"launcher", "legion-testpg", "panic", "runtime", "testpg", "workload-identity", "session-writer"}
	jjRevertParts      = []string{
		`'Revert "' ++ description.first_line() ++ '"' ++ "\n"`,
		`"\n"`,
		`"This reverts commit " ++ commit_id ++ ".\n"`,
	}
)

type jjTrailer struct{ key, value string }

type paneAttribution struct {
	issueKey   string
	repository string
	role       string
	email      string
}

func isStepRole(role string) bool {
	return role != "controller" && !containsString(podRoleNames, role) && stepRolePattern.MatchString(role)
}

func isTrailerRole(role string) bool {
	return isStepRole(role) || role == "controller"
}

func resolvedRepository(workspace string) string {
	if workspace == "" {
		return ""
	}
	root, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return ""
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return ""
	}
	store := filepath.Join(root, ".jj", "repo")
	info, err := os.Stat(store)
	if err != nil {
		return ""
	}
	named := store
	if !info.IsDir() {
		raw, err := os.ReadFile(store)
		if err != nil {
			return ""
		}
		named = kit.TrimJS(string(raw))
	}
	if named == "" {
		return ""
	}
	if !filepath.IsAbs(named) {
		named = filepath.Join(root, ".jj", named)
	}
	resolved, err := filepath.EvalSymlinks(named)
	if err != nil {
		return ""
	}
	return resolved
}

func (r *Invocation) paneAttribution() paneAttribution {
	pane := paneAttribution{
		issueKey:   r.Env("LEGION_ISSUE_TRAILER"),
		repository: resolvedRepository(r.Env("LEGION_WORKSPACE")),
	}
	if role, ok := r.Lookup("LEGION_ROLE"); ok && isTrailerRole(role) {
		pane.role = role
	}
	if email, ok := r.Lookup("JJ_EMAIL"); ok && paneEmail.MatchString(email) {
		pane.email = email
	}
	return pane
}

func tomlBasicString(value string) (string, bool) {
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return "", false
		}
	}
	return `"` + strings.ReplaceAll(strings.ReplaceAll(value, `\`, `\\`), `"`, `\"`) + `"`, true
}

func commitTrailers(trailers []jjTrailer) string {
	parts := make([]string, len(trailers))
	for i, t := range trailers {
		parts[i] = t.key + ": " + t.value
	}
	return `commit_trailers = '"` + strings.Join(parts, `\n`) + `"'` + "\n"
}

func templatesTable(pair []jjTrailer, email string) string {
	revert := append([]string{}, jjRevertParts...)
	revert = append(revert, `"\n"`)
	for _, t := range pair {
		revert = append(revert, `"`+t.key+": "+t.value+`\n"`)
	}
	source := jjRevertTrailerLine
	if email != "" {
		source = "(" + jjRevertTrailerLine + ` || author.email() == "` + email + `")`
	}
	var text strings.Builder
	text.WriteString("[templates]\n")
	text.WriteString(commitTrailers(pair))
	text.WriteString("revert_description = '''\nconcat(\n")
	for _, part := range revert {
		text.WriteString("  " + part + ",\n")
	}
	text.WriteString(")\n'''\n")
	text.WriteString("duplicate_description = '''\nconcat(\n  description,\n  if(description && " + source + ", concat(\n")
	text.WriteString(`    if(!trailers, "\n"),` + "\n")
	for _, t := range pair {
		held := `trailers.any(|t| t.key() == "` + t.key + `" && t.value() == "` + t.value + `")`
		text.WriteString("    if(!" + held + `, "` + t.key + ": " + t.value + `\n"),` + "\n")
	}
	text.WriteString("  )),\n)\n'''\n")
	return text.String()
}

func scopeTable(pair []jjTrailer, issueKey, repository string) string {
	if issueKey == "" || !paneIssueKey.MatchString(issueKey) || repository == "" {
		return ""
	}
	scopedTo, ok := tomlBasicString(repository)
	if !ok {
		return ""
	}
	return "\n[[--scope]]\n--when.repositories = [" + scopedTo + "]\n[--scope.templates]\n" +
		commitTrailers(append(append([]jjTrailer{}, pair...), jjTrailer{"Dispatch", issueKey}))
}

func withoutOverlays(chain string) string {
	var kept []string
	for _, entry := range strings.Split(chain, ":") {
		if entry != "" && !attributionOverlay.MatchString(filepath.Base(entry)) {
			kept = append(kept, entry)
		}
	}
	return strings.Join(kept, ":")
}

func exportJjSessionAttribution(ctx context.Context, run *Invocation, session, stateDir string) (string, bool) {
	pane := run.paneAttribution()
	if !sessionIDShape.MatchString(session) {
		return "", false
	}
	overlay := filepath.Join(stateDir, "omp-attribution-"+session+".toml")
	active, _ := run.Lookup("JJ_CONFIG")
	for _, entry := range strings.Split(active, ":") {
		if entry == overlay {
			return active, true
		}
	}
	base := ""
	if active != "" {
		base = withoutOverlays(active)
	}
	if base == "" {
		base = userConfigChain(ctx, run, time.Duration(run.ShorterInterval(jjChainTimeoutVariable, jjChainTimeoutMs))*time.Millisecond)
	}
	if base == "" {
		return "", false
	}
	pair := []jjTrailer{{"Omp-Session", session}}
	if pane.role != "" {
		pair = append(pair, jjTrailer{"Legion-Role", pane.role})
	}
	contents := templatesTable(pair, pane.email) + scopeTable(pair, pane.issueKey, pane.repository)
	if !writeJjOverlay(stateDir, overlay, contents) {
		run.overlayEnv("JJ_CONFIG", base)
		return "", false
	}
	chain := base + ":" + overlay
	run.overlayEnv("JJ_CONFIG", chain)
	return chain, true
}

func writeJjOverlay(stateDir, overlay, contents string) bool {
	if err := os.MkdirAll(stateDir, 0o777); err != nil {
		return false
	}
	temporary := overlay + "." + strconv.Itoa(os.Getpid()) + ".tmp"
	if err := os.WriteFile(temporary, []byte(contents), 0o666); err != nil {
		return false
	}
	return os.Rename(temporary, overlay) == nil
}

func (p *Process) overlayEnv(name, value string) {
	lookup, environ := p.Lookup, p.Environ
	p.Lookup = func(key string) (string, bool) {
		if key == name {
			return value, true
		}
		return lookup(key)
	}
	p.Environ = func() []string {
		prefix := name + "="
		var kept []string
		for _, entry := range environ() {
			if !strings.HasPrefix(entry, prefix) {
				kept = append(kept, entry)
			}
		}
		return append(kept, prefix+value)
	}
}

func userConfigChain(ctx context.Context, run *Invocation, timeout time.Duration) string {
	jj, err := lookPathIn("jj", run.Env("PATH"))
	if err != nil {
		return ""
	}
	outRead, outWrite, err := os.Pipe()
	if err != nil {
		return ""
	}
	errRead, errWrite, err := os.Pipe()
	if err != nil {
		_ = outRead.Close()
		_ = outWrite.Close()
		return ""
	}
	cmd := &exec.Cmd{Path: jj, Args: []string{"jj", "config", "path", "--user"}}
	cmd.Env = run.Environ()
	cmd.Stdout = outWrite
	cmd.Stderr = errWrite
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	startErr := cmd.Start()
	_ = outWrite.Close()
	_ = errWrite.Close()
	if startErr != nil {
		_ = outRead.Close()
		_ = errRead.Close()
		return ""
	}
	defer outRead.Close()
	defer errRead.Close()
	pid := cmd.Process.Pid
	killGroup := func() { _ = syscall.Kill(-pid, syscall.SIGKILL) }
	stdout := make(chan []byte, 1)
	go func() {
		raw, _ := io.ReadAll(outRead)
		stdout <- raw
	}()
	stderrDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, errRead)
		close(stderrDone)
	}()
	exited := make(chan int, 1)
	go func() {
		state, err := cmd.Process.Wait()
		killGroup()
		code := -1
		if err == nil {
			code = state.ExitCode()
		}
		exited <- code
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var code int
	var output []byte
	waiting := 3
	for waiting > 0 {
		select {
		case code = <-exited:
			waiting--
		case output = <-stdout:
			waiting--
		case <-stderrDone:
			stderrDone = nil
			waiting--
		case <-timer.C:
			killGroup()
			return ""
		case <-ctx.Done():
			killGroup()
			return ""
		}
	}
	if code != 0 {
		return ""
	}
	var paths []string
	for _, line := range strings.Split(string(output), "\n") {
		if line != "" {
			paths = append(paths, line)
		}
	}
	return strings.Join(paths, ":")
}
