package api

import (
	"fmt"
	"net/http"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/steprecord"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func planRatingOf(req HandoffCompleteRequest) (*record.PlanRating, *intake.Refusal) {
	if req.PlanRating == nil && req.PlanReason == nil {
		return nil, nil
	}
	var wrong string
	switch {
	case req.PlanRating == nil:
		wrong = "planReason comes with no planRating"
	case req.PlanReason == nil:
		wrong = fmt.Sprintf("planRating %d comes with no planReason", *req.PlanRating)
	default:
		switch steprecord.CheckRating(*req.PlanRating, *req.PlanReason) {
		case steprecord.RatingHolds:
			return &record.PlanRating{Rating: *req.PlanRating, Reason: *req.PlanReason}, nil
		case steprecord.RatingOffScale:
			wrong = fmt.Sprintf("planRating %d is outside %d to %d", *req.PlanRating, steprecord.RatingLeast, steprecord.RatingMost)
		case steprecord.RatingReasonBlank:
			wrong = "planReason is blank"
		case steprecord.RatingReasonLong:
			wrong = fmt.Sprintf("planReason is %d characters, and it holds at most %d", utf8.RuneCountInString(*req.PlanReason), steprecord.RatingReasonMax)
		}
	}
	return nil, &intake.Refusal{Status: http.StatusBadRequest, Code: "PLAN_RATING_INPUT", Message: fmt.Sprintf(
		"%s: a rating of the plan is a whole number from %d to %d in planRating with why in planReason, one to %d characters, the two together; nothing was recorded", wrong, steprecord.RatingLeast, steprecord.RatingMost, steprecord.RatingReasonMax)}
}
