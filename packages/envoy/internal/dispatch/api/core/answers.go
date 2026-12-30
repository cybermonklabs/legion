package core

import (
	"math"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	MyAnswersDefaultLimit = 50
	MyAnswersMaxLimit     = 200
)

func ParseMyAnswersPage(r *http.Request) (limit, offset int, err error) {
	query := r.URL.Query()
	limit = MyAnswersDefaultLimit
	if value, present, valid := ParseQueryInt(query, "limit", 1, MyAnswersMaxLimit); present {
		if !valid {
			return 0, 0, Errorf(apicode.InvalidQuery, "limit must be one integer from 1 to %d", MyAnswersMaxLimit)
		}
		limit = value
	}
	if value, present, valid := ParseQueryInt(query, "offset", 0, math.MaxInt); present {
		if !valid {
			return 0, 0, Errorf(apicode.InvalidQuery, "offset must be one non-negative integer")
		}
		offset = value
	}
	return limit, offset, nil
}

func AnswerIsCurrent(answeredAt time.Time, ask model.Ask) bool {
	return ask.State == asks.StateAnswered && ask.Answer != nil && ask.Answer.At.Equal(answeredAt)
}
