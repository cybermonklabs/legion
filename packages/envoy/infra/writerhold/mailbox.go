package writerhold

import (
	"context"
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/streamset"
)

// A package test may supply its own immutable declaration on its context. No
// command, flag, server answer or exported setter supplies this key.
// The production path always uses the build's topology declaration.
type declaredStreamsKey struct{}

var holdDeclarations = streamset.Declared(streamset.Settings{})

func streamDeclarations(ctx context.Context) []streamset.Stream {
	if declared, ok := ctx.Value(declaredStreamsKey{}).([]streamset.Stream); ok {
		return declared
	}
	return holdDeclarations
}

func protectedStreamNames(ctx context.Context) []string {
	declared := streamDeclarations(ctx)
	names := streamset.HoldStreams()
	if _, ok := streamset.Find(declared, streamset.MailboxStream); ok && !slices.Contains(names, streamset.MailboxStream) {
		names = append(names, streamset.MailboxStream)
	}
	for _, name := range streamset.SourceStreams(declared) {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

// admitsServerRoutes reports whether declared holds a row whose route the server writes with no
// client, the mailbox (its republish) or a row's consumer source: the hold then proves those
// routes disjoint over every listed stream's configuration (disjointInventory, takeCensus).
func admitsServerRoutes(declared []streamset.Stream) bool {
	_, mailbox := streamset.Find(declared, streamset.MailboxStream)
	return mailbox || len(streamset.SourceStreams(declared)) > 0
}

// disjointInventory proves the admitted routes disjoint before a held callback and at preflight.
// Expected absence does not excuse an unreadable listed configuration.
func disjointInventory(ctx context.Context, nc *nats.Conn, step string, present []string) error {
	declared := streamDeclarations(ctx)
	if !admitsServerRoutes(declared) {
		return nil
	}
	listed, _, err := streams.ListStreams(ctx, nc, nil)
	if err != nil {
		return unknownf(step, err, "the admitted server routes' complete stream inventory")
	}
	for _, name := range present {
		if !slices.ContainsFunc(listed, func(info streamset.Info) bool { return info.Config.Name == name }) {
			return unknownf(step, nil, "STREAM.LIST does not hold %s, which its STREAM.INFO read found present", name)
		}
	}
	if err := streamset.MailboxDisjoint(declared, listed, protectedSubjects(ctx, listed)); err != nil {
		return refusef(step, "%v", err)
	}
	if err := streamset.SourceDisjoint(declared, listed); err != nil {
		return refusef(step, "%v", err)
	}
	return nil
}

func mailboxSettings(ctx context.Context, step string, info streamset.Info) error {
	declared, _ := streamset.Find(streamDeclarations(ctx), info.Config.Name)
	if err := streamset.MailboxSettings(declared, info); err != nil {
		return refusef(step, "%v", err)
	}
	return nil
}
