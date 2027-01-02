package issues

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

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
	recoveries := changeRecoveriesAt(at)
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
			if part, _, ok := issuePartIn(request.Members); ok {
				return part.judgeSuccess(at(), ctx, stored)
			}
			return at().repeatedIssueChange(ctx, request.PathValue("key"), stored, request.Body)
		},
		KeyedFor: func(ctx context.Context, request *routing.Request) (routing.KeyedRule, bool) {
			return at().keyedIssueChange(request, recoveries)
		},
		Recoveries: []*routing.Recovery{recoveries.state, recoveries.status, recoveries.admission},
	})}
}

type changeRecoveries struct{ state, status, admission *routing.Recovery }

func changeRecoveriesAt(at func() *Server) changeRecoveries {
	recoveries := changeRecoveries{
		state:     recoverChangeAt(at, (*Server).recoverIssueState),
		status:    recoverChangeAt(at, (*Server).recoverStatusChange),
		admission: recoverChangeAt(at, (*Server).recoverIssueAdmission),
	}
	recoveries.status.Refuse = func(w http.ResponseWriter, r *http.Request, refusal error, point json.RawMessage) {
		s := at()
		core.RecoverableWrite[core.StatusChangeRecovery]{Refuse: s.RefuseStatusChangeKey}.On(s.Server).Keyed.Refuse(w, r, refusal, point)
	}
	return recoveries
}

func recoverChangeAt[P any](at func() *Server, replay func(*Server, context.Context, *routing.Request, P) (*ops.ChangeAnswer, error)) *routing.Recovery {
	return routing.Recover(func(ctx context.Context, request *routing.Request, point P) (*ops.ChangeAnswer, error) {
		return replay(at(), ctx, request, point)
	}, routing.ReplaysEach)
}

func refuseLimitedMarker(ctx context.Context) error {
	viewer, _ := core.ViewerFrom(ctx)
	return core.FullMemberRefusal("write_id is taken from no restricted member", viewer)
}

func (s *Server) keyedIssueChange(request *routing.Request, recoveries changeRecoveries) (routing.KeyedRule, bool) {
	if part, _, ok := issuePartIn(request.Members); ok {
		return routing.KeyedRule{ReadsRow: func(ctx context.Context, request *routing.Request) error {
			return s.mayRepeatIssuePart(ctx, request, part)
		}}, true
	}
	body, ok := request.Body.(PatchIssueV2Input)
	if !ok {
		return routing.KeyedRule{}, false
	}
	var rule routing.KeyedRule
	switch write, err := chosenWrite(body, request.Members); {
	case err != nil:
		return routing.KeyedRule{}, false
	case write == closesIssue:
		return routing.KeyedRule{Unkeyed: true}, true
	case write == setsIssueState:
		rule.Recovery = recoveries.state
	case write == changesIssueStatus:
		rule.Recovery, rule.Resumes = recoveries.status, true
	case write == writesIssueFields && body.CheckAdmission:
		rule.Recovery = recoveries.admission
	}
	if body.DesignGates != nil {
		rule.ReadsRow = s.mayRepeatDesignGates
	}
	return rule, true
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

func (s *Server) recoverIssueState(ctx context.Context, request *routing.Request, point core.IssueStateRecovery) (*ops.ChangeAnswer, error) {
	return &ops.ChangeAnswer{Body: s.issueStateChange(ctx, point.Answer, request.Body)}, nil
}

func (s *Server) recoverStatusChange(ctx context.Context, request *routing.Request, point core.StatusChangeRecovery) (*ops.ChangeAnswer, error) {
	if point.Issue == nil {
		return nil, errStatusChangeLost
	}
	return &ops.ChangeAnswer{Body: s.statusChangeAnswer(ctx, core.StatusChangeAnswer{Issue: *point.Issue, Changed: point.Changed}, request.Body)}, nil
}

func (s *Server) recoverIssueAdmission(ctx context.Context, request *routing.Request, point core.IssueAdmissionRecovery) (*ops.ChangeAnswer, error) {
	writer, err := issueWriterOf(request.Callers, nil)
	if err != nil {
		return nil, err
	}
	key := request.PathValue("key")
	answer, err := s.recoveredAdmission(ctx, writer, key, point)
	if err == nil {
		answer.Body, err = s.withClosePart(ctx, key, answer.Body, request.Body)
	}
	return &ops.ChangeAnswer{Body: answer}, err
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
