//go:build testhooks

package apitest

import (
	"context"
	"strings"
	"sync"
)

type RecordedWriter struct {
	mu     sync.Mutex
	inputs []string
	Answer string
}

func (r *RecordedWriter) Write(_ context.Context, _, input string) (string, int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.inputs = append(r.inputs, input)
	return r.Answer, 1, nil
}

func (r *RecordedWriter) Since(from int) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.inputs[from:], "\n")
}

func (r *RecordedWriter) Say(answer string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Answer = answer
}

func (r *RecordedWriter) Count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.inputs)
}
