package sandbox

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const sandboxTestParallelism = 8

func TestMain(m *testing.M) {
	testbin.GitHubLaunchHelper()
	if err := flag.Set("test.parallel", strconv.Itoa(sandboxTestParallelism)); err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: set this package's default -parallel: %v\n", err)
		os.Exit(1)
	}
	fixtureenv.MustGuard()
	os.Exit(testpg.Main("legion_sandbox_test", func() int { return testwait.Run(m) }))
}
