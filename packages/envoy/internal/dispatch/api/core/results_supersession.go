package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type CheckResultSupersessionInput struct {
	Actor                *model.Actor                         `json:"actor"`
	Supersedes           string                               `json:"supersedes" required:"true"`
	Reason               string                               `json:"reason" required:"true"`
	EarlierContext       displaymodel.CheckMeasurementContext `json:"earlier_context" required:"true"`
	LaterContext         displaymodel.CheckMeasurementContext `json:"later_context" required:"true"`
	AttestLegacyBranches bool                                 `json:"attest_legacy_branches" description:"Attest to missing run branches of measurements recorded before Dispatch captured run branches. Only a signed-in person can attest."`
}

func (s *Server) ExactResultCommitOnBranch(ctx context.Context, repository, branch, commit string) (bool, error) {
	owner, repo, err := refs.SplitGitHubRepo(repository)
	if err != nil {
		return false, err
	}
	client := s.Deps.ResultsGitHubForAPI()
	// Results reads of the process that ask at once share one ask (delivery.ShareFact); any other
	// caller asks as it is.
	return delivery.ShareFact(ctx, client, "exact_branch", repository, branch+"@"+commit, func(ctx context.Context) (bool, error) {
		token, err := client.RepositoryToken(ctx, owner, repo)
		if err != nil {
			return false, err
		}
		head, err := client.Branch(ctx, token, owner, repo, branch)
		if err != nil {
			return false, err
		}
		if head == commit {
			return true, nil
		}
		return client.CommitOnBranch(ctx, token, owner, repo, head, commit)
	})
}

func VerifiedLegacyBranchAttestation(annotation displaymodel.CheckResultSupersession) bool {
	return annotation.LegacyBranchesAttested && annotation.Actor.Kind == "user" && annotation.Actor.Proven
}

func MatchesSupersessionBranch(result displaymodel.CheckResult, branch string, attested bool) bool {
	if result.RunBranch != "" {
		return result.RunBranch == branch
	}
	return attested && result.RecordedAt.IsZero()
}

func IndependentSupersessionActor(reviewer model.Actor, later displaymodel.CheckResult) bool {
	recorder := later.Actor
	// Only a signed-in person can review an unverified result from before the insertion
	// clock was added. New measurements have that clock even when an older writer records them.
	if !recorder.Proven && (!later.RecordedAt.IsZero() || reviewer.Kind != "user") {
		return false
	}
	if apiform.IdentityOf(reviewer) == apiform.IdentityOf(recorder) ||
		sameSupersessionSession(reviewer, recorder) || sameSupersessionSession(recorder, reviewer) {
		return false
	}
	person := supersessionPerson(recorder)
	if person != "" && person == supersessionPerson(reviewer) {
		return false
	}
	if recorder.Service != nil && reviewer.Service != nil && *recorder.Service == *reviewer.Service {
		return false
	}
	return true
}

func sameSupersessionSession(subject, delegate model.Actor) bool {
	return subject.Kind == "session" && delegate.Act != nil && delegate.Act.SessionProven &&
		subject.ID == delegate.Act.Session
}

func supersessionPerson(actor model.Actor) string {
	if actor.Kind == "user" {
		return model.CanonicalLogin(actor.ID)
	}
	if actor.Owner != nil {
		return model.CanonicalLogin(*actor.Owner)
	}
	return ""
}
