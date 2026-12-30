package core

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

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
	_, contains, err := s.ReadExactResultCommitOnBranch(ctx, repository, branch, commit)
	return contains, err
}

func (s *Server) ReadExactResultCommitOnBranch(ctx context.Context, repository, branch, commit string) (tip string, contains bool, err error) {
	owner, repo, err := refs.SplitGitHubRepo(repository)
	if err != nil {
		return "", false, err
	}
	client := s.Deps.ResultsGitHubForAPI()
	token, err := client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return "", false, err
	}
	head, err := client.Branch(ctx, token, owner, repo, branch)
	if err != nil {
		return "", false, err
	}
	if head == commit {
		return head, true, nil
	}
	contains, err = client.CommitOnBranch(ctx, token, owner, repo, head, commit)
	return head, contains, err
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

func (c *ComparisonReader) onExactBranch(ctx context.Context, repo, branch, commit string) (branchAnswer delivery.BranchAnswer, missingPair bool) {
	key := [3]string{strings.ToLower(repo), branch, commit}
	if c.closeDiscovery != nil {
		if answer, held := c.exactCommits[key]; held {
			return answer, false
		}
		answer := delivery.BranchUnknown
		if contains, err := c.server.ExactResultCommitOnBranch(ctx, repo, branch, commit); err == nil {
			answer = exactBranchAnswer(contains)
		}
		c.exactCommits[key] = answer
		return answer, false
	}
	answer, held := c.exactBranchFacts[key]
	if !held {
		answer = c.storedExactBranch(ctx, repo, branch, commit)
		c.exactBranchFacts[key] = answer
	}
	if answer.cause != nil {
		c.met(*answer.cause)
		return answer.answer, answer.cause.key.base != ""
	}
	return answer.answer, false
}

func (c *ComparisonReader) storedExactBranch(ctx context.Context, repo, branch, commit string) heldAnswer[delivery.BranchAnswer] {
	key := causeKey{dependency: dependencyOnBranch, repo: repo, branch: branch, commit: commit}
	unknown := heldAnswer[delivery.BranchAnswer]{answer: delivery.BranchUnknown}
	var tip string
	var contains *bool
	err := c.server.Deps.Store.Pool.QueryRow(c.server.resultsReadOn(ctx, dependencyOnBranch), `
		select t.tip, case when t.tip = $3 then true else h.holds end
		from branch_tips t
		left join commit_holds h on h.repo = t.repo and h.commit_sha = t.tip and h.merge_sha = $3
		where t.repo = lower($1) and t.branch = $2`, repo, branch, commit).Scan(&tip, &contains)
	switch {
	case err != nil && !errors.Is(err, pgx.ErrNoRows):
		unknown.cause = &readCause{key: key, err: err}
	case contains != nil:
		return heldAnswer[delivery.BranchAnswer]{answer: exactBranchAnswer(*contains)}
	case !c.keyed:
		unknown.cause = &readCause{key: key, err: errRepositoryUnseen}
	case tip == "":
		fact := delivery.MissingFact{Kind: delivery.FactOnBranch, Repo: repo, Branch: branch, Commit: commit}
		unknown.cause = c.notRecorded(key, fact, errNotRecorded)
	default:
		key.base = tip
		fact := delivery.MissingFact{Kind: delivery.FactHolds, Repo: repo, Commit: tip, Merge: commit}
		unknown.cause = c.notRecorded(key, fact, errNotRecorded)
	}
	return unknown
}

func exactBranchAnswer(contains bool) delivery.BranchAnswer {
	if contains {
		return delivery.BranchCarries
	}
	return delivery.BranchDoesNotCarry
}
