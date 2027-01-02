package hook

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const replayRepository = "/nonexistent-repository-root"

func init() {
	if len(os.Args) > 2 && os.Args[2] == "--codex-standby" {
		os.Exit(runFakeBun())
	}
}

func (s *sandbox) placeFakeBun(t testing.TB, sc *scenarioFile) {
	if sc.Codex == nil || !sc.Codex.FakeBun || s.repo != replayRepository {
		return
	}
	if err := os.Symlink(s.self, filepath.Join(s.root, "bin", "bun")); err != nil {
		t.Fatalf("%s: fake bun: %v", sc.Name, err)
	}
}

func runFakeBun() int {
	stat, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		return 1
	}
	text := string(stat)
	fields := strings.Split(text[strings.LastIndexByte(text, ')')+2:], " ")
	execPath, _ := os.Executable()
	cwd, _ := os.Getwd()
	argv := make([]any, 0, len(os.Args)-1)
	for _, arg := range os.Args[1:] {
		argv = append(argv, arg)
	}
	fds := make([]any, 0, 3)
	for fd := range 3 {
		path := "/proc/self/fd/" + strconv.Itoa(fd)
		target, err := os.Readlink(path)
		if err != nil {
			var node *hookkit.ErrnoError
			if errors.As(hookkit.NodeError(err, "readlink", path, ""), &node) {
				target = node.Code
			}
		}
		fds = append(fds, target)
	}
	names := []string{}
	values := map[string]string{}
	for _, entry := range os.Environ() {
		name, value, _ := strings.Cut(entry, "=")
		if _, seen := values[name]; !seen {
			names = append(names, name)
		}
		values[name] = value
	}
	sort.Strings(names)
	env := make([]any, 0, len(names))
	for _, name := range names {
		env = append(env, name+"="+values[name])
	}
	seen := hookkit.Object{
		{Key: "execPath", Value: execPath},
		{Key: "argv", Value: argv},
		{Key: "cwd", Value: cwd},
		{Key: "sessionLeader", Value: len(fields) > 3 && fields[3] == strconv.Itoa(os.Getpid())},
		{Key: "fds", Value: fds},
		{Key: "env", Value: env},
	}
	root := filepath.Dir(os.Getenv("PLUGIN_DATA"))
	if err := os.WriteFile(filepath.Join(root, "standby-seen.json"), []byte(hookkit.Stringify(seen, "  ")+"\n"), 0o666); err != nil {
		return 1
	}
	_ = os.Remove(filepath.Join(root, "standby-pending"))
	return 0
}
