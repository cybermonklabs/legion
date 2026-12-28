package oauth_test

import (
	"flag"
	"os"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/testtransport"
)

const oauthTestParallelism = 4

func TestMain(m *testing.M) {
	testtransport.Install()
	if err := flag.Set("test.parallel", strconv.Itoa(oauthTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	os.Exit(cmdtest.Main(m))
}
