package main

import (
	"context"
	"errors"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/mergestate"
)

var errFollowsUnread = errors.New("the lists of follows are not read")

type follows struct {
	renames ghrename.Renames
}

func openFollows(_ *bus.Client, renames ghrename.Renames, _ *logging.Logger) *follows {
	return &follows{renames: renames}
}

func (f *follows) Followed(context.Context, string) (bool, error) { return false, errFollowsUnread }

func (f *follows) Sessions(mergestate.PullRequest) []string { return nil }

func (f *follows) Subscriptions() ([]mergestate.Subscription, error) { return nil, errFollowsUnread }

func (f *follows) MovedRepository(p mergestate.PullRequest) (mergestate.PullRequest, bool) {
	for _, pair := range f.renames.Pairs() {
		if strings.EqualFold(pair.Former, p.Owner+"/"+p.Repo) {
			owner, repo, _ := strings.Cut(pair.Current, "/")
			return mergestate.PullRequest{Owner: owner, Repo: repo, Number: p.Number}, true
		}
	}
	return mergestate.PullRequest{}, false
}
