package conversationkit

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/inbox/threads"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func mentionedPeople(out *[]string) func([]string, *string) error {
	return func(people []string, unknown *string) error {
		if err := core.PersonMentionRefusal(unknown); err != nil {
			return err
		}
		*out = people
		return nil
	}
}

func queuePersonMentions(ctx context.Context, q core.Queryer, queue core.WriteQueue, write threads.Write, people, explicit []string, out *[]string) error {
	*out = nil
	people, err := core.VisiblePersonMentions(ctx, q, write, people, explicit)
	if err != nil {
		return err
	}
	if len(people) == 0 {
		return nil
	}
	return queue.Queue(func(b *store.WriteBatch) error {
		threads.Record(b, write, people, explicit, mentionedPeople(out))
		return nil
	})
}
