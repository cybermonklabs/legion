//go:build actorjobs

package actorjobs

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testbuild"
)

type legionBinaries struct {
	legion, legiond string
}

var builtLegion = sync.OnceValues(func() (legionBinaries, error) {
	if os.Getenv("LEGION_TEST_BUILD_BAZEL") != "" {
		root := os.Getenv("TEST_SRCDIR")
		legion, err := testbuild.Runfile(root, os.Getenv("LEGION_TEST_BUILD_LEGION"))
		if err != nil {
			return legionBinaries{}, fmt.Errorf("the legion runfile (LEGION_TEST_BUILD_LEGION): %w", err)
		}
		legiond, err := testbuild.Runfile(root, os.Getenv("LEGION_TEST_BUILD_LEGIOND"))
		if err != nil {
			return legionBinaries{}, fmt.Errorf("the legiond runfile (LEGION_TEST_BUILD_LEGIOND): %w", err)
		}
		return legionBinaries{legion: legion, legiond: legiond}, nil
	}
	module, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		return legionBinaries{}, err
	}
	dir, err := testbuild.Dir()
	if err != nil {
		return legionBinaries{}, err
	}
	out := legionBinaries{legion: filepath.Join(dir, "legion"), legiond: filepath.Join(dir, "legiond")}
	for binary, command := range map[string]string{out.legion: "./cmd/legion", out.legiond: "./cmd/legiond"} {
		started := time.Now()
		build := exec.Command("go", "build", "-C", module, "-o", binary, command)
		if log, err := build.CombinedOutput(); err != nil {
			return legionBinaries{}, fmt.Errorf("go build %s: %v\n%s", command, err, log)
		}
		fmt.Fprintf(os.Stderr, "actorjobs: built %s in %s\n", command, time.Since(started).Round(time.Millisecond))
	}
	return out, nil
})

func legionBinariesOf(t *testing.T) legionBinaries {
	t.Helper()
	out, err := builtLegion()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

var builtStandin = sync.OnceValues(func() (string, error) {
	if os.Getenv("LEGION_TEST_BUILD_BAZEL") != "" {
		standin, err := testbuild.Runfile(os.Getenv("TEST_SRCDIR"), os.Getenv("LEGION_TEST_BUILD_OMP_STANDIN"))
		if err != nil {
			return "", fmt.Errorf("the Oh My Pi stand-in runfile (LEGION_TEST_BUILD_OMP_STANDIN): %w", err)
		}
		return standin, nil
	}
	module, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		return "", err
	}
	dir, err := testbuild.Dir()
	if err != nil {
		return "", err
	}
	standin := filepath.Join(dir, "omp")
	build := exec.Command("go", "build", "-C", module, "-o", standin, "./internal/runtime/tmux/testdata/omp-standin.go")
	if log, err := build.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build the Oh My Pi stand-in: %v\n%s", err, log)
	}
	return standin, nil
})

func ompStandin(t *testing.T) string {
	t.Helper()
	standin, err := builtStandin()
	if err != nil {
		t.Fatal(err)
	}
	return standin
}
