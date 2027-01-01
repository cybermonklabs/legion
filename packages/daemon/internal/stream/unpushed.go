package stream

import (
	"context"
	"crypto/rand"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

func (c *Conn) ReadUnpushed(ctx context.Context, read runtime.UnpushedRead, timeout time.Duration) (runtime.UnpushedWork, error) {
	id := rand.Text()
	frame := shimwire.ReadUnpushed{ID: id, Issue: read.Issue, Merged: read.Merged, Sessions: read.Sessions,
		MergedHeads: read.MergedHeads, TimeoutMs: int(timeout.Milliseconds())}
	if err := frame.Validate(); err != nil {
		return runtime.UnpushedWork{}, fmt.Errorf("worker-stream: %s: %w", c.claim, err)
	}
	answer, err := c.request(ctx, frame, id, "", timeout+c.rpcTimeout)
	if err != nil {
		return runtime.UnpushedWork{}, err
	}
	switch answer := answer.(type) {
	case shimwire.ReadUnpushedResult:
		if err := answer.Validate(); err != nil {
			return runtime.UnpushedWork{}, fmt.Errorf("worker-stream: %s: %w", c.claim, err)
		}
		if !answer.OK {
			return runtime.UnpushedWork{}, c.resultRefusal(answer, shimwire.TypeReadUnpushed, answer.Error)
		}
		return runtime.UnpushedWork{Commits: answer.Commits, WorkingCopyChanged: answer.WorkingCopyChanged}, nil
	case shimwire.Response:
		if !answer.Success {
			return runtime.UnpushedWork{}, c.refusal(shimwire.TypeReadUnpushed, answer.Error, answer.Code)
		}
	}
	return runtime.UnpushedWork{}, fmt.Errorf("worker-stream: %s %s answered by a %s frame", c.claim, shimwire.TypeReadUnpushed, answer.FrameType())
}
