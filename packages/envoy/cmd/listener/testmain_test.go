package main

import (
	"flag"
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listener/answer/answertest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var startWatch = flag.Duration("startwatch", 0, "watch the durable-refusal and JetStream-unavailable listeners stay live and unready for this duration after their first refusal or answer (0 disables)")

func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(listenerTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	os.Exit(cmdtest.Run(func() int { return answertest.Run(func() int { return testwait.Run(m) }) }))
}
