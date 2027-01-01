package agentrun_test

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
)

func init() {
	djNewWorkspace = func(settings *agentrun.Settings, made time.Time) { settings.NewWorkspace = made }
}
