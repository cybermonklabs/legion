package api

import (
	"fmt"
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixtureenv"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestMain(m *testing.M) {
	fixtureenv.MustGuard()
	os.Exit(testpg.Main("legion_api_test", func() int { return withRouteCensus(testwait.Run(m)) }))
}

func withRouteCensus(code int) int {
	problems := append(routeAnswerProblems(), requestDecodedProblems()...)
	for _, problem := range problems {
		fmt.Fprintln(os.Stderr, "FAIL: "+problem)
	}
	if len(problems) > 0 {
		return 1
	}
	return code
}
