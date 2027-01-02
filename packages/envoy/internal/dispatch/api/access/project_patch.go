package access

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/projects"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type projectChange struct {
	daemon         *daemonPatch
	assignee       *string
	provenSessions *bool
	steps          *[]string
	repoNamed      bool
	repo           *string
}

func (h projectHandlers) patch(ctx context.Context, in *projects.PatchInput) (*projects.PatchedAnswer, error) {
	s := &Server{Server: h.server()}
	project, err := s.LoadProject(ctx, s.StoreOf(ctx).Pool, in.Key)
	if err != nil {
		return nil, err
	}
	members := in.Members()
	change := projectChange{provenSessions: in.Body.ProvenSessions}
	change.repo, change.repoNamed, err = core.ParseIssueRepo(members["default_repository"], "default_repository", apicode.InvalidProject)
	if err != nil {
		return nil, err
	}
	if _, named := members["daemon"]; named {
		if change.daemon, err = daemonPatchOf(in.Body.Daemon); err != nil {
			return nil, err
		}
	}
	if in.Body.DefaultAssignee == nil && in.Body.GatedSteps == nil && !change.repoNamed && change.provenSessions == nil && change.daemon == nil {
		return nil, core.Errorf(apicode.InvalidProject, "a patch of a project names default_assignee, gated_steps, default_repository, proven_sessions, daemon or more than one of them")
	}
	actor, err := projectPatcher(ctx, in)
	if err != nil {
		return nil, err
	}
	if in.Body.DefaultAssignee != nil {
		assignee, err := s.allowedDefaultAssignee(ctx, "default_assignee", *in.Body.DefaultAssignee)
		if err != nil {
			return nil, err
		}
		change.assignee = &assignee
	}
	if in.Body.GatedSteps != nil {
		steps, err := validGatedSteps("gated_steps", in.Body.GatedSteps)
		if err != nil {
			return nil, err
		}
		change.steps = &steps
	}
	if err := s.changeProject(ctx, actor, project, change); err != nil {
		return nil, err
	}
	patched, err := readProjectV2(ctx, s.StoreOf(ctx).Pool, in.Key)
	if err != nil {
		return nil, err
	}
	if change.assignee == nil {
		patched.DefaultAssignee = nil
	}
	answer := projects.PatchedProjectV2{ProjectV2: patched}
	if change.daemon != nil {
		answer.DaemonPart = change.daemon.answer(ctx)
	}
	return &projects.PatchedAnswer{Body: answer}, nil
}

// A person decides who a project's work lands on and that its sessions need no proof, so a credential that holds the person
// scope writes these two as its person.
func projectPatcher(ctx context.Context, in *projects.PatchInput) (model.Actor, error) {
	if in.Body.DefaultAssignee != nil || (in.Body.ProvenSessions != nil && !*in.Body.ProvenSessions) {
		return core.SettingsWriterOf(ctx, &in.Chain, in.Body.Actor)
	}
	actor, err := in.Callers().From(in.Body.Actor)
	if err != nil {
		return model.Actor{}, err
	}
	return actor.(model.Actor), nil
}

func (s *Server) changeProject(ctx context.Context, actor model.Actor, project model.Project, change projectChange) error {
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if change.provenSessions != nil {
			if err := lockProvenSessions(ctx, tx, project.Key); err != nil {
				return err
			}
		}
		return store.LockOwner(ctx, tx, store.ProjectOwner(project.Key))
	})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if change.daemon != nil {
		if err := change.daemon.write(ctx, tx, project.Key, actor); err != nil {
			return err
		}
	}
	var events []model.Event
	if change.assignee != nil {
		event, err := s.writeProjectDefaultAssignee(ctx, tx, actor, project.Key, *change.assignee)
		if err != nil {
			return err
		}
		events = append(events, event)
	}
	if change.provenSessions != nil {
		event, err := s.writeProjectProvenSessions(ctx, tx, actor, &project, *change.provenSessions)
		if err != nil {
			return err
		}
		if event != nil {
			events = append(events, *event)
		}
	}
	if change.steps != nil {
		event, err := s.writeProjectGatedSteps(ctx, tx, actor, &project, *change.steps)
		if err != nil {
			return err
		}
		if event != nil {
			events = append(events, *event)
		}
	}
	var changedRepo *string
	if change.repoNamed {
		_, event, err := s.writeProjectDefaultRepository(ctx, tx, actor, project.Key, change.repo)
		if err != nil {
			return err
		}
		if event != nil {
			events = append(events, *event)
			changedRepo = change.repo
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.Publish(ctx, events...)
	s.recordProjectRepository(ctx, changedRepo)
	if change.daemon != nil {
		change.daemon.announce(ctx, s.StoreOf(ctx).Pool, project.Key)
	}
	return nil
}
