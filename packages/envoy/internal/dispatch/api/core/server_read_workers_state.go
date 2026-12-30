package core

import "github.com/sjawhar/envoy/internal/dispatch/duty"

type ServerReadWorkersState struct {
	ReadWork    duty.Work  `json:"-" dispatch:"private"`
	ReadWorkers *duty.Work `json:"-" dispatch:"private"`
}
