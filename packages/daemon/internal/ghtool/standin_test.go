package ghtool

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard"
	"github.com/cybermonklabs/legion/packages/daemon/internal/programbound"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const standInExecutable = "ghtool-test-stand-in"

func TestMain(m *testing.M) {
	if startedAsTheStandIn() {
		os.Exit(standIn())
	}
	if deadline, ok := testwait.BinaryDeadline(); ok {
		programbound.SetDeadline(deadline, testwait.DefaultSpan)
	}
	os.Exit(testpg.Main("legion_ghtool_test", func() int { return testwait.Run(m) }))
}

func startedAsTheStandIn() bool {
	return filepath.Base(os.Args[0]) == standInExecutable
}

func standInCopyRefusal() error {
	if startedAsTheStandIn() {
		return fmt.Errorf("the stand-in gh (%s) is running the tests instead of handling the invocation in TestMain", os.Args[0])
	}
	return nil
}

type behaviour struct {
	Stdout            string
	Stderr            string
	Responses         map[string]string
	Sleep             time.Duration
	Exit              int
	Killed            bool
	HelpDir           string
	Visibility        string
	VisibilityRefused string
}

type invocation struct {
	Help  bool
	Argv  []string
	Env   []string
	Cwd   string
	Empty map[string]bool
}

func (i invocation) guardRead() bool {
	return slices.ContainsFunc(i.Env, func(pair string) bool {
		return strings.HasPrefix(pair, leakguard.VisibilityReadVar+"=")
	})
}

func standIn() int {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "stand-in gh: missing shim path")
		return 101
	}
	dir := filepath.Dir(os.Args[1])
	data, err := os.ReadFile(filepath.Join(dir, "behaviour.json"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "stand-in gh:", err)
		return 101
	}
	var b behaviour
	if err := json.Unmarshal(data, &b); err != nil {
		fmt.Fprintln(os.Stderr, "stand-in gh:", err)
		return 101
	}
	args := os.Args[2:]
	if n := len(args); n > 0 && args[n-1] == "--help" {
		recordInvocation(dir, invocation{Help: true, Argv: args})
		text, err := standInHelp(b.HelpDir, args[:n-1])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Print(text)
		return 0
	}
	cwd, _ := os.Getwd()
	inv := invocation{Argv: args, Env: slices.Sorted(slices.Values(os.Environ())), Cwd: cwd, Empty: map[string]bool{}}
	for _, name := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME"} {
		inv.Empty[name] = isEmptyDir(os.Getenv(name))
	}
	inv.Empty["cwd"] = isEmptyDir(cwd)
	recordInvocation(dir, inv)
	if inv.guardRead() {
		if b.VisibilityRefused != "" {
			os.Stdout.WriteString(b.VisibilityRefused)
			return 1
		}
		visibility := b.Visibility
		if visibility == "" {
			visibility = "public"
		}
		fmt.Println(visibility)
		return 0
	}
	time.Sleep(b.Sleep)
	out := b.Stdout
	if response, ok := b.Responses[strings.Join(args, " ")]; ok {
		out = response
	}
	os.Stdout.WriteString(out)
	os.Stderr.WriteString(b.Stderr)
	if b.Killed {
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
	}
	return b.Exit
}

func isEmptyDir(dir string) bool {
	entries, err := os.ReadDir(dir)
	return err == nil && len(entries) == 0
}

func recordInvocation(dir string, inv invocation) {
	line, _ := json.Marshal(inv)
	file, err := os.OpenFile(filepath.Join(dir, "invocations.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer file.Close()
	_, _ = file.Write(append(line, '\n'))
}

func standInHelp(helpDir string, path []string) (string, error) {
	name := "gh"
	if len(path) > 0 {
		name = strings.Join(path, "_")
	}
	if data, err := os.ReadFile(filepath.Join(helpDir, name+".txt")); err == nil {
		return string(data), nil
	}
	reference, err := os.Open(filepath.Join(helpDir, "reference.txt"))
	if err != nil {
		return "", err
	}
	defer reference.Close()
	spelled := "gh " + strings.Join(path, " ")
	var usage string
	var flags, children []string
	inside := false
	scanner := bufio.NewScanner(reference)
	scanner.Buffer(nil, 1<<20)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "#") {
			heading := strings.Trim(strings.TrimSpace(strings.TrimLeft(line, "#")), "`")
			inside = false
			rest, ok := strings.CutPrefix(heading, spelled)
			if !ok || (rest != "" && rest[0] != ' ') {
				continue
			}
			if words := strings.Fields(rest); len(words) > 0 && referenceCommandWord.MatchString(words[0]) {
				children = append(children, words[0])
				continue
			}
			usage, inside = heading, true
			continue
		}
		if inside && referenceFlagLine.MatchString(line) {
			flags = append(flags, line)
		}
	}
	if usage == "" {
		return "", fmt.Errorf("unknown command %q for %q", path[len(path)-1], "gh "+strings.Join(path[:len(path)-1], " "))
	}
	if len(children) > 0 {
		text := "USAGE\n  " + spelled + " <command> [flags]\n\nAVAILABLE COMMANDS\n"
		for _, child := range children {
			text += "  " + child + ":  " + child + "\n"
		}
		return text, nil
	}
	text := "USAGE\n  " + usage + "\n\nFLAGS\n" + strings.Join(flags, "\n") + "\n\nINHERITED FLAGS\n      --help                     Show help for command\n"
	if slices.Contains([]string{"pr", "issue", "release", "run", "workflow", "label", "cache"}, path[0]) {
		text += "  -R, --repo [HOST/]OWNER/REPO   Select another repository using the [HOST/]OWNER/REPO format\n"
	}
	return text, nil
}

var (
	referenceCommandWord = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	referenceFlagLine    = regexp.MustCompile(`^\s+(?:-([A-Za-z0-9]), )?--([A-Za-z0-9][A-Za-z0-9-]*)(?: (\S+))?(?:\s{2,}(.*)|\s*)$`)
)
