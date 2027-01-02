package workkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/speckit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// WithholdPriorities empties the strategic priorities of an issue for a limited member: a priority belongs to no project, so no project
// of theirs shows it. The revision goes too, since it would tell that there is a priority.
func WithholdPriorities(ctx context.Context, advances *[]model.IssueAdvance, revision *int64) {
	if _, limited := speckit.RestrictedPersonViewer(ctx); limited {
		*advances, *revision = []model.IssueAdvance{}, 0
	}
}
