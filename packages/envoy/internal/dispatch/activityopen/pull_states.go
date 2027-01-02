package activityopen

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// PullState is one pull request credited to an issue as the records stand at a moment: its title,
// empty where the record holds none; its link on GitHub; when it merged, and when it closed, which
// is its merge time where the record holds no other; whether a review approves its current head
// while no reviewer's change request stands, nil where the records cannot say; and, while it waits
// on review, since when its current head commit was pushed. ReviewUnknown says why the records
// cannot say whether or since when it waits on review, and is nil where they can.
type PullState struct {
	Title         string
	URL           string
	MergedAt      *time.Time
	ClosedAt      *time.Time
	Approved      *bool
	ReviewSince   *time.Time
	ReviewUnknown *activity.Unknown
}

// PullStates reads the PullState at now of every pull request credited to issue, keyed by its
// repository in lower case and its number. It reads the records the open-issues page reads of a
// pull request, and decides what one waits on by the rules of that page.
func PullStates(ctx context.Context, q store.Queryer, issue string, now time.Time) (map[delivery.PullRequestKey]PullState, error) {
	read := activity.Read{DB: q, Scope: activity.Scope{Issues: []string{issue}}}
	pulls, err := readCredited(ctx, read, now)
	if err != nil {
		return nil, err
	}
	states := make(map[delivery.PullRequestKey]PullState, len(pulls))
	if len(pulls) == 0 {
		return states, nil
	}
	reviews, replaced, err := readReviews(ctx, read, pulls, now)
	if err != nil {
		return nil, err
	}
	var open []pullFacts
	for _, pull := range pulls {
		if wasOpen, known := openAt(pull, now); wasOpen && known {
			open = append(open, pull)
		}
	}
	checks, err := readChecks(ctx, read, open, now, &pageFacts{})
	if err != nil {
		return nil, err
	}
	for _, pull := range pulls {
		key := lookupKey(pull)
		state := PullState{Title: pull.Title, URL: pullURL(pull), Approved: approvedAt(pull, reviews[key], replaced[key])}
		state.MergedAt, state.ClosedAt = endedAt(pull)
		state.ReviewSince, state.ReviewUnknown = reviewWait(pull, reviews[key], checks[key], replaced[key], now)
		states[delivery.PullRequestKey{Repo: strings.ToLower(pull.Repo), Number: pull.Number}] = state
	}
	return states, nil
}

func endedAt(pull pullFacts) (*time.Time, *time.Time) {
	if pull.State == "open" {
		return nil, nil
	}
	closed := pull.ClosedAt
	if closed == nil {
		closed = pull.MergedAt
	}
	if pull.State != "merged" {
		return nil, inUTC(closed)
	}
	return inUTC(pull.MergedAt), inUTC(closed)
}

func approvedAt(pull pullFacts, reviews []review, replaced bool) *bool {
	if pull.Head == "" || !pull.WindowRead || replaced {
		return nil
	}
	approved := headApproval(pull, reviews) != nil && changesRequested(reviews) == nil
	return &approved
}

func reviewWait(pull pullFacts, reviews []review, check *hold, replaced bool, now time.Time) (*time.Time, *activity.Unknown) {
	wasOpen, known := openAt(pull, now)
	switch {
	case !known:
		return nil, activity.NewUnknown(activity.ReasonNotRecorded,
			"The saved records do not say whether this pull request is open.")
	case !wasOpen:
		return nil, nil
	case !pull.WindowRead:
		return nil, activity.NewUnknown(activity.ReasonNotConfigured, fmt.Sprintf(
			"The merge window does not read %s, so no review, draft state or merge queue record of this pull request is saved.",
			strings.ToLower(pull.Repo)))
	case replaced:
		return nil, activity.NewUnknown(activity.ReasonNotRecorded,
			"A review of this pull request was submitted or dismissed after the moment read, and the records keep "+
				"only each reviewer's newest review.")
	}
	held := pullWait(pull, reviews, check, now)
	switch {
	case held.Kind == holdNone:
		return nil, activity.NewUnknown(activity.ReasonNotRecorded,
			"The saved records give no head commit of this pull request.")
	case held.Kind != holdReview:
		return nil, nil
	case held.At == nil:
		return nil, activity.NewUnknown(activity.ReasonNotRecorded,
			"The saved records give no time at which the current head commit was pushed: Dispatch saves when a push "+
				"replaced a head commit, not when one first appeared.")
	}
	return held.At, nil
}

func pullURL(pull pullFacts) string {
	if pull.URL != "" {
		return pull.URL
	}
	return fmt.Sprintf("https://github.com/%s/pull/%d", pull.Repo, pull.Number)
}

func inUTC(at *time.Time) *time.Time {
	if at == nil {
		return nil
	}
	utc := at.UTC()
	return &utc
}
