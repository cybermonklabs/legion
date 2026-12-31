//go:build testhooks

package apitest

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

type InvalidLoadOnceStore struct {
	docs.VersionedStore
	mu      sync.Mutex
	Invalid map[string]bool
}

func (s *InvalidLoadOnceStore) FailNextLoad(room string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Invalid[room] = true
}

func (s *InvalidLoadOnceStore) takeInvalid(room string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	invalid := s.Invalid[room]
	delete(s.Invalid, room)
	return invalid
}

// LoadRoom returns undecodable bytes where the injection is armed: the rebuild route and every reader
// that builds a room load through it (docs.StoredLoad), and the stored history's own head and generation
// come back with the bytes, so the rebuild that follows judges the history that stands. LoadDocument and
// LoadForEdit decode for their callers, so there the injection is the refusal itself.
func (s *InvalidLoadOnceStore) LoadRoom(ctx context.Context, room string) (docs.StoredLoad, error) {
	invalid := s.takeInvalid(room)
	loaded, err := s.VersionedStore.LoadRoom(ctx, room)
	if err != nil || !invalid {
		return loaded, err
	}
	loaded.Update = []byte{0xff}
	return loaded, nil
}

func (s *InvalidLoadOnceStore) Load(ctx context.Context, room string) (persistence.LoadResult, error) {
	loaded, err := s.LoadRoom(ctx, room)
	if err != nil {
		return persistence.LoadResult{}, err
	}
	return persistence.LoadResult{Update: loaded.Update, Version: loaded.Version}, nil
}

func (s *InvalidLoadOnceStore) LoadDocument(ctx context.Context, room string) (docs.LoadedDocument, error) {
	if s.takeInvalid(room) {
		return docs.LoadedDocument{}, fmt.Errorf("%w: decode live document: the history this test stored does not decode", docs.ErrDocumentUnloadable)
	}
	return s.VersionedStore.LoadDocument(ctx, room)
}

func (s *InvalidLoadOnceStore) RebuildSource(context.Context, string) (docs.RebuildSource, error) {
	return docs.RebuildSource{Refused: errors.New("the history this test stored does not decode")}, nil
}

func (s *InvalidLoadOnceStore) LoadForEdit(ctx context.Context, room string, client crdt.ClientID) (docs.LoadedDocument, error) {
	if s.takeInvalid(room) {
		return docs.LoadedDocument{}, fmt.Errorf("%w: decode live document: the history this test stored does not decode", docs.ErrDocumentUnloadable)
	}
	return s.VersionedStore.LoadForEdit(ctx, room, client)
}
