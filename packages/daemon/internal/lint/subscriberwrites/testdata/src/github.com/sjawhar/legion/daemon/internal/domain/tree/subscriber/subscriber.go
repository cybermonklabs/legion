package subscriber

import (
	foreign "github.com/sjawhar/legion/daemon/internal/domain/ask/store"
	own "github.com/sjawhar/legion/daemon/internal/domain/tree/store"
)

//legion:subscriber tree
func bad() {
	foreign.Write() // want ".+"
}

//legion:subscriber tree
func good() {
	own.Write()
}

func ordinaryFunction() {
	foreign.Write()
}

//legion:subscriber ask
func otherModule() {
	foreign.Write()
	own.Write() // want ".+"
}
