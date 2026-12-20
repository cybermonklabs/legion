// Package process runs quality's commands with platform-specific cancellation and bounded pipe waits.
package process

import (
	"context"
	"errors"
	"log"
	"os/exec"
	"time"
)

// CleanupWait bounds repeated attempts to stop a cancelled command's session. SIGKILL needs no
// grace period, but a large session needs time to exit and be observed again. Together with
// PipeWait this stays below run's ten-second abandonment grace.
const CleanupWait = 3 * time.Second

// PipeWait bounds os/exec's pipe-copy wait, including when a descendant has left the session.
// Expiring it is an error, never a successful result containing only a prefix of the output.
const PipeWait = time.Second

const pollInterval = 10 * time.Millisecond

// Command is an exec.Cmd whose Run waits for cancellation cleanup and preserves cleanup errors.
// os/exec alone can discard an error from Cancel when the direct child exits unsuccessfully.
type Command struct {
	*exec.Cmd
	ctx        context.Context
	cleanupErr error
}

// CommandContext prepares a command with Linux session cleanup, a process-group fallback on
// other Unix platforms, or exec's existing direct-child cancellation on non-Unix platforms.
// Callers still choose the working directory, environment and output destinations.
func CommandContext(ctx context.Context, name string, args ...string) *Command {
	c := &Command{Cmd: exec.CommandContext(ctx, name, args...), ctx: ctx}
	configure(c)
	c.WaitDelay = PipeWait
	return c
}

// Run keeps ordinary exec exit errors unchanged and returns the context's error on cancellation.
// Wait synchronizes with Cancel before returning, so cleanupErr needs no separate lock.
func (c *Command) Run() error {
	err := c.Cmd.Run()
	if c.cleanupErr != nil {
		log.Printf("quality: command %s: %v", c.Path, c.cleanupErr)
		return errors.Join(c.ctx.Err(), c.cleanupErr)
	}
	if ctxErr := c.ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	return err
}
