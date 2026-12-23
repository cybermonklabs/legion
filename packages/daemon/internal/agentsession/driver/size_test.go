package driver

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

func TestLargeInputIsNotDecodedAgainForTheCoreOrRequestSizing(t *testing.T) {
	var s session
	ev, err := event.New(event.KindInput, event.AuthorGateway, event.Input{
		DeliveryID: "input", Source: event.SourceACP, Wake: true,
		Items: []event.Item{event.Text(event.RoleUser, strings.Repeat("a", 800_000))},
	})
	if err != nil {
		t.Fatal(err)
	}
	ev.Seq = 17
	s.window.Append(ev)
	for _, tc := range []struct {
		name string
		run  func(*testing.B)
	}{
		{"translate", func(b *testing.B) {
			for b.Loop() {
				got, err := s.translate(ev)
				if err != nil || got != (core.Input{Seq: 17, Wake: true}) {
					b.Fatalf("translate: %+v, %v", got, err)
				}
			}
		}},
		{"size", func(b *testing.B) {
			for b.Loop() {
				if got := s.requestTokens(); got != 200_000 {
					b.Fatalf("request size: %d, want 200000 tokens", got)
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := testing.Benchmark(tc.run).AllocedBytesPerOp(); got > 4096 {
				t.Fatalf("reusing an 800 KB input allocated %d bytes; want at most 4 KiB", got)
			}
		})
	}
}
