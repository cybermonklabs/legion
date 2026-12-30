package policygate

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/ghrequest"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/fold"
)

const (
	graphQLPath = "/graphql"
	// gitHubGitHost and gitHubUploadsHost are the two GitHub hosts beside the API host on which the proxy
	// picks an installation by the account a request names.
	gitHubGitHost     = "github.com"
	gitHubUploadsHost = "uploads.github.com"
	// The two forms of a request for two repositories of one account.
	pairByHeader  = "two repositories, by path and header"
	pairByGraphQL = "two repositories, in one GraphQL query"
)

// UnreachableRow is an allow row that no request can use on either side, since the profile serves no
// account it names. It gives the row's place in its list, and neither its path nor the account.
type UnreachableRow struct {
	Profile string `json:"profile"`
	Row     int    `json:"row"`
	Reason  string `json:"reason"`
}

func (in Inputs) apiHost() string { return cmp.Or(in.RequestHost, githubname.APIHost) }

// pathNames is the account and the repository that a request's path names, as the proxy reads them
// (pathName of package proxy): "" for each that it does not name. A path that names a repository by its
// number has an account that only GitHub knows, so it is named "?", which no profile serves.
func pathNames(host, path string) (account, repository string) {
	segments := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(segments) < 2 || segments[0] == "" || segments[1] == "" {
		return "", ""
	}
	if host == gitHubGitHost {
		if repository = strings.TrimSuffix(segments[1], ".git"); repository == "" {
			return "", ""
		}
		return fold.ASCII(segments[0]), fold.ASCII(repository)
	}
	switch segments[0] {
	case "repos":
		if len(segments) >= 3 && segments[2] != "" {
			return fold.ASCII(segments[1]), fold.ASCII(segments[2])
		}
	case "orgs", "users":
		return fold.ASCII(segments[1]), ""
	case "repositories":
		if id, err := strconv.ParseInt(segments[1], 10, 64); err == nil && id > 0 {
			return "?", ""
		}
	}
	return "", ""
}

// accountsNamed is each account that a case names, in the proxy's order: its header, its path and its
// GraphQL query.
func accountsNamed(c requestCase, path string) []string {
	var names []string
	for _, header := range c.headers {
		if strings.EqualFold(header[0], proxyrules.CipherRepositoryHeader) {
			if owner, _, ok := githubname.SplitEntry(strings.TrimSpace(header[1])); ok {
				names = append(names, fold.ASCII(owner))
			}
		}
	}
	if account, _ := pathNames(c.req.Host, path); account != "" {
		names = append(names, account)
	}
	if c.req.GraphQL != nil {
		for _, repository := range c.req.Repositories {
			owner, _, _ := githubname.SplitEntry(repository)
			names = append(names, fold.ASCII(owner))
		}
	}
	return names
}

// readInGraphQL makes c one GraphQL query that reads each of repositories, or its own account for none.
func (c *requestCase) readInGraphQL(repositories ...string) {
	c.req.Repositories = repositories
	c.req.GraphQL = &ghrequest.GraphQLOperation{Readable: true, Type: "query", RootFields: []string{"repository"}}
	var query strings.Builder
	query.WriteString("query {")
	for i, repository := range repositories {
		owner, name, _ := githubname.SplitEntry(repository)
		fmt.Fprintf(&query, " r%d: repository(owner: %q, name: %q) { id }", i, owner, name)
	}
	if len(repositories) == 0 {
		c.req.GraphQL.RootFields = []string{"viewer"}
		query.WriteString(" viewer { login }")
	}
	query.WriteString(" }")
	body, _ := json.Marshal(map[string]string{"query": query.String()})
	c.body = string(body)
}

// allowRows is the rows that a profile's requests are held to one by one: its own, or its kind's where it
// has none.
func allowRows(rules proxyrules.Rules) []proxyrules.Allow {
	if len(rules.Names) == 0 {
		return nil
	}
	if own := rules.Names[0].Allow; own != nil {
		return own
	}
	return rules.Names[0].Inline.Allow
}

// pairCases is, for each account with two known repositories or more, the first of them with each other
// one, once by path and header and once in one GraphQL query. The policy is asked about each repository of
// a request, so what forbids one of two shows here, and what forbids it in one form alone too.
func pairCases(in Inputs, p requestProfile, repositories []string) []requestCase {
	query := ""
	for _, row := range allowRows(p.rules) {
		// The rows are asked one by one elsewhere. The pair needs one query that a row admits.
		if exact, set := row.QueryExact.Value(); set && row.Method == "POST" && row.PathExact == graphQLPath {
			query = exact
			break
		}
	}
	var out []requestCase
	first := map[string]string{}
	for _, other := range repositories {
		account, _, _ := githubname.SplitEntry(other)
		repo, paired := first[account]
		if !paired {
			first[account] = other
			continue
		}
		request := ghrequest.Request{APIHost: true, Host: in.apiHost(), Method: "GET", Path: "/repos/" + repo, Repositories: []string{repo, other}}
		out = append(out, requestCase{req: request, account: account, variant: pairByHeader, headers: [][2]string{{proxyrules.CipherRepositoryHeader, other}}})
		request.Method, request.Path = "POST", graphQLPath
		graphQL := requestCase{req: request, account: account, variant: pairByGraphQL, query: query}
		graphQL.readInGraphQL(repo, other)
		out = append(out, graphQL)
	}
	return out
}

// rowCases is the requests that each allow row of p was written for, on each GitHub host the row can travel
// on, and for an exact row the nearest ones that it refuses. A row that no request of these can meet is
// unknown. The one exception is a row that the account alone refuses: on every host of the row its path
// itself names an account that neither side serves, each side's list read by itself, and the rules of
// both sides admit it. report then names the row as unreachable.
func rowCases(in Inputs, p, converted requestProfile, repositories []string, report *Report) []requestCase {
	var out []requestCase
	for i, row := range allowRows(p.rules) {
		name := fmt.Sprintf("allow[%d]", i)
		hosts, others := in.rowHosts(p.rules.Names[0].Inline.Hosts, row.Host)
		var met, refused []requestCase
		for _, host := range hosts {
			c := in.rowCase(row, host, cmp.Or(row.PathExact, row.PathPrefix))
			c.variant, c.row = name, name
			c.query, _ = row.QueryExact.Value()
			if unservedByBoth(p, converted, c) {
				refused = append(refused, c)
				continue
			}
			met = append(met, address(p, c, repositories)...)
			met = append(met, in.nearRow(p, row, c, repositories)...)
		}
		out = append(out, met...)
		switch {
		case len(met) != 0:
		case len(refused) != 0 && !others && !slices.ContainsFunc(refused, func(c requestCase) bool { return !rulesAdmit(p, c) || !rulesAdmit(converted, c) }):
			report.UnreachableRows = append(report.UnreachableRows, UnreachableRow{Profile: p.name, Row: i, Reason: "it names an account that the profile does not serve"})
		default:
			report.missingPopulation(fmt.Sprintf("requests for GitHub profile %s: none can meet %s", p.name, name))
		}
	}
	return out
}

// rowHosts is each GitHub host that a row for host travels on, where "" is every one that the kind binds, and
// whether it travels on any other host too. The proxy picks no installation on another host, so the gate
// builds no request for one.
func (in Inputs) rowHosts(bound []string, host string) (github []string, others bool) {
	known := []string{in.apiHost(), gitHubGitHost, gitHubUploadsHost}
	if host != "" {
		bound = []string{host}
	}
	for _, candidate := range known {
		if proxyrules.HostBound(bound, candidate) {
			github = append(github, candidate)
		}
	}
	return github, slices.ContainsFunc(bound, func(h string) bool { return !slices.Contains(known, fold.ASCII(h)) })
}

// rowCase is a request by row's method for path on host, before it names an account.
func (in Inputs) rowCase(row proxyrules.Allow, host, path string) requestCase {
	return requestCase{req: ghrequest.Request{APIHost: host == in.apiHost(), Host: host, Method: row.Method, Path: (&url.URL{Path: path}).EscapedPath()}}
}

// nearRow is the requests closest to c that an exact row refuses: its path with another query and with
// none, and a path below it. They show a row that lost its query or became a prefix.
func (in Inputs) nearRow(p requestProfile, row proxyrules.Allow, c requestCase, repositories []string) []requestCase {
	if row.PathExact == "" {
		return nil
	}
	below := in.rowCase(row, c.req.Host, strings.TrimSuffix(row.PathExact, "/")+"/policy-gate")
	below.variant, below.query = c.variant+", a path below it", c.query
	near := []requestCase{below}
	if exact, set := row.QueryExact.Value(); set {
		another, none := c, c
		another.row, none.row = "", ""
		another.variant, another.query = c.variant+", another query", strings.TrimPrefix(exact+"&policy-gate=1", "&")
		near = append(near, another)
		if exact != "" {
			none.variant, none.query = c.variant+", no query", ""
			near = append(near, none)
		}
	}
	var out []requestCase
	for _, c := range near {
		out = append(out, address(p, c, repositories)...)
	}
	return out
}

// address gives c the account it goes under and the repositories that the proxy would read from it: those
// its path names, else a known repository of the account, in its GraphQL query or its header. A grant of
// one token holds a token for each account of the profile, whatever the path names, so c is then asked
// for each of them.
func address(p requestProfile, c requestCase, repositories []string) []requestCase {
	path, err := url.PathUnescape(c.req.Path)
	if err != nil {
		path = c.req.Path
	}
	account, repository := pathNames(c.req.Host, path)
	accounts := []string{account}
	switch {
	case p.scope.Value != githubname.ValueInstallations:
		accounts = p.scope.Accounts
	case account == "":
		owner, _, _ := githubname.SplitEntry(repositories[0])
		accounts = []string{owner}
	}
	out := make([]requestCase, 0, len(accounts))
	for _, under := range accounts {
		next := c
		next.account = under
		var known []string
		if i := slices.IndexFunc(repositories, func(r string) bool {
			owner, _, _ := githubname.SplitEntry(r)
			return strings.EqualFold(owner, under)
		}); i >= 0 {
			known = repositories[i : i+1 : i+1]
		}
		switch {
		case repository != "":
			next.req.Repositories = []string{githubname.Entry(account, repository)}
		case account != "":
		case c.req.APIHost && c.req.Method == "POST" && path == graphQLPath:
			next.readInGraphQL(known...)
		case len(known) != 0:
			next.req.Repositories = known
			next.headers = [][2]string{{proxyrules.CipherRepositoryHeader, known[0]}}
		}
		out = append(out, next)
	}
	return out
}

// unservedByBoth reports whether c's path itself names a repository of an account that neither side
// serves, so that the account alone refuses c. Each side's list is its own: today's is the applied
// set's, and converted's was read from the converted row. A grant of one token is not refused by the
// account a path names, so its rows are never such rows.
func unservedByBoth(p, converted requestProfile, c requestCase) bool {
	path, err := url.PathUnescape(c.req.Path)
	if err != nil {
		return false
	}
	account, repository := pathNames(c.req.Host, path)
	return repository != "" && converted.scope != nil &&
		p.scope.Value == githubname.ValueInstallations && converted.scope.Value == githubname.ValueInstallations &&
		!p.serves(account) && !converted.serves(account)
}

// rulesAdmit reports whether the proxy rules alone let c through.
func rulesAdmit(p requestProfile, c requestCase) bool {
	path, err := url.PathUnescape(c.req.Path)
	return err == nil && proxyRefusal(p, c, path) == ""
}
