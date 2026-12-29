package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const goingLineTime = 500 * time.Millisecond

type goingLineInput struct {
	Words   string             `json:"words" required:"true"`
	Context *goingContextInput `json:"context"`
}

type goingLine struct {
	Line    string `json:"line" enum:"search,ask,do,file"`
	Decided bool   `json:"decided"`
}

func (s *server) postGoingLine(w http.ResponseWriter, r *http.Request) {
	person, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	var input goingLineInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	words := strings.TrimSpace(input.Words)
	if words == "" {
		writeError(w, r, apicode.GoingInput, "words is required: what the person typed")
		return
	}
	if length := text.Units16(words); length > contracts.GoingWordsMax {
		capExceeded(w, r, "words", length, contracts.GoingWordsMax)
		return
	}
	chip, err := goingContextFrom(input.Context)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, s.goingLine(r.Context(), person.ID, words, chip))
}

func (s *server) goingLine(ctx context.Context, login, words string, chip *goingrun.Context) goingLine {
	if text.IsIssueKey(words) {
		return goingLine{Line: question.LineSearch, Decided: true}
	}
	decider := s.deps.Decider
	if decider == nil {
		return goingLine{Line: question.LineAsk}
	}
	ctx, cancel := context.WithTimeout(ctx, goingLineTime)
	defer cancel()
	decide := func(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
		result, err := decider.Decide(ctx, questions, state)
		if err != nil {
			return nil, err
		}
		if result.Fault != "" {
			return nil, fmt.Errorf("the decision model answered with the fault %s", result.Fault)
		}
		return result.Answers, nil
	}
	request := changeplan.Request{Words: words, Person: login, Now: s.clock().Now()}
	if chip != nil {
		request.Issue, request.Project = chip.Issue, chip.Project
	}
	return s.readFirstLine(ctx, decide, request)
}

func (s *server) readFirstLine(ctx context.Context, decide changeplan.Decide, request changeplan.Request) goingLine {
	writes, asks := make(chan *question.Writes, 1), make(chan *bool, 1)
	go func() {
		defer s.surviveChange("read what a first line changes", "", func() { writes <- nil })
		wants, err := changeplan.ReadWants(ctx, decide, request)
		if err != nil {
			writes <- nil
			return
		}
		writes <- &question.Writes{Create: wants.Create, Change: wants.Change}
	}()
	go func() {
		defer s.surviveChange("read whether a first line asks", "", func() { asks <- nil })
		state, _ := json.Marshal(map[string]string{"request": request.Words})
		found, err := decide(ctx, state, question.AsksQuestions())
		if err != nil {
			asks <- nil
			return
		}
		asked := question.Asks(found)
		asks <- &asked
	}()
	line, decided := question.FirstLine(question.Reading{Writes: <-writes, Asks: <-asks})
	return goingLine{Line: line, Decided: decided}
}
