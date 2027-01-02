package fault

import (
	"context"
	"errors"
)

const WorkerRuntimeBoundary Boundary = "runtime"

const (
	LaunchWorker   Op = "launch"
	RegisterWorker Op = "registration"
	StopWorker     Op = "stop"
)

// WorkerRuntime classifies failures at the process boundary, not outcomes of the agent it runs.
func WorkerRuntime(op Op, err error) *Error {
	if err == nil || errors.Is(err, context.Canceled) {
		return nil
	}
	var known *Error
	if errors.As(err, &known) && (known.Class == Transient || known.Class == Permanent) {
		return known
	}
	if known := Kubernetes(KubeResend, err); known.Code != UnknownCode && (known.Class == Transient || known.Class == Permanent) {
		return &known
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &Error{Boundary: WorkerRuntimeBoundary, Op: op, Class: Transient, Code: "DeadlineExceeded", Err: err}
	}
	if op == StopWorker {
		return Unknown(WorkerRuntimeBoundary, op, err)
	}
	return nil
}
