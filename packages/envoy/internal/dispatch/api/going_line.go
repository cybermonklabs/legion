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
	if _, ok := s.actingPerson(w, r); !ok {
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
	line, decided := question.FirstLine(s.readFirstLine(r.Context(), s.deps.Decider, words, chip))
	WriteJSON(w, http.StatusOK, goingLine{Line: line, Decided: decided})
}

// ReadFirstLine reads the words that a person typed in the command bar on a page, as POST
// /api/v2/going-lines does before question.FirstLine names the line on top. A key, and any words on
// a server with no decision model, read as a search with no model call. Other words go to the typed
// decisions, which have 500 ms in all to answer.
func ReadFirstLine(ctx context.Context, decider *Decider, words string, page *goingrun.Context) question.Reading {
	return (&server{}).readFirstLine(ctx, decider, words, page)
}

func (s *server) readFirstLine(ctx context.Context, decider *Decider, words string, page *goingrun.Context) question.Reading {
	if text.IsIssueKey(words) || decider == nil {
		asks := false
		return question.Reading{Writes: &question.Writes{}, Asks: &asks}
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
	request := changeplan.Request{Words: words}
	if page != nil {
		request.Issue, request.Project = page.Issue, page.Project
	}
	return s.readLine(ctx, decide, request)
}
