package api

import (
	"flag"
	"os"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const apiTestParallelism = 4

func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(apiTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	os.Exit(testwait.Run(m))
}
