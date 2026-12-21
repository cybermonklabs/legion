package dispatch

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/core/designreview"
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
	// The review list has commit order but no event sequences. Fence it with the
	// issue's sequence so an older event delivered later cannot undo the read.
	after, err := client.IssueRow(ctx, key)
	if err != nil {
		return DesignStartBasis{}, fmt.Errorf("confirm the design review read of %s: %w", key, err)
	}
	if issue.LastSeq != after.LastSeq || read.Spec != after.PrimaryArtifactID || read.Verification != after.VerificationArtifactID {
		return DesignStartBasis{}, fmt.Errorf("issue %s changed while reading design reviews", key)
	}
	read.ReviewedThrough = issue.LastSeq
	return read, nil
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
