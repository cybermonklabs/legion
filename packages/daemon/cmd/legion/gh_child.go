package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
)

func keepGhFiles(args []string, operands []ghroute.FileArgument, contents map[string]string) (_ []string, _ []*os.File, err error) {
	held := make([]*os.File, 0, len(contents))
	defer func() {
		if err != nil {
			closeGhFiles(held)
		}
	}()
	paths := make(map[string]string, len(contents))
	out := slices.Clone(args)
	for _, operand := range operands {
		prefix, ok := strings.CutSuffix(out[operand.Index], operand.Path)
		text, scanned := contents[operand.Path]
		if !ok || !scanned {
			return nil, nil, errors.New("a file argument has no checked contents")
		}
		path, alreadyHeld := paths[operand.Path]
		if !alreadyHeld {
			file, err := unlinkedTemp("legion-gh-body-*")
			if err != nil {
				return nil, nil, err
			}
			path = fmt.Sprintf("/dev/fd/%d", 3+len(held))
			held = append(held, file)
			if _, err := file.WriteString(text); err != nil {
				return nil, nil, err
			}
			if _, err := file.Seek(0, io.SeekStart); err != nil {
				return nil, nil, err
			}
			paths[operand.Path] = path
		}
		out[operand.Index] = prefix + path
	}
	return out, held, nil
}

func closeGhFiles(files []*os.File) {
	for _, file := range files {
		file.Close()
	}
}

func ghChildStdin(buffered []byte, rest bool) io.Reader {
	switch {
	case buffered == nil:
		return os.Stdin
	case rest:
		return io.MultiReader(bytes.NewReader(buffered), os.Stdin)
	}
	return bytes.NewReader(buffered)
}

func runGhChild(ctx context.Context, gh string, args, env []string, stdin io.Reader, checkedFiles []*os.File, stderr io.Writer, call *ghCallRecord) int {
	child := exec.CommandContext(context.WithoutCancel(ctx), gh, args...)
	child.Env = env
	child.ExtraFiles = checkedFiles
	child.Stdin = stdin
	if _, file := stdin.(*os.File); !file {
		child.WaitDelay = procgroup.WaitDelay
	}
	forwarded := []os.Signal{syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) {
		forwarded = append(forwarded, syscall.SIGHUP)
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, forwarded...)
	defer signal.Stop(signals)
	if cause := context.Cause(ctx); cause != nil {
		if status, ok := endedBySignal(cause); ok {
			return status
		}
		ghroute.PrintRefusal(stderr, ghRunError(gh, cause))
		return 1
	}
	child.Stdout, child.Stderr = os.Stdout, os.Stderr
	call.startReporting()
	if err := child.Start(); err != nil {
		ghroute.PrintRefusal(stderr, ghRunError(gh, err))
		return 1
	}
	defer forwardTo(child.Process, signals)()
	err := child.Wait()
	status, err := ghRunStatus(gh, err)
	if err != nil {
		ghroute.PrintRefusal(stderr, err)
	}
	return status
}

func ghRunStatus(gh string, err error) (int, error) {
	var exited *exec.ExitError
	switch {
	case err == nil, errors.Is(err, exec.ErrWaitDelay):
		return 0, nil
	case errors.As(err, &exited):
		return procgroup.ExitStatus(exited.ProcessState), nil
	}
	return 1, ghRunError(gh, err)
}

func ghRunError(gh string, err error) error {
	return fmt.Errorf("run %s: %w", gh, err)
}

func forwardTo(process *os.Process, signals <-chan os.Signal) (stop func()) {
	done := make(chan struct{})
	forwarded := make(chan struct{})
	go func() {
		defer close(forwarded)
		for {
			select {
			case sig := <-signals:
				_ = process.Signal(sig)
			case <-done:
				return
			}
		}
	}()
	return func() {
		close(done)
		<-forwarded
	}
}

func ghChildEnviron(environ []string, set map[string]string) []string {
	forced := maps.Clone(ghChildForced)
	maps.Copy(forced, set)
	out := make([]string, 0, len(forced)+len(ghChildTestEnviron)+32)
	out = append(out, ghChildTestEnviron...)
	keeps := ghChildKeeps(environ, forced["GH_CONFIG_DIR"])
	for _, pair := range environ {
		if name, value, _ := strings.Cut(pair, "="); forced[name] == "" && keeps(name, value) {
			out = append(out, pair)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(forced)) {
		out = append(out, name+"="+forced[name])
	}
	return append(out, ghChildGitConfig(environ)...)
}

var ghChildForced = map[string]string{
	"GH_NO_UPDATE_NOTIFIER": "1",
	"GH_PROMPT_DISABLED":    "1",
	"GH_EDITOR":             ghNoEditor,
	"GH_TELEMETRY":          "0",
	"GIT_CONFIG_GLOBAL":     "/dev/null",
	"GIT_CONFIG_NOSYSTEM":   "1",
}

var ghChildTestEnviron []string

func ghChildKeeps(environ []string, dir string) func(name, value string) bool {
	source, token := leakguard.TokenOf(environ), ""
	if source == leakguard.DirectoryToken && dir != "" && leakguard.NamesAirlock(environ) {
		token, _ = ghconfig.DirToken(dir)
	}
	tokenChild := leakguard.TokenChildKeeps(environ, source, token)
	return func(name, value string) bool { return tokenChild(name, value) || ghChildNames[name] }
}

const ghNoEditor = "/bin/false"

var ghChildNames = map[string]bool{
	"XDG_CONFIG_HOME": true, "XDG_DATA_HOME": true, "XDG_STATE_HOME": true, "XDG_CACHE_HOME": true,
	"GH_REPO": true, "GH_TOKEN": true, "GITHUB_TOKEN": true,
	"NO_COLOR": true, "CLICOLOR": true, "CLICOLOR_FORCE": true, "COLORTERM": true, "GLAMOUR_STYLE": true,
	"GH_MDWIDTH": true, "GH_SPINNER_DISABLED": true,
	"GIT_TERMINAL_PROMPT": true,
	"GIT_AUTHOR_NAME":     true, "GIT_AUTHOR_EMAIL": true, "GIT_COMMITTER_NAME": true, "GIT_COMMITTER_EMAIL": true,
	"LEGION_GH_PATH": true, "LEGION_GH_OWNERS_DIR": true,
	leakguard.CheckVar: true, leakguard.CheckerVar: true, leakguard.BytecodeCheckerVar: true, leakguard.RulesFileVar: true, wrappedGitAt: true,
	leakguard.PrivateNamesConfigVar: true,
	"LEGION_ROLE":                   true, "LEGION_ISSUE": true,
	"DISPATCH_HOST": true, "DISPATCH_SESSION_ID": true, "ENVOY_SESSION_ID": true,
	"CLAUDE_CODE_SESSION_ID": true, "CLAUDE_CODE_CHILD_SESSION": true,
}

var ghForcedGitConfig = [][2]string{
	{"http.sslVerify", "true"},
	{"submodule.recurse", "false"},
	{"fetch.recurseSubmodules", "false"},
	{"push.recurseSubmodules", "no"},
}

func ghChildGitConfig(environ []string) []string {
	env := map[string]string{}
	for _, pair := range environ {
		if name, value, ok := strings.Cut(pair, "="); ok {
			env[name] = value
		}
	}
	var pairs [][2]string
	if count, err := strconv.Atoi(env["GIT_CONFIG_COUNT"]); err == nil {
		allowed := sandbox.GitConfigPairs()
		for i := range min(count, len(environ)) {
			key, hasKey := env["GIT_CONFIG_KEY_"+strconv.Itoa(i)]
			value, hasValue := env["GIT_CONFIG_VALUE_"+strconv.Itoa(i)]
			if !hasKey || !hasValue {
				continue
			}
			normalized := gitConfigKey(key)
			if slices.ContainsFunc(allowed, func(pair [2]string) bool {
				return pair[1] == value && gitConfigKey(pair[0]) == normalized
			}) {
				pairs = append(pairs, [2]string{key, value})
			}
		}
	}
	pairs = append(pairs, ghForcedGitConfig...)
	out := []string{"GIT_CONFIG_COUNT=" + strconv.Itoa(len(pairs))}
	for i, pair := range pairs {
		out = append(out, "GIT_CONFIG_KEY_"+strconv.Itoa(i)+"="+pair[0], "GIT_CONFIG_VALUE_"+strconv.Itoa(i)+"="+pair[1])
	}
	return out
}

func gitConfigKey(key string) string {
	first, last := strings.Index(key, "."), strings.LastIndex(key, ".")
	if first < 0 || first == last {
		return strings.ToLower(key)
	}
	return strings.ToLower(key[:first]) + key[first:last] + strings.ToLower(key[last:])
}

func withGitHubUseHTTPPath(env []string) ([]string, error) {
	count := 0
	for _, pair := range env {
		if value, ok := strings.CutPrefix(pair, "GIT_CONFIG_COUNT="); ok {
			n, err := strconv.Atoi(value)
			if err != nil || n < 0 {
				return nil, fmt.Errorf("GIT_CONFIG_COUNT holds %s, which is no count, so git's configuration cannot be extended; unset it", ghroute.Shown(value, "a value that is not printed"))
			}
			count = n
		}
	}
	key, value := fmt.Sprintf("GIT_CONFIG_KEY_%d", count), fmt.Sprintf("GIT_CONFIG_VALUE_%d", count)
	out := make([]string, 0, len(env)+3)
	for _, pair := range env {
		if name, _, _ := strings.Cut(pair, "="); name != "GIT_CONFIG_COUNT" && name != key && name != value {
			out = append(out, pair)
		}
	}
	return append(out, key+"=credential.https://github.com.useHttpPath", value+"=true", fmt.Sprintf("GIT_CONFIG_COUNT=%d", count+1)), nil
}
