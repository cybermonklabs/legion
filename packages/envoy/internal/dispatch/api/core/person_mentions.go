package core

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type IssueMessageResponse struct {
	ShapedMessage `dispatch:"private"`
	People        []string `json:"people,omitempty"`
}

func mentionedPeople(out *[]string) func([]string, *string) error {
	return func(people []string, unknown *string) error {
		if err := personMentionRefusal(unknown); err != nil {
			return err
		}
		*out = people
		return nil
	}
}

func personMentionRefusal(unknown *string) error {
	if unknown != nil {
		return Errorf(apicode.MentionInput, "person %q has not signed in", *unknown)
	}
	return nil
}

func VisiblePersonMentions(ctx context.Context, q Queryer, write threads.Write, people, explicit []string) ([]string, error) {
	viewer, restricted := RestrictedPersonViewer(ctx)
	if !restricted || len(people) == 0 {
		return people, nil
	}
	defer AuthTimeOf(ctx).Span()()
	project, _, err := graphstore.ScopeOf(ctx, q, write.IssueKey, write.ArtifactID)
	if err != nil {
		return nil, err
	}
	visible, err := ProjectNamedPeople(ctx, q, viewer, project, people)
	if err != nil {
		return nil, err
	}
	slices.Sort(visible)
	isVisible := func(login string) bool {
		_, ok := slices.BinarySearch(visible, login)
		return ok
	}
	for _, login := range explicit {
		if !isVisible(login) {
			return nil, Errorf(apicode.MentionInput, "person %q is not available to mention on this project", login)
		}
	}
	return slices.DeleteFunc(people, func(login string) bool { return !isVisible(login) }), nil
}

func queuePersonMentions(ctx context.Context, q Queryer, queue WriteQueue, write threads.Write, people, explicit []string, out *[]string) error {
	*out = nil
	people, err := VisiblePersonMentions(ctx, q, write, people, explicit)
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
