package issues

import (
	"context"

	legionops "github.com/sjawhar/envoy/dispatchops/legion"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// AttestationOperations binds the attestations of an issue's plan to handlers that run on the server that
// server answers.
func AttestationOperations(server func() *core.Server) []routing.Binding {
	attest := func(ctx context.Context, callers routing.Callers, at attestationAddress, body legionops.AttestationInput) (*legionops.AttestAnswer, error) {
		s := &Server{Server: server()}
		if err := s.RefuseUnseenIssueV2(ctx, at.issue); err != nil {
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
	}
}
