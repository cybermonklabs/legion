//go:build !testhooks

package documentkit

import (
	"context"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
)

func (*Server) PauseContentWrite(context.Context, string) {}

func (*Server) PauseUploadWrite(context.Context, core.ArtifactTarget, string) {}
