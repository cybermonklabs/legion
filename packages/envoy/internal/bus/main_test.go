package bus

import (
	"flag"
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
// package to that (docs/testing.md, "A test in a package whose tests run beside each other"). The
// tests that change or read back something the whole process shares (t.Setenv, connectionBuild,
// the default logger, the sever hook, the process's goroutines or its allocations), or that hold
// a wall-clock bound close to what they wait for, run alone, before the rest, and they are what
// sets the run's floor: 59 of the package's 516 tests take 51 s of a 95 s -race run at
// GOMAXPROCS=4 on a dev box (medians of three runs: 93.3, 94.5 and 97.0 s whole, 50.8, 51.3 and
// 51.4 s of them alone), where the other 457 take 43 s between them.
// A test that reads log lines gives the clients it reads them from
// a logger of its own (WithLogger), never the default one. A test that needs a server has a
// JetStream account of its own on the shared one (testnats.URL) or a server of its own. The shared
// server starts with testnats' own number of accounts (firstAccounts), since a server's start time
// grows faster than its account count, and declares more by a reload when a test asks past them;
// that reload holds every client while parallel tests run beside it (0.5-0.9 s, measured at
// -count=4).
//
// go test parses its flags inside m.Run, so a -parallel on the command line still wins.
const busTestParallelism = 8

// captureFixtures is the -capture flag: with it, the tests that capture what the module's
// nats-server answers write those answers under testdata/, where the tests that read them find
// them, and without it they write nothing. Each fixture names the command that writes it
// (TestEveryStartReportsTheStreamsLastSequenceAndTheConsumersPriorDelivery,
// TestCaptureTheStreamInfoAnswerWithAHole).
var captureFixtures = flag.Bool("capture", false, "write the nats-server answers this package's fixtures hold under testdata/")

// TestMain sets the package's default -parallel and removes the NATS server the package's tests
// share (testnats.Main).
func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(busTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	os.Exit(testnats.Main(m))
}
