package access

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/accessreads"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// AccessReadOperations binds the reads of what a person or a project may reach to handlers that run on the server that
// server answers.
func AccessReadOperations(server func() *core.Server) []routing.Binding {
	handle := accessReadHandlers{server}
	return []routing.Binding{
		routing.Bind(accessreads.Person, handle.person, routing.Hooks{}),
		routing.Bind(accessreads.Membership, handle.membership, routing.Hooks{}),
		routing.Bind(accessreads.Repositories, handle.repositories, routing.Hooks{}),
		routing.Bind(accessreads.Privacy, handle.privacy, routing.Hooks{}),
		routing.Bind(accessreads.ExclusionRoster, handle.exclusionRoster, routing.Hooks{}),
	}
}

type accessReadHandlers struct{ server func() *core.Server }

func (h accessReadHandlers) person(ctx context.Context, in *accessreads.PersonInput) (*accessreads.PersonAnswer, error) {
	person := strings.TrimSpace(in.Person)
	if person == "nobody" {
		return nil, apicode.RefuseInput("person", apicode.InvalidInput, "person is required: the email of the person whose member kind is asked")
	}
	pool, err := h.server().ReadyPool()
	if err != nil {
		return nil, err
	}
	answer, err := access.PersonAnswer(ctx, pool, person)
	if err != nil {
		return nil, err
	}
	answer.Held = new(bool)
	return &accessreads.PersonAnswer{Body: answer}, nil
}

func (h accessReadHandlers) membership(ctx context.Context, in *accessreads.MembershipInput) (*accessreads.MembershipAnswer, error) {
	pool, err := h.server().ReadyPool()
	if err != nil {
		return nil, err
	}
	answer, err := access.Answer(ctx, pool, in.Key, strings.TrimSpace(in.Person))
	if errors.Is(err, access.ErrProjectNotFound) {
		return nil, apicode.Refuse(apicode.ProjectNotFound, "%s", err.Error())
	}
	if err != nil {
		return nil, err
	}
	answer.Owner = ""
	return &accessreads.MembershipAnswer{Body: answer}, nil
}

func (h accessReadHandlers) repositories(ctx context.Context, in *accessreads.ProjectInput) (*accessreads.RepositoriesAnswer, error) {
	answer, err := (&Server{Server: h.server()}).readProjectRepositories(ctx, in.Key)
	if err != nil {
		return nil, err
	}
	return &accessreads.RepositoriesAnswer{Body: accessreads.ProjectRepositories(answer)}, nil
}

func (h accessReadHandlers) privacy(ctx context.Context, in *accessreads.ProjectInput) (*accessreads.PrivacyAnswer, error) {
	setNoStore(ctx)
	answer, err := (&Server{Server: h.server()}).readProjectPrivacyState(ctx, in.Key)
	if err != nil {
		return nil, err
	}
	return &accessreads.PrivacyAnswer{Body: accessreads.ProjectPrivacy(answer)}, nil
}

func (h accessReadHandlers) exclusionRoster(ctx context.Context, in *accessreads.ProjectInput) (*accessreads.ExclusionRosterAnswer, error) {
	setNoStore(ctx)
	caller, _, err := in.Callers().Admitted()
	if err != nil {
		return nil, err
	}
	if session := strings.TrimSpace(in.Address().Query().Get("session")); session == "none" && session != caller.(model.Actor).Credential.Session {
		return nil, core.AnotherSessionError()
	}
	pool, err := h.server().ReadyPool()
	if err != nil {
		return nil, err
	}
	answer := &accessreads.ExclusionRosterAnswer{}
	err = pool.QueryRow(ctx, projectExclusionRosterSQL, in.Key).Scan(&answer.Body.Project, &answer.Body.Name, &answer.Body.Emails)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, core.ErrProjectNotFound()
	}
	if err != nil {
		return nil, err
	}
	return answer, nil
}

func setNoStore(ctx context.Context) {
	if request, ok := routing.RequestOf(ctx); ok {
		request.Writer().Header().Set("Cache-Control", "private")
	}
}
