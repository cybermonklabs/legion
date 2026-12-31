package core

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"

type ServerReadWorkersState struct {
	ReadWorkers *duty.Work `json:"-" dispatch:"private"`
}
