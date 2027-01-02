package issues

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	ops "github.com/sjawhar/envoy/dispatchops/issues"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// IssueOperations binds the operations of the issues to handlers that run on the server that server answers.
func IssueOperations(server func() *core.Server) []routing.Binding {
	at := func() *Server { return &Server{Server: server()} }
	change := func(ctx context.Context, in *ops.ChangeInput) (*ops.ChangeAnswer, error) {
		answer, err := at().changeIssue(ctx, in)
		if err != nil {
			return nil, err
		}
		return &ops.ChangeAnswer{Body: answer}, nil
	}
	return []routing.Binding{routing.Bind(ops.Change, change, routing.Hooks{
		Project: func(ctx context.Context, path routing.PathValues) (string, bool, error) {
			return core.IssueProject(ctx, server().Database(), path.PathValue("key"))
		},
		AuthorizeRequestKey: func(ctx context.Context, request *routing.Request) error {
			if body, ok := request.Body.(PatchIssueV2Input); !ok || body.WriteID == nil || access.HidesIssue(ctx, request.PathValue("key")) {
				return nil
			}
			return refuseLimitedMarker(ctx)
		},
		AuthorizeStoredSuccess: func(ctx context.Context, request *routing.Request, stored []byte) ([]byte, error) {
			return at().repeatedIssueChange(ctx, request.PathValue("key"), stored, request.Body)
		},
		KeyedFor: func(ctx context.Context, request *routing.Request) (routing.KeyedRule, bool) {
			return at().keyedIssueChange(request)
		},
	})}
}

func refuseLimitedMarker(ctx context.Context) error {
	viewer, _ := core.ViewerFrom(ctx)
	return core.FullMemberRefusal("write_id is taken from no restricted member", viewer)
}

func (s *Server) keyedIssueChange(request *routing.Request) (routing.KeyedRule, bool) {
	if part, _, ok := issuePartIn(request.Members); ok {
		return routing.KeyedRule{
			ReadsRow: func(ctx context.Context, request *routing.Request) error {
				return s.mayRepeatIssuePart(ctx, request, part)
			},
			AuthorizeStoredSuccess: func(ctx context.Context, _ *routing.Request, stored []byte) ([]byte, error) {
				return part.judgeSuccess(s, ctx, stored)
			},
		}, true
	}
	body, ok := request.Body.(PatchIssueV2Input)
	if !ok {
		return routing.KeyedRule{}, false
	}
	rule, selected := routing.KeyedRule{AuthorizeStoredSuccess: func(ctx context.Context, request *routing.Request, stored []byte) ([]byte, error) {
		return s.repeatedIssueChange(ctx, request.PathValue("key"), stored, request.Body)
	}}, true
	switch write, err := chosenWrite(body, request.Members); {
	case err != nil:
		return routing.KeyedRule{}, false
	case write == closesIssue:
		return routing.KeyedRule{Unkeyed: true}, true
	case write == setsIssueState:
		rule.Recovery = routing.Recover(s.recoverIssueState, routing.ReplaysEach)
	case write == changesIssueStatus:
		rule.Recovery = routing.Recover(s.recoverStatusChange, routing.ReplaysEach)
		rule.Resumes = true
		rule.Recovery.Refuse = core.RecoverableWrite[core.StatusChangeRecovery]{Refuse: s.RefuseStatusChangeKey}.On(s.Server).Keyed.Refuse
	case write == writesIssueFields && body.CheckAdmission:
		rule.Recovery = routing.Recover(s.recoverIssueAdmission, routing.ReplaysEach)
	default:
		selected = body.DesignGates != nil
	}
	if body.DesignGates != nil {
		rule.ReadsRow = s.mayRepeatDesignGates
	}
	return rule, selected
}

func (s *Server) repeatedIssueChange(ctx context.Context, key string, stored []byte, body any) ([]byte, error) {
	seen, _, err := core.SnapshotViewerOf(ctx, s.Deps.Store.Pool)
	if errors.Is(err, core.ErrNoRequestViewer) {
		seen, err = ctx, nil
	}
	if err != nil {
		return nil, err
	}
	return s.withClosePart(seen, key, stored, body)
}

type statusChangeOutput struct{ Body StatusChangeAnswer }

type admissionOutput struct{ Body core.RecipientJSON }

func (s *Server) recoverIssueState(ctx context.Context, request *routing.Request, point core.IssueStateRecovery) (*ops.ChangeAnswer, error) {
	return &ops.ChangeAnswer{Body: s.issueStateChange(ctx, point.Answer, request.Body)}, nil
}

func (s *Server) recoverStatusChange(ctx context.Context, request *routing.Request, point core.StatusChangeRecovery) (*statusChangeOutput, error) {
	if point.Issue == nil {
		return nil, errStatusChangeLost
	}
	return &statusChangeOutput{Body: s.statusChangeAnswer(ctx, core.StatusChangeAnswer{Issue: *point.Issue, Changed: point.Changed}, request.Body)}, nil
}

func (s *Server) recoverIssueAdmission(ctx context.Context, request *routing.Request, point core.IssueAdmissionRecovery) (*admissionOutput, error) {
	writer, err := issueWriterOf(request.Callers, nil)
	if err != nil {
		return nil, err
	}
	key := request.PathValue("key")
	answer, err := s.recoveredAdmission(ctx, writer, key, point)
	if err == nil {
		answer.Body, err = s.withClosePart(ctx, key, answer.Body, request.Body)
	}
	return &admissionOutput{Body: answer}, err
}

func (s *Server) mayRepeatIssuePart(ctx context.Context, request *routing.Request, part issuePart) error {
	caller, _, err := request.Callers.Admitted()
	if err != nil {
		return err
	}
	if part.caller != nil {
		if err := part.caller(caller.(model.Actor)); err != nil {
			return err
		}
	}
	credential, err := core.CredentialArgumentIn(ctx)
	if err != nil {
		return err
	}
	if err := findVisibleIssue(ctx, s.Deps.Store.Pool, request.PathValue("key"), credential); errors.Is(err, pgx.ErrNoRows) {
		return missingCheckInIssue()
	} else if err != nil {
		return fmt.Errorf("read the issue of a repeated write: %w", err)
	}
	return nil
}

func (s *Server) mayRepeatDesignGates(ctx context.Context, request *routing.Request) error {
	writer, err := issueWriterOf(request.Callers, request.Body.(PatchIssueV2Input).Actor)
	if err != nil {
		return err
	}
	return issuekit.RefuseDesignGateWriter(ctx, s.Deps.Store.Pool, writer, request.PathValue("key"))
}

func issueWriterOf(callers routing.Callers, supplied *model.Actor) (core.IssueWriter, error) {
	writer, err := callers.Writer(supplied)
	if err != nil {
		return core.IssueWriter{}, err
	}
	return writer.(core.IssueWriter), nil
}
