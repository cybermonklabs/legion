package core

import "github.com/cybermonklabs/legion/dispatch/internal/duty"

type ServerReadWorkersState struct {
	ReadWork duty.Work `json:"-" dispatch:"private"`
}
