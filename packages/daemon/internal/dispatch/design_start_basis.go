package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/designreview"
)

type DesignStartBasis struct {
	Spec, Verification                     string
	SpecApproved, VerificationApproved     int
	SpecApprovedAt, VerificationApprovedAt time.Time
	ReviewedThrough                        int64
	SpecVerdicts, VerificationVerdicts     []DesignReviewVerdict
}

type DesignReviewVerdict struct {
	Version  int
	Approved bool
	At       time.Time
}

func ReadDesignStartBasis(ctx context.Context, client Client, key string) (DesignStartBasis, error) {
	issue, err := client.IssueRow(ctx, key)
	if err != nil {
		return DesignStartBasis{}, fmt.Errorf("read design documents of %s: %w", key, err)
	}
	read := DesignStartBasis{Spec: issue.PrimaryArtifactID, Verification: issue.VerificationArtifactID}
	for _, doc := range [2]struct {
		id         string
		approved   *int
		approvedAt *time.Time
		verdicts   *[]DesignReviewVerdict
	}{
		{read.Spec, &read.SpecApproved, &read.SpecApprovedAt, &read.SpecVerdicts},
		{read.Verification, &read.VerificationApproved, &read.VerificationApprovedAt, &read.VerificationVerdicts},
	} {
		if doc.id == "" {
			continue
		}
		reviews, err := client.Reviews(ctx, doc.id)
		if errors.Is(err, ErrDocumentNotFound) {
			continue
		}
		if err != nil {
			return DesignStartBasis{}, fmt.Errorf("read approvals of %s for %s: %w", doc.id, key, err)
		}
		*doc.verdicts, *doc.approved, *doc.approvedAt = designStartVerdicts(reviews)
	}
	if len(read.SpecVerdicts) == 0 && len(read.VerificationVerdicts) == 0 {
		return read, nil
	}
	// Reviews have commit order but no event sequences. The issue log can
	// confirm the read through unrelated writes without admitting a stale review.
	after, err := client.IssueRow(ctx, key)
	if err != nil {
		return DesignStartBasis{}, fmt.Errorf("confirm the design review read of %s: %w", key, err)
	}
	if after.LastSeq < issue.LastSeq || read.Spec != after.PrimaryArtifactID || read.Verification != after.VerificationArtifactID {
		return DesignStartBasis{}, fmt.Errorf("issue %s changed while reading design reviews", key)
	}
	if err := confirmDesignReviewWindow(ctx, client, key, read.Spec, read.Verification, issue.LastSeq, after.LastSeq); err != nil {
		return DesignStartBasis{}, err
	}
	read.ReviewedThrough = after.LastSeq
	return read, nil
}

func confirmDesignReviewWindow(ctx context.Context, client Client, key, spec, verification string, after, through int64) error {
	for after < through {
		page, err := client.EventsPage(ctx, key, after)
		if err != nil {
			return fmt.Errorf("read design review events of %s: %w", key, err)
		}
		for _, raw := range page.Events {
			var event struct {
				Seq  int64  `json:"seq"`
				Type string `json:"type"`
			}
			if err := json.Unmarshal(raw, &event); err != nil {
				return fmt.Errorf("read design review event of %s after %d: %w", key, after, err)
			}
			if event.Seq != after+1 || event.Type == "" {
				return fmt.Errorf("incomplete design review event window of %s after %d", key, after)
			}
			if event.Type == "artifact.approved" || event.Type == "artifact.changes_requested" {
				var review struct {
					Payload struct {
						Document string `json:"artifact_id"`
					} `json:"payload"`
				}
				if err := json.Unmarshal(raw, &review); err != nil {
					return fmt.Errorf("read design review event of %s at %d: %w", key, event.Seq, err)
				}
				if document := review.Payload.Document; document == "" || document == spec || document == verification {
					return fmt.Errorf("issue %s changed while reading design reviews", key)
				}
			}
			after = event.Seq
			if after == through {
				return nil
			}
		}
		if !page.More || len(page.Events) == 0 {
			return fmt.Errorf("incomplete design review event window of %s after %d", key, after)
		}
	}
	return nil
}

func designStartVerdicts(reviews []Review) ([]DesignReviewVerdict, int, time.Time) {
	if len(reviews) == 0 {
		return nil, 0, time.Time{}
	}
	history := make([]designreview.Review, 0, len(reviews))
	var verdicts []DesignReviewVerdict
	index := make(map[int]int, len(reviews))
	for _, row := range reviews {
		if row.Version <= 0 || !row.ByPerson() || (row.State != "approved" && row.State != "changes_requested") {
			continue
		}
		history = append(history, designreview.Review{Version: row.Version, Approved: row.State == "approved"})
		if _, seen := index[row.Version]; !seen {
			index[row.Version] = len(verdicts)
			verdicts = append(verdicts, DesignReviewVerdict{Version: row.Version, At: row.At})
		}
	}
	approved := designreview.ApprovedVersions(history, 0)
	for _, row := range approved {
		verdicts[index[row.Version]].Approved = true
	}
	if len(approved) == 0 {
		return verdicts, 0, time.Time{}
	}
	highest := verdicts[index[approved[0].Version]]
	return verdicts, highest.Version, highest.At
}
