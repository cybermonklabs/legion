package policygate

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/ghrequest"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

const requestsRoute = "requests"

type requestProfile struct {
	name, source, appID string
	scope               *policy.GitHubBlock
	rules               proxyrules.Rules
}

type mintAsk struct {
	// The proxy selects the installation slot by account, and the App by source.
	Installation string
	Scope        secrets.GitHubScope
}

type recordingMinter struct{ ask mintAsk }

func (m *recordingMinter) mint(account string, scope *policy.GitHubBlock) {
	m.ask.Scope = secrets.GitHubScope{Value: scope.Value, Permissions: scope.Permissions}
	if scope.Value == githubname.ValueApp {
		return
	}
	m.ask.Installation = requests.GitHubSlot(account)
	if scope.Value == githubname.ValueToken {
		m.ask.Installation = requests.SlotValue
	}
	m.ask.Scope.Accounts = []string{account}
	for _, repo := range scope.Repositories {
		owner, _, _ := githubname.SplitEntry(repo)
		if strings.EqualFold(owner, account) {
			m.ask.Scope.Repositories = append(m.ask.Scope.Repositories, strings.ToLower(repo))
		}
	}
	slices.Sort(m.ask.Scope.Repositories)
	m.ask.Scope.Repositories = slices.Compact(m.ask.Scope.Repositories)
}

// answerStage is what a side's answer says about policy, which is the only thing two refusals
// can agree or differ about. A signing failure after an admission does not take the admission
// back, and a side with no binding to ask about refused nothing.
type answerStage int

const (
	stageRefused   answerStage = iota // the policy refused the case
	stageAdmitted                     // the policy admitted it; the route may still fail to sign
	stageUndecided                    // nothing decided it: ghrequest answered an error
	stageNotAsked                     // no policy was asked: the side has no binding to ask about
)

type routeAnswer struct {
	status            int
	code, reason      string
	credential, appID string
	mint              mintAsk
	stage             answerStage
}

func routeRefusal(status int, code, reason string) routeAnswer {
	return routeAnswer{status: status, code: code, reason: reason}
}

// cedarUndecided is the reason ghrequest gives where no policy decided the case: Decide refuses a
// grant that carries no kind, having evaluated nothing, and Decider.authorize refuses a request
// whose Cedar answer carries an error. That error is not always a broken policy — Answer.Err also
// carries an input the request could not supply, such as policy.ErrNoProjectState — so the stage
// says that nothing decided the case, and no more.
const cedarUndecided = "error"

func cedarRefusal(code string, out ghrequest.Outcome) routeAnswer {
	a := routeRefusal(403, code, out.Refusal.Reason)
	if out.Refusal.Reason == cedarUndecided {
		a.stage = stageUndecided
	}
	return a
}

func (a routeAnswer) String() string {
	if a.status != 200 {
		return strings.TrimSpace(fmt.Sprintf("%d %s %s", a.status, a.code, a.reason))
	}
	scope, _ := json.Marshal(a.mint)
	return fmt.Sprintf("allow %s app %s %s", a.credential, a.appID, scope)
}

// stagesAgree reports whether two refusals say the same thing about policy. An admission does
// not agree with a refusal, in either direction, and nothing agrees with an undecided answer. A
// converted side that was never asked contradicts nothing: only a credential the conversion
// classified as unserved, whose converted row is absent, produces it, and report.go files that
// credential itself, as Unknown or as an expected unserved refusal.
//
// Only an after can carry stageNotAsked: compareAppOperations sets it on the converted answer
// alone, and the legacy side is built by routeRefusal, signingAnswer and validateOperation,
// none of which sets it. The predicate is written to be no wider than that one producer, so a
// later side that did carry it would be reported rather than quietly agreeing with anything.
func stagesAgree(before, after answerStage) bool {
	if after == stageNotAsked {
		return true
	}
	return before == after && before != stageUndecided
}

func (r *Report) compare(route string, c Case, before, after routeAnswer, allowInvalid bool) {
	if reflect.DeepEqual(before, after) {
		return
	}
	if before.status != 200 && after.status != 200 && stagesAgree(before.stage, after.stage) {
		return
	}
	difference := Difference{Gate: route, Case: c, Before: before.String(), After: after.String()}
	if allowInvalid && before.status == 200 && after.status == 403 && after.reason == "invalid-request" {
		difference.Expected, difference.Kind = "invalid GitHub request", InvalidRecordedRequest
		r.ExpectedDifferences = append(r.ExpectedDifferences, difference)
		return
	}
	r.Differences = append(r.Differences, difference)
}

type requestCase struct {
	req              ghrequest.Request
	variant, account string
	body             string
	headers          [][2]string
}

func todayProxyAdmits(profile requestProfile, c requestCase) routeAnswer {
	if profile.scope == nil || profile.appID == "" {
		return routeRefusal(503, "APP_SOURCE_UNSERVED", "")
	}
	path, err := url.PathUnescape(c.req.Path)
	if err != nil {
		path = c.req.Path
	}
	if len(profile.rules.Names) != 0 {
		_, why := proxyrules.Admit(profile.rules, proxyrules.Grant{Secret: profile.name, Placeholder: "request-probe"}, &proxyrules.Request{
			ConnectHost: c.req.Host, ConnectPort: 443, SNI: c.req.Host, HostHeader: c.req.Host, Method: c.req.Method, Path: path, RawPath: c.req.Path, Body: c.body, Headers: c.headers,
		})
		if why != "" {
			return routeRefusal(403, "AIRLOCK_NOT_ALLOWED", why)
		}
	}
	if profile.scope.Value == githubname.ValueApp {
		return routeAnswer{status: 200, credential: profile.source, appID: profile.appID}
	}
	if repositoryPath, ok := strings.CutPrefix(path, "/repos/"); ok {
		pathOwner, _, _ := githubname.SplitEntry(repositoryPath)
		for _, header := range c.headers {
			if !strings.EqualFold(header[0], proxyrules.CipherRepositoryHeader) {
				continue
			}
			headerOwner, _, ok := githubname.SplitEntry(strings.TrimSpace(header[1]))
			if ok && !strings.EqualFold(pathOwner, headerOwner) {
				return routeRefusal(400, "GITHUB_ACCOUNTS_MIXED", "")
			}
		}
	}
	if !slices.ContainsFunc(profile.scope.Accounts, func(a string) bool { return strings.EqualFold(a, c.account) }) {
		return routeRefusal(403, "GITHUB_REPOSITORY_NOT_SERVED", "")
	}
	return routeAnswer{status: 200, credential: profile.source, appID: profile.appID}
}

func newProxyAdmits(profile requestProfile, c requestCase, snap *cedarpolicy.Snapshot, p policy.Requester, groups record.Groups, grant ghrequest.Grant) routeAnswer {
	out := todayProxyAdmits(profile, c)
	if out.status != 200 || profile.scope.Value == githubname.ValueApp {
		return out
	}
	result := ghrequest.Decide(snap, p, groups, grant, c.req)
	if !result.Allowed {
		return cedarRefusal("GITHUB_REQUEST_NOT_ALLOWED", result)
	}
	return out
}

func recordRequestMint(in Inputs, profile requestProfile, c requestCase, answer routeAnswer, newSide bool) routeAnswer {
	if answer.status != 200 {
		return answer
	}
	var m recordingMinter
	m.mint(c.account, profile.scope)
	if newSide && in.changeMint != nil {
		m.ask = in.changeMint(m.ask)
	}
	answer.mint = m.ask
	return answer
}

type requestGrant struct {
	principal policy.Requester
	grant     ghrequest.Grant
}

type reportedGrant struct {
	principal      string
	representative int
}

type grantClass struct {
	identity int
	grant    ghrequest.Grant
}

func compareRequests(ctx context.Context, in Inputs, snapshot *cedarpolicy.Snapshot, principals []policy.Requester, report *Report) error {
	converted := snapshot.Rows()
	rows, ids := convertedRequestProfiles(converted)
	credentials := make(map[string]policyrev.CredentialAttributes, len(converted.Credentials))
	for _, row := range converted.Credentials {
		credentials[row.Name] = row.Attributes
	}
	oldProfiles := legacyAppProfiles(in)
	cache := map[[2]string][]string{}
	groups := in.Groups
	if groups != nil {
		groups = &requestGroupSnapshot{groups: groups, facts: map[[2]string][2]bool{}}
	}
	_, identityClasses := snapshot.Compiled().PrincipalClasses(principals, groups)
	totalProfiles := 0
	for _, name := range slices.Sorted(maps.Keys(oldProfiles)) {
		if err := ctx.Err(); err != nil {
			return err
		}
		secret := oldProfiles[name]
		app := secret.Profile.Source
		if in.controlCredential != "" && app != in.controlCredential {
			continue
		}
		totalProfiles++
		if !in.Served(app) {
			continue
		}
		if secret.Profile.GitHub == nil {
			report.missingPopulation("GitHub scope for profile " + name)
			continue
		}
		before := requestProfile{name: name, source: app, appID: in.AppIDs[app], scope: secret.Profile.GitHub}
		rules, err := todayRules(in, name, secret.Proxy, secret.Profile.Allow)
		if err != nil {
			return err
		}
		before.rules = rules
		after := requestProfile{name: name}
		if row, ok := rows[name]; ok {
			after.source = row.Credential
			if in.Served(row.Credential) {
				after.appID = ids[row.Credential]
			}
			// Read as the load reads a row (policy.DecodeExact): a name it does not know makes
			// the row unreadable there, so a loose read here would compare a scope this broker
			// will never serve. Such a row is reported as a difference, and ends no report.
			unreadable := ""
			if len(row.GitHub) != 0 {
				if err := policy.DecodeExact("github", row.GitHub, &after.scope); err != nil {
					unreadable, after.scope = err.Error(), nil
				}
			}
			var allow []proxyrules.Allow
			if unreadable == "" && len(row.Allow) != 0 {
				if err := policy.DecodeExact("allow", row.Allow, &allow); err != nil {
					unreadable, allow = err.Error(), nil
				}
			}
			if unreadable != "" {
				report.Differences = append(report.Differences, Difference{
					Gate:   requestsRoute,
					Case:   Case{Credential: app, Profile: name, Operation: string(policy.ActionUse), Variant: "profile row"},
					Before: "the profiles file serves it",
					After:  "the converted row cannot be read: " + unreadable,
				})
				continue
			}
			after.rules = convertedRules(in, row, credentials[row.Credential], allow)
		}
		cases := requestCases(ctx, in, before, cache, report)
		if len(cases) == 0 {
			continue
		}
		var grants []reportedGrant
		var reps []requestGrant
		seen := map[grantClass]int{}
		for i, principal := range principals {
			decision, err := legacyDecision(in.Set, secret, principal, decisionLifetime{}, in.JudgeEnabled)
			if err == nil && decision.Kind == "" && decision.MaxSeconds > 0 {
				// A profile can refuse the unsigned default but admit a signed grant at its cap.
				decision, err = legacyDecision(in.Set, secret, principal, decisionLifetime{seconds: decision.MaxSeconds}, in.JudgeEnabled)
			}
			if err != nil {
				return fmt.Errorf("profile %s, requester %s: %w", name, principalLabel(principal), err)
			}
			if decision.Kind == "" {
				continue
			}
			if decision.Kind == "judge" && in.Set.Withholds(principal, name) {
				decision.Kind = "person"
			}
			grant := ghrequest.Grant{Name: name, Kind: decision.Kind, Lifetime: policy.Lifetime{Seconds: decision.Seconds, Session: decision.Session}}
			id := i
			if identityClasses != nil {
				id = identityClasses[i]
			}
			class := grantClass{id, grant}
			index, ok := seen[class]
			g := requestGrant{principal, grant}
			if !ok {
				index = len(reps)
				seen[class] = index
				reps = append(reps, g)
			}
			grants = append(grants, reportedGrant{principal: principalLabel(principal), representative: index})
		}
		if len(grants) == 0 {
			report.missingPopulation("admitted principals for GitHub profile " + name)
			continue
		}
		first := grants[0]
		release := reps[first.representative]
		releaseCase := Case{Profile: name, Credential: app, Principal: first.principal, Variant: "pre-conversion-grant"}
		if in.skipLegacyRelease {
			report.missingPopulation("legacy release answer for pre-conversion grant " + name)
			continue
		}
		prior, err := in.Set.Evaluate(name, release.principal, release.grant.Lifetime)
		if err != nil || prior.Outcome == "" {
			report.missingPopulation(fmt.Sprintf("legacy release answer for pre-conversion grant %s: %v", name, err))
			continue
		}
		current := snapshot.Compiled().Authorize(cedarpolicy.Request{
			Action: policy.ActionUse, Name: name, ResourceType: "Profile", Requester: release.principal, Groups: groups,
			Lifetime: release.grant.Lifetime, Decision: release.grant.Kind, Withheld: snapshot.Withholds(release.principal, name),
		})
		legacyAllowed := prior.Outcome == policy.Automatic || prior.Outcome == policy.Approval
		cedarAllowed := current.Kind == release.grant.Kind && current.Err == nil && len(current.Errors) == 0
		if !legacyAllowed || !cedarAllowed {
			report.Differences = append(report.Differences, Difference{Gate: requestsRoute, Case: releaseCase, Before: prior.Outcome, After: fmt.Sprintf("%s (%v)", current.Kind, current.Err)})
		}
		report.expect(requestsRoute, name, (len(grants)+1)*len(cases))
		if after.scope == nil {
			report.Differences = append(report.Differences, Difference{Gate: requestsRoute, Case: Case{Profile: name, Credential: app}, Before: "served profile", After: "no converted GitHub profile"})
			continue
		}
		answers := make([]routeAnswer, len(reps))
		run, closeWorkers := requestWorkers(reps, answers, min(runtime.GOMAXPROCS(0), len(reps)), func(c requestCase, g requestGrant) routeAnswer {
			return recordRequestMint(in, after, c, newProxyAdmits(after, c, snapshot, g.principal, groups, g.grant), true)
		})
		for _, c := range cases {
			if err := ctx.Err(); err != nil {
				closeWorkers()
				return err
			}
			if in.omitRequestCase != nil && in.omitRequestCase(Case{Profile: name, Credential: app, Request: c.req, Variant: c.variant}) {
				continue
			}
			old := recordRequestMint(in, before, c, todayProxyAdmits(before, c), false)
			run(c)
			for _, g := range grants {
				report.count(requestsRoute, name)
				test := Case{Principal: g.principal, Credential: app, Profile: name, Request: c.req, Variant: c.variant}
				report.compare(requestsRoute, test, old, answers[g.representative], c.variant == "invalid-path")
			}
			report.count(requestsRoute, name)
			test := Case{Principal: first.principal, Credential: app, Profile: name, Request: c.req, Variant: "pre-conversion-grant/" + c.variant}
			report.compare(requestsRoute, test, old, answers[first.representative], c.variant == "invalid-path")
		}
		closeWorkers()
	}
	shownEmpty := in.NoApps && len(in.Sources) == 0
	if totalProfiles == 0 && in.controlCredential == "" && !hasConfiguredAppProfile(in) && !shownEmpty {
		report.missingPopulation("GitHub profiles and access words")
	}
	return nil
}

func hasConfiguredAppProfile(in Inputs) bool {
	for _, name := range in.Profiles.Names() {
		p := in.Profiles.Lookup(name)
		if p != nil && p.GitHub != nil && policy.ActsAsGitHubApp(in.Sources[p.Source].Type()) {
			return true
		}
	}
	return false
}

func requestCases(ctx context.Context, in Inputs, p requestProfile, cache map[[2]string][]string, report *Report) []requestCase {
	// The stand-in host where the local stack names one, so a proxied profile's cases reach a
	// decision instead of stopping at the kind's host check. A production start names none and
	// uses githubname.APIHost, the only host a deployment's rules bind.
	host := cmp.Or(in.RequestHost, githubname.APIHost)
	newRequest := func(method, path string, repos ...string) ghrequest.Request {
		return ghrequest.Request{APIHost: true, Host: host, Method: method, Path: path, Repositories: repos}
	}
	if p.scope.Value == githubname.ValueApp {
		return []requestCase{{req: newRequest("GET", "/app"), variant: "app-value"}}
	}
	repositories := transportRepositories(ctx, in, p, cache, report)
	if len(repositories) == 0 {
		return nil
	}
	repo := repositories[0]
	owner, name, _ := githubname.SplitEntry(repo)
	out := make([]requestCase, 0, len(repositories)+5)
	for _, r := range repositories {
		account, _, _ := githubname.SplitEntry(r)
		out = append(out, requestCase{req: newRequest("GET", "/repos/"+r, r), account: account, variant: "repository"})
	}
	out = append(out, requestCase{req: newRequest("GET", "/orgs/"+owner+"/actions/runners"), account: owner, variant: "owner-only"})
	gql := newRequest("POST", "/graphql", repo)
	gql.GraphQL = &ghrequest.GraphQLOperation{Readable: true, Type: "query", RootFields: []string{"repository"}}
	body, _ := json.Marshal(map[string]string{"query": fmt.Sprintf(`query { repository(owner: %q, name: %q) { id } }`, owner, name)})
	out = append(out, requestCase{req: gql, body: string(body), account: owner, variant: "graphql"})
	other := "gate-other-owner"
	if other == owner {
		other += "-2"
	}
	return append(out,
		requestCase{
			req: newRequest("GET", "/repos/"+repo, repo, other+"/other"), account: owner, variant: "mixed-accounts",
			headers: [][2]string{{proxyrules.CipherRepositoryHeader, other + "/other"}},
		},
		requestCase{req: newRequest("GET", "/repos/"+repo+"/pulls%5C1", repo), account: owner, variant: "invalid-path"},
		requestCase{req: newRequest("GET", "/repos/"+repo+"/pulls/1", repo), account: owner, variant: "readable-path"},
	)
}

func transportRepositories(ctx context.Context, in Inputs, p requestProfile, samples map[[2]string][]string, report *Report) []string {
	if len(p.scope.Repositories) != 0 {
		out := make([]string, 0, len(p.scope.Repositories))
		for _, repo := range p.scope.Repositories {
			out = append(out, strings.ToLower(repo))
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	var out []string
	for _, account := range p.scope.Accounts {
		account = strings.ToLower(account)
		key := [2]string{p.source, account}
		repos, read := samples[key]
		if !read {
			label := fmt.Sprintf("GitHub installation repositories for %s on %s", p.source, account)
			if in.Repositories == nil {
				report.missingPopulation(label + ": no repository reader")
			} else if sample, err := in.Repositories(ctx, p.source, account); err != nil {
				report.missingPopulation(fmt.Sprintf("%s: %v", label, err))
			} else {
				for _, repo := range sample.Names {
					repo = strings.ToLower(repo)
					owner, name, _ := githubname.SplitEntry(repo)
					if owner == account && githubname.ValidRepositoryName(name) {
						repos = append(repos, repo)
					}
				}
				slices.Sort(repos)
				repos = slices.Compact(repos)
				if want := min(2, sample.Total); want <= 0 || len(repos) != want {
					report.missingPopulation(fmt.Sprintf("%s: read %d of the requested %d from %d total repositories", label, len(repos), want, sample.Total))
				}
			}
			report.Sources["GitHub installation repositories"] += Count(len(repos))
			samples[key] = repos
		}
		out = append(out, repos...)
	}
	return out
}

func requestWorkers(grants []requestGrant, answers []routeAnswer, workers int, evaluate func(requestCase, requestGrant) routeAnswer) (func(requestCase), func()) {
	if workers < 2 {
		return func(c requestCase) {
			for i, g := range grants {
				answers[i] = evaluate(c, g)
			}
		}, func() {}
	}
	type job struct {
		c           requestCase
		first, last int
	}
	jobs := make(chan job, workers)
	var pending, pool sync.WaitGroup
	for range workers {
		pool.Go(func() {
			for j := range jobs {
				for i, g := range grants[j.first:j.last] {
					answers[j.first+i] = evaluate(j.c, g)
				}
				pending.Done()
			}
		})
	}
	return func(c requestCase) {
		pending.Add(workers)
		for i := range workers {
			jobs <- job{c, i * len(grants) / workers, (i + 1) * len(grants) / workers}
		}
		pending.Wait()
	}, func() { close(jobs); pool.Wait() }
}

type requestGroupSnapshot struct {
	mu     sync.Mutex
	groups record.Groups
	facts  map[[2]string][2]bool
}

func (g *requestGroupSnapshot) Membership(group, login string) (bool, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	key := [2]string{group, login}
	if f, ok := g.facts[key]; ok {
		return f[0], f[1]
	}
	member, fresh := g.groups.Membership(group, login)
	g.facts[key] = [2]bool{member, fresh}
	return member, fresh
}
