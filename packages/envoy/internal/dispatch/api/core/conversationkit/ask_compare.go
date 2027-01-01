package conversationkit

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/asks/compare"
	"github.com/sjawhar/envoy/internal/dispatch/modelrun"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

const openAskComparisons = 32

func (s *Server) askComparisons(id string) *compare.Comparisons {
	s.AskTurnsOnce.Do(func() { s.AskTurns = semaphore.NewWeighted(openAskComparisons) })
	comparisons := &compare.Comparisons{
		Pool: s.Deps.Store.Pool, Finder: searchkit.NewNearestAsks(s.Server), Turns: s.AskTurns, Clock: s.Clock(), Log: s.Log(), Build: s.Deps.BuildCommit,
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
