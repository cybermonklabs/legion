package issuekit

import (
	"cmp"
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const personalDoneDeliveries = "all"

const PersonalDoneText = " This PATCH has one exception to the close check refusal. A signed-in person can set status to done " +
	"without status-change options if no other close blocker remains and every missing production result has " +
	"a standing pass on the immediately preceding deployed build. Each build must contain every delivery the check covers. " +
	"Agent sessions, including sessions with person scope, cannot use the exception. The close is ordinary and does not record a result."

type previousProductionDeploy struct {
	current  model.Deploy
	previous model.Deploy
}

type personalDoneRead struct {
	deploys map[[2]string]previousProductionDeploy
	passes  map[string]displaymodel.CheckPassStands
}

func (s *Server) readPersonalDone(ctx context.Context, issue string) (*verifiedCloseCheckRead, error) {
	personal := &personalDoneRead{
		deploys: make(map[[2]string]previousProductionDeploy),
		passes:  make(map[string]displaymodel.CheckPassStands),
	}
	read, err := s.compareChecksAsClose(ctx, issue, true, personalDoneDeliveries, personal)
	if refused := core.FenceRefusal(ctx); refused != nil {
		return nil, refused
	}
	if err != nil || read == nil || len(personal.passes) == 0 {
		return nil, err
	}
	for _, check := range read.checks {
		if check.PassStands.Answer != model.PassStandsYes && personal.passes[check.BlockID].Deploy == nil {
			return nil, nil
		}
	}
	if read.readsExactBranches() {
		if err := s.confirmVerifiedCloseExactBranches(ctx, read); err != nil {
			return nil, err
		}
	}
	return read, nil
}

func (read *personalDoneRead) comparePrevious(ctx context.Context, q core.Queryer, reader *checkkit.ComparisonReader,
	check displaymodel.CheckBlock, results []displaymodel.CheckResult,
) error {
	if !checkkit.MissingProductionResult(check) {
		return nil
	}
	repo := cmp.Or(checkkit.CiRepoScope(check), check.Repo)
	program := check.PassStands.Deploy.Program
	key := [2]string{repo, program}
	sample, held := read.deploys[key]
	if !held {
		for _, deploy := range reader.Deploys[repo].Deploys {
			if deploy.Program == program {
				sample.current = deploy
				break
			}
		}
		if sample.current.ID == 0 {
			return core.ErrStaleCloseChecks
		}
		previous, err := delivery.PreviousProductionDeploy(ctx, q, sample.current)
		if err != nil {
			return fmt.Errorf("read the preceding production deployment: %w", err)
		}
		sample.previous = previous
		read.deploys[key] = sample
	}
	if sample.previous.ID == 0 {
		return nil
	}
	stands, err := reader.PreviousProductionPass(ctx, check, results, sample.previous, sample.current)
	if err != nil {
		return err
	}
	if stands.Answer == model.PassStandsYes {
		read.passes[check.BlockID] = stands
	}
	return nil
}

func (read *personalDoneRead) confirm(ctx context.Context, q core.Queryer) error {
	for _, sample := range read.deploys {
		previous, err := delivery.PreviousProductionDeploy(ctx, q, sample.current)
		if err != nil {
			return err
		}
		if previous.ID != sample.previous.ID || previous.Commit != sample.previous.Commit || !previous.DeployedAt.Equal(sample.previous.DeployedAt) {
			return core.ErrStaleCloseChecks
		}
	}
	return nil
}

func (read *verifiedCloseCheckRead) personalProductionChecks() map[string]model.CloseProductionCheck {
	checks := make(map[string]model.CloseProductionCheck)
	for _, check := range read.checks {
		shown := check.PassStands.Deploy
		if check.Subject != "production" || shown == nil {
			continue
		}
		repo := cmp.Or(checkkit.CiRepoScope(check), check.Repo)
		for _, deploy := range read.comparisons.Deploys[repo].Before {
			if deploy.Program == shown.Program && deploy.Commit == shown.Commit && deploy.DeployedAt.Equal(shown.DeployedAt) {
				checks[check.BlockID] = model.CloseProductionCheck{
					Artifact: check.ArtifactID, Version: check.Version, Repo: deploy.Repo, Program: deploy.Program, Deploy: deploy.ID, Commit: deploy.Commit,
				}
				break
			}
		}
	}
	return checks
}

func (read *verifiedCloseCheckRead) mayAwaitProductionResult(check displaymodel.CheckBlock, stands displaymodel.CheckPassStands, subject *IssueCloseCheckDelivery) bool {
	if read.personal == nil || subject == nil || stands.Reason != checkkit.NoResultFromDeploy {
		return false
	}
	previous, passed := read.personal.passes[check.BlockID]
	if !passed {
		return false
	}
	check.PassStands = previous
	return checkkit.ClosePassAtDelivery(check, subject.Repository, "", subject.MergeCommit, read.coverage).Answer == model.PassStandsYes
}

func (s *Server) judgePersonalDone(ctx context.Context, tx pgx.Tx, before model.Issue, read *verifiedCloseCheckRead) error {
	if err := read.personal.confirm(ctx, tx); err != nil {
		return err
	}
	blocks, err := s.VerifiedCloseBlockers(ctx, tx, before, read, core.CloseSight(ctx), nil, nil)
	if err != nil {
		return err
	}
	if len(blocks) > 0 {
		return core.Errorf(blocks[0].code, "%s", blocks[0].reason)
	}
	return nil
}
