package main

import (
	"fmt"
	"os"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

func main() {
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
	if err := os.WriteFile(os.Args[2], []byte("ready"), 0600); err != nil {
		fail("ready: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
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
	fmt.Printf("PASS %s: stream stayed %s\n", os.Args[1], want)
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
