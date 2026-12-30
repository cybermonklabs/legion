package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/asks/compare"
	"github.com/sjawhar/envoy/internal/dispatch/modelrun"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

type AskCompare struct {
	Model reviewer.Model `json:"-" dispatch:"private"`
}

func (s *Server) askComparisons(id string) *compare.Comparisons {
	comparisons := &compare.Comparisons{
		Pool: s.Deps.Store.Pool, Finder: NewNearestAsks(s), Clock: s.Clock(), Log: s.Log(), Build: s.Deps.BuildCommit,
	}
	if s.Deps.AskCompare != nil {
		comparisons.Judge = askCompareJudge{server: s, model: s.Deps.AskCompare.Model, id: id}
	}
	return comparisons
}

type askCompareJudge struct {
	server *Server
	model  reviewer.Model
	id     string
}

func (j askCompareJudge) Settling(ctx context.Context, question compare.Question, earlier []compare.Earlier) (compare.Judgment, error) {
	started := j.server.Clock().Now()
	settled, err := reviewer.Settle(ctx, j.model, reviewer.SettleQuestion(question), settleEarlier(earlier))
	record := j.server.ModelAidRecord("ask-compare", j.id, started, []reviewer.Call{settled.Call})
	record.Outcome, record.Whole = "compared", j.server.Clock().Now().Sub(started)
	if err != nil {
		record.Outcome = "failed"
	}
	modelrun.Log(j.server.Log(), record)
	return compare.Judgment{Named: settled.By, Model: cmp.Or(settled.Call.Served, settled.Call.Deployment), Prompt: settled.Prompt}, withoutReplyText(err)
}

// withoutReplyText is err for a log. A model call's failure can quote what the model or its provider
// wrote, which can hold an address, a credential or a person's words.
func withoutReplyText(err error) error {
	var failed *reviewer.ModelError
	if !errors.As(err, &failed) || failed.Err != nil {
		return err
	}
	told := *failed
	told.Detail = ""
	if told.Status != 0 {
		told.Detail = fmt.Sprintf("status %d", told.Status)
	}
	return &told
}

func settleEarlier(earlier []compare.Earlier) []reviewer.SettleEarlier {
	settling := make([]reviewer.SettleEarlier, len(earlier))
	for index, e := range earlier {
		settling[index] = reviewer.SettleEarlier{
			Asked: e.Asked, Answered: e.Answered, Place: e.Place, Question: e.Question, Options: e.Options, Answer: e.Answer,
		}
	}
	return settling
}
