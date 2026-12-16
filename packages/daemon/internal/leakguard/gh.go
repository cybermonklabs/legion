package leakguard

import (
	"context"
	"fmt"
	"io"
	"os"
)

// GhRequest is one gh call, as the caller is about to make it.
type GhRequest struct {
	// Args is the whole argv the caller would hand gh, gh's own name aside.
	Args []string
	// Stdin is what the caller would hand gh on its standard input, nil for nothing. It is read
	// where the shared check asks for it, and what is read comes back from GhCall for the caller
	// to hand gh in its place.
	Stdin io.Reader
}

// Step is a step of GhCall that Options.OnStep is told of as it starts.
type Step string

// StepCheck is the shared check, where the deployment runs one.
const StepCheck Step = "check"

// step tells Options.OnStep that step starts, where a caller asked to be told.
func (g *Guard) step(step Step) {
	if g.opts.OnStep != nil {
		g.opts.OnStep(step)
	}
}

// WhatGhCall is what a refusal and a setup failure of this shape call the write. Both halves of
// the check — the first call and the one that follows it with the buffer — report the one call,
// and a caller that refuses a gh call before it hands the guard any names the call by it too, so
// the two read alike.
const WhatGhCall = "the gh call"

// GhCall checks a gh call before it is made, in the shared check's gh-guard shape, and answers
// the standard input it read.
//
// The check reads a call that takes its body on standard input in two goes: the first call exits
// 4, meaning "this call reads standard input; buffer it and ask me again", and the second call is
// handed the buffer. The buffer is a regular file, never a pipe: the check reads it twice, and
// the check itself refuses a pipe for that reason. The bytes come back so the caller can hand
// them to gh, because by then this package has read the caller's standard input and the caller
// cannot read it again; nil means standard input was never read and the caller's own is still
// whole.
func (g *Guard) GhCall(ctx context.Context, req GhRequest) ([]byte, error) {
	g.step(StepCheck)
	check, err := g.sharedCheck(WhatGhCall)
	if err != nil {
		return nil, err
	}
	defer check.remove()
	if check.path == "" {
		return nil, nil
	}
	return g.ghGuard(ctx, check, req)
}

// ghGuard runs the shared check in its gh-guard shape over req, and answers the standard input it
// buffered for the check's second go (askAgain), nil where the check asked for none, and the
// refusal or setup failure of the check's answer, if any (readStatus).
func (g *Guard) ghGuard(ctx context.Context, check sharedRun, req GhRequest) ([]byte, error) {
	argv := modeArgv(check.path, "gh-guard", req.Args...)
	status, printed, err := g.run(ctx, child{argv: argv})
	if err != nil {
		return nil, sharedNotRun(WhatGhCall, err, printed)
	}
	var buffered []byte
	if status == checkWantsStdin {
		if buffered, status, printed, err = g.askAgain(ctx, argv, check.dir, req); err != nil {
			return buffered, err
		}
	}
	return buffered, readStatus(WhatGhCall, status, printed)
}

// maxGhStdin is the most this package reads of the standard input it buffers for the shared
// check. The guard reads at most one byte past the bound. It refuses standard input longer than
// the bound as a setup failure rather than a pass.
const maxGhStdin = 1 << 20

// readStdin is the caller's standard input, read whole, and the empty buffer where the caller
// hands none.
//
// The read is bounded by maxGhStdin: the bytes are held in memory and handed to the check as a
// file, and no body GitHub's REST API would take comes near a mebibyte. Input past the bound is a
// setup failure, which refuses the call — the check has not read what it would publish — and
// never a truncated buffer handed on as if it were the whole.
func readStdin(req GhRequest) ([]byte, error) {
	if req.Stdin == nil {
		return []byte{}, nil
	}
	// One byte past the bound, so input at the bound is read whole and longer input is known to
	// be longer without reading it.
	read, err := io.ReadAll(io.LimitReader(req.Stdin, maxGhStdin+1))
	if err != nil {
		return nil, &SetupFailure{What: WhatGhCall, Why: "the call's standard input could not be read", Err: err}
	}
	if len(read) > maxGhStdin {
		return nil, &SetupFailure{
			What: WhatGhCall,
			Why:  fmt.Sprintf("the call's standard input is longer than %d bytes, the most this guard reads of what a call sends", maxGhStdin),
		}
	}
	return read, nil
}

// askAgain buffers the caller's standard input to a regular file (readStdin) and asks the check
// again, with that file as a descriptor of the child's and PUBLIC_LEAK_CHECK_STDIN naming it. The
// file is made in dir, the private copy's directory under a deployment's digest (sharedRun.dir):
// the check reads the file and the caller hands gh the bytes in memory, so a file another role
// could open by its name and rewrite before the check reads it — the issue's scratch, where every
// role's TMPDIR is, is every role's to write — would let the check clear bytes gh never sends. With
// no digest told, dir is "" and the file is made in the temporary directory, as before the
// setting. It is gone before this returns: the bytes go back to the caller in memory, which is
// where they came from.
func (g *Guard) askAgain(ctx context.Context, argv []string, dir string, req GhRequest) ([]byte, int, string, error) {
	buffered, err := readStdin(req)
	if err != nil {
		return nil, 0, "", err
	}
	file, err := os.CreateTemp(dir, "leakguard-stdin-")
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
	// The child's descriptor is a dup of this one and shares its offset, so the file is rewound
	// here and not by whoever reads it.
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return buffered, 0, "", &SetupFailure{What: WhatGhCall, Why: "the call's standard input could not be buffered", Err: err}
	}
	// ExtraFiles' first entry is the child's descriptor 3, which is the one named here.
	const buffer = 3
	status, printed, err := g.run(ctx, child{
		argv:  argv,
		files: []*os.File{file},
		env: []string{
			fmt.Sprintf("PUBLIC_LEAK_CHECK_STDIN=/dev/fd/%d", buffer),
			// The check's own advice on exit 4 is for a caller that cannot buffer. This one
			// just did, so the advice is turned off.
			"PUBLIC_LEAK_CHECK_STDIN_BUFFERS=1",
		},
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
