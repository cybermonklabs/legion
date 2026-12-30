package core

import "github.com/sjawhar/envoy/internal/dispatch/duty"

type ServerReadWorkersState struct {
	ReadWorkers *duty.Work `json:"-" dispatch:"private"`
}
