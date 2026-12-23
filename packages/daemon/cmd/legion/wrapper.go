package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/sjawhar/legion/daemon/internal/lookpath"
)

func startWrapper(ctx context.Context, name, usage string, args []string, stderr io.Writer) (status int, runs bool) {
	if len(args) > 0 && helpRequested(args[0]) {
		fmt.Fprint(stderr, usage)
		return 0, false
	}
	if len(args) < 3 || (args[0] != "--real" && args[0] != "--after") || args[1] == "" || args[2] != "--" {
		fmt.Fprintf(stderr, "legion %s: give --real <%s> or --after <directory>, then --, then the %s arguments\n%s", name, name, name, usage)
		return 2, false
	}
	signal.Reset(os.Interrupt, syscall.SIGTERM)
	if status, ok := signalled(ctx); ok {
		return status, false
	}
	return 0, true
}

type wrapperChain struct {
	reentries int
	ran       []string
}

// String is the chain as the variable holds it: `<reentries>:<path>:<path>…`.
func (c wrapperChain) String() string {
	return strconv.Itoa(c.reentries) + ":" + strings.Join(c.ran, ":")
}

func parseWrapperChain(value string) (chain wrapperChain, listed []os.FileInfo) {
	count, rest, ok := strings.Cut(value, ":")
	n, err := strconv.ParseUint(count, 10, 31)
	if !ok || err != nil {
		return wrapperChain{}, nil
	}
	chain.reentries = int(n)
	for _, path := range strings.Split(rest, ":") {
		if path == "" {
			continue
		}
		chain.ran = append(chain.ran, path)
		if info, err := os.Stat(path); err == nil {
			listed = append(listed, info)
		}
	}
	return chain, listed
}

func withVariable(env []string, name, value string) []string {
	env = slices.DeleteFunc(env, func(entry string) bool {
		return strings.HasPrefix(entry, name+"=")
	})
	return append(env, name+"="+value)
}

type wrapperPick struct {
	run     string
	chain   wrapperChain
	reentry bool
	after   []wrapperCandidate
}

type wrapperCandidate struct {
	lookpath.Found
	script bool
}

func pickAfter(name, own, path, marker string) (wrapperPick, error) {
	found, ownAt := lookpath.Others(path, name, own)
	var pick wrapperPick
	for _, f := range found {
		if f.Index > ownAt {
			pick.after = append(pick.after, wrapperCandidate{Found: f, script: isScript(f.Path)})
		}
	}
	chain, listed := parseWrapperChain(marker)
	isListed := func(f lookpath.Found) bool {
		return slices.ContainsFunc(listed, func(info os.FileInfo) bool { return os.SameFile(info, f.Info) })
	}
	pick.reentry = slices.ContainsFunc(found, isListed)
	switch {
	case !pick.reentry:
		if len(pick.after) == 0 {
			return wrapperPick{}, fmt.Errorf("no %s on PATH after %s", name, own)
		}
		chain = wrapperChain{}
		pick.run = pick.after[0].Path
	case chain.reentries < len(found):
		chain.reentries++
		if i := slices.IndexFunc(pick.after, func(c wrapperCandidate) bool { return !isListed(c.Found) }); i >= 0 {
			pick.run = pick.after[i].Path
		} else {
			pick.run = pick.helper()
		}
	}
	if pick.run == "" {
		return wrapperPick{}, fmt.Errorf("the %s programs on PATH after %s run one another in a loop", name, own)
	}
	chain.ran = append(chain.ran, pick.run)
	pick.chain = chain
	return pick, nil
}

func (p wrapperPick) helper() string {
	for _, c := range p.after {
		if !c.script {
			return c.Path
		}
	}
	return ""
}

func isScript(path string) bool {
	_, compiled, err := lookpath.Kind(path)
	return err != nil || !compiled
}

func execWrapped(command, path string, args, env []string, keep *os.File, stderr io.Writer) int {
	err := syscall.Exec(path, append([]string{path}, args...), env)
	if errors.Is(err, syscall.ENOEXEC) {
		err = syscall.Exec("/bin/sh", append([]string{"/bin/sh", path}, args...), env)
	}
	runtime.KeepAlive(keep)
	line, status := wrapperStartFailure(command, path, err)
	fmt.Fprint(stderr, line)
	return status
}

func wrapperStartFailure(command, path string, err error) (line string, status int) {
	status = 126
	if errors.Is(err, syscall.ENOENT) {
		status = 127
	}
	return fmt.Sprintf("%s: run %s: %v\n", command, path, err), status
}
