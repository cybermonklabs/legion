package actors

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var _ runtime.CallerSource = (*Runtime)(nil)

func (r *Runtime) Callers(context.Context) ([]runtime.Caller, error) { return nil, nil }

func (r *Runtime) WatchCallers(func()) {}
