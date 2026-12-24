package bus

import (
	"bytes"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A read of a consumer the stream does not hold is answered 10014, and the function that handled
// that answer, Client.consumerInfo, writes one line of it in the family CONSUMER.INFO. With no Log
// installed, as before a program's eventline.Start, the same read writes no line to standard
// error, where Start's Log writes.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log, and the read with none sets os.Stderr.
func TestAConsumerReadOfAMissingConsumerWritesOneAPIErrorLine(t *testing.T) {
	owner, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(func() { closeClient(t, owner) })
	ctx := testwait.Context(t)
	read := func(t *testing.T) {
		t.Helper()
		if _, err := owner.ConsumerInfo(ctx, "missing"); !errors.Is(err, jetstream.ErrConsumerNotFound) {
			t.Fatalf("the read of the consumer missing answered %v, want %v", err, jetstream.ErrConsumerNotFound)
		}
	}

	t.Run("with a Log installed", func(t *testing.T) {
		lines := eventlinetest.Install(t, eventline.Listener, "replica-a", time.Hour)
		read(t)
		var written []map[string]any
		for _, entry := range lines.Entries(t) {
			if entry["event"] == "envoy.jetstream_api_error" {
				written = append(written, entry)
			}
		}
		if len(written) != 1 || written[0]["family"] != "CONSUMER.INFO" || written[0]["code"] != 10014.0 || written[0]["caller"] != "Client.consumerInfo" {
			t.Fatalf("the read wrote %v; want one line of family CONSUMER.INFO, code 10014, caller Client.consumerInfo", written)
		}
	})

	t.Run("with no Log installed", func(t *testing.T) {
		stderr, err := os.CreateTemp(t.TempDir(), "stderr")
		if err != nil {
			t.Fatal(err)
		}
		defer stderr.Close()
		saved := os.Stderr
		os.Stderr = stderr
		func() {
			defer func() { os.Stderr = saved }()
			read(t)
		}()
		written, err := os.ReadFile(stderr.Name())
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(written, []byte("envoy.jetstream_api_error")) {
			t.Fatalf("the read with no Log installed wrote %q to standard error; want no line", written)
		}
	})
}
