package secretstoretest

import (
	"context"
	"sync/atomic"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
)

type Counting struct {
	secretstore.Store
	Describes atomic.Int64
}

func (c *Counting) Describe(ctx context.Context, id string, opts secretstore.ReadOptions) (secretstore.Listing, error) {
	c.Describes.Add(1)
	return c.Store.Describe(ctx, id, opts)
}

type Held struct {
	secretstore.Store
	Entered chan<- string
	Release <-chan struct{}
}

func (h Held) Describe(ctx context.Context, id string, opts secretstore.ReadOptions) (secretstore.Listing, error) {
	h.Entered <- id
	select {
	case <-h.Release:
	case <-ctx.Done():
		return secretstore.Listing{}, ctx.Err()
	}
	return h.Store.Describe(ctx, id, opts)
}

type Failing struct {
	secretstore.Store
	ListErr, DescribeErr, ReadErr error
	DescribeID                    string
}

func (f Failing) List(ctx context.Context, prefix string, opts secretstore.ReadOptions) ([]secretstore.Listing, error) {
	if f.ListErr != nil {
		return nil, f.ListErr
	}
	return f.Store.List(ctx, prefix, opts)
}

func (f Failing) Describe(ctx context.Context, id string, opts secretstore.ReadOptions) (secretstore.Listing, error) {
	if f.DescribeErr != nil && (f.DescribeID == "" || id == f.DescribeID) {
		return secretstore.Listing{}, f.DescribeErr
	}
	return f.Store.Describe(ctx, id, opts)
}

func (f Failing) Read(ctx context.Context, source string, opts secretstore.ReadOptions) (string, error) {
	if f.ReadErr != nil {
		return "", f.ReadErr
	}
	return f.Store.Read(ctx, source, secretstore.ReadOptions{})
}
