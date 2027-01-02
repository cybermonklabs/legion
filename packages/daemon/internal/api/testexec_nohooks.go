//go:build !testhooks

package api

func (s *server) testRoutes() []route { return nil }
