package leakguard

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/cybermonklabs/legion/packages/daemon/internal/rolefile"
)

type GhRequest struct {
	Args          []string
	FileArguments []GhFileArgument
	Stdin         io.Reader
}

// GhFileArgument is a file a gh call reads by the path at Args[Index]: the value of Option
// (--body-file, --env-file, …), or, with Asset, a release asset gh uploads under the path's base
// name, its #label after it in the word.
type GhFileArgument struct {
	Index  int
	Path   string
	Option string
	Asset  bool
}

type GhAnswer struct {
	Stdin []byte
	Args  []string
	Files []*os.File
	kept  ghKept
}

// Close closes Files and removes the kept copies Args names. Call it after gh has exited.
func (a GhAnswer) Close() {
	closeGhFiles(a.Files)
	a.kept.remove()
}

const checkProgram = "public_leak_check.py"

type Step string

const StepCheck Step = "check"

func (g *Guard) step(step Step) {
	if g.opts.OnStep != nil {
		g.opts.OnStep(step)
	}
}

const WhatGhCall = "the gh call"

func (g *Guard) GhCall(ctx context.Context, req GhRequest) (GhAnswer, error) {
	g.step(StepCheck)
	check, err := g.sharedCheck(WhatGhCall)
	if err != nil {
		return GhAnswer{}, err
	}
	defer check.remove()
	if check.path == "" {
		return GhAnswer{}, nil
	}
	kept, err := g.keepGhFiles(req.FileArguments)
	if err != nil {
		return GhAnswer{}, err
	}
	var answer GhAnswer
	answer.Stdin, err = g.ghGuard(ctx, check, kept.checked(req), kept)
	if err == nil {
		answer.Args, answer.Files, err = kept.send(req)
	}
	if err == nil && answer.Args != nil && slices.ContainsFunc(req.FileArguments, func(a GhFileArgument) bool { return a.Asset }) {
		answer.kept = kept
		return answer, nil
	}
	kept.remove()
	if err != nil {
		answer.Args, answer.Files = nil, nil
	}
	return answer, err
}

func (g *Guard) ghGuard(ctx context.Context, check sharedRun, req GhRequest, kept ghKept) ([]byte, error) {
	argv := modeArgv(check.path, "gh-guard", req.Args...)
	status, printed, err := g.run(ctx, child{argv: argv, env: check.env()})
	if err != nil {
		return nil, sharedNotRun(WhatGhCall, err, kept.callers(printed))
	}
	var buffered []byte
	if status == checkWantsStdin {
		if buffered, status, printed, err = g.askAgain(ctx, argv, check, req); err != nil {
			return buffered, err
		}
	}
	return buffered, readStatus(WhatGhCall, status, kept.callers(printed))
}

const maxGhFile = 1 << 20

const maxGhFileSaid = ", the most this guard reads of what a call sends"

func ghFileFailure(named GhFileArgument, why string, err error) error {
	return &SetupFailure{What: WhatGhCall, Why: ghFileNamed(named) + ", " + why, Err: err}
}

func ghFileNamed(named GhFileArgument) string {
	if named.Option == "" {
		return "the release asset " + shownText(named.Path)
	}
	return "the file " + shownText(named.Option) + " names, " + shownText(named.Path)
}

const maxGhKept = 64 << 20

const maxGhKeptSaid = ", the most the shared check reads of the files one call sends"

type ghKept struct {
	dir   string
	paths map[string]string
}

func (g *Guard) keepGhFiles(arguments []GhFileArgument) (ghKept, error) {
	if len(arguments) == 0 {
		return ghKept{}, nil
	}
	kept := ghKept{paths: map[string]string{}}
	unkept := func(err error) (ghKept, error) {
		kept.remove()
		return ghKept{}, &SetupFailure{What: WhatGhCall, Why: "the files the call sends could not be kept where only this role can reach them", Err: err}
	}
	under, err := copyBase(g.privateBase, g.privateFallback)
	if err != nil {
		return unkept(err)
	}
	if kept.dir, err = os.MkdirTemp(under, "gh-files-"); err != nil {
		return unkept(err)
	}
	if err := os.Chmod(kept.dir, 0o700); err != nil {
		return unkept(err)
	}
	left := int64(maxGhKept)
	for i, file := range arguments {
		if _, held := kept.paths[file.Path]; held {
			continue
		}
		dir := filepath.Join(kept.dir, strconv.Itoa(i))
		if err := os.Mkdir(dir, 0o700); err != nil {
			return unkept(err)
		}
		path := filepath.Join(dir, filepath.Base(file.Path))
		n, past, err := keepGhFile(file, path, left)
		switch {
		case err != nil:
			kept.remove()
			return ghKept{}, err
		case past && file.Asset:
			kept.remove()
			return ghKept{}, ghFileFailure(file, fmt.Sprintf("is %d bytes, more than the %d bytes left of the %d bytes this guard keeps in the role's memory of the files one call sends, so it was not sent; send an asset of up to %d bytes in a gh release upload call of its own, and upload a larger one from outside the role, such as from a release workflow", n, left, maxGhKept, maxGhKept), nil)
		case past:
			kept.remove()
			return ghKept{}, ghFileFailure(file, fmt.Sprintf("takes the files the call sends past %d bytes", maxGhKept)+maxGhKeptSaid, nil)
		}
		left -= n
		kept.paths[file.Path] = path
	}
	return kept, nil
}

func keepGhFile(named GhFileArgument, path string, bound int64) (n int64, past bool, err error) {
	source, err := os.OpenFile(named.Path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return 0, false, ghFileFailure(named, "could not be opened", withoutPath(err))
	}
	defer source.Close()
	info, err := source.Stat()
	if err != nil {
		return 0, false, ghFileFailure(named, "could not be read", withoutPath(err))
	}
	if !info.Mode().IsRegular() {
		return 0, false, ghFileFailure(named, "is no regular file but "+fileKind(info.Mode())+", which this guard cannot keep without taking its bytes from gh; put the text in a file", nil)
	}
	if info.Size() > bound {
		return info.Size(), true, nil
	}
	copied, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return 0, false, &SetupFailure{What: WhatGhCall, Why: ghFileNamed(named) + ", could not be kept", Err: err}
	}
	n, err = io.Copy(copied, io.LimitReader(source, bound+1))
	if closed := copied.Close(); err == nil {
		err = closed
	}
	switch {
	case err != nil:
		return n, false, ghFileFailure(named, "could not be kept", withoutPath(err))
	case n > bound:
		return n, true, nil
	}
	return n, false, os.Chmod(path, 0o400)
}

func fileKind(mode os.FileMode) string {
	switch {
	case mode&os.ModeNamedPipe != 0:
		return "a named pipe"
	case mode&os.ModeSocket != 0:
		return "a socket"
	case mode&os.ModeDevice != 0:
		return "a device"
	case mode.IsDir():
		return "a directory"
	}
	return "another kind of file"
}

func (k ghKept) remove() {
	if k.dir != "" {
		_ = rolefile.RemoveTree(k.dir)
	}
}

func (k ghKept) callers(printed string) string {
	if len(k.paths) == 0 {
		return printed
	}
	pairs := make([]string, 0, 2*len(k.paths))
	for caller, path := range k.paths {
		pairs = append(pairs, path, caller)
	}
	return strings.NewReplacer(pairs...).Replace(printed)
}

func (a GhFileArgument) in(args []string, path string) (string, bool) {
	if a.Index >= len(args) {
		return "", false
	}
	if a.Asset {
		label, cut := strings.CutPrefix(args[a.Index], a.Path)
		return path + label, cut
	}
	prefix, cut := strings.CutSuffix(args[a.Index], a.Path)
	return prefix + path, cut
}

func (k ghKept) checked(req GhRequest) GhRequest {
	if len(req.FileArguments) == 0 {
		return req
	}
	args := slices.Clone(req.Args)
	for _, operand := range req.FileArguments {
		if path, ok := k.paths[operand.Path]; ok {
			if word, at := operand.in(args, path); at {
				args[operand.Index] = word
			}
		}
	}
	req.Args = args
	return req
}

func (k ghKept) send(req GhRequest) (_ []string, files []*os.File, err error) {
	if len(req.FileArguments) == 0 || k.paths == nil {
		return nil, nil, nil
	}
	defer func() {
		if err != nil {
			closeGhFiles(files)
		}
	}()
	args := slices.Clone(req.Args)
	fds := map[string]string{}
	for _, operand := range req.FileArguments {
		path, kept := k.paths[operand.Path]
		if _, at := operand.in(args, path); !kept || !at {
			return nil, files, &SetupFailure{What: WhatGhCall, Why: "a file the call sends has no kept copy", Err: fmt.Errorf("argument %d names %s", operand.Index, shownText(operand.Path))}
		}
		if !operand.Asset {
			fd, held := fds[operand.Path]
			if !held {
				file, err := os.Open(path)
				if err != nil {
					return nil, files, &SetupFailure{What: WhatGhCall, Why: "the kept copy of a file the call sends could not be opened", Err: err}
				}
				fd = "/dev/fd/" + strconv.Itoa(3+len(files))
				files = append(files, file)
				fds[operand.Path] = fd
			}
			path = fd
		}
		args[operand.Index], _ = operand.in(args, path)
	}
	return args, files, nil
}

func closeGhFiles(files []*os.File) {
	for _, file := range files {
		file.Close()
	}
}

func readStdin(req GhRequest) ([]byte, error) {
	if req.Stdin == nil {
		return []byte{}, nil
	}
	read, err := io.ReadAll(io.LimitReader(req.Stdin, maxGhFile+1))
	if err != nil {
		return nil, &SetupFailure{What: WhatGhCall, Why: "the call's standard input could not be read", Err: err}
	}
	if len(read) > maxGhFile {
		return nil, &SetupFailure{
			What: WhatGhCall,
			Why:  fmt.Sprintf("the call's standard input is longer than %d bytes%s", maxGhFile, maxGhFileSaid),
		}
	}
	return read, nil
}

func (g *Guard) askAgain(ctx context.Context, argv []string, check sharedRun, req GhRequest) ([]byte, int, string, error) {
	buffered, err := readStdin(req)
	if err != nil {
		return nil, 0, "", err
	}
	file, err := os.CreateTemp(check.dir, "leakguard-stdin-")
	if err != nil {
		return buffered, 0, "", &SetupFailure{What: WhatGhCall, Why: "the call's standard input could not be buffered", Err: err}
	}
	defer func() {
		file.Close()
		os.Remove(file.Name())
	}()
	if _, err := file.Write(buffered); err != nil {
		return buffered, 0, "", &SetupFailure{What: WhatGhCall, Why: "the call's standard input could not be buffered", Err: err}
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return buffered, 0, "", &SetupFailure{What: WhatGhCall, Why: "the call's standard input could not be buffered", Err: err}
	}
	const buffer = 3
	status, printed, err := g.run(ctx, child{
		argv:  argv,
		files: []*os.File{file},
		env: check.env(
			fmt.Sprintf("PUBLIC_LEAK_CHECK_STDIN=/dev/fd/%d", buffer),
			"PUBLIC_LEAK_CHECK_STDIN_BUFFERS=1",
		),
	})
	if err != nil {
		return buffered, 0, "", sharedNotRun(WhatGhCall, err, printed)
	}
	if status == checkWantsStdin {
		return buffered, 0, printed, &SetupFailure{
			What: WhatGhCall,
			Why:  "the shared public leak check asked for standard input again after it was given",
			Err:  printedError(printed),
		}
	}
	return buffered, status, printed, nil
}
