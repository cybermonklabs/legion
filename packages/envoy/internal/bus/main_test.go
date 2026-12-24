package bus

import (
	"context"
	"errors"
	"flag"
	"net"
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
)

const busTestParallelism = 8

// captureFixtures is the -capture flag: with it, the tests that capture what the module's
// nats-server answers write those answers under testdata/, where the tests that read them find
// them, and without it they write nothing. Each fixture names the command that writes it
// (TestEveryStartReportsTheStreamsLastSequenceAndTheConsumersPriorDelivery,
// TestCaptureTheStreamInfoAnswerWithAHole, TestCaptureConsumerNamesPages).
var captureFixtures = flag.Bool("capture", false, "write the nats-server answers this package's fixtures hold under testdata/")

func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(busTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	net.DefaultResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("the bus tests' resolver asks no server: CI's sandbox resolves no name, so a name these tests hand the bus must not need one")
		},
	}
	os.Exit(testnats.Main(m))
}
