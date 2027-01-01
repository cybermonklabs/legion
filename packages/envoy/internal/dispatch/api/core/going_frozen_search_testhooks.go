//go:build testhooks

package core

import (
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

type GoingFrozenSearch struct {
	mu        sync.Mutex
	Questions map[GoingFrozenKey]*GoingFrozenQuestion `json:"-" dispatch:"private"`
}

type GoingFrozenKey struct {
	Project, Words string `json:"-" dispatch:"private"`
}

type GoingFrozenQuestion struct {
	Reads []displaymodel.SearchResponse `json:"-" dispatch:"private"`
	asked int
}

func (f *GoingFrozenSearch) Next(project, words string) (displaymodel.SearchResponse, int, time.Duration, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	question := f.Questions[GoingFrozenKey{Project: project, Words: words}]
	if question == nil {
		return displaymodel.SearchResponse{}, 0, 0, false
	}
	number := question.asked%len(question.Reads) + 1
	read := question.Reads[number-1]
	question.asked++
	return read, number, time.Duration(read.TookMS) * time.Millisecond, true
}
