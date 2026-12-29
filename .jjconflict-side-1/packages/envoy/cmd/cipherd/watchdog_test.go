package main

import (
	"os"
	"syscall"
	"testing"
)

const secondSignalRepetitions = 500

func twoSignals() chan os.Signal {
	again := make(chan os.Signal, 2)
	again <- syscall.SIGTERM
	again <- syscall.SIGTERM
	return again
}

func TestASecondSignalAtAServingBrokerAlwaysDrains(t *testing.T) {
	t.Parallel()
	serveStarted := make(chan struct{})
	close(serveStarted)
	exits := 0
	for range secondSignalRepetitions {
		if !secondSignalFindsServing(twoSignals(), serveStarted) {
			exits++
		}
	}
	if exits != 0 {
		t.Fatalf("a second signal at a serving broker answered exit %d times in %d; want drain every time", exits, secondSignalRepetitions)
	}
}

func TestASecondSignalBeforeServingExits(t *testing.T) {
	t.Parallel()
	if secondSignalFindsServing(twoSignals(), make(chan struct{})) {
		t.Fatal("a second signal before the broker was serving answered drain; want exit")
	}
}
