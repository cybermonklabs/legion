package main

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/store"
)

type follows struct {
	renames ghrename.Renames
	lists   *store.ListFollowers
	logger  *slog.Logger
}

func (f *follows) Followed(ctx context.Context, subject string) (bool, error) {
	return f.lists.Follows(ctx, subject, f.renames.FormerTopic(subject)), nil
}

func (f *follows) names(p mergestate.PullRequest) []mergestate.PullRequest {
	names := []mergestate.PullRequest{subjectName(mergestate.PullRequest{Owner: p.Owner, Repo: p.Repo, Number: p.Number})}
	for _, pair := range f.renames.Pairs() {
		owner, repo, _ := strings.Cut(pair.Current, "/")
		if strings.EqualFold(owner, p.Owner) && strings.EqualFold(repo, p.Repo) {
			owner, repo, _ = strings.Cut(pair.Former, "/")
			names = append(names, subjectName(mergestate.PullRequest{Owner: owner, Repo: repo, Number: p.Number}))
		}
	}
	return names
}

func (f *follows) Read(ctx context.Context, pulls ...mergestate.PullRequest) (mergestate.Followers, error) {
	var subjects []string
	for _, pull := range pulls {
		for _, name := range f.names(pull) {
			subjects = append(subjects, mergestate.Topic(name))
		}
	}
	var listed []store.Interest
	var err error
	if len(subjects) == 0 {
		listed, err = f.lists.List(ctx)
	} else {
		listed, err = f.lists.Following(ctx, subjects...)
	}
	if err != nil {
		f.logger.Warn("merge state knows no follower at the moment, because the lists in the log cannot be read",
			slog.Int("pull_requests", len(pulls)), slog.String("error", err.Error()))
	}
	found := &followedPulls{whole: err == nil, named: map[mergestate.PullRequest][]string{}, moved: map[mergestate.PullRequest][]string{}}
	for _, interest := range listed {
		for _, topic := range interest.Topics {
			pull, ok := mergestate.NamesPullRequest(topic)
			if !ok {
				continue
			}
			pull.TopicOnly = false
			if current, ok := f.MovedRepository(pull); ok {
				pull = inLowerCase(subjectName(current))
				found.moved[pull] = append(found.moved[pull], interest.SessionID)
				continue
			}
			found.named[pull] = append(found.named[pull], interest.SessionID)
		}
	}
	return found, nil
}

// followedPulls holds who follows each pull request: in named under the name that the topic spells, and in
// moved, for a topic of a repository's former name, under the current name in lower case, since GitHub spells
// that name in its own letter case.
type followedPulls struct {
	whole        bool
	named, moved map[mergestate.PullRequest][]string
}

func subjectName(p mergestate.PullRequest) mergestate.PullRequest {
	p.Owner, p.Repo = contracts.SanitizeSubjectSegment(p.Owner), contracts.SanitizeSubjectSegment(p.Repo)
	return p
}

func inLowerCase(p mergestate.PullRequest) mergestate.PullRequest {
	p.Owner, p.Repo = strings.ToLower(p.Owner), strings.ToLower(p.Repo)
	return p
}

func (f *followedPulls) Whole() bool { return f.whole }

func (f *followedPulls) Sessions(p mergestate.PullRequest) []string {
	p.TopicOnly = false
	p = subjectName(p)
	sessions := slices.Concat(f.named[p], f.moved[inLowerCase(p)])
	slices.Sort(sessions)
	return slices.Compact(sessions)
}

func (f *followedPulls) Subscriptions() ([]mergestate.Subscription, error) {
	pulls := maps.Clone(f.named)
	maps.Copy(pulls, f.moved)
	var out []mergestate.Subscription
	for pull := range pulls {
		sessions := f.Sessions(pull)
		pull.TopicOnly = true
		out = append(out, mergestate.Subscription{PullRequest: pull, Sessions: sessions})
	}
	slices.SortFunc(out, func(a, b mergestate.Subscription) int {
		return strings.Compare(mergestate.Topic(a.PullRequest), mergestate.Topic(b.PullRequest))
	})
	return out, nil
}

func (f *follows) MovedRepository(p mergestate.PullRequest) (mergestate.PullRequest, bool) {
	for _, pair := range f.renames.Pairs() {
		if strings.EqualFold(pair.Former, p.Owner+"/"+p.Repo) {
			owner, repo, _ := strings.Cut(pair.Current, "/")
			return mergestate.PullRequest{Owner: owner, Repo: repo, Number: p.Number}, true
		}
	}
	return mergestate.PullRequest{}, false
}
