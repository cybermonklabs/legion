package api

import (
	"flag"
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/testwait"
)

const apiTestParallelism = 4

func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(apiTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	secrets.DefaultDeadlineForTest(testwait.MainGiveUpAt)
	os.Exit(testwait.Run(m))
}
