package dispatch

import (
	"context"
	"errors"
	"fmt"
	"time"
)

type DesignStartBasis struct {
	Spec, Verification                     string
	SpecApproved, VerificationApproved     int
	SpecApprovedAt, VerificationApprovedAt time.Time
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
	}{
		{read.Spec, &read.SpecApproved, &read.SpecApprovedAt},
		{read.Verification, &read.VerificationApproved, &read.VerificationApprovedAt},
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
		for _, review := range reviews {
			if review.State != "approved" || !review.ByPerson() {
				continue
			}
			if review.Version > *doc.approved || (review.Version == *doc.approved && review.At.After(*doc.approvedAt)) {
				*doc.approved, *doc.approvedAt = review.Version, review.At
			}
		}
	}
	return read, nil
}
