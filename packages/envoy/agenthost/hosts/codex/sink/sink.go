// Package sink shows Envoy messages in one Codex thread.
package sink

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/agenthost/abi"
)

// Config is what a Sink needs of its thread. PluginData is the plugin data directory (PLUGIN_DATA) that
// the Codex hooks share; Thread is the Codex thread id and Session the Envoy session (the thread when
// empty); Rollout is the thread's rollout path; CodexHome, Executable and Env make the `codex queue`
// command. Run, Queue, Running and Now replace the command runner, the reader of Codex's queue, the
// turn state read from the rollout and the clock. Poll is the pause between two looks, and LandWithin
// how long a run whose outcome is unclear may still land after it can no longer run; a negative
// LandWithin holds such a message until a place shows it.
type Config struct {
	PluginData string
	Thread     string
	Session    string
	Rollout    string
	CodexHome  string
	Executable string
	Env        []string
	Run        Runner
	Queue      QueueReader
	Running    func(ctx context.Context) (bool, error)
	Now        func() time.Time
	Log        *slog.Logger
	Poll       time.Duration
	LandWithin time.Duration
}

// Sink delivers the messages of one Codex thread: it queues a message with `codex queue` while the
// thread is idle, and leaves it in the thread's disk inbox for the prompt hook while a turn runs.
type Sink struct{}

var _ abi.Sink = (*Sink)(nil)

// New checks cfg, reads what an earlier Sink left on disk and starts the Sink's worker.
func New(cfg Config) (*Sink, error) { return &Sink{}, nil }

// Deliver puts m in the thread's inbox and returns; settled hears once Codex has the message.
func (s *Sink) Deliver(ctx context.Context, m abi.Message, settled func(abi.Evidence)) error {
	return nil
}

// Withdraw drops a message that still waits in the inbox. A message that a hook or Codex may have stays.
func (s *Sink) Withdraw(id string, why string) {}

// Sources reads from which sessions the thread's transcript comes, as the session-start hook recorded it.
func (s *Sink) Sources(ctx context.Context) ([]abi.Source, error) { return nil, nil }

// Close stops the worker and waits for it.
func (s *Sink) Close() error { return nil }
