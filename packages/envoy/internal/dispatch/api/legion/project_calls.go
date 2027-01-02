package legion

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/projectcalls"
	wire "github.com/sjawhar/envoy/dispatchwire/legion"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// ProjectCallOperations binds the calls about a project that read or write what its Legion daemon does to
// handlers that run on the server that server answers.
func ProjectCallOperations(server func() *core.Server) []routing.Binding {
	return []routing.Binding{
		routing.Bind(projectcalls.HeldTasks, func(ctx context.Context, in *projectcalls.ProjectInput) (*projectcalls.HeldTasksAnswer, error) {
			writer, err := core.OperationWriter(ctx, nil)
			if err != nil {
				return nil, err
			}
			held, err := Of(server()).outsideTaskGrantsOf(ctx, writer, in.Key)
			if err != nil {
				return nil, err
			}
			return &projectcalls.HeldTasksAnswer{Body: report.HeldTasks{HeldTasks: held}}, nil
		}, routing.Hooks{}),
		routing.Bind(projectcalls.AdmissionBlock, func(ctx context.Context, in *projectcalls.ProjectInput) (*projectcalls.AdmissionBlockAnswer, error) {
			block, err := Of(server()).projectAdmissionBlock(ctx, in.Key)
			if err != nil {
				return nil, err
			}
			return &projectcalls.AdmissionBlockAnswer{Body: block}, nil
		}, routing.Hooks{}),
		routing.Bind(projectcalls.PublishController, func(ctx context.Context, in *projectcalls.ControllerInput) (*projectcalls.ControllerAnswer, error) {
			writer, err := core.OperationWriter(ctx, in.Body.Actor)
			if err != nil {
				return nil, err
			}
			stored, err := Of(server()).publishController(ctx, in.Key, writer, in.Body)
			if err != nil {
				return nil, err
			}
			return &projectcalls.ControllerAnswer{Body: stored}, nil
		}, routing.Hooks{Project: requestkit.ProjectOfKey(server)}),
		routing.Bind(projectcalls.RaiseFence, func(ctx context.Context, in *projectcalls.FenceInput) (*projectcalls.FenceAnswer, error) {
			caller, err := core.OperationCallerOf(ctx)
			if err != nil {
				return nil, err
			}
			fence, err := requestkit.Of(server()).RaiseLegionFence(ctx, in.Key, int64(in.Body.Epoch), caller.Actor.ID)
			if err != nil {
				return nil, err
			}
			return &projectcalls.FenceAnswer{Body: fence}, nil
		}, routing.Hooks{Project: requestkit.ProjectOfKey(server)}),
		routing.Bind(projectcalls.RecordOutage, func(ctx context.Context, in *projectcalls.OutageInput) (*projectcalls.OutageAnswer, error) {
			record, err := Of(server()).recordOutage(ctx, in.Key, in.Body, core.OperationWriter)
			if err != nil {
				return nil, err
			}
			return &projectcalls.OutageAnswer{Body: record}, nil
		}, routing.Hooks{Project: requestkit.ProjectOfKey(server), Recovery: routing.Recover(func(_ context.Context, _ *routing.Request, point core.OutageRecovery) (*projectcalls.OutageAnswer, error) {
			return &projectcalls.OutageAnswer{Body: point.Answer}, nil
		}, routing.ReplaysLost)}),
	}
}

func (s *Server) projectAdmissionBlock(ctx context.Context, key string) (wire.ProjectAdmissionBlock, error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return wire.ProjectAdmissionBlock{}, err
	}
	var answer wire.ProjectAdmissionBlock
	err = pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		ctx, reader, err := core.SnapshotViewerOf(ctx, tx)
		if err != nil {
			return err
		}
		if !access.SeesEveryRow(reader) && !reader.Reads(key) {
			return core.ErrProjectNotFound()
		}
		if _, err := s.LoadProject(ctx, tx, key); err != nil {
			return err
		}
		blocks, err := legion.ListAdmissionBlocks(ctx, tx)
		if err != nil {
			return err
		}
		blocks = slices.DeleteFunc(blocks, func(block legion.AdmissionBlock) bool { return block.Project != key || block.Admission == nil })
		if blocks, err = admissionBlocksSeen(ctx, tx, reader, blocks); err != nil {
			return err
		}
		if len(blocks) == 0 {
			return core.Errorf(apicode.AdmissionBlockNotFound, "Dispatch holds no admission block of project %s", key)
		}
		answer = wire.ProjectAdmissionBlock{Project: key, Admission: wireAdmission(*blocks[0].Admission), ObservedAt: blocks[0].ObservedAt}
		return nil
	})
	return answer, err
}

func wireAdmission(admission legion.Admission) wire.ProjectAdmission {
	answer := wire.ProjectAdmission{
		Active: admission.Active, Cap: admission.Cap, P0Holders: admission.P0Holders, Trees: admission.Trees, Waiting: admission.Waiting,
	}
	for _, blocked := range admission.Blocked {
		answer.Blocked = append(answer.Blocked, wire.ProjectIssueBlocked{BlockedBy: blocked.BlockedBy, Issue: blocked.Issue})
	}
	if rank := admission.Rank; rank != nil {
		answer.Rank = &wire.ProjectAdmissionOrder{Order: append([]string{}, rank.Order...), ReadAt: rank.ReadAt, Setting: rank.Setting}
		if rank.Unread != nil {
			answer.Rank.Unread = &wire.ProjectAdmissionUnread{Reason: rank.Unread.Reason, Since: rank.Unread.Since}
		}
	}
	return answer
}
