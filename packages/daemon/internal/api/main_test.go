package api

import (
	"fmt"
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestMain(m *testing.M) {
	fixtureenv.MustGuard("LEGION_CONTROL")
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
