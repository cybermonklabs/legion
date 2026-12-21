package main

// The plants and harness of TestTheWriterInventoryRefusesAWriteThroughAHeadNoChunkWriteIsHanded
// (production_terms_test.go): the files it plants in internal/session, the reading of a child's
// output for the line that judges a plant, and the planting of a file into the loaded program.

import (
	"go/ast"
	"go/parser"
	"go/types"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writerPlantChildEnv marks the child process of
// TestTheWriterInventoryRefusesAWriteThroughAHeadNoChunkWriteIsHanded and names its plant.
const writerPlantChildEnv = "ENVOY_LISTENER_WRITER_PLANT_CHILD"

// writerPlant is a file planted in internal/session and the function of it that writes a checked
// bucket outside every member of the inventory. judged, where it is set, holds the words one of
// which a line naming function must also hold for the write the plant hides to count as judged.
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

// writerPlantJudged is whether output, a child's run of the inventory's check, has a line that
// names plant's function and, where plant.judged is set, one of its words.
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

// plantSessionFile type-checks plant into internal/session as loaded, adds it to the package's
// files and indexes the program again, so check walks it as one of the package's own files.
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

// writerPlantImports imports a plant's packages as internal/session itself imported them.
type writerPlantImports map[string]*types.Package

func (m writerPlantImports) Import(path string) (*types.Package, error) {
	if pkg, ok := m[path]; ok {
		return pkg, nil
	}
	return nil, os.ErrNotExist
}
