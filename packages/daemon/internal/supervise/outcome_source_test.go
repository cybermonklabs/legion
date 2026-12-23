package supervise

import (
	"go/types"
)

const (
	internalPath     = "github.com/sjawhar/legion/daemon/internal/"
	supervisePath    = internalPath + "supervise"
	runtimePath      = internalPath + "runtime"
	streamPath       = internalPath + "stream"
	claudebridgePath = internalPath + "claudebridge"
)

func isNamed(typ types.Type, path, name string) bool {
	named, ok := typ.(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == path && named.Obj().Name() == name
}
