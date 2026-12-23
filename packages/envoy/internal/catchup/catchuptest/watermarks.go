//go:build unix

package catchuptest

import (
	"context"
	"fmt"
	"sync"
)

// SweepWatermarks is a stand-in for the role service's answer to the sweep-watermark request of a
// role mailbox subject (catchup.SweepWatermarkReader), which a test sets for each subject to answer
// a watermark or to fail. A subject it holds neither for is an error, so no read takes a watermark
// the test did not set.
type SweepWatermarks struct {
	mu         sync.Mutex
	watermarks map[string]uint64
	failures   map[string]error
}

func NewSweepWatermarks() *SweepWatermarks {
	return &SweepWatermarks{watermarks: map[string]uint64{}, failures: map[string]error{}}
}

// Set makes the stand-in answer watermark for subject.
func (w *SweepWatermarks) Set(subject string, watermark uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.failures, subject)
	w.watermarks[subject] = watermark
}

// Fail makes the stand-in answer err for subject.
func (w *SweepWatermarks) Fail(subject string, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.watermarks, subject)
	w.failures[subject] = err
}

func (w *SweepWatermarks) ReadSweepWatermark(ctx context.Context, roleSubject string) (uint64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err, ok := w.failures[roleSubject]; ok {
		return 0, err
	}
	watermark, ok := w.watermarks[roleSubject]
	if !ok {
		return 0, fmt.Errorf("the test set no sweep watermark for %s", roleSubject)
	}
	return watermark, nil
}
