package policygate

import (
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
		difference.Expected = "invalid GitHub request"
		r.ExpectedDifferences = append(r.ExpectedDifferences, difference)
		return
	}
	r.Differences = append(r.Differences, difference)
}

type requestCase struct {
	req              ghrequest.Request
	variant, account string
	body             string
	query            string // the raw query, which no report prints: a row may ask for an exact one
	headers          [][2]string
	row              string // the allow row that the case is written to meet, if it is
}

func todayProxyAdmits(profile requestProfile, c requestCase) routeAnswer {
	if profile.scope == nil || profile.appID == "" {
		return routeRefusal(503, "APP_SOURCE_UNSERVED", "")
	}
	path, err := url.PathUnescape(c.req.Path)
	if err != nil {
		path = c.req.Path
	}
	if why := proxyRefusal(profile, c, path); why != "" {
		return routeRefusal(403, "AIRLOCK_NOT_ALLOWED", why)
	}
	if profile.scope.Value == githubname.ValueApp {
		return routeAnswer{status: 200, credential: profile.source, appID: profile.appID}
	}
	names := accountsNamed(c, path)
	for _, name := range names {
		if name != names[0] {
			return routeRefusal(400, "GITHUB_ACCOUNTS_MIXED", "")
		}
	}
	account := c.account
	// The proxy picks one of a grant's installations by the account a request names. A grant of one token
	// has nothing to pick, so there the names choose nothing.
	if profile.scope.Value == githubname.ValueInstallations {
		if len(names) == 0 {
			return routeRefusal(400, "GITHUB_ACCOUNT_UNNAMED", "")
		}
		account = names[0]
	}
	if !profile.serves(account) {
		return routeRefusal(403, "GITHUB_REPOSITORY_NOT_SERVED", "")
	}
	return routeAnswer{status: 200, credential: profile.source, appID: profile.appID}
}

// proxyRefusal is why the proxy rules of profile refuse c, whose decoded path is path, and "" where they do not.
func proxyRefusal(profile requestProfile, c requestCase, path string) string {
	if len(profile.rules.Names) == 0 {
		return ""
	}
	_, why := proxyrules.Admit(profile.rules, proxyrules.Grant{Secret: profile.name, Placeholder: "request-probe"}, &proxyrules.Request{
		ConnectHost: c.req.Host, ConnectPort: 443, SNI: c.req.Host, HostHeader: c.req.Host, Method: c.req.Method, Path: path, RawPath: c.req.Path, Query: c.query, Body: c.body, Headers: c.headers,
	})
	return why
}

func (p requestProfile) serves(account string) bool {
	return p.scope != nil && slices.ContainsFunc(p.scope.Accounts, func(a string) bool { return strings.EqualFold(a, account) })
}

func newProxyAdmits(profile requestProfile, c requestCase, snap *cedarpolicy.Snapshot, p policy.Requester, groups record.Groups, grant ghrequest.Grant, decider ghrequest.Decider) routeAnswer {
	out := todayProxyAdmits(profile, c)
	if out.status != 200 || profile.scope.Value == githubname.ValueApp {
		return out
	}
	result := decider.Decide(snap, p, groups, grant, c.req)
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
	sort           string // principalSort
	representative int
	variant        string // how the variants of its cases start: how it differs from the grant of today's settings
}

type grantClass struct {
	identity int
	grant    ghrequest.Grant
}

// cedarQuestions is the repositories that the converted policy was asked about for one case, each in lower
// case, and "" for a question that names none. Several workers ask at once.
type cedarQuestions struct {
	mu    sync.Mutex
	asked map[string]bool
}

func (q *cedarQuestions) add(repository string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.asked == nil {
		q.asked = map[string]bool{}
	}
	q.asked[repository] = true
}

// take reports whether every one of repositories was asked about, and starts again with none.
func (q *cedarQuestions) take(repositories []string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	asked := q.asked
	q.asked = nil
	if len(repositories) == 0 {
		return asked[""]
	}
	return !slices.ContainsFunc(repositories, func(r string) bool { return !asked[strings.ToLower(r)] })
}

// requestSides is one profile as each side holds a request to it, and the requests to compare.
type requestSides struct {
	before, after requestProfile
	cases         []requestCase
}

// requestComparison is what the comparison of requests reads for every profile.
type requestComparison struct {
	in          Inputs
	snapshot    *cedarpolicy.Snapshot
	groups      record.Groups
	rows        map[string]policyrev.ProfileRow
	appIDs      map[string]string
	credentials map[string]policyrev.CredentialAttributes
	samples     map[[2]string][]string
}

func newRequestComparison(in Inputs, snapshot *cedarpolicy.Snapshot) *requestComparison {
	converted := snapshot.Rows()
	q := &requestComparison{in: in, snapshot: snapshot, groups: in.Groups, credentials: make(map[string]policyrev.CredentialAttributes, len(converted.Credentials)), samples: map[[2]string][]string{}}
	q.rows, q.appIDs = convertedRequestProfiles(converted)
	for _, row := range converted.Credentials {
		q.credentials[row.Name] = row.Attributes
	}
	if q.groups != nil {
		q.groups = &requestGroupSnapshot{groups: q.groups, facts: map[[2]string][2]bool{}}
	}
	return q
}

// sides is the profile that secret is served as today. It is false where there is nothing to compare, and
// report then says why.
func (q *requestComparison) sides(ctx context.Context, secret policy.Secret, report *Report) (requestSides, bool, error) {
	name, app := secret.Name, secret.Profile.Source
	if secret.Profile.GitHub == nil {
		report.missingPopulation("GitHub scope for profile " + name)
		return requestSides{}, false, nil
	}
	rules, err := todayRules(q.in, name, secret.Proxy, secret.Profile.Allow)
	if err != nil {
		return requestSides{}, false, err
	}
	s := requestSides{before: requestProfile{name: name, source: app, appID: q.in.AppIDs[app], scope: secret.Profile.GitHub, rules: rules}, after: requestProfile{name: name}}
	if row, ok := q.rows[name]; ok {
		s.after.source = row.Credential
		if q.in.Served(row.Credential) {
			s.after.appID = q.appIDs[row.Credential]
		}
		if len(row.GitHub) != 0 {
			if err := json.Unmarshal(row.GitHub, &s.after.scope); err != nil {
				return requestSides{}, false, fmt.Errorf("profile %s GitHub scope: %w", name, err)
			}
		}
		var allow []proxyrules.Allow
		if len(row.Allow) != 0 {
			if err := json.Unmarshal(row.Allow, &allow); err != nil {
				return requestSides{}, false, fmt.Errorf("profile %s proxy rules: %w", name, err)
			}
		}
		s.after.rules = convertedRules(q.in, row, q.credentials[row.Credential], allow)
	}
	s.cases = requestCases(ctx, q.in, s.before, s.after, q.samples, report)
	if len(s.cases) == 0 {
		report.missingPopulation("requests for GitHub profile " + name)
	}
	return s, len(s.cases) != 0, nil
}

func (q *requestComparison) today(s requestSides, c requestCase) routeAnswer {
	return recordRequestMint(q.in, s.before, c, todayProxyAdmits(s.before, c), false)
}

func (q *requestComparison) converted(s requestSides, c requestCase, g requestGrant, decider ghrequest.Decider) routeAnswer {
	return recordRequestMint(q.in, s.after, c, newProxyAdmits(s.after, c, q.snapshot, g.principal, q.groups, g.grant, decider), true)
}

func compareRequests(ctx context.Context, in Inputs, snapshot *cedarpolicy.Snapshot, principals []policy.Requester, report *Report) error {
	q := newRequestComparison(in, snapshot)
	held, err := q.heldGrants(ctx, report)
	if err != nil {
		return err
	}
	oldProfiles := legacyAppProfiles(in)
	_, identityClasses := snapshot.Compiled().PrincipalClasses(principals, q.groups)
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
		sides, ok, err := q.sides(ctx, secret, report)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		grants, reps, err := requestGrants(in, snapshot, secret, principals, identityClasses)
		if err != nil {
			return err
		}
		if len(grants) == 0 {
			report.missingPopulation("admitted principals for GitHub profile " + name)
			continue
		}
		report.expect(requestsRoute, name, len(grants)*len(sides.cases))
		if sides.after.scope == nil {
			report.Differences = append(report.Differences, Difference{Gate: requestsRoute, Case: Case{Profile: name, Credential: app}, Before: "served profile", After: "no converted GitHub profile"})
			continue
		}
		if err := q.compare(ctx, sides, grants, reps, report); err != nil {
			return err
		}
		if err := q.compareHeldRequests(ctx, sides, held[name], report); err != nil {
			return err
		}
	}
	if totalProfiles == 0 && in.controlCredential == "" && !hasConfiguredAppProfile(in) {
		report.missingPopulation("GitHub profiles and access words")
	}
	return nil
}

// requestGrants is the grant that today's policy gives each principal for secret, under each setting of
// the judge, and one more for the first principal who gets one while withholding the name. A person's
// grant and a judge's can meet different forbids, and a withheld name is a person's to give also where the
// App is otherwise served at once. A principal whose session does not name the App's private project is asked
// as if it did: otherwise only a recorded session could get a grant of it, and the result would say that
// there is one. Principals whom no policy tells apart share a representative in reps.
func requestGrants(in Inputs, snapshot *cedarpolicy.Snapshot, secret policy.Secret, principals []policy.Requester, identityClasses []int) (grants []reportedGrant, reps []requestGrant, err error) {
	seen := map[grantClass]int{}
	add := func(principal policy.Requester, identity int, grant ghrequest.Grant, variant string) {
		class := grantClass{identity, grant}
		index, ok := seen[class]
		if !ok {
			index = len(reps)
			seen[class] = index
			reps = append(reps, requestGrant{principal, grant})
		}
		grants = append(grants, reportedGrant{principal: principalLabel(principal), sort: principalSort(principal), representative: index, variant: variant})
	}
	ways := judgeWays(in, snapshot, secret.Name)
	for i, principal := range principals {
		identity := i
		if identityClasses != nil {
			identity = identityClasses[i]
		}
		asks := inOwnProject(principal, secret)
		if len(asks.Projects) != len(principal.Projects) {
			identity = -2 - identity // Principals of one class stay alike when each is given the same project.
		}
		var given []ghrequest.Grant
		for _, way := range ways {
			grant, ok, err := admittedGrant(in, secret, asks, way.judge)
			if err != nil {
				return nil, nil, err
			}
			if !ok || slices.Contains(given, grant) {
				continue
			}
			given = append(given, grant)
			add(asks, identity, grant, way.variant)
		}
	}
	for _, principal := range principals {
		if principal.Restricted || in.Set.Withholds(principal, secret.Name) {
			continue
		}
		principal = inOwnProject(principal, secret)
		principal.Withheld = append(slices.Clone(principal.Withheld), secret.Name)
		grant, ok, err := admittedGrant(in, secret, principal, in.JudgeEnabled)
		if err != nil {
			return nil, nil, err
		}
		if ok {
			add(principal, -1, grant, withheldVariant(true))
			break
		}
	}
	return grants, reps, nil
}

// inOwnProject is r with secret's project given to its session, where that project is private and it is not.
func inOwnProject(r policy.Requester, secret policy.Secret) policy.Requester {
	if secret.Project == "" || r.ProjectStates[secret.Project] != policy.ProjectPrivate || slices.Contains(r.Projects, secret.Project) {
		return r
	}
	return inProjects(r, []string{secret.Project}, policy.ProjectPrivate, true)
}

// admittedGrant is the grant that today's policy gives principal for secret, and false for none.
func admittedGrant(in Inputs, secret policy.Secret, principal policy.Requester, judge bool) (ghrequest.Grant, bool, error) {
	decision, err := legacyDecision(in.Set, secret, principal, decisionLifetime{}, judge)
	if err == nil && decision.Kind == "" && decision.MaxSeconds > 0 {
		// A profile can refuse the unsigned default but admit a signed grant at its cap.
		decision, err = legacyDecision(in.Set, secret, principal, decisionLifetime{seconds: decision.MaxSeconds}, judge)
	}
	if err != nil {
		return ghrequest.Grant{}, false, fmt.Errorf("profile %s, asked by %s: %w", secret.Name, principalSort(principal), err)
	}
	if decision.Kind == "judge" && in.Set.Withholds(principal, secret.Name) {
		decision.Kind = "person"
	}
	return ghrequest.Grant{Name: secret.Name, Kind: decision.Kind, Lifetime: policy.Lifetime{Seconds: decision.Seconds, Session: decision.Session}}, decision.Kind != "", nil
}

// compare asks both sides for each case. Two equal refusals say nothing of the converted policy, so the
// profile is unknown where a request that today's side admits did not reach that policy for each
// repository it names, where today's side refuses the request an allow row was written for, and where it
// admits no request at all.
func (q *requestComparison) compare(ctx context.Context, sides requestSides, grants []reportedGrant, reps []requestGrant, report *Report) error {
	name, app := sides.before.name, sides.before.source
	var questions cedarQuestions
	answers := make([]routeAnswer, len(reps))
	run, closeWorkers := requestWorkers(reps, answers, min(runtime.GOMAXPROCS(0), len(reps)), func(c requestCase, g requestGrant) routeAnswer {
		return q.converted(sides, c, g, ghrequest.Decider{AfterAnswer: questions.add})
	})
	defer closeWorkers()
	// The App's own value signs no request, so none of it reaches a policy; compareDecisions holds its release.
	exercised := sides.before.scope.Value == githubname.ValueApp
	for _, c := range sides.cases {
		if err := ctx.Err(); err != nil {
			return err
		}
		if q.in.omitRequestCase != nil && q.in.omitRequestCase(Case{Profile: name, Credential: app, Request: c.req, Variant: c.variant}) {
			continue
		}
		old := q.today(sides, c)
		run(c)
		reached, found := questions.take(c.req.Repositories), len(report.Differences)
		for _, g := range grants {
			report.count(requestsRoute, name)
			test := Case{Principal: g.principal, sort: g.sort, Credential: app, Profile: name, Request: c.req, Variant: g.variant + c.variant}
			report.compare(requestsRoute, test, old, answers[g.representative], c.variant == invalidPath)
		}
		switch {
		case old.status != 200:
			if c.row != "" {
				report.missingPopulation(fmt.Sprintf("requests for GitHub profile %s: today's rules refuse the one that %s is for", name, c.row))
			}
		case sides.before.scope.Value == githubname.ValueApp, c.variant == invalidPath:
		case reached:
			exercised = true
		case len(report.Differences) == found:
			report.missingPopulation(fmt.Sprintf("requests for GitHub profile %s: the converted policy was not asked about each repository of case %q", name, c.variant))
		}
	}
	if !exercised {
		report.missingPopulation("requests for GitHub profile " + name + ": today's side admits none that asks the converted policy")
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

const invalidPath = "invalid-path"

func requestCases(ctx context.Context, in Inputs, p, converted requestProfile, cache map[[2]string][]string, report *Report) []requestCase {
	// The stand-in host where the local stack names one, so a proxied profile's cases reach a
	// decision instead of stopping at the kind's host check. A production start names none and
	// uses githubname.APIHost, the only host a deployment's rules bind.
	host := in.apiHost()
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
	owner, _, _ := githubname.SplitEntry(repo)
	out := make([]requestCase, 0, len(repositories)+5)
	for _, r := range repositories {
		account, _, _ := githubname.SplitEntry(r)
		out = append(out, requestCase{req: newRequest("GET", "/repos/"+r, r), account: account, variant: "repository"})
	}
	out = append(out, requestCase{req: newRequest("GET", "/orgs/"+owner+"/actions/runners"), account: owner, variant: "owner-only"})
	gql := requestCase{req: newRequest("POST", graphQLPath), account: owner, variant: "graphql"}
	gql.readInGraphQL(repo)
	out = append(out, gql)
	other := "gate-other-owner"
	if other == owner {
		other += "-2"
	}
	out = append(out,
		requestCase{
			req: newRequest("GET", "/repos/"+repo, repo, other+"/other"), account: owner, variant: "mixed-accounts",
			headers: [][2]string{{proxyrules.CipherRepositoryHeader, other + "/other"}},
		},
		requestCase{req: newRequest("GET", "/repos/"+repo+"/pulls%5C1", repo), account: owner, variant: invalidPath},
		requestCase{req: newRequest("GET", "/repos/"+repo+"/pulls/1", repo), account: owner, variant: "readable-path"},
	)
	out = append(out, pairCases(in, p, repositories)...)
	return append(out, rowCases(in, p, converted, repositories, report)...)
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
