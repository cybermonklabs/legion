package roles

import (
	"os"

	_ "github.com/nats-io/nats.go"
)

// CONTROL (INFRA-6469): a NATS import roles' go list -deps must refuse, and an executable write
// the fork lock check must name. Not in Bazel's srcs: only infra_go_files carries it.
func plantedInstall(name string) error { return os.WriteFile(name, nil, 0o755) }
