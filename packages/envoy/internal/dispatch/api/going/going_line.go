package going

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const goingLineTime = 500 * time.Millisecond

type goingLineInput struct {
	Words   string             `json:"words" required:"true"`
	Context *goingContextInput `json:"context"`
}

type goingLine struct {
	Line       string `json:"line" enum:"search,ask,do,file"`
	Decided    bool   `json:"decided"`
	FileSecond bool   `json:"file_second"`
}

func (s *Server) postGoingLine(w http.ResponseWriter, r *http.Request) {
	person, ok := s.ActingPersonWithCredential(w, r)
	if !ok {
		return
	}
	var input goingLineInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	words := strings.TrimSpace(input.Words)
	if words == "" {
		core.WriteError(w, r, apicode.InvalidInput, "words is required: what the person typed")
		return
	}
	if length := text.Units16(words); length > contracts.GoingWordsMax {
		core.CapExceeded(w, r, "words", length, contracts.GoingWordsMax)
		return
	}
	chip, err := goingContextFrom(input.Context)
	// The routes of runs and questions answer a context they do not take with codes of their own;
	// the line answers the one code of its case.
	var refused *apicode.Refused
	if errors.As(err, &refused) {
		refused.Code = apicode.InvalidInput
		if errors.Is(err, errContextPastBound) {
			refused.Code = apicode.CapExceeded
		}
	}
	if err == nil {
		err = s.HideLostPlaces(r.Context(), person, &chip)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, s.goingLine(r.Context(), person, words, chip))
}

func (s *Server) goingLine(ctx context.Context, reader model.Actor, words string, chip *goingrun.Context) goingLine {
	if text.IsIssueKey(words) {
		return goingLine{Line: question.LineSearch, Decided: true}
	}
	decider := s.Deps.Decider
	if decider == nil {
		return goingLine{Line: question.LineSearch, Decided: true}
	}
	ctx, cancel := context.WithTimeout(ctx, goingLineTime)
	defer cancel()
	decide := decideBy(decider)
	request := changeplan.Request{Words: words, Person: reader.ID, Now: s.Clock().Now()}
	if chip != nil {
		request.Page = chip.Page()
	}
	return s.readFirstLine(ctx, reader, decide, request)
}

func (s *Server) readFirstLine(ctx context.Context, reader model.Actor, decide changeplan.Decide, request changeplan.Request) goingLine {
	reading, found := changeplan.ReadLine(ctx, decide, request, s.SurviveChange)
	s.GoingLines.Keep(reader, request.Words, request.Page,
		found, s.Clock().Now())
	line, decided := question.FirstLine(reading)
	return goingLine{Line: line, Decided: decided, FileSecond: question.FileSecond(reading)}
}

func decideBy(decider *core.Decider) changeplan.Decide {
	return func(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
		result, err := decider.Decide(ctx, questions, state)
		if err != nil {
			return nil, err
		}
		if result.Fault != "" {
			return nil, fmt.Errorf("the decision model answered with the fault %s", result.Fault)
		}
		return result.Answers, nil
	}
}
