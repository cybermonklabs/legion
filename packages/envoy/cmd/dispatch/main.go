package main

import (
	"context"
	"log/slog"
	"os"
	"runtime"
	"runtime/metrics"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/eventline"
)

func init() {
	_, _ = os.Stderr.WriteString("diag-procs " + strconv.Itoa(runtime.GOMAXPROCS(0)) + " " + strconv.Itoa(runtime.NumCPU()) + "\n")
	go func() {
		sample := []metrics.Sample{{Name: "/sched/pauses/total/gc:seconds"}, {Name: "/sched/latencies:seconds"}}
		var last uint64
		var waits []uint64
		for {
			metrics.Read(sample)
			var n uint64
			if sample[0].Value.Kind() == metrics.KindFloat64Histogram {
				for _, c := range sample[0].Value.Float64Histogram().Counts {
					n += c
				}
			}
			now := strconv.FormatInt(time.Now().UnixNano(), 10)
			if n != last {
				_, _ = os.Stderr.WriteString("diag-gc-pause " + now + " " + strconv.FormatUint(n, 10) + "\n")
				last = n
			}
			if sample[1].Value.Kind() == metrics.KindFloat64Histogram {
				histogram := sample[1].Value.Float64Histogram()
				if len(waits) == len(histogram.Counts) {
					for i, c := range histogram.Counts {
						if c > waits[i] && histogram.Buckets[i] >= 0.0002 {
							_, _ = os.Stderr.WriteString("diag-sched-wait " + now + " " + strconv.FormatInt(int64(histogram.Buckets[i]*1e9), 10) + " " + strconv.FormatUint(c-waits[i], 10) + "\n")
						}
					}
				}
				waits = slices.Clone(histogram.Counts)
			}
			time.Sleep(250 * time.Microsecond)
		}
	}()
}

type buildOptions struct {
	grace time.Duration
	holds testHolds
}

func mustBuildSettings() buildOptions {
	build := buildOptions{grace: stopGrace}
	build.applyTestSettings()
	return build
}

func main() {
	setDefaultLogger(os.Stderr)
	build := mustBuildSettings()
	logOutsideTurns()
	if len(os.Args) > 1 {
		os.Exit(subcommandMain(os.Args[1:], build.holds.eventMarks()))
	} else {
		serveDispatch(build)
	}
}

func serveDispatch(build buildOptions) {
	startup := prepareStartup(build)
	startup.holds.beforeLines()
	startLines(startup.holds.eventMarks())
	startup.holds.afterLines()
	defer startup.lines.StopLog()
	runDispatch(startup)
}

func subcommandMain(args []string, marks []eventline.Option) int {
	if sub, ok := subcommandNamed(args[0]); ok && sub.writesLines {
		startLines(marks)
		defer eventline.Stop()
	}
	return runSubcommand(context.Background(), args, processSettings(), os.Stdout, os.Stderr)
}

func startLines(marks []eventline.Option) {
	replica, err := os.Hostname()
	if err != nil {
		slog.Warn("dispatch: the event lines name no replica: the host name could not be read", "error", err)
	}
	eventline.Start(eventline.Dispatch, replica, marks...)
}

func (state *startupState) exit(code int) {
	state.lines.Begin()
	if receipts := state.gitHubCalls.ReceiptStream(); receipts != nil {
		receipts.Close()
	}
	state.stopping.wait("log lines", state.closeLogLines)
	state.lines.StopLog()
	os.Exit(code)
}

func (state *startupState) killAfter(arrived time.Time) time.Time {
	if context.Cause(state.signals) == context.Canceled {
		return time.Time{}
	}
	return arrived.Add(state.grace)
}

func runDispatch(startup *startupState) {
	defer startup.stopping.end()
	defer startup.stopping.wait("log lines", startup.startLogLines())
	defer startup.holds.stopEnded()
	defer startup.stopSignals()
	defer startup.cancel()
	defer startup.stopping.wait("access lines", startup.startAccessLines())
	closeNATS := startup.connectMessageBus()
	defer startup.stopping.wait("NATS connections", closeNATS)
	startup.listenWhileStarting()
	defer startup.stopEarlyHTTP()
	startup.openDatabase()
	startup.prepareServices()
	startup.prepareServiceTokens()
	startup.configureRuntime()
	defer startup.gitHubCalls.ReceiptStream().Close()
	if !startup.buildAppContext() {
		return
	}
	if !startup.registerBeforeLoops() {
		return
	}
	startup.startIssuers()
	outboxPool := startup.openOutboxPools()
	startup.configureWakes()
	startup.startStoreLoops()
	closePrivateProjects := startup.startPrivateProjects()
	defer startup.stopping.wait("NATS connections of the rooms and the private projects", func() {
		closeTogether(closePrivateProjects, startup.closeRooms)
	})
	stopGitHubLoops := startup.startGitHubLoops()
	defer func() {
		startup.cancel()
		startup.stopping.wait(jobs[jobCIReconcile].name+", "+jobs[jobCIVerify].name, stopGitHubLoops)
		startup.stopping.wait(jobs[jobGitHubRatePublisher].name, startup.stopGitHubRate)
	}()
	startup.startDelivery()
	if startup.startsIntakes() {
		defer stopIntakesOnExit(startup.cancel, startup.intakes)
	}
	startup.prepareServer()
	startup.startOutbox(outboxPool)
	startup.startLateBackgroundLoops()
	startup.serve()
}
