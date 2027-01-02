//go:build testhooks

// Package locksteps holds each writer of Dispatch's store at each of its steps in turn. RequireEachStepIsWaitedAtInTurn proves
// there that the writer waits at the step, holds the locks of the earlier ones and not those of the later ones.
package locksteps
