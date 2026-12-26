package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
)

// RetainedReviewPlacement uses checkout evidence only from the original reviewing process.
func (c LegacyTaskClaim) RetainedReviewPlacement(run LegacyTaskRun, place report.Placement) report.Placement {
	if run.Role != "reviewer" {
		return place
	}
	if c.ReviewReportPlacement != nil {
		place.Repository = c.ReviewReportPlacement.Repository
		place.PullRequest = c.ReviewReportPlacement.PullRequest
		place.Revision = c.ReviewReportPlacement.Revision
	} else if c.ReviewLaunchGeneration == c.Generation && c.Generation > 0 && commitid.Valid(c.ReviewLaunchHead) {
		place.Revision = c.ReviewLaunchHead
	}
	return place
}

type legacyReviewReference struct {
	ID          int64  `json:"reviewId"`
	PullRequest string `json:"pullRequest"`
}

func retainReviewPlacement(ctx context.Context, tx pgx.Tx, issue, attempt string, run *LegacyTaskRun,
	worker LegacyTaskClaim, claimIndex int, sealed json.RawMessage, facts report.Facts,
) error {
	if worker.EndedGeneration == worker.Generation {
		return ErrLegacyTaskReportNotCurrent
	}
	place := worker.RetainedReviewPlacement(*run, report.Placement{
		Repository: run.PRRepo, PullRequest: run.PRNumber, Revision: run.StartCommit,
	})
	if sealed != nil {
		retained, err := sealedReviewPlacement(sealed, attempt, worker)
		if err != nil {
			return err
		}
		place = retained
	}
	var body struct {
		Review json.RawMessage `json:"review"`
	}
	if err := json.Unmarshal([]byte(facts.Body), &body); err != nil {
		return err
	}
	var named legacyReviewReference
	if len(body.Review) != 0 {
		if err := json.Unmarshal(body.Review, &named); err != nil && place.Revision != facts.Commit {
			return legacyReviewConflict("HANDOFF_REVIEW_UNPROVEN", "the report does not identify a recorded GitHub review of this launch; nothing was staged")
		}
	}
	if named.ID == 0 {
		if place.Revision != "" && facts.Commit != place.Revision {
			return &InvalidLegacyTaskReport{Refusal: &report.Refusal{Code: "HANDOFF_COMMIT_MISMATCH", Message: fmt.Sprintf(
				"the retained reviewing launch checked %s, but this report names commit %q; nothing was recorded", place.Revision, facts.Commit)}}
		}
		return nil
	}
	return retainNamedReviewPlacement(ctx, tx, issue, run, worker, claimIndex, place, sealed != nil, named, facts)
}

func retainNamedReviewPlacement(ctx context.Context, tx pgx.Tx, issue string, run *LegacyTaskRun, worker LegacyTaskClaim,
	claimIndex int, place report.Placement, sealed bool, named legacyReviewReference, facts report.Facts,
) error {
	location, ok := reviewPullFromURL(named.PullRequest)
	unproven := func() error {
		return legacyReviewConflict("HANDOFF_REVIEW_UNPROVEN", "the report does not name a completed GitHub review owned by this reviewing claim, session and entry at the reported head; nothing was staged")
	}
	if !ok || !commitid.Valid(facts.Commit) {
		return unproven()
	}
	var event, repo string
	var generation uint64
	err := tx.QueryRow(ctx, `select event, repo, coalesce(process_generation, 0) from submitted_reviews
		where issue = $1 and lower(repo) = lower($2) and number = $3 and review_id = $4
		and head = $5 and claim = $6 and session = $7 and entry = $8 and submitted_at is not null`,
		issue, location.Repository, location.PullRequest, named.ID, facts.Commit, worker.Token, worker.Session, run.Entry).
		Scan(&event, &repo, &generation)
	if errors.Is(err, pgx.ErrNoRows) {
		return unproven()
	}
	if err != nil {
		return err
	}
	location.Repository, location.Revision = strings.ToLower(repo), facts.Commit
	fixed := sealed || worker.ReviewReportPlacement != nil
	exactPlacement := place.Revision == location.Revision && place.PullRequest == location.PullRequest &&
		strings.EqualFold(place.Repository, location.Repository)
	if generation != worker.Generation && (generation != 0 || !exactPlacement && !fixed) {
		return legacyReviewConflict("HANDOFF_REVIEW_PROCESS_UNPROVEN", fmt.Sprintf(
			"GitHub review %d of %s#%d at %s remains recorded, but its submitting process does not identify this retained reviewing launch; nothing was staged",
			named.ID, location.Repository, location.PullRequest, location.Revision))
	}
	if (event == "approve" && facts.Verdict != "pass") || (event == "request_changes" && facts.Verdict != "fail") {
		return legacyReviewConflict("HANDOFF_REVIEW_UNPROVEN", "the report verdict disagrees with the recorded GitHub review; nothing was staged")
	}
	if exactPlacement {
		return nil
	}
	if fixed {
		return legacyReviewConflict("HANDOFF_REVIEW_PLACEMENT_MISMATCH", fmt.Sprintf(
			"GitHub review %d of %s#%d at %s remains recorded. The retained launch is bound to %s#%d at %s; nothing was staged",
			named.ID, location.Repository, location.PullRequest, location.Revision, place.Repository, place.PullRequest, place.Revision))
	}
	_, err = tx.Exec(ctx, `update task_workflow_imports set legacy = jsonb_set(legacy, $2::text[], $3::jsonb)
		where issue = $1`, issue, []string{"claims", strconv.Itoa(claimIndex), "review_report_placement"}, location)
	return err
}

func sealedReviewPlacement(payload json.RawMessage, attempt string, worker LegacyTaskClaim) (report.Placement, error) {
	var sealed struct {
		Attempts []struct {
			ID       string `json:"id"`
			Launches []struct {
				Number    uint64            `json:"number"`
				Session   string            `json:"session"`
				EndResult string            `json:"result"`
				Placement *report.Placement `json:"placement"`
			} `json:"launches"`
		} `json:"attempts"`
	}
	if err := json.Unmarshal(payload, &sealed); err != nil {
		return report.Placement{}, err
	}
	for _, run := range sealed.Attempts {
		if run.ID != attempt {
			continue
		}
		for _, launch := range run.Launches {
			if launch.Number == worker.Generation && launch.Session == worker.Session && launch.Placement != nil {
				if launch.EndResult == report.CheckoutMismatch {
					return report.Placement{}, ErrLegacyTaskReportNotCurrent
				}
				return *launch.Placement, nil
			}
		}
	}
	return report.Placement{}, ErrLegacyTaskReportNotCurrent
}

func reviewPullFromURL(raw string) (report.Placement, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, "github.com") || u.User != nil {
		return report.Placement{}, false
	}
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if len(parts) != 4 || parts[0] == "" || parts[1] == "" || parts[2] != "pull" {
		return report.Placement{}, false
	}
	number, err := strconv.Atoi(parts[3])
	return report.Placement{Repository: parts[0] + "/" + parts[1], PullRequest: number}, err == nil && number > 0
}

func legacyReviewConflict(code, message string) error {
	return &InvalidLegacyTaskReport{Conflict: true, Refusal: &report.Refusal{Code: code, Message: message}}
}
