package ghrequest

import (
	"errors"
	"net/url"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/ghreqtype"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// Decider allows tests to observe the repositories passed to Cedar.
type Decider struct {
	AfterAnswer func(repository string)
}

func Decide(snap *cedarpolicy.Snapshot, principal policy.Requester, groups record.Groups, grant Grant, req Request) Outcome {
	return (Decider{}).Decide(snap, principal, groups, grant, req)
}

func (d Decider) Decide(snap *cedarpolicy.Snapshot, principal policy.Requester, groups record.Groups, grant Grant, req Request) Outcome {
	revision := snap.Revision()
	var segments []string
	if req.APIHost {
		var err error
		segments, err = ghreqtype.Segments(req.Path)
		if errors.Is(err, ghreqtype.ErrNonCanonical) {
			return invalidRequest(revision)
		}
	}
	path := decodedPath(req.Path, segments)
	target := cedarpolicy.Target{Host: req.Host, Method: req.Method, Path: path}
	if req.APIHost && req.Method == "POST" && path == "/graphql" {
		g := req.GraphQL
		if g == nil || !g.Readable || (g.Type != "query" && g.Type != "mutation") {
			return invalidRequest(revision)
		}
		target.GraphQLType, target.GraphQLFields = g.Type, g.RootFields
	} else if segments != nil {
		target.RequestType, _ = ghreqtype.OfSegments(req.Method, segments)
	}
	repos := canonicalRepositories(req.Repositories)
	if grant.Kind == "" {
		out := refused(revision, repos, target.RequestType, "error", nil)
		out.Err = errors.New("the grant records no decision kind")
		return out
	}
	return d.authorize(snap, cedarpolicy.Request{
		Action: policy.ActionUse, Name: grant.Name, ResourceType: "Profile", Requester: principal, Groups: groups,
		Project: grant.Project, Issue: grant.Issue, Held: grant.Kind, Lifetime: grant.Lifetime, Withheld: snap.Withholds(principal, grant.Name), Target: target,
	}, repos)
}

func DecideAppOperation(snap *cedarpolicy.Snapshot, account policy.Requester, groups record.Groups, profile, operation, repository string) Outcome {
	return (Decider{}).DecideAppOperation(snap, account, groups, profile, operation, repository)
}

func (d Decider) DecideAppOperation(snap *cedarpolicy.Snapshot, account policy.Requester, groups record.Groups, profile, operation, repository string) Outcome {
	if operation == "" {
		return invalidRequest(snap.Revision())
	}
	var repos []string
	if repository != "" {
		repos = []string{strings.ToLower(repository)}
	}
	if profile == "" {
		return refused(snap.Revision(), repos, nil, "none", nil)
	}
	return d.authorize(snap, cedarpolicy.Request{
		Action: policy.ActionAppOperation, Name: profile, ResourceType: "Profile", Requester: account, Groups: groups,
		Decision: policy.Automatic, Target: cedarpolicy.Target{Operation: operation},
	}, repos)
}

func (d Decider) authorize(snap *cedarpolicy.Snapshot, req cedarpolicy.Request, repositories []string) Outcome {
	var permits, forbids, failures []string
	var noPermit, evaluationError bool
	var failure error
	for i := range max(1, len(repositories)) {
		if len(repositories) != 0 {
			req.Target.Repository = repositories[i]
		}
		a := snap.Compiled().Authorize(req)
		if a.Kind == "" && a.Err == nil && len(a.Errors) == 0 && req.Held != "" {
			// The refusal names what forbids the grant's own kind. A policy that forbids only what is given
			// at once does not refuse what a person or the judge decided.
			own := req
			own.Decision = req.Held
			a = snap.Compiled().Authorize(own)
		}
		if d.AfterAnswer != nil {
			d.AfterAnswer(req.Target.Repository)
		}
		if a.Err != nil || len(a.Errors) != 0 {
			evaluationError = true
			failures = append(failures, a.Errors...)
			if failure == nil {
				failure = a.Err
			}
		}
		if a.Kind == "" {
			noPermit = true
			forbids = append(forbids, a.Forbids...)
		} else {
			permits = append(permits, a.Policies...)
		}
	}
	switch {
	case evaluationError:
		out := refused(snap.Revision(), repositories, req.Target.RequestType, "error", sortedUnique(failures))
		out.Err = failure
		return out
	case len(forbids) != 0:
		return refused(snap.Revision(), repositories, req.Target.RequestType, "forbid", sortedUnique(forbids))
	case noPermit:
		return refused(snap.Revision(), repositories, req.Target.RequestType, "none", nil)
	default:
		return Outcome{Allowed: true, Policies: sortedUnique(permits), RequestType: req.Target.RequestType, Revision: snap.Revision()}
	}
}

func canonicalRepositories(input []string) []string {
	if len(input) == 0 {
		return nil
	}
	repos := make([]string, len(input))
	for i, repo := range input {
		repos[i] = strings.ToLower(repo)
	}
	return sortedUnique(repos)
}

func sortedUnique(values []string) []string { slices.Sort(values); return slices.Compact(values) }

func decodedPath(raw string, segments []string) string {
	if !strings.Contains(raw, "%") {
		return raw
	}
	if segments != nil {
		return "/" + strings.Join(segments, "/")
	}
	parts := strings.Split(raw, "/")
	for i, part := range parts {
		if decoded, err := url.PathUnescape(part); err == nil {
			parts[i] = decoded
		}
	}
	return strings.Join(parts, "/")
}

func invalidRequest(revision int64) Outcome {
	return refused(revision, nil, nil, "invalid-request", nil)
}

func refused(revision int64, repositories, requestType []string, reason string, policies []string) Outcome {
	return Outcome{Revision: revision, RequestType: requestType, Refusal: &Refusal{
		Revision: revision, Repositories: repositories, RequestType: requestType, Reason: reason, Policies: policies,
	}}
}
