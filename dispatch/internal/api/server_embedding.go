package api

import "github.com/cybermonklabs/legion/dispatch/internal/api/core"

type server struct {
	*core.Server
	openAPI         ServedOpenAPI
	openAPIInternal ServedOpenAPI
}
