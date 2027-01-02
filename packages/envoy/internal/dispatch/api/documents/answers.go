package documents

import (
	"context"

	"github.com/sjawhar/envoy/dispatchops/answers"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// AnswerOperations binds the operations of the answers to handlers that run on the server that server answers.
func AnswerOperations(server func() *core.Server) []routing.Binding {
	return []routing.Binding{
		routing.Bind(answers.List, func(ctx context.Context, in *answers.ListInput) (*answers.ListOutput, error) {
			return (&Server{Server: server()}).listAnswers(ctx, in)
		}, routing.Hooks{}),
	}
}

func (s *Server) listAnswers(ctx context.Context, in *answers.ListInput) (*answers.ListOutput, error) {
	pagings := answers.OfArtifact
	switch {
	case (in.Artifact == "") == (in.Ask == ""):
		return nil, apicode.RefuseInput("artifact", apicode.InvalidInput, "name exactly one of artifact and ask")
	case in.Ask != "":
		pagings = answers.OfAsk
	}
	paging, goes := pagings[in.Sort]
	if !goes {
		return nil, apicode.RefuseInput("sort", apicode.InvalidInput,
			"sort is event_seq or -event_seq with artifact, and created_at or -created_at with ask")
	}
	page, err := paging.Open(in.Address(), in.Limit)
	if err != nil {
		return nil, err
	}
	var given answers.GivenAnswers
	if in.Ask != "" {
		given, err = s.answersOfAsk(ctx, in.Ask, page.Page, in.Trees == "1")
	} else {
		given, err = s.answersOfArtifact(ctx, in.Artifact, page.Order, page.Page, in.Trees == "1")
	}
	if err != nil {
		return nil, err
	}
	return &answers.ListOutput{Body: given}, nil
}

func shapeAnswer(answer *answers.GivenAnswer, reader *texttrees.Reader) {
	reader.TextOf(&answer.TextTree, answer.Text)
	texttrees.RegisterSelectedLabels(reader, answer.Selected, &answer.SelectedTrees)
	if answer.Ask != nil {
		reader.Text(&answer.Ask.QuestionTree, answer.Ask.Question)
	}
	for index := range answer.Artifacts {
		artifact := &answer.Artifacts[index]
		reader.TextOf(&artifact.ReasonTree, artifact.Reason)
	}
}

func answeredAsk(ask asks.Asked, given *asks.Decided) *answers.AnsweredAsk {
	read := &answers.AnsweredAsk{
		ID: ask.ID, Question: ask.Question, Kind: ask.Kind, State: ask.State, EditedAt: apiform.TimestampPtr(ask.EditedAt),
		Current: given != nil && ask.Holds(*given), Ref: ask.Ref, WaitingOnPerson: ask.Person,
	}
	read.Owner.Document = ask.Document
	if ask.Issue != nil {
		read.Owner.Issue = &model.OpenAskIssue{Key: ask.Issue.Key, Title: ask.Issue.Title}
	}
	return read
}
