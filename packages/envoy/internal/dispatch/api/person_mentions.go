package api

import (
	"context"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/inbox"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

type askMentionResponse struct {
	shapedAsk
	People []string `json:"people,omitempty"`
}

type issueMessageResponse struct {
	shapedMessage
	People []string `json:"people,omitempty"`
}

func bodyPersonMentions(body string, origins text.Origins) []string {
	if !strings.Contains(body, "dispatch://person/") {
		return nil
	}
	var parties commentParties
	readBodyParties(&parties, map[string]struct{}{}, pmdoc.ReadBodyReferences(body, origins))
	return parties.people
}

func mentionedPeople(out *[]string) func([]string, *string) error {
	return func(people []string, unknown *string) error {
		if unknown != nil {
			return errorf(apicode.MentionInput, "person %q has not signed in", *unknown)
		}
		*out = people
		return nil
	}
}

func visiblePersonMentions(ctx context.Context, q queryer, write inbox.MentionWrite, people, explicit []string) ([]string, error) {
	viewer, restricted := restrictedPersonViewer(ctx)
	if !restricted || len(people) == 0 {
		return people, nil
	}
	project, _, err := graphstore.ScopeOf(ctx, q, write.IssueKey, write.ArtifactID)
	if err != nil {
		return nil, err
	}
	visible, err := projectNamedPeople(ctx, q, viewer, project, people)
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
			return nil, errorf(apicode.MentionInput, "person %q is not available to mention on this project", login)
		}
	}
	return slices.DeleteFunc(people, func(login string) bool { return !isVisible(login) }), nil
}

func queuePersonMentions(ctx context.Context, q queryer, ledger *docs.Ledger, write inbox.MentionWrite, people, explicit []string, out *[]string) error {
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
