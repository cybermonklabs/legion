package agentrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/acphub"
	"github.com/sjawhar/legion/daemon/internal/agentrun/rows"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"golang.org/x/sys/unix"
)

const (
	shellLimit      = 120 * time.Second
	shellCharacters = 8_000
	shellBytes      = 4 * shellCharacters
)

type shellRun struct {
	ID           string                 `json:"id"`
	Conversation string                 `json:"conversation"`
	Command      string                 `json:"command"`
	Actor        string                 `json:"actor,omitempty"`
	Result       *legionacp.ShellResult `json:"result,omitempty"`
	Cut          bool                   `json:"cut,omitempty"`
	Turns        []string               `json:"turns,omitempty"`
	Read         bool                   `json:"read,omitempty"`

	done chan struct{}
}

func (run *shellRun) command() acphub.Command {
	return acphub.Command{ID: run.ID, Actor: run.Actor, Line: run.Command}
}

func (a asked) Shell(ctx context.Context, command acphub.Command) (legionacp.ShellResult, *acp.RequestError) {
	run, refusal := a.shellOf(command)
	if refusal == nil {
		refusal = await(ctx, run.done)
	}
	if refusal != nil {
		return legionacp.ShellResult{}, refusal
	}
	return *run.Result, nil
}

func (r *runner) shellOf(command acphub.Command) (*shellRun, *acp.RequestError) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if i := slices.IndexFunc(r.shells, func(run *shellRun) bool { return run.ID == command.ID }); i >= 0 {
		return r.shells[i], nil
	}
	switch {
	case r.closing || r.session == nil:
		return nil, acp.NewInternalError(map[string]string{"reason": legionacp.ErrSessionEnded})
	case !r.admits():
		return nil, acphub.AdmissionClosed()
	case r.shell != nil:
		return nil, acp.NewInvalidRequest(map[string]string{"reason": legionacp.ReasonShellBusy})
	}
	run := &shellRun{ID: command.ID, Conversation: r.conversation, Command: command.Line, Actor: command.Actor, done: make(chan struct{})}
	if err := r.saveShell(run); err != nil {
		return nil, internal(err)
	}
	r.shells, r.shell = append(r.shells, run), run
	r.hub.ShellStarted(command)
	r.prompts.Go(func() { r.runShell(run) })
	return run, nil
}

func (r *runner) runShell(run *shellRun) {
	ctx, done := context.WithTimeout(r.serving, shellLimit)
	defer done()
	output := &shellOutput{}
	err := r.host.Run(ctx, r.inShell(run.Command, output))
	result := legionacp.ShellResult{Ended: legionacp.ShellExit}
	exit := &ExitError{}
	switch {
	case err == nil:
		result.ExitCode = new(0)
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		result.Ended = legionacp.ShellLimit
	case ctx.Err() != nil, errors.Is(err, context.Canceled):
		result.Ended = legionacp.ShellClosing
	case errors.As(err, &exit):
		result.ExitCode = &exit.Code
	default:
		result.Ended = legionacp.ShellUnknown
		r.log.Error("a shell command of a client did not run to its end", "message", run.ID, "error", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	result.Output, run.Cut = output.text()
	r.shell = nil
	r.endShell(run, result)
	close(run.done)
}

func (r *runner) inShell(line string, output io.Writer) Command {
	program := r.program.Command()
	return Command{
		Argv: []string{"/bin/bash", "-c", `exec /bin/bash -c "$1" 2>&1`, "bash", line},
		Environment: slices.DeleteFunc(slices.Clone(program.Environment), func(variable string) bool {
			return strings.HasPrefix(variable, "BASH_ENV=") || strings.HasPrefix(variable, "ENV=")
		}),
		Directory: program.Directory,
		Output:    output,
	}
}

func (r *runner) endShell(run *shellRun, result legionacp.ShellResult) {
	run.Result = &result
	if err := r.saveShell(run); err != nil {
		r.log.Error("after a new start the end of a shell command is not known", "message", run.ID, "error", err)
	}
	r.hub.ShellEnded(run.command(), result)
}

func (r *runner) loseShells() {
	for _, run := range r.shells {
		if run.Result == nil {
			r.endShell(run, legionacp.ShellResult{Ended: legionacp.ShellUnknown})
		}
	}
}

func (r *runner) unreported(run *shellRun) bool {
	return run.Result != nil && !run.Read && run.Conversation == r.conversation
}

func (r *runner) shellReports(t *turn) (reports []string) {
	for _, run := range r.shells {
		if !r.unreported(run) {
			continue
		}
		run.Turns = append(run.Turns, t.id)
		if err := r.saveShell(run); err != nil {
			run.Turns = run.Turns[:len(run.Turns)-1]
			r.log.Error("the agent does not read of a shell command in this turn", "message", run.ID, "turn", t.id, "error", err)
			continue
		}
		reports = append(reports, shellReport(run))
	}
	return reports
}

func (r *runner) readShellsIn(turn string) {
	for _, run := range r.shells {
		if run.Read || !slices.Contains(run.Turns, turn) {
			continue
		}
		run.Read = true
		if err := r.saveShell(run); err != nil {
			r.log.Error("after a new start the agent reads of a shell command again", "message", run.ID, "error", err)
		}
	}
}

func (r *runner) unreadShells(turns []string) error {
	for _, run := range r.shells {
		told, read := run.Turns, run.Read
		run.Turns = slices.DeleteFunc(slices.Clone(told), func(turn string) bool { return slices.Contains(turns, turn) })
		if len(run.Turns) == len(told) {
			continue
		}
		run.Read = false
		if err := r.saveShell(run); err != nil {
			run.Turns, run.Read = told, read
			return err
		}
	}
	return nil
}

func (r *runner) shellFile() string {
	return filepath.Join(filepath.Dir(r.settings.Journal), "shell.jsonl")
}

func (r *runner) readShells() error {
	ended := make(chan struct{})
	close(ended)
	_, err := rows.Read(r.shellFile(), 0, []string{`"id"`}, func(line shellRun) bool {
		line.done = ended
		if i := slices.IndexFunc(r.shells, func(run *shellRun) bool { return run.ID == line.ID }); i >= 0 {
			r.shells[i] = &line
		} else {
			r.shells = append(r.shells, &line)
		}
		return true
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func (r *runner) saveShell(run *shellRun) error {
	line, err := json.Marshal(run)
	if err != nil {
		return err
	}
	directory, err := rolefile.OpenDir(filepath.Dir(r.shellFile()))
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	file, err := rolefile.OpenRegular(int(directory.Fd()), filepath.Base(r.shellFile()), r.shellFile(), unix.O_APPEND|unix.O_CREAT|unix.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(file, "\n%s\n", line)
	if err == nil {
		err = file.Sync()
	}
	return errors.Join(err, file.Close(), directory.Sync())
}

type shellOutput struct {
	mu   sync.Mutex
	kept []byte
}

func (o *shellOutput) Write(data []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.kept = append(o.kept, data[:min(len(data), shellBytes-len(o.kept))]...)
	return len(data), nil
}

func (o *shellOutput) text() (text string, cut bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	characters := []rune(strings.Map(func(character rune) rune {
		if unicode.IsControl(character) && character != '\n' && character != '\t' {
			return -1
		}
		return character
	}, string(o.kept)))
	if cut = len(o.kept) == shellBytes || len(characters) > shellCharacters; cut {
		characters = characters[:min(len(characters), shellCharacters)]
	}
	return strings.TrimRightFunc(string(characters), unicode.IsSpace), cut
}
