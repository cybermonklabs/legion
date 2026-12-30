package core

import (
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type AskMentionResponse struct {
	ShapedAsk `dispatch:"private"`
	People    []string `json:"people,omitempty"`
	Under     string   `json:"under,omitempty" description:"The canonical dispatch:// address of the node of the issue's conversation tree the ask was written under; absent when the write named no under."`
}

func bodyPersonMentions(body string, origins text.Origins) []string {
	if !strings.Contains(body, "dispatch://person/") {
		return nil
	}
	var parties CommentParties
	ReadBodyParties(&parties, map[string]struct{}{}, pmdoc.ReadBodyReferences(body, origins))
	return parties.People
}

func mentionedPeople(out *[]string) func([]string, *string) error {
	return func(people []string, unknown *string) error {
		if unknown != nil {
			return Errorf(apicode.MentionInput, "person %q has not signed in", *unknown)
		}
		*out = people
		return nil
	}
}

func visiblePersonMentions(ctx context.Context, q Queryer, write inbox.MentionWrite, people, explicit []string) ([]string, error) {
	viewer, restricted := RestrictedPersonViewer(ctx)
	if !restricted || len(people) == 0 {
		return people, nil
	}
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

func QueuePersonMentions(ctx context.Context, q Queryer, ledger *docs.Ledger, write inbox.MentionWrite, people, explicit []string, out *[]string) error {
	people, err := visiblePersonMentions(ctx, q, write, people, explicit)
	if err != nil {
		return err
	}
	if len(people) == 0 {
		return nil
	}
	return ledger.Queue(func(b *store.WriteBatch) error {
		inbox.RecordMentions(b, write, people, explicit, mentionedPeople(out))
		return nil
	})
}
