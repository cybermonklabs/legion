package delivery

import (
	"cmp"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/apirefusal"
	"github.com/cybermonklabs/legion/dispatch/internal/githubapp"
)

type windowPassCost struct {
	lane                                         githubapp.GraphQLLane
	queries, checksUnread, queueEntriesUnread    int
	missingPullAliases                           int
	points                                       int64
	openPages                                    int
	headsWritten, headsRepaired, linkedHeadsRead int
	github, wait                                 time.Duration
	requests                                     githubapp.RequestCounter
	unread                                       map[PullRequestKey]map[string]windowUnreadCause
	whole                                        map[PullRequestKey]bool

	queryShare                             time.Duration
	readinessRules                         map[windowReadinessRuleKey]windowReadinessRuleResult
	readinessClassicOff                    map[windowReadinessRuleKey]bool
	readinessTrunkCommits                  map[windowTrunkCommitKey]bool
	readinessReviewFences                  map[string]map[int]windowReadinessReviewFences
	readinessSubjects, readinessCandidates int
	readinessRuleReads                     int
	readinessRuleTime                      time.Duration
	readinessRenewed                       bool
	readinessInvalidated                   int
}

type windowUnreadCause struct {
	message string
	fields  []any
	err     error
}

func (c *windowPassCost) leftUnread(repo string, number int, cause string, facts ...string) {
	c.keepUnread(repo, number, windowUnreadCause{message: cause}, facts...)
}

func (c *windowPassCost) leftUnreadError(repo string, number int, cause string, err error, fact string) {
	fields := append(apirefusal.LogFields(err), "cause", cause)
	c.keepUnread(repo, number, windowUnreadCause{message: cause, fields: fields, err: err}, fact)
}

func init() {
	apirefusal.Forwards((*windowPassCost).leftUnreadError)
}

func (c *windowPassCost) keepUnread(repo string, number int, cause windowUnreadCause, facts ...string) {
	pull := PullRequestKey{Repo: repo, Number: number}
	if c.unread == nil {
		c.unread = map[PullRequestKey]map[string]windowUnreadCause{}
	}
	if c.unread[pull] == nil {
		c.unread[pull] = map[string]windowUnreadCause{}
	}
	for _, fact := range facts {
		c.unread[pull][fact] = cause
	}
}

func (c *windowPassCost) readWhole(repo string, number int, whole bool) {
	pull := PullRequestKey{Repo: strings.ToLower(repo), Number: number}
	if !whole {
		delete(c.whole, pull)
		return
	}
	if c.whole == nil {
		c.whole = map[PullRequestKey]bool{}
	}
	c.whole[pull] = true
}

func (c *windowPassCost) readWholly(repo string, number int) bool {
	return c.whole[PullRequestKey{Repo: strings.ToLower(repo), Number: number}]
}

func (r *WindowReconcile) logUnread(cost *windowPassCost) {
	pulls := slices.SortedFunc(maps.Keys(cost.unread), func(a, b PullRequestKey) int {
		return cmp.Or(strings.Compare(a.Repo, b.Repo), cmp.Compare(a.Number, b.Number))
	})
	for _, pull := range pulls {
		facts := cost.unread[pull]
		attrs := make([]any, 0, len(facts))
		for _, fact := range slices.Sorted(maps.Keys(facts)) {
			cause := facts[fact]
			if len(cause.fields) == 0 {
				attrs = append(attrs, slog.String(fact, cause.message))
			} else {
				attrs = append(attrs, slog.Group(fact, cause.fields...))
			}
		}
		r.logger.Warn("dispatch: merge window reconcile: a pull request's facts are left unread",
			"repo", pull.Repo, "number", pull.Number, slog.Group("unread", attrs...))
	}
}
