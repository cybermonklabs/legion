package messagekit

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/speckit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"
)

type IssueMessageResponse struct {
	wirekit.ShapedMessage `dispatch:"private"`
	People                []string `json:"people,omitempty"`
}

func VisiblePersonMentions(ctx context.Context, q wirekit.Queryer, write threads.Write, people, explicit []string) ([]string, error) {
	viewer, restricted := speckit.RestrictedPersonViewer(ctx)
	if !restricted || len(people) == 0 {
		return people, nil
	}
	defer sightkit.AuthTimeOf(ctx).Span()()
	project, _, err := graphstore.ScopeOf(ctx, q, write.IssueKey, write.ArtifactID)
	if err != nil {
		return nil, err
	}
	visible, err := speckit.ProjectNamedPeople(ctx, q, viewer, project, people)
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
			return nil, wirekit.Errorf(apicode.MentionInput, "person %q is not available to mention on this project", login)
		}
	}
	return slices.DeleteFunc(people, func(login string) bool { return !isVisible(login) }), nil
}
