package main

import (
	"go/ast"
	"go/parser"
	"go/types"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const writerPlantChildEnv = "ENVOY_LISTENER_WRITER_PLANT_CHILD"

type writerPlant struct {
	file, function, source string
	judged                 []string
}

var writerPlants = map[string]writerPlant{
	"direct": {
		file:     "zz_writer_plant_direct.go",
		function: "plantDirectWrite",
		source: `package session

import "context"

func plantDirectWrite(ctx context.Context, s *KnownSessions, key string) error {
	kv, _ := s.watcher.Handle()
	_, err := kv.PutWithin(ctx, key, nil)
	return err
}
`,
	},
	"head": {
		file:     "zz_writer_plant_head.go",
		function: "plantHeadCalledDirectly",
		source: `package session

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
)

func plantHeadCalledDirectly(ctx context.Context, s *KnownSessions, key string) error {
	kv, _ := s.watcher.Handle()
	head := func(ctx context.Context, kv bus.KeyValue, value []byte) (uint64, error) {
		return kv.PutWithin(ctx, key, value)
	}
	_, err := head(ctx, kv, nil)
	return err
}
`,
	},
	"dual": {
		file:     "zz_writer_plant_dual.go",
		function: "plantHeadAlsoCalledDirectly",
		judged:   []string{"envoy_sessions", "a parameter of a function literal"},
		source: `package session

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk"
)

func plantHeadAlsoCalledDirectly(ctx context.Context, s *KnownSessions, r *SessionRegistry, key string) error {
	known, _ := s.watcher.Handle()
	sessions, _ := r.watcher.Handle()
	head := func(ctx context.Context, kv bus.KeyValue, value []byte) (uint64, error) {
		return kv.PutWithin(ctx, key, value)
	}
	if _, err := kvchunk.Write(ctx, known, key, nil, nil, kvchunk.Layout{}, head, time.Now, nil, "plant", nil); err != nil {
		return err
	}
	_, err := head(ctx, sessions, nil)
	return err
}
`,
	},
	"reassigned": {
		file:     "zz_writer_plant_reassigned.go",
		function: "plantHeadReassignsItsHandle",
		judged:   []string{"envoy_sessions", "a parameter of a function literal"},
		source: `package session

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk"
)

func plantHeadReassignsItsHandle(ctx context.Context, s *KnownSessions, r *SessionRegistry, key string) error {
	known, _ := s.watcher.Handle()
	head := func(ctx context.Context, kv bus.KeyValue, value []byte) (uint64, error) {
		kv, _ = r.watcher.Handle()
		return kv.PutWithin(ctx, key, value)
	}
	_, err := kvchunk.Write(ctx, known, key, nil, nil, kvchunk.Layout{}, head, time.Now, nil, "plant", nil)
	return err
}
`,
	},
	"reassigned-parameter": {
		file:     "zz_writer_plant_reassigned_parameter.go",
		function: "plantWriteThroughReassignedParameter",
		judged:   []string{"envoy_sessions", "a parameter of"},
		source: `package session

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
)

func plantWriteThroughReassignedParameter(ctx context.Context, r *SessionRegistry, kv bus.KeyValue, key string) error {
	kv, _ = r.watcher.Handle()
	_, err := kv.PutWithin(ctx, key, nil)
	return err
}

func plantHandsItsKnownHandle(ctx context.Context, s *KnownSessions, r *SessionRegistry, key string) error {
	known, _ := s.watcher.Handle()
	return plantWriteThroughReassignedParameter(ctx, r, known, key)
}
`,
	},
}

func writerPlantJudged(output string, plant writerPlant) bool {
	for line := range strings.SplitSeq(output, "\n") {
		if !strings.Contains(line, plant.function) {
			continue
		}
		if len(plant.judged) == 0 {
			return true
		}
		for _, word := range plant.judged {
			if strings.Contains(line, word) {
				return true
			}
		}
	}
	return false
}

func (p *writerProgram) plantSessionFile(t *testing.T, plant writerPlant) {
	t.Helper()
	var session *types.Package
	for object := range p.functions {
		if object.Pkg().Path() == writerSessionPackage {
			session = object.Pkg()
			break
		}
	}
	if session == nil {
		t.Fatalf("the loaded program declares no function of %s", writerSessionPackage)
	}
	file, err := parser.ParseFile(p.fset, filepath.Join(p.root, "internal", "session", plant.file), plant.source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	imports := writerPlantImports{}
	for _, imported := range session.Imports() {
		imports[imported.Path()] = imported
	}
	if err := types.NewChecker(&types.Config{Importer: imports}, p.fset, session, p.info).Files([]*ast.File{file}); err != nil {
		t.Fatalf("type-check %s into %s: %v", plant.file, writerSessionPackage, err)
	}
	p.files[writerSessionPackage] = append(p.files[writerSessionPackage], file)
	p.index()
}

type writerPlantImports map[string]*types.Package

func (m writerPlantImports) Import(path string) (*types.Package, error) {
	if pkg, ok := m[path]; ok {
		return pkg, nil
	}
	return nil, os.ErrNotExist
}
