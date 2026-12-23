package supervise

import (
	"go/types"
)

// sends is whether a call of fn is a prompt send (sendAnswer): fn is a method of runtime.Conn or
// of the stream's Conn, whose methods take a pointer.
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
