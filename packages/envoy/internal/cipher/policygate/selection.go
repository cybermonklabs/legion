package policygate

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/appops"
	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/ghreqtype"
	"github.com/sjawhar/envoy/internal/cipher/ghselect"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

const selectionHost = githubname.APIHost

type selectionAnswer struct {
	credential, appID, reason string
	apps                      []string
	permissions               map[string]string
}

func selectionResult(out ghselect.Outcome) selectionAnswer {
	switch {
	case out.Choice != nil:
		return selectionAnswer{credential: out.Choice.Credential, appID: out.Choice.AppID, permissions: out.Choice.Scope.Permissions}
	case out.Fixed != nil:
		return selectionAnswer{reason: out.Fixed.Reason}
	default:
		return selectionAnswer{reason: out.Refusal.Reason, apps: out.Refusal.Apps}
	}
}

func compareSelectionAnswers(report *Report, c Case, before, after selectionAnswer) {
	c.Before, c.After = cmp.Or(before.credential, before.reason, "none"), cmp.Or(after.credential, after.reason, "none")
	if len(before.apps) > 1 {
		c.Apps = before.apps
		report.Multiple = append(report.Multiple, c)
	}
	changed := before.credential != after.credential || before.appID != after.appID || after.reason == "error" || !slices.Equal(before.apps, after.apps)
	for _, reason := range [...]string{"binding-mismatch", policy.ReasonRestrictedMember} {
		changed = changed || (before.reason == reason) != (after.reason == reason)
	}
	if before.credential != "" && before.credential == after.credential {
		if before.appID != after.appID {
			c.Before += " (App " + before.appID + ")"
			c.After += " (App " + after.appID + ")"
		}
		if before.permissions != nil && !maps.Equal(before.permissions, after.permissions) {
			changed = true
			c.Before += fmt.Sprintf(" %v", before.permissions)
			c.After += fmt.Sprintf(" %v", after.permissions)
		}
	}
	if changed {
		if len(c.Apps) == 0 {
			c.Apps = after.apps
		}
		report.Differences = append(report.Differences, Difference{Gate: "selection", Case: c, Before: c.Before, After: c.After})
	}
}

func compareSelection(ctx context.Context, in Inputs, snapshot *cedarpolicy.Snapshot, principals []policy.Requester, report *Report) error {
	if report.Sources == nil {
		report.Sources = make(map[string]Count)
	}
	appIDs := map[string]string{}
	for name, source := range in.Sources {
		if !policy.ActsAsGitHubApp(source.Type()) || !in.Served(name) {
			continue
		}
		value, _ := policy.TrimLineEnding(in.Values[name])
		parsed, err := secrets.ParseValue(source.Type(), value)
		if err != nil {
			return fmt.Errorf("selection: read App ID for %s: %w", name, err)
		}
		appIDs[name] = cmp.Or(parsed.GitHubApp.AppID, parsed.GitHubAppKMS.AppID)
	}
	decider := ghselect.Decider{Eligible: in.Served}
	if err := compareOperationSelection(ctx, in, snapshot, decider, appIDs, report); err != nil {
		return err
	}
	return compareTransportSelection(ctx, in, snapshot, decider, appIDs, principals, report)
}

func compareOperationSelection(ctx context.Context, in Inputs, snapshot *cedarpolicy.Snapshot, decider ghselect.Decider, appIDs map[string]string, report *Report) error {
	if len(in.Legacy.AppOperations) == 0 {
		return nil
	}
	profiles := map[string]string{}
	for _, p := range snapshot.Rows().Profiles {
		profiles[p.Name] = p.Credential
	}
	accounts := map[string]bool{}
	for _, list := range in.APIAccounts {
		for _, account := range list {
			accounts[account] = true
		}
	}
	outsider := "google:selection-outsider@example.invalid"
	for i := 1; accounts[outsider]; i++ {
		outsider = "google:selection-outsider" + strconv.Itoa(i) + "@example.invalid"
	}
	for _, caller := range slices.Sorted(maps.Keys(in.Legacy.AppOperations)) {
		binding := in.Legacy.AppOperations[caller]
		allowed := api.AppOperationsOf(caller)
		profile := binding.Source + ".app-operations." + caller
		for _, account := range append(slices.Clone(in.APIAccounts[caller]), outsider) {
			patterns := in.Legacy.Repositories[account]
			for _, operation := range appops.All {
				variants := []repositoryCase{{}}
				if operation == wire.AppOperationGetRepositoryInstallation {
					variants = operationRepositories(patterns)
				}
				for _, variant := range variants {
					if err := ctx.Err(); err != nil {
						return err
					}
					owner, repo, _ := githubname.SplitEntry(variant.repository)
					call, err := appops.CallOf(selectionOperationBody(operation, owner, repo))
					if err != nil {
						return fmt.Errorf("selection: %s fixture: %w", operation, err)
					}
					c := Case{Principal: account, Credential: binding.Source, Repository: call.Repository, Operation: call.Operation, Variant: variant.kind}
					if call.Repository == "" {
						c.Profile = profile
					}
					var before, after selectionAnswer
					if !slices.Contains(allowed, call.Operation) {
						c.Variant = "outside-operation"
					} else {
						accountAllowed := account != outsider && (call.Repository == "" || len(patterns) == 0 || appops.InRepositories(patterns, call.Repository))
						if account == outsider {
							c.Variant = "outside-account"
						}
						if id := appIDs[binding.Source]; accountAllowed && id != "" {
							if id == binding.AppID {
								before = selectionAnswer{credential: binding.Source, appID: id}
							} else {
								before.reason = "binding-mismatch"
							}
						}
						requester := policy.Requester{Holder: account}
						if call.Repository != "" {
							after = selectionResult(decider.DecideAppOperation(snapshot, requester, in.Groups, call.Operation, call.Repository))
						} else if app := profiles[profile]; app != "" && in.Served(app) {
							decision, err := snapshot.Decide(policy.ActionAppOperation, profile, requester, policy.Lifetime{}, policy.Target{Operation: call.Operation}, false, in.Groups)
							switch {
							case err != nil:
								after.reason = "error"
							case decision.Outcome == policy.Automatic:
								for name, id := range snapshot.GitHubCredentials("") {
									if name == app {
										after = selectionAnswer{credential: name, appID: id}
										break
									}
								}
							}
						}
						if accountAllowed && after.credential == "" && after.reason != "error" && after.reason != "several" && profiles[profile+".mismatch"] == binding.Source && in.Served(binding.Source) {
							after.reason = "binding-mismatch"
						}
					}
					report.Sources["App operation cases"]++
					compareSelectionAnswers(report, c, before, after)
				}
			}
		}
	}
	return nil
}

func selectionOperationBody(operation, owner, repo string) wire.AppOperationRequest {
	body := wire.AppOperationRequest{Operation: operation}
	switch operation {
	case wire.AppOperationListInstallations:
		body.Page, body.PerPage = 1, 10
	case wire.AppOperationGetInstallation:
		body.InstallationID = 12345
	case wire.AppOperationGetRepositoryInstallation:
		body.Owner, body.Repo = owner, repo
	case wire.AppOperationListHookDeliveries:
		body.PerPage = 10
	case wire.AppOperationGetHookDelivery, wire.AppOperationRedeliverHookDelivery:
		body.DeliveryID = 12345
	}
	return body
}

type repositoryCase struct{ repository, kind string }

func operationRepositories(patterns []string) []repositoryCase {
	if len(patterns) == 0 {
		return []repositoryCase{{repository: "acme/widgets"}, {repository: "other/tools"}}
	}
	var out []repositoryCase
	owners := map[string]bool{}
	for _, pattern := range patterns {
		pattern = strings.ToLower(pattern)
		owner, _, _ := githubname.SplitEntry(pattern)
		owners[owner] = true
		if strings.HasSuffix(pattern, "/*") {
			out = append(out, repositoryCase{repository: freshSelectionName(githubname.Entry(owner, "widgets"), func(name string) bool { return slices.Contains(patterns, name) })})
			continue
		}
		out = append(out, repositoryCase{repository: pattern})
		if !slices.ContainsFunc(patterns, func(p string) bool { return strings.EqualFold(p, githubname.Entry(owner, "*")) }) {
			out = append(out, repositoryCase{freshSelectionName(githubname.Entry(owner, "outside-probe"), func(name string) bool { return appops.InRepositories(patterns, name) }), "outside-repository"})
		}
	}
	owner := freshSelectionName("outside-owner", func(name string) bool { return owners[name] })
	return append(out, repositoryCase{githubname.Entry(owner, "widgets"), "outside-owner"})
}

func freshSelectionName(base string, used func(string) bool) string {
	name := base
	for i := 1; used(name); i++ {
		name = base + "-" + strconv.Itoa(i)
	}
	return name
}

type selectionProfile struct {
	secret policy.Secret
	rules  proxyrules.Rules
}

func compareTransportSelection(ctx context.Context, in Inputs, snapshot *cedarpolicy.Snapshot, decider ghselect.Decider, appIDs map[string]string, principals []policy.Requester, report *Report) error {
	var profiles []selectionProfile
	appliedRules, fileRules := in.Set.ProxyRules(), in.Profiles.FileRules()
	for _, name := range slices.Sorted(maps.Keys(in.Set.Secrets)) {
		s := in.Set.Secrets[name]
		p := s.Profile
		if p == nil || p.GitHub == nil || p.GitHub.Value == githubname.ValueApp || appIDs[p.Source] == "" {
			continue
		}
		entry := selectionProfile{secret: s}
		if s.Proxy != "" {
			kind := appliedRules.Kind(s.Proxy)
			if kind == nil {
				kind = fileRules.Kind(s.Proxy)
			}
			if kind == nil {
				return fmt.Errorf("selection: profile %s has no proxy kind %s", name, s.Proxy)
			}
			entry.rules.Names = []proxyrules.Binding{{Name: name, Inline: kind, Allow: p.Allow}}
		}
		profiles = append(profiles, entry)
	}
	if len(profiles) == 0 {
		return nil
	}

	decisions := make([][]policy.Decision, len(principals))
	for i, principal := range principals {
		decisions[i] = make([]policy.Decision, len(profiles))
		for j, p := range profiles {
			d, err := in.Set.Evaluate(p.secret.Name, principal)
			if err != nil {
				return fmt.Errorf("selection: %s for %s: %w", p.secret.Name, principalLabel(principal), err)
			}
			decisions[i][j] = d
		}
	}

	type requestKey struct{ repository, host, method, path, graphql string }
	seen := map[requestKey]bool{}
	samples := map[[2]string][]string{}
	endpoints := ghreqtype.Endpoints()
	matching := make([]int, 0, len(profiles))
	for profileIndex, p := range profiles {
		profile := p.secret.Profile
		repos := transportRepositories(ctx, in, p, samples, report)
		hosts := selectionHosts(p)
		for _, repository := range repos {
			owner, repo, _ := githubname.SplitEntry(repository.repository)
			visit := func(host, method, path, kind string, op *ghselect.GraphQLOperation, permissions ghreqtype.RequestType) error {
				if err := ctx.Err(); err != nil {
					return err
				}
				key := requestKey{repository.repository, host, method, path, ""}
				if op != nil {
					key.graphql = op.Type
				}
				if seen[key] {
					return nil
				}
				seen[key] = true
				req := ghselect.Request{Repositories: []string{repository.repository}, Resolved: true, Host: host, Method: method, Path: path, GraphQL: op}
				matching = matching[:0]
				for j, candidate := range profiles {
					if profileAdmitsTransport(candidate, req, owner, permissions) {
						matching = append(matching, j)
					}
				}
				for i, principal := range principals {
					before := legacyTransportSelection(in, principal, profiles, matching, decisions[i], appIDs, op != nil)
					after := selectionResult(decider.Decide(snapshot, principal, in.Groups, req))
					c := Case{Principal: principalLabel(principal), Credential: profile.Source, Profile: profile.Name, Repository: repository.repository, Request: req, Variant: cmp.Or(repository.kind, kind)}
					if c.Variant == "" && before.credential == "" && len(before.apps) == 0 && decisions[i][profileIndex].Outcome == policy.Deny {
						c.Variant = "outside-principal"
					}
					report.Sources["GitHub transport cases"]++
					compareSelectionAnswers(report, c, before, after)
				}
				return nil
			}
			for _, endpoint := range endpoints {
				distance := permissionDistance(profile.GitHub.Permissions, endpoint.RequestType)
				if distance < 0 || distance > 1 {
					continue
				}
				path := materializeEndpoint(endpoint.Template, owner, repo, "12345")
				actual, ok := ghreqtype.Match(endpoint.Method, path)
				if !ok || actual.Template != endpoint.Template {
					return fmt.Errorf("selection: %s %s materialized as %s, matched %q", endpoint.Method, endpoint.Template, path, actual.Template)
				}
				for _, host := range hosts {
					kind := "higher-permission"
					if distance == 0 {
						kind = proxyBoundary(p, host, endpoint.Method, path)
					}
					if err := visit(host, endpoint.Method, path, kind, nil, actual.RequestType); err != nil {
						return err
					}
				}
			}
			for _, op := range []*ghselect.GraphQLOperation{{Operations: 1, Type: "query", RootFields: []string{"repository"}}, {Operations: 1, Type: "mutation", RootFields: []string{"updatePullRequest"}}} {
				for _, host := range hosts {
					if err := visit(host, "POST", "/graphql", proxyBoundary(p, host, "POST", "/graphql"), op, nil); err != nil {
						return err
					}
				}
			}
		}
	}
	return ctx.Err()
}

func transportRepositories(ctx context.Context, in Inputs, entry selectionProfile, samples map[[2]string][]string, report *Report) []repositoryCase {
	p := entry.secret.Profile
	var out []repositoryCase
	if len(p.GitHub.Repositories) != 0 {
		for _, repository := range p.GitHub.Repositories {
			repository = strings.ToLower(repository)
			owner, _, _ := githubname.SplitEntry(repository)
			out = append(out, repositoryCase{repository: repository}, repositoryCase{freshSelectionName(githubname.Entry(owner, "outside-probe"), func(name string) bool { return slices.Contains(p.GitHub.Repositories, name) }), "outside-repository"})
		}
	} else {
		for _, owner := range p.GitHub.Accounts {
			key := [2]string{p.Source, owner}
			repos, read := samples[key]
			if !read {
				if in.Repositories != nil {
					values, err := in.Repositories(ctx, p.Source, owner)
					if err == nil {
						for _, value := range values {
							value = strings.ToLower(value)
							a, name, _ := githubname.SplitEntry(value)
							if a == owner && githubname.ValidRepositoryName(name) {
								repos = append(repos, value)
							}
						}
					}
				}
				slices.Sort(repos)
				repos = slices.Compact(repos)
				if len(repos) < 2 {
					report.Unknown = append(report.Unknown, "GitHub installation repositories for "+p.Source+" on "+owner)
				} else {
					repos = repos[:2]
				}
				report.Sources["GitHub installation repositories"] += Count(len(repos))
				samples[key] = repos
			}
			for _, repository := range repos {
				out = append(out, repositoryCase{repository: repository})
			}
		}
	}
	owner := freshSelectionName("outside-owner", func(owner string) bool { return slices.Contains(in.Sources[p.Source].GitHubOwnerLogins(), owner) })
	return append(out, repositoryCase{githubname.Entry(owner, "widgets"), "outside-owner"})
}

func selectionHosts(p selectionProfile) []string {
	if len(p.rules.Names) == 0 {
		return []string{selectionHost}
	}
	b := p.rules.Names[0]
	hosts := []string{selectionHost}
	for _, host := range b.Inline.Hosts {
		hosts = append(hosts, strings.ToLower(strings.Replace(host, "*.", "probe.", 1)))
	}
	for _, row := range b.Allow {
		if row.Host != "" {
			hosts = append(hosts, strings.ToLower(row.Host))
		}
	}
	hosts = append(hosts, freshSelectionName("outside.probe", func(host string) bool { return proxyrules.HostBound(b.Inline.Hosts, host) }))
	slices.Sort(hosts)
	return slices.Compact(hosts)
}

func proxyBoundary(p selectionProfile, host, method, path string) string {
	if len(p.rules.Names) == 0 {
		return ""
	}
	b := p.rules.Names[0]
	if !proxyrules.HostBound(b.Inline.Hosts, host) {
		return "outside-kind-host"
	}
	r := &proxyrules.Request{Method: method, Path: path, RawPath: path}
	for _, layer := range [...]struct {
		name string
		rows []proxyrules.Allow
	}{{"kind", b.Inline.Allow}, {"profile", b.Allow}} {
		if layer.rows == nil {
			continue
		}
		if boundary := allowBoundary(layer.rows, host, r); boundary != "" {
			return "outside-" + layer.name + "-" + boundary
		}
	}
	return ""
}

func allowBoundary(rows []proxyrules.Allow, host string, r *proxyrules.Request) string {
	outside := "host"
	for _, row := range rows {
		if row.Host != "" && !strings.EqualFold(row.Host, host) {
			continue
		}
		if outside == "host" {
			outside = "method"
		}
		if row.Method != r.Method {
			continue
		}
		if proxyrules.PathUnder(row.PathPrefix, r) {
			return ""
		}
		outside = "path"
	}
	return outside
}

func profileAdmitsTransport(p selectionProfile, req ghselect.Request, owner string, needed ghreqtype.RequestType) bool {
	g := p.secret.Profile.GitHub
	if !slices.Contains(g.Accounts, owner) || (len(g.Repositories) != 0 && !slices.Contains(g.Repositories, req.Repositories[0])) || permissionDistance(g.Permissions, needed) != 0 {
		return false
	}
	if len(p.rules.Names) == 0 {
		return true
	}
	kind, _ := proxyrules.Admit(p.rules, proxyrules.Grant{Secret: p.secret.Name, Placeholder: "selection-probe"}, &proxyrules.Request{
		ConnectHost: req.Host, ConnectPort: 443, SNI: req.Host, HostHeader: req.Host, Method: req.Method, Path: req.Path, RawPath: req.Path,
	})
	return kind != nil
}

func permissionDistance(allowed map[string]string, needed ghreqtype.RequestType) int {
	distance := 0
	for _, entry := range needed {
		permission, level, _ := strings.Cut(entry, ":")
		rank := githubname.LevelRank(allowed[permission])
		if rank == 0 {
			return -1
		}
		distance = max(distance, githubname.LevelRank(level)-rank)
	}
	return distance
}

func legacyTransportSelection(in Inputs, principal policy.Requester, profiles []selectionProfile, matching []int, decisions []policy.Decision, appIDs map[string]string, graphql bool) selectionAnswer {
	if principal.Restricted {
		return selectionAnswer{reason: policy.ReasonRestrictedMember}
	}
	var first string
	var apps []string
	var permissions map[string]string
	for _, i := range matching {
		p := profiles[i].secret
		decision := decisions[i]
		if decision.Outcome == policy.Deny {
			continue
		}
		app := p.Profile.Source
		source := in.Sources[app]
		serviceOwned := source.Owner != policy.OwnerShared && !policy.ValidPersonOwner(source.Owner) && !policy.ValidGroupOwner(source.Owner)
		if in.Set.Withholds(principal, p.Name) || (!serviceOwned && (source.Admin || source.Tier == policy.TierHuman)) {
			return selectionAnswer{reason: "forbid"}
		}
		if decision.Outcome != policy.Automatic || p.PersonApprovesEveryRelease() {
			continue
		}
		switch {
		case first == "":
			first = app
			if graphql {
				permissions = maps.Clone(p.Profile.GitHub.Permissions)
			}
		case first == app:
			for key, level := range permissions {
				other := p.Profile.GitHub.Permissions[key]
				if other == "" {
					delete(permissions, key)
				} else if githubname.LevelRank(other) < githubname.LevelRank(level) {
					permissions[key] = other
				}
			}
		case !slices.Contains(apps, app):
			if len(apps) == 0 {
				apps = append(apps, first)
			}
			apps = append(apps, app)
		}
	}
	if len(apps) > 0 {
		slices.Sort(apps)
		return selectionAnswer{reason: "several", apps: apps}
	}
	if permissions != nil {
		permissions[githubname.MetadataPermission] = "read"
	}
	return selectionAnswer{credential: first, appID: appIDs[first], permissions: permissions}
}

func materializeEndpoint(template, owner, repository, id string) string {
	var path strings.Builder
	path.Grow(len(template))
	for {
		prefix, rest, slot := strings.Cut(template, "{")
		path.WriteString(prefix)
		if !slot {
			return path.String()
		}
		name, rest, closed := strings.Cut(rest, "}")
		if !closed {
			return path.String() + "{" + name
		}
		template = rest
		switch {
		case name == "id", name == "number", name == "run_attempt", strings.HasSuffix(name, "_id"), strings.HasSuffix(name, "_number"):
			path.WriteString(id)
		case name == "owner", name == "org", name == "username", name == "enterprise":
			path.WriteString(owner)
		case name == "repo":
			path.WriteString(repository)
		case name == "ref", name == "branch", name == "tag":
			path.WriteString("main")
		case name == "basehead":
			path.WriteString("main...feature")
		case name == "path":
			path.WriteString("docs/README.md")
		case name == "dir":
			path.WriteString("docs")
		case name == "environment_name":
			path.WriteString("prod")
		default:
			path.WriteString("v1")
		}
	}
}
