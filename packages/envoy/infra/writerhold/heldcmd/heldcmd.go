// Package heldcmd routes the writer hold's command words, hold, streams, store and buckets, to their
// commands (writerhold.Command, writerhold.StreamsCommand, writerhold.StoreCommand and
// buckets.Command): the routing
// cmd/envoy-infra runs them through, so that a program composing writerhold.Deps of its own
// (writerhold.NewDeps) runs the same commands, with the same flags, parsing and runs.
package heldcmd

import (
	"context"
	"io"

	"github.com/sjawhar/envoy/infra/buckets"
	"github.com/sjawhar/envoy/infra/writerhold"
)

// Run runs word's command with args, the words after word, on d, and returns its exit code; held
// is false, with nothing run, when word is none of hold, streams, store and buckets.
func Run(ctx context.Context, word string, args []string, stdout, stderr io.Writer, d writerhold.Deps) (code int, held bool) {
	switch word {
	case "buckets":
		return buckets.Command(ctx, args, stdout, stderr, d), true
	case "hold":
		return writerhold.Command(ctx, args, stdout, stderr, d), true
	case "store":
		return writerhold.StoreCommand(ctx, args, stdout, stderr, d), true
	case "streams":
		return writerhold.StreamsCommand(ctx, args, stdout, stderr, d), true
	}
	return 0, false
}
