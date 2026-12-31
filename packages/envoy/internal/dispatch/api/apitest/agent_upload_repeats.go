//go:build testhooks

package apitest

import (
	"context"
	"io"
	"sync/atomic"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files/filestest"
)

type AgentUploadRepeatBody struct {
	io.Reader
	BeforeRead func()
	AtEOF      func()
	Reads      int
	ReadField  int64
	Ended      bool
}

func (b *AgentUploadRepeatBody) Read(p []byte) (int, error) {
	b.Reads++
	if b.Reads == 1 && b.BeforeRead != nil {
		b.BeforeRead()
	}
	n, err := b.Reader.Read(p)
	b.ReadField += int64(n)
	if err == io.EOF && !b.Ended {
		b.Ended = true
		if b.AtEOF != nil {
			b.AtEOF()
		}
	}
	return n, err
}

type AgentUploadRepeatFiles struct {
	*filestest.Memory
	Puts atomic.Int64
}

func (s *AgentUploadRepeatFiles) Put(ctx context.Context, sha, mime string, body []byte) error {
	s.Puts.Add(1)
	return s.Memory.Put(ctx, sha, mime, body)
}
