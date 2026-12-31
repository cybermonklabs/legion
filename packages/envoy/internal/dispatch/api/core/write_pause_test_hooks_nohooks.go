//go:build !testhooks

package core

import "context"

func (*Server) PauseContentWrite(context.Context, string) {}

func (*Server) pauseUploadWrite(context.Context, ArtifactTarget, string) {}
