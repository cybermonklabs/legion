package main

import (
	"crypto/rand"
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/buildversion"
)

var buildCommit string

var processBuild = sync.OnceValue(func() string {
	if buildCommit != "" {
		return buildCommit
	}
	return buildversion.String() + " " + rand.Text()
})
