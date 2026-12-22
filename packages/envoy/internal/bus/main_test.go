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

// busTestParallelism is how many of this package's tests, and of a test's parallel subtests, run at
// once when the command line names no -parallel. A -race run of the package alone on 4 CPUs used
// 1.4% of them over its 720 s (build-cluster Job legion-ci-bus-race-profile-rcv2l, 2026-11-23): its
// tests wait on NATS, on proxies that never answer and on the bus's own request bounds, not on a
// core, so go test's default of GOMAXPROCS (4 on CI's arm runner) left them waiting four at a time.
// Every test calls t.Parallel as its first statement, or says on its first line, in a
// `// Not parallel:` comment, why it cannot, and TestEveryTestCallsParallelOrSaysWhyNot holds the
// package to that (docs/testing/a-test-in-a-package-whose-tests-run-beside-each-other.md, "A test in a package whose tests run beside each other"). The
// tests that change or read back something the whole process shares (t.Setenv, connectionBuild,
// the default logger, the sever hook, the process's goroutines or its allocations), or that hold
// a wall-clock bound close to what they wait for, run alone, before the rest, and they are what
// sets the run's floor: 59 of the package's 516 tests take 51 s of a 95 s -race run at
// GOMAXPROCS=4 on a dev box (medians of three runs: 93.3, 94.5 and 97.0 s whole, 50.8, 51.3 and
// 51.4 s of them alone), where the other 457 take 43 s between them.
// A test that reads log lines gives the clients it reads them from
// a logger of its own (WithLogger), never the default one. A test that needs a server has a
// JetStream account of its own on the shared one (testnats.URL) or a server of its own.
//
// go test parses its flags inside m.Run, so a -parallel on the command line still wins.
const busTestParallelism = 8

// captureFixtures is the -capture flag: with it, the tests that capture what the module's
// nats-server answers write those answers under testdata/, where the tests that read them find
// them, and without it they write nothing. Each fixture names the command that writes it
// (TestEveryStartReportsTheStreamsLastSequenceAndTheConsumersPriorDelivery,
// TestCaptureTheStreamInfoAnswerWithAHole, TestCaptureConsumerNamesPages).
var captureFixtures = flag.Bool("capture", false, "write the nats-server answers this package's fixtures hold under testdata/")

// keepMachineResolver keeps the machine's resolver for the whole test binary. Only the natslive
// build sets it (natslive_resolver_test.go), because its containers' URLs name the host that
// DOCKER_HOST names.
var keepMachineResolver bool

// TestMain sets the package's default -parallel, gives the binary a resolver of its own unless
// keepMachineResolver is set, and removes the NATS server the package's tests share
// (testnats.Main).
//
// CI runs this package in a sandbox whose network is loopback alone, where no name resolves; on a
// machine with DNS, the names a test hands the bus (a proxy's host name, the metadata server's
// own) would be asked of the network. The binary's resolver answers what /etc/hosts answers,
// localhost among them, and fails every other name at once without sending a packet, as the
// sandbox does. Every lookup of the binary meets it: the bus's proxy dialer and googleidentity's
// dialer set no Resolver of their own, so they use net.DefaultResolver.
func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(busTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	if !keepMachineResolver {
		net.DefaultResolver = &net.Resolver{
			PreferGo: true,
			Dial: func(context.Context, string, string) (net.Conn, error) {
				return nil, errors.New("the bus tests' resolver asks no server: CI's sandbox resolves no name, so a name these tests hand the bus must not need one")
			},
		}
	}
	os.Exit(testnats.Main(m))
}
