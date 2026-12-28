package bustest

import (
	"maps"
	"strconv"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const FrozenGeneration = "1000000000"

const generationKey = "dispatch.stream-generation"

func NarrowedAsTheQuiesce(subjects []string) []string {
	narrowed := make([]string, len(subjects))
	for i, subject := range subjects {
		tokens := strings.Split(subject, ".")
		for j, token := range tokens {
			if token == "*" {
				tokens[j] = "__envoy_move_frozen"
				break
			}
			if token == ">" {
				tokens[j] = "__envoy_move_frozen.>"
				break
			}
		}
		narrowed[i] = strings.Join(tokens, ".")
	}
	return narrowed
}

func NarrowStream(t testing.TB, js natsgo.JetStreamContext, keep func(subject string) bool) natsgo.StreamConfig {
	t.Helper()
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read %s to narrow it: %v", bus.Stream, err)
	}
	original := info.Config
	narrowed := original
	narrowed.Subjects = make([]string, len(original.Subjects))
	for i, subject := range original.Subjects {
		narrowed.Subjects[i] = subject
		if keep == nil || !keep(subject) {
			narrowed.Subjects[i] = NarrowedAsTheQuiesce([]string{subject})[0]
		}
	}
	narrowed.Metadata = maps.Clone(original.Metadata)
	if narrowed.Metadata == nil {
		narrowed.Metadata = map[string]string{}
	}
	narrowed.Metadata[generationKey] = FrozenGeneration
	if _, err := js.UpdateStream(&narrowed); err != nil {
		t.Fatalf("narrow %s as the quiesce does: %v", bus.Stream, err)
	}
	return original
}

func RestoreStream(t testing.TB, js natsgo.JetStreamContext, original natsgo.StreamConfig) {
	t.Helper()
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read %s to restore it: %v", bus.Stream, err)
	}
	restored := info.Config
	restored.Subjects = original.Subjects
	if _, err := js.UpdateStream(&restored); err != nil {
		t.Fatalf("restore the subjects of %s: %v", bus.Stream, err)
	}
}

func AwaitDeployedCapture(t *testing.T, client *bus.Client, topic string, captures bool) {
	t.Helper()
	testwait.Until(t, "the client to read a deployed list where "+topic+" is captured="+strconv.FormatBool(captures),
		func() (bool, bool) {
			read := client.DeployedStreamCaptures(topic)
			return read, read == captures
		})
}
