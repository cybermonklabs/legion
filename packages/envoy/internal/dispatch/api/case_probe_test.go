package api

// A scratch reading for INFRA-9347, not for merge: a CPU profile of the whole test binary.

import (
	"os"
	"path/filepath"
	"runtime/pprof"
)

func startCaseProfile() func() {
	dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if dir == "" {
		return func() {}
	}
	f, err := os.Create(filepath.Join(dir, "cases.pprof"))
	if err != nil {
		return func() {}
	}
	if err := pprof.StartCPUProfile(f); err != nil {
		_ = f.Close()
		return func() {}
	}
	return func() {
		pprof.StopCPUProfile()
		_ = f.Close()
	}
}
