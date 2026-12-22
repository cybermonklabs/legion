package ghselect

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/ghreqtype"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

// Decider excludes unserved credentials before any policy evaluation.
// A nil Eligible considers every GitHub App credential in the snapshot served.
type Decider struct {
	Eligible func(credential string) bool
}

func Decide(snap *cedarpolicy.Snapshot, principal policy.Requester, groups record.Groups, req Request) Outcome {
	return (Decider{}).Decide(snap, principal, groups, req)
}

func (d Decider) Decide(snap *cedarpolicy.Snapshot, principal policy.Requester, groups record.Groups, req Request) Outcome {
	if principal.Restricted {
		return Outcome{Fixed: &FixedRefusal{Code: "RESTRICTED_MEMBER", Reason: policy.ReasonRestrictedMember}}
	}
	segments, err := ghreqtype.Segments(req.Path)
	repos, account := repositories(req.Repositories)
	ref := Refusal{Revision: snap.Revision(), Repositories: repos}
	if len(repos) == 0 {
		ref.Remedy = noRepositoryRemedy
	}
	if err != nil {
		return ref.refuse("invalid-request", nil)
	}
	target := cedarpolicy.Target{Host: req.Host, Method: req.Method, Path: "/" + strings.Join(segments, "/")}
	graphql := req.Method == "POST" && len(segments) == 1 && segments[0] == "graphql"
	if graphql {
		op := req.GraphQL
		if op == nil || op.Operations != 1 || (op.Type != "query" && op.Type != "mutation") {
			return ref.refuse("invalid-request", nil)
		}
		target.GraphQLType, target.GraphQLFields = op.Type, op.RootFields
	} else {
		requestType, ok := ghreqtype.OfSegments(req.Method, segments)
		ref.RequestType = requestType
		if !ok || req.GraphQL != nil {
			return ref.refuse("invalid-request", nil)
		}
		target.RequestType = requestType
	}
	if !req.Resolved || account == "" {
		return ref.refuse("invalid-request", nil)
	}
	return d.decide(snap, principal, groups, policy.ActionUse, account, target, ref)
}

func DecideAppOperation(snap *cedarpolicy.Snapshot, principal policy.Requester, groups record.Groups, operation, repository string) Outcome {
	return (Decider{}).DecideAppOperation(snap, principal, groups, operation, repository)
}

func (d Decider) DecideAppOperation(snap *cedarpolicy.Snapshot, principal policy.Requester, groups record.Groups, operation, repository string) Outcome {
	ref := Refusal{Revision: snap.Revision()}
	if repository == "" {
		ref.Remedy = noRepositoryRemedy
		return ref.refuse("invalid-request", nil)
	}
	var account string
	ref.Repositories, account = repositories([]string{repository})
	if operation == "" || account == "" {
		return ref.refuse("invalid-request", nil)
	}
	return d.decide(snap, principal, groups, policy.ActionAppOperation, account, cedarpolicy.Target{Operation: operation}, ref)
}

func (d Decider) decide(snap *cedarpolicy.Snapshot, principal policy.Requester, groups record.Groups, action policy.Action, account string, target cedarpolicy.Target, ref Refusal) Outcome {
	compiled := snap.Compiled()
	permits := compiled.PermitsOnly()
	request := cedarpolicy.Request{Action: action, ResourceType: "Credential", Requester: principal, Groups: groups, Target: target}
	isAppOperation := action == policy.ActionAppOperation
	var first Choice
	var apps, winning, higherPermits, automaticPermits, forbids, failures []string
	var evaluationFailed bool
	for name, credential := range snap.GitHubCredentials(account) {
		if !isAppOperation && !credential.CoversAccount {
			continue
		}
		if d.Eligible != nil && !d.Eligible(name) {
			continue
		}
		request.Name = name
		request.Withheld = snap.Withholds(principal, name)
		matchesAll, candidate := true, false
		var candidatePermits, candidateForbids []string
		for _, repository := range ref.Repositories {
			request.Target.Repository = repository
			for _, kind := range [...]string{policy.Automatic, "judge", "person"} {
				request.Decision = kind
				a := permits.Authorize(request)
				if a.Err != nil || len(a.Errors) != 0 {
					evaluationFailed = true
					failures = append(failures, a.Errors...)
				}
				candidate = candidate || a.Kind != ""
				if kind == policy.Automatic {
					matchesAll = matchesAll && a.Kind == policy.Automatic && len(a.Forbids) == 0
					if a.Kind != "" {
						candidatePermits = append(candidatePermits, a.Policies...)
					}
					candidateForbids = append(candidateForbids, a.Forbids...)
				} else if a.Kind != "" {
					higherPermits = append(higherPermits, a.Policies...)
				}
			}
		}
		if candidate {
			forbids = append(forbids, candidateForbids...)
		}
		switch {
		case !matchesAll:
			automaticPermits = append(automaticPermits, candidatePermits...)
		case first.Credential == "":
			first = Choice{Credential: name, AppID: credential.AppID, Account: account, Policies: candidatePermits, RequestType: ref.RequestType}
		default:
			if len(apps) == 0 {
				apps = append(apps, first.Credential)
				winning = first.Policies
			}
			apps = append(apps, name)
			winning = append(winning, candidatePermits...)
		}
	}

	switch {
	case evaluationFailed:
		return ref.refuse("error", failures)
	case len(forbids) != 0:
		return ref.refuse("forbid", forbids)
	case len(apps) != 0:
		ref.Apps = sortedUnique(apps)
		return ref.refuse("several", winning)
	case first.Credential == "":
		automaticPermits = sortedUnique(automaticPermits)
		higherOnly := slices.DeleteFunc(higherPermits, func(id string) bool {
			_, automatic := slices.BinarySearch(automaticPermits, id)
			return automatic
		})
		return ref.refuse("none", higherOnly)
	}

	first.Policies = sortedUnique(first.Policies)
	if action == policy.ActionUse {
		var permissions map[string]string
		if target.GraphQLType != "" {
			var missing []string
			permissions, missing = graphQLPermissions(compiled, first.Policies)
			if len(missing) != 0 {
				return ref.refuse("error", missing)
			}
		} else {
			permissions = make(map[string]string, len(target.RequestType)+1)
			for _, entry := range target.RequestType {
				addPermission(permissions, entry)
			}
		}
		permissions[githubname.MetadataPermission] = "read"
		first.Scope = secrets.GitHubScope{
			Accounts: []string{account}, Repositories: ref.Repositories, Permissions: permissions, Value: githubname.ValueToken,
		}
	}
	return Outcome{Choice: &first, RequestType: ref.RequestType}
}

func (r Refusal) refuse(reason string, policies []string) Outcome {
	r.Reason, r.Policies = reason, sortedUnique(policies)
	return Outcome{Refusal: &r, RequestType: r.RequestType}
}

func sortedUnique(values []string) []string {
	slices.Sort(values)
	return slices.Compact(values)
}

func repositories(input []string) (repos []string, account string) {
	repos = make([]string, len(input))
	valid := len(input) != 0
	for i, entry := range input {
		owner, name, _ := githubname.SplitEntry(entry)
		if !githubname.ValidLogin(owner) || !githubname.ValidRepositoryName(name) {
			valid = false
		}
		owner = strings.ToLower(owner)
		repos[i] = strings.ToLower(entry)
		if i == 0 {
			account = owner
		} else if account != owner {
			valid = false
		}
	}
	if !valid {
		account = ""
	}
	return sortedUnique(repos), account
}

func graphQLPermissions(compiled *cedarpolicy.Compiled, policies []string) (map[string]string, []string) {
	var common, current map[string]string
	var missing []string
	for _, id := range policies {
		annotation, ok := compiled.GitHubPermissions(id)
		if !ok {
			missing = append(missing, id)
			continue
		}
		if common == nil {
			common = make(map[string]string)
			for entry := range strings.SplitSeq(annotation, ",") {
				addPermission(common, entry)
			}
			continue
		}
		if current == nil {
			current = make(map[string]string, len(common))
		}
		for entry := range strings.SplitSeq(annotation, ",") {
			addPermission(current, entry)
		}
		for key, level := range common {
			other := current[key]
			if other == "" {
				delete(common, key)
			} else if githubname.LevelRank(other) < githubname.LevelRank(level) {
				common[key] = other
			}
		}
		clear(current)
	}
	return common, missing
}

func addPermission(permissions map[string]string, entry string) {
	key, level, _ := strings.Cut(entry, ":")
	if githubname.LevelRank(level) > githubname.LevelRank(permissions[key]) {
		permissions[key] = level
	}
}
