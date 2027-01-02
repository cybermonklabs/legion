package resultkit

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type CloseDeployRead struct {
	Before   []model.Deploy `json:"-" dispatch:"private"`
	Programs []string       `json:"-" dispatch:"private"`
	Implicit bool           `json:"-" dispatch:"private"`
}

type CloseDeployReads map[string]CloseDeployRead

func (read CloseDeployRead) SelectPrograms(rows []model.Deploy) []model.Deploy {
	if read.Implicit {
		return rows
	}
	return slices.DeleteFunc(rows, func(deploy model.Deploy) bool {
		return !slices.Contains(read.Programs, deploy.Program)
	})
}

func (reads CloseDeployReads) Confirm(ctx context.Context, q wirekit.Queryer) error {
	for repo, before := range reads {
		current, err := delivery.CurrentDeploys(ctx, q, repo)
		if err != nil {
			return err
		}
		if !slices.EqualFunc(before.Before, before.SelectPrograms(current), func(a, b model.Deploy) bool {
			return a.ID == b.ID && a.Commit == b.Commit && a.DeployedAt.Equal(b.DeployedAt)
		}) {
			return ErrStaleCloseChecks
		}
	}
	return nil
}
