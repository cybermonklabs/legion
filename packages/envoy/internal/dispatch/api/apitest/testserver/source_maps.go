//go:build testhooks

package testserver

import (
	"context"
	"slices"
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/platform"
)

type FakeDashboardAssets struct {
	Files map[string][]byte
	Hold  func(ctx context.Context, key string) error

	mu   sync.Mutex
	read []string
}

func (f *FakeDashboardAssets) DashboardAsset(ctx context.Context, key string) ([]byte, error) {
	f.mu.Lock()
	f.read = append(f.read, key)
	f.mu.Unlock()
	if f.Hold != nil {
		if err := f.Hold(ctx, key); err != nil {
			return nil, err
		}
	}
	content, held := f.Files[key]
	if !held {
		return nil, platform.ErrDashboardAssetNotFound
	}
	return content, nil
}

func (f *FakeDashboardAssets) KeysRead() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.read)
}

func HoldingSourceMap(name string) *FakeDashboardAssets {
	return &FakeDashboardAssets{Files: map[string][]byte{"source-maps/" + name: []byte(apitest.StoredSourceMap)}}
}
