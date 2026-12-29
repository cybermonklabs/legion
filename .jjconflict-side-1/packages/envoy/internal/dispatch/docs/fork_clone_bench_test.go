package docs

import (
	"fmt"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func BenchmarkWriteFork(b *testing.B) {
	for _, size := range []int{51 << 10, 200 << 10} {
		live := benchmarkLiveDocument(b, size)
		name := fmt.Sprintf("%dKiB", size>>10)
		service := &Service{}
		options := forkOptions(forkWriteClient)
		b.Run(name+"/state", func(b *testing.B) {
			benchmarkRendering(b, service, "bench", live)
			b.ReportAllocs()
			for b.Loop() {
				var state []byte
				if _, _, _, err := service.atPoint("bench", live, func(_ roomPoint, view *crdt.ApplyView) {
					state = view.EncodeStateAsUpdateV1()
				}); err != nil {
					b.Fatal(err)
				}
				if _, err := buildFork(forkWriteClient, state); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(name+"/clone", func(b *testing.B) {
			benchmarkRendering(b, service, "bench", live)
			b.ReportAllocs()
			for b.Loop() {
				var fork *crdt.Doc
				if _, _, _, err := service.atPoint("bench", live, func(_ roomPoint, view *crdt.ApplyView) {
					fork = view.Clone(options...)
				}); err != nil {
					b.Fatal(err)
				}
				if fork == nil {
					b.Fatal("the room produced no clone")
				}
			}
		})
		b.Run(name+"/speculate", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := live.Speculate(forkWriteClient, nil, func(*crdt.Transaction) error { return nil }); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(name+"/lock/state", func(b *testing.B) {
			benchmarkRendering(b, service, "bench", live)
			b.ReportAllocs()
			for b.Loop() {
				live.View(func(view *crdt.ApplyView) {
					view.EncodeStateAsUpdateV1()
				})
			}
		})
		b.Run(name+"/lock/clone", func(b *testing.B) {
			benchmarkRendering(b, service, "bench", live)
			b.ReportAllocs()
			for b.Loop() {
				live.View(func(view *crdt.ApplyView) {
					view.Clone(options...)
				})
			}
		})
	}
}
