package issues

import (
	"context"

	legionops "github.com/sjawhar/envoy/dispatchops/legion"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// RecordOperations binds the records that the daemon writes of an issue's work, the attestations of its
// plan and the failures of its agents, to handlers that run on the server that server answers.
func RecordOperations(server func() *core.Server) []routing.Binding {
	attest := func(ctx context.Context, callers routing.Callers, at attestationAddress, body legionops.AttestationInput) (*legionops.AttestAnswer, error) {
		s := &Server{Server: server()}
		if err := s.RefuseMissingIssueV2(ctx, at.issue); err != nil {
			return nil, err
		}
		writer, err := core.WriterOf(callers, body.Actor)
		if err != nil {
			return nil, err
		}
		record, err := s.recordAttestation(ctx, writer.Actor, at, attestationInput(body))
		if err != nil {
			return nil, err
		}
		return &legionops.AttestAnswer{Body: record}, nil
	}
	hooks := routing.Hooks{Project: func(ctx context.Context, path routing.PathValues) (string, bool, error) {
		return core.IssueProject(ctx, server().Database(), path.PathValue("key"))
	}}
	return []routing.Binding{
		routing.Bind(legionops.Attest, func(ctx context.Context, in *legionops.AttestInput) (*legionops.AttestAnswer, error) {
			return attest(ctx, in.Callers(), attestationAddress{
				issue: in.Issue, generation: in.Generation, task: in.Task, attester: in.Attester, place: in.Place,
			}, in.Body)
		}, hooks),
		routing.Bind(legionops.AttestPullRequest, func(ctx context.Context, in *legionops.AttestPullRequestInput) (*legionops.AttestAnswer, error) {
			return attest(ctx, in.Callers(), attestationAddress{
				issue: in.Issue, generation: in.Generation, task: in.Task, attester: in.Attester, place: in.Place,
				pullRequest: &attestedPullRequest{owner: in.Owner, repo: in.Repo, number: in.Number},
			}, in.Body)
		}, hooks),
		routing.Bind(legionops.RecordRoleFailure, func(ctx context.Context, in *legionops.RoleFailureRequest) (*legionops.RoleFailureAnswer, error) {
			s := &Server{Server: server()}
			if err := s.RefuseMissingIssueV2(ctx, in.Issue); err != nil {
				return nil, err
			}
			writer, err := core.WriterOf(in.Callers(), in.Body.Actor)
			if err != nil {
				return nil, err
			}
			status, recorded, err := s.recordFailure(ctx, writer, in.Issue, roleFailureInput(in.Body))
			if err != nil {
				return nil, err
			}
			return &legionops.RoleFailureAnswer{Status: status, Body: legionops.RoleFailureRecorded(recorded)}, nil
		}, hooks),
	}
}
