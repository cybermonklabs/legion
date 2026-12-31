//go:build testhooks

package apitest

import (
	"context"
	"sync/atomic"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
)

type CountingCIReader struct {
	Reader cievents.HeadsReader
	Reads  atomic.Int32
}

func (c *CountingCIReader) Read(ctx context.Context, repo, sha string) (cievents.Head, error) {
	c.Reads.Add(1)
	return c.Reader.Read(ctx, repo, sha)
}

func (c *CountingCIReader) ReadHeads(ctx context.Context, refs []cievents.HeadRef) ([]cievents.Head, error) {
	c.Reads.Add(int32(len(refs)))
	return c.Reader.ReadHeads(ctx, refs)
}
