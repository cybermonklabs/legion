package supervise

import (
	"go/types"
)

// The packages this test reads, by import path.
const (
	internalPath     = "github.com/sjawhar/legion/daemon/internal/"
	supervisePath    = internalPath + "supervise"
	runtimePath      = internalPath + "runtime"
	streamPath       = internalPath + "stream"
	claudebridgePath = internalPath + "claudebridge"
)

// isNamed is whether typ is the named type the package at path declares as name, read from its
// source or from its export data.
func isNamed(typ types.Type, path, name string) bool {
	named, ok := typ.(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == path && named.Obj().Name() == name
}
