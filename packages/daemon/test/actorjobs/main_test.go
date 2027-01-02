//go:build actorjobs

// Package actorjobs runs the daemon, the launcher and the services they call as real processes: the
// real legiond and legion binaries, nats-server, the Envoy listener, Dispatch and PostgreSQL, with an
// in-process Agent Substrate fake that starts each actor's PID 1 in a namespace laid out as the worker
// image. Its tests run in a cluster Job of the default (gVisor) class, which admits user namespaces.
package actorjobs

import (
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestMain(m *testing.M) {
	switch {
	case os.Getenv(imageProbeEnv) != "":
		os.Exit(imageProbeMain())
	case os.Getenv(actorRootEnv) != "":
		os.Exit(actorRootMain())
	case os.Getenv(actorImageEnv) != "":
		os.Exit(actorImageMain())
	}
	os.Exit(testbuild.Main(func() int { return testwait.Run(m) }))
}
