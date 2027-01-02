package main

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"golang.org/x/sys/unix"

	legionclaim "github.com/sjawhar/legion/daemon/internal/claim"
)

type gitTrailer struct{ key, value string }

func (l gitTrailer) String() string { return l.key + ": " + l.value }

func (l gitTrailer) sameAs(held string) bool {
	key, value, ok := strings.Cut(held, ": ")
	return ok && strings.EqualFold(key, l.key) && value == l.value
}

func gitTrailers(env map[string]string) []gitTrailer {
	var lines []gitTrailer
	if id := agentSession(env); id != "" {
		lines = append(lines, gitTrailer{"Omp-Session", id})
	}
	if role := legionclaim.Role(env["LEGION_ROLE"]); legionclaim.IsRole(role) || role == legionclaim.RoleController {
		lines = append(lines, gitTrailer{"Legion-Role", string(role)})
	}
	return lines
}

func agentSession(env map[string]string) string {
	host := env["DISPATCH_HOST"]
	if host == "" && env["CLAUDE_CODE_CHILD_SESSION"] == "1" {
		host = "claude"
	}
	id := ""
	switch host {
	case "omp":
		id = env["DISPATCH_SESSION_ID"]
	case "claude":
		if id = env["ENVOY_SESSION_ID"]; id == "" {
			id = env["CLAUDE_CODE_SESSION_ID"]
		}
	}
	if id == "" {
		id = launcherSession(env[launcherwire.SocketVariable])
	}
	if !legionclaim.SessionIDRule.MatchString(id) {
		return ""
	}
	return id
}

const launcherAnswerBound = 2 * time.Second

var launcherSessions sync.Map

func launcherSession(socket string) string {
	if socket == "" {
		return ""
	}
	if known, ok := launcherSessions.Load(socket); ok {
		return known.(string)
	}
	session := askLauncherSession(socket)
	launcherSessions.Store(socket, session)
	return session
}

func askLauncherSession(socket string) string {
	deadline := time.Now().Add(launcherAnswerBound)
	conn, err := (&net.Dialer{Deadline: deadline}).Dial("unix", socket)
	if err != nil {
		return ""
	}
	defer conn.Close()
	request := launcherwire.AgentRequest{ID: rand.Text()}
	if err := conn.SetDeadline(deadline); err != nil {
		return ""
	}
	if err := json.NewEncoder(conn).Encode(request); err != nil {
		return ""
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		return ""
	}
	answer, err := launcherwire.DecodeAgentAnswer(line)
	if identity, is := answer.(launcherwire.AgentIdentity); err == nil && is && identity.ID == request.ID {
		return identity.Session
	}
	return ""
}

var gitIntRule = regexp.MustCompile(`^[ \t\n\v\f\r]*([+-]?(?:0[xX][0-9a-fA-F]+|0[bB][01]+|0[0-7]*|[1-9][0-9]*))([kKmMgG]?)$`)

func gitIsolated(env map[string]string) bool {
	if env["GIT_CONFIG_GLOBAL"] == "/dev/null" {
		return true
	}
	value := env["GIT_CONFIG_NOSYSTEM"]
	if b, ok := gitBoolWord(value); ok {
		return b
	}
	number := gitIntRule.FindStringSubmatch(value)
	if number == nil {
		return false
	}
	n, err := strconv.ParseInt(number[1], 0, 64)
	factor := int64(1)
	switch number[2] {
	case "k", "K":
		factor = 1 << 10
	case "m", "M":
		factor = 1 << 20
	case "g", "G":
		factor = 1 << 30
	}
	return err == nil && n != 0 && n >= -math.MaxInt32/factor && n <= math.MaxInt32/factor
}

type gitCommit struct {
	args  []string
	keep  *os.File
	stdin *os.File
}

func commitWithTrailers(git gitReader, route stashRoute, args []string, env map[string]string) (gitCommit, error) {
	written := gitCommit{args: slices.Concat(git.globals, []string{"commit"}, args)}
	if gitIsolated(env) {
		return written, nil
	}
	want := gitTrailers(env)
	if len(want) == 0 {
		return written, nil
	}
	opts, ok := readCommitOptions(args)
	if !ok || opts.help || opts.dryRun || opts.statusFormat || opts.null {
		return written, nil
	}
	plan, ok := opts.plan()
	if !ok {
		return written, nil
	}
	if !git.atLeast(2, 32) {
		return written, nil
	}
	b := commitBuild{git: git, route: route, opts: opts, plan: plan}
	lines, stash, err := b.lines(want)
	if err != nil {
		return gitCommit{}, err
	}
	commit := gitCommit{args: slices.Clone(args)}
	if stash != nil {
		if stash.gitPath != "" {
			word := commit.args[stash.arg]
			commit.args[stash.arg] = word[:stash.at] + stash.gitPath
		}
		if stash.stdin {
			commit.stdin = stash.file
		} else {
			commit.keep = stash.file
		}
	}
	added := make([]string, 0, 2*len(lines))
	for _, line := range lines {
		added = append(added, "--trailer", line.String())
	}
	commit.args = slices.Concat(git.globals, []string{"commit"}, commit.args[:opts.end], added, commit.args[opts.end:])
	return commit, nil
}

type stashRoute int

const (
	stashOnStandardInput stashRoute = iota
	stashThroughDescriptor
	stashNone
)

type commitStash struct {
	file    *os.File
	stdin   bool
	gitPath string
	arg     int
	at      int
}

func stashSource(f commitFile, path string, readStdin, onStandardInput bool, route stashRoute) (string, commitReadStatus, *commitStash, error) {
	file, err := unlinkedTemp("legion-git-message-*")
	if err != nil {
		return "", readDeclined, nil, nil
	}
	var read []byte
	if readStdin {
		read, err = io.ReadAll(os.Stdin)
	} else {
		read, err = os.ReadFile(path)
	}
	if err != nil {
		file.Close()
		return "", readFailed, nil, nil
	}
	if _, err := file.Write(read); err != nil {
		file.Close()
		return "", readDeclined, nil, fmt.Errorf("keep the text git can no longer read: %w", err)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		file.Close()
		return "", readDeclined, nil, fmt.Errorf("rewind the text kept for git: %w", err)
	}
	stash := &commitStash{file: file, stdin: true, arg: f.arg, at: f.at}
	switch {
	case onStandardInput:
	case route == stashOnStandardInput:
		stash.gitPath = "/dev/stdin"
	default:
		if _, err := unix.FcntlInt(file.Fd(), unix.F_SETFD, 0); err != nil {
			file.Close()
			return "", readDeclined, nil, fmt.Errorf("keep the text git can no longer read open for git: %w", err)
		}
		stash.stdin, stash.gitPath = false, "/dev/fd/"+strconv.Itoa(int(file.Fd()))
	}
	return string(read), readDone, stash, nil
}

func namesADescriptor(path string) (names, standardInput bool) {
	named := func(path string) (bool, bool) {
		path = filepath.Clean(path)
		zero := path == "/dev/stdin" || path == "/dev/fd/0" || path == "/proc/self/fd/0"
		return zero || path == "/dev/stdout" || path == "/dev/stderr" ||
			strings.HasPrefix(path, "/dev/fd/") || strings.HasPrefix(path, "/proc/self/fd/"), zero
	}
	link := path
	for range 40 {
		if names, zero := named(link); names {
			return true, zero
		}
		target, err := os.Readlink(link)
		if err != nil {
			break
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(link), target)
		}
		link = target
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false, false
	}
	return named(resolved)
}

func unlinkedTemp(pattern string) (*os.File, error) {
	file, err := os.CreateTemp("", pattern)
	if err != nil {
		return nil, err
	}
	if err := os.Remove(file.Name()); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

func ontoStandardInput(file *os.File) error {
	return dupOnto(int(file.Fd()), 0)
}
