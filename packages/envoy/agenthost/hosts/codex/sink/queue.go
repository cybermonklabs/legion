package sink

import "context"

// Command is one run of the Codex executable: its path, its arguments after the name, and its environment.
type Command struct {
	Path string
	Args []string
	Env  []string
}

// Exit is how a started command ended: its exit code (-1 when a signal ended it), the signal, and its output.
type Exit struct {
	Code   int
	Signal string
	Stdout string
	Stderr string
}

// Runner runs a command. It returns an error only when the command never started.
type Runner func(ctx context.Context, c Command) (Exit, error)

// RunCommand runs c as a child process and kills it with SIGKILL after 30 seconds or when ctx ends.
func RunCommand(ctx context.Context, c Command) (Exit, error) { return Exit{}, nil }

// Queued is one entry of a Codex thread's queue of user messages.
type Queued struct {
	ID       string
	ClientID string
	Text     string
}

// QueueReader lists the entries that Codex's queue holds for a thread.
type QueueReader func(ctx context.Context, thread string) ([]Queued, error)

// AppServerQueue reads a thread's queue through `codex app-server`, started with env for each read.
func AppServerQueue(executable string, env []string) QueueReader {
	return func(context.Context, string) ([]Queued, error) { return nil, nil }
}
