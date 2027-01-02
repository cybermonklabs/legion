package main

import (
	"context"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

func TestTheTableCopiesSettingTurnsTheGraphCopyOff(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for off, want := range map[bool][]string{false: {jobs[jobGraphCopy].name}, true: nil} {
		state := &startupState{ctx: ctx, runner: jobRunner{roles: workerRole}, database: &store.Store{}}
		state.boot.TableCopiesOff = off
		state.startGraphCopy()
		if !slices.Equal(state.runner.started, want) {
			t.Errorf("with the copies off = %v the process started %q, want %q", off, state.runner.started, want)
		}
	}
}
