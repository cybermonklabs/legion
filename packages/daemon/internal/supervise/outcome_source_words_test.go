package supervise

import (
	"go/types"
)

func sends(fn *types.Func) bool {
	if fn == nil || fn.Signature().Recv() == nil {
		return false
	}
	receiver := fn.Signature().Recv().Type()
	if pointer, ok := receiver.(*types.Pointer); ok {
		receiver = pointer.Elem()
	}
	return isNamed(receiver, runtimePath, "Conn") || isNamed(receiver, streamPath, "Conn")
}
