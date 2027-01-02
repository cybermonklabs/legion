package daemon

import (
	"strconv"

	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
)

func madeAt(contract int) sandbox.PodContract {
	return sandbox.PodContract{Pod: podUpdatePod, Recorded: strconv.Itoa(contract), Present: true}
}

var madeWithNoRecord = sandbox.PodContract{Pod: podUpdatePod}
