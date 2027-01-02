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

// WorkerRuntime classifies process-boundary failures. A Kubernetes launch request
// carries the classification of its operation, API response, or transport failure.
// Other runtime faults carry the classification of the operation that failed.
func WorkerRuntime(op Op, err error) *Error {
	if err == nil || errors.Is(err, context.Canceled) {
		return nil
	}
	var known *Error
	if errors.As(err, &known) && (known.Class == Transient || known.Class == Permanent) {
		return known
	}
	if op == LaunchWorker {
		if _, ok := kubernetesStatus(err); ok {
			return kubernetesLaunchFailure(op, err)
		}
	} else if known := Kubernetes(KubeResend, err); known.Code != UnknownCode && (known.Class == Transient || known.Class == Permanent) {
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
