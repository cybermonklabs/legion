package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var (
	saysClauseEnd     = regexp.MustCompile(`[,:;.](\s|$)`)
	saysParenthetical = regexp.MustCompile(`\s*\([^()]*\)`)
)

const (
	goingLineTime    = 500 * time.Millisecond
	goingChangesTime = 450 * time.Millisecond
)

type goingLineInput struct {
	Words   string             `json:"words" required:"true"`
	Context *goingContextInput `json:"context"`
}

type goingLine struct {
	Line    string            `json:"line" enum:"search,ask,do,file"`
	Decided bool              `json:"decided"`
	Changes []goingLineChange `json:"changes,omitempty"`
	Planner bool              `json:"planner,omitempty"`
	More    int               `json:"more,omitempty"`
}

type goingLineChange struct {
	Operation string `json:"operation"`
	Says      string `json:"says"`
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
	reading, chosen := s.readGoingLine(r.Context(), s.deps.Decider, s.goingAPI, words, chip)
	line, decided := question.FirstLine(reading)
	answer := goingLine{Line: line, Decided: decided}
	if chosen != nil {
		answer.Planner = chosen.Planner
		if chosen.Planner {
			answer.More = chosen.Asked - len(chosen.Operations)
		}
		for _, name := range chosen.Operations {
			operation, _ := s.goingAPI.Named(name)
			answer.Changes = append([]goingLineChange{{Operation: name, Says: operationSays(operation)}}, answer.Changes...)
		}
	}
	WriteJSON(w, http.StatusOK, answer)
}

// ReadGoingLine reads the words that a person typed in the command bar on a page, as POST
// /api/v2/going-lines does before question.FirstLine names the line on top. A key, and any words on
// a server with no decision model, read as a search with no model call. Other words go to the typed
// decisions of the line, which have 500 ms in all to answer, and beside them to the change planner's
// choice of the catalogue's writes (changeplan.ChooseOperations), which has 450 ms. The choice is
// kept only for a do line and only when it came in time; a line of another kind does not wait for
// it.
func ReadGoingLine(ctx context.Context, decider *Decider, catalogue goingapi.Catalogue, words string, page *goingrun.Context) (question.Reading, *changeplan.Choice) {
	return (&server{}).readGoingLine(ctx, decider, catalogue, words, page)
}

func (s *server) readGoingLine(ctx context.Context, decider *Decider, catalogue goingapi.Catalogue, words string, page *goingrun.Context) (question.Reading, *changeplan.Choice) {
	if text.IsIssueKey(words) || decider == nil {
		asks := false
		return question.Reading{Writes: &question.Writes{}, Asks: &asks}, nil
	}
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
	var shown going.Page
	if page != nil {
		shown = going.Page{Path: page.Path, Project: page.Project, Issue: page.Issue, Block: page.Block}
		request.Path, request.Project, request.Issue, request.Block = page.Path, page.Project, page.Issue, page.Block
	}
	choosing, stop := context.WithTimeout(ctx, goingChangesTime)
	defer stop()
	chosen := make(chan *changeplan.Choice, 1)
	go func() {
		var choice *changeplan.Choice
		defer func() { chosen <- choice }()
		defer s.surviveChange("choose the writes of the first line", "", func() { choice = nil })
		found, err := changeplan.ChooseOperations(choosing, lineChoices{decide: decide}, request, catalogue)
		if err == nil {
			choice = &found
		}
	}()
	reading, cancel := context.WithTimeout(ctx, goingLineTime)
	defer cancel()
	read := s.readLine(reading, decide, words, shown)
	if line, _ := question.FirstLine(read); line != question.LineDo {
		return read, nil
	}
	return read, <-chosen
}

type lineChoices struct {
	changeplan.Source
	decide lineDecide
}

func (c lineChoices) Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	return c.decide(ctx, state, questions)
}

func operationSays(operation goingapi.Operation) string {
	said := saysParenthetical.ReplaceAllString(operation.Description, "")
	if end := saysClauseEnd.FindStringIndex(said); end != nil {
		said = said[:end[0]]
	}
	said = strings.TrimSpace(said)
	for _, member := range slices.Sorted(maps.Keys(operation.Picks)) {
		value, _ := json.Marshal(operation.Picks[member])
		said += ", " + member + " " + strings.Trim(string(value), `"`)
	}
	return said
}
