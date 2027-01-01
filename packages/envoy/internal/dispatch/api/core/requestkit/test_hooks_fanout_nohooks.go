//go:build !testhooks

package requestkit

import (
	"context"
)

func (s *Server) StartTestHooks(context.Context) {}

func (s *Server) WaitTestHooks() {}
