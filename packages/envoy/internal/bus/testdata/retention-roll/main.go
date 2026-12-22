package main

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

func main() {
	if os.Args[1] == "reset" {
		reset()
		return
	}
	want := nats.LimitsPolicy
	if os.Args[1] == "interest" {
		want = nats.InterestPolicy
	}
	opts := []bus.ConnectOption{bus.WithKeepInterval(200 * time.Millisecond)}
	opts = append(opts, retentionOption(want)...)
	client, err := bus.ConnectOwningStream([]string{os.Getenv("LEGION_TEST_NATS_URL")}, opts...)
	if err != nil {
		fail("connect: %v", err)
	}
	defer client.Close()
	holdRetention(client)
	if err := os.WriteFile(os.Args[2], []byte("ready"), 0600); err != nil {
		fail("ready: %v", err)
	}
	run := 5 * time.Second
	if len(os.Args) > 3 {
		if run, err = time.ParseDuration(os.Args[3]); err != nil {
			fail("run length %q: %v", os.Args[3], err)
		}
	}
	deadline := time.Now().Add(run)
	for time.Now().Before(deadline) {
		info, err := client.JS().StreamInfo(bus.Stream)
		if err != nil || info.Config.Retention != want {
			fail("stream retention: info=%v error=%v, want %s", info, err, want)
		}
		if name := retentionDurable(); want == nats.InterestPolicy && name != "" {
			if _, err := client.JS().ConsumerInfo(bus.Stream, name); err != nil {
				fail("retention durable %s: %v", name, err)
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	fmt.Printf("PASS %s: stream stayed %s for %s\n", os.Args[1], want, run)
}

// reset deletes the notification stream, so each run starts from none whatever an earlier run on
// the same hub left.
func reset() {
	nc, err := nats.Connect(os.Getenv("LEGION_TEST_NATS_URL"))
	if err != nil {
		fail("connect: %v", err)
	}
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		fail("jetstream: %v", err)
	}
	if err := js.DeleteStream(bus.Stream); err != nil && !errors.Is(err, nats.ErrStreamNotFound) {
		fail("delete %s: %v", bus.Stream, err)
	}
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
