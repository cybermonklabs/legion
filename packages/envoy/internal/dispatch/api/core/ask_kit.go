package core

import (
	"context"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/draftstream"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

func (s *Server) AskOwner(owner Owner) askroutes.Owner {
	asked := askroutes.Owner{Owner: asking.Owner{IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID}}
	if key := owner.IssueKey; key != nil {
		asked.Missing = func(ctx context.Context) error { return s.RefuseMissingIssueOnPool(ctx, *key) }
	}
	return asked
}

type AskKit struct {
	*Server `dispatch:"private"`
}

func (k AskKit) Decode(r *http.Request, input any) error { return DecodeJSON(r, input) }

func (k AskKit) Answer(w http.ResponseWriter, status int, body any) { WriteJSON(w, status, body) }

func (k AskKit) Refuse(w http.ResponseWriter, r *http.Request, err error) {
	k.WriteHandlerError(w, r, err)
}

func (k AskKit) LogUnread(r *http.Request, what string, code apicode.Code, err error) {
	k.Log().Warn("dispatch: "+what+" could not be read",
		append([]any{"operation", RouteName(r.Context()), "code", code.Name()}, apirefusal.LogFields(err)...)...)
}

func (k AskKit) Caller(r *http.Request) (askroutes.Caller, error) {
	actor, human, ok := AdmittedCallerOf(r)
	if !ok {
		return askroutes.Caller{}, ErrNoAdmittedCaller
	}
	caller := askroutes.Caller{Actor: actor, Human: human, Credential: actor.Credential, SessionParameter: RequestSession(r)}
	if caller.Credential == nil {
		caller.Credential = scopelessCredential
	}
	return caller, nil
}

func (k AskKit) Person(r *http.Request) (model.Actor, error) { return k.personOf(r) }

func (k AskKit) Writer(r *http.Request, supplied *model.Actor) (writer model.Actor, session string, err error) {
	caller, human, ok := AdmittedCallerOf(r)
	if !ok {
		return model.Actor{}, "", ErrNoAdmittedCaller
	}
	return k.ResolveRecordedActor(r, caller, human, supplied)
}

func (k AskKit) WriterOrPerson(r *http.Request, supplied *model.Actor) (writer model.Actor, session string, err error) {
	caller, human, ok := AdmittedCallerOf(r)
	if !ok {
		return model.Actor{}, "", ErrNoAdmittedCaller
	}
	if human {
		return caller.Recorded(), "", nil
	}
	actor, noted, err := k.resolveSessionOfAnyLength(r, caller, supplied)
	return actor.Recorded(), noted, err
}

func (k AskKit) ChargeWriter(r *http.Request, session string, supplied *model.Actor) error {
	caller, _, ok := AdmittedCallerOf(r)
	if !ok {
		return ErrNoAdmittedCaller
	}
	return k.writeAsSession(r, caller, session, supplied)
}

func (k AskKit) ChargeActing(r *http.Request, session string) error {
	return k.ActThroughSession(r, session)
}

func (k AskKit) UnderReader(r *http.Request) (model.Actor, error) {
	caller, _, ok := AdmittedCallerOf(r)
	if !ok {
		return model.Actor{}, ErrNoAdmittedCaller
	}
	return k.underReaderOf(r.Context(), caller)
}

func (k AskKit) MayNameSession(ctx context.Context, person model.Actor, session string) error {
	return PathSessionPersonRefusal(ctx, k.Database(), person, session)
}

func (k AskKit) Viewer(ctx context.Context, caller model.Actor) (model.Viewer, error) {
	return k.ViewerAt(ctx, caller)
}

func (k AskKit) ReadingSession(r *http.Request) (string, error) {
	caller, _, ok := AdmittedCallerOf(r)
	if !ok {
		return "", ErrNoAdmittedCaller
	}
	if CredentialProvesSession(caller) {
		return caller.ID, nil
	}
	session := RequestSession(r)
	if session == "" {
		return "", Errorf(apicode.SessionRequired, "a comparison is read as the session that started it: name yours in ?session=")
	}
	return session, k.RefuseNamedConversationSession(r.Context(), k.Database(), caller, session)
}

func (k AskKit) InBackground(run func(lifetime context.Context)) {
	k.Detached.Go(func() { run(k.PostContext()) })
}

func (k AskKit) RequireRead(w http.ResponseWriter, r *http.Request, missing error) bool {
	return k.RequireCallerReads(w, r, missing, ProjectPathAskForAPI)
}

func (k AskKit) MayBeAsked(ctx context.Context, login string, project func() (string, error)) (string, error) {
	return AllowedProjectLogin(ctx, k.Database(), login, project)
}

func (k AskKit) SignedIn(ctx context.Context, login string) (string, error) {
	return AllowedLogin(ctx, k.Database(), login)
}

func (k AskKit) Wrote(ctx context.Context, askID string, texts []string, events ...model.Event) {
	k.Publish(ctx, events...)
	k.StoreDisplayTrees(ctx, askID, texts...)
}

func (k AskKit) Trees(ctx context.Context, wanted bool) *texttrees.Reader {
	return k.ReadDisplayTrees(ctx, wanted)
}

func (k AskKit) Offer(r *http.Request, question string) (offered func(asks.Ask, time.Time) *displaymodel.Suggestions, end func()) {
	embedding := k.startRelatedEmbedding(r.Context(), question)
	return func(ask asks.Ask, committed time.Time) *displaymodel.Suggestions {
		source := suggestionSource{kind: "ask", askID: ask.ID, actor: ask.Author, issueKey: Deref(ask.IssueKey), artifactID: Deref(ask.ArtifactID)}
		suggestions, _ := k.RelatedCheckOf(r, RelatedInput{
			Text: ask.Question, Title: ask.Question, source: source, Question: true, record: true,
			meaningBy: k.writeMeaningDeadline(committed, 0), embedding: embedding,
		})
		return suggestions
	}, embedding.end
}

func (k AskKit) Stream(r *http.Request, read draftstream.Source) (*http.Request, draftstream.Source) {
	r = ObserveAndClearAuthTime(r)
	return r, k.WhileCallerStands(r, read)
}

func (k AskKit) RewriteModel(r *http.Request) (reviewer.Model, bool, error) {
	var base reviewer.Model
	if k.Deps.RewriteDefine != nil {
		base = k.Deps.RewriteDefine.Config.Model
	}
	chosen, err := k.RequestModel(r, base)
	return chosen, k.Deps.RewriteDefine != nil, err
}
