package statekit

import "github.com/sjawhar/envoy/internal/dispatch/duty"

type ServerReadWorkersState struct {
	ReadWork duty.Work `json:"-" dispatch:"private"`
}
