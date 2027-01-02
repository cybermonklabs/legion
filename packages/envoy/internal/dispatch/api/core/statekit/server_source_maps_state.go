package statekit

import "golang.org/x/sync/semaphore"

type ServerSourceMapsState struct {
	SourceMapReads *semaphore.Weighted `json:"-" dispatch:"private"`
}
