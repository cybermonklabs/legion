//go:build testhooks

package apitest

import (
	"context"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

type CountingCIReader struct {
	Reader cievents.Reader
	Reads  atomic.Int32
}

func (c *CountingCIReader) Read(ctx context.Context, repo, sha string) (cievents.Head, error) {
	c.Reads.Add(1)
	return c.Reader.Read(ctx, repo, sha)
}
