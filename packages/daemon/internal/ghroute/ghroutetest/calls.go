package ghroutetest

import (
	"maps"
	"slices"
)

var ReadLeafCalls = map[string][]string{
	"pr view":        {"pr", "view", "1", "-R", "acme/widgets"},
	"pr list":        {"pr", "list", "-R", "acme/widgets"},
	"pr diff":        {"pr", "diff", "1", "-R", "acme/widgets"},
	"pr checks":      {"pr", "checks", "1", "-R", "acme/widgets"},
	"pr status":      {"pr", "status", "-R", "acme/widgets"},
	"run view":       {"run", "view", "5", "-R", "acme/widgets"},
	"run list":       {"run", "list", "-R", "acme/widgets"},
	"issue view":     {"issue", "view", "1", "-R", "acme/widgets"},
	"issue list":     {"issue", "list", "-R", "acme/widgets"},
	"issue status":   {"issue", "status", "-R", "acme/widgets"},
	"repo view":      {"repo", "view", "acme/widgets"},
	"repo list":      {"repo", "list", "acme"},
	"release view":   {"release", "view", "v1", "-R", "acme/widgets"},
	"release list":   {"release", "list", "-R", "acme/widgets"},
	"workflow view":  {"workflow", "view", "ci.yaml", "-R", "acme/widgets"},
	"workflow list":  {"workflow", "list", "-R", "acme/widgets"},
	"search code":    {"search", "code", "widget", "--repo", "acme/widgets"},
	"search commits": {"search", "commits", "widget", "--repo", "acme/widgets"},
	"search issues":  {"search", "issues", "repo:acme/widgets", "is:open"},
	"search prs":     {"search", "prs", "widget", "--repo", "acme/widgets"},
	"search repos":   {"search", "repos", "widget", "--owner", "acme"},
	"label list":     {"label", "list", "-R", "acme/widgets"},
	"cache list":     {"cache", "list", "-R", "acme/widgets"},
}

var readLeafSpellings = [][]string{
	{"run", "list", "-R", "acme/widgets", "-w", "ci.yaml"},
	{"pr", "view", "1", "--repo", "acme/widgets", "--json", "title,body", "-q", ".title"},
	{"pr", "checks", "1", "-R", "acme/widgets", "--required", "--fail-fast", "--json", "name"},
	{"issue", "list", "-R", "acme/widgets", "-s", "open", "-l", "bug", "-L", "5", "--json", "number"},
	{"search", "issues", "--repo", "acme/widgets", "--state", "open", "--include-prs", "--json", "number"},
}

var GuardedLeafSpellings = [][]string{
	{"pr", "view", "1", "--repo=acme/widgets"},
	{"pr", "view", "1", "-Racme/widgets"},
	{"issue", "list", "-R", "acme/widgets", "--search", ""},
	{"issue", "list", "-R", "acme/widgets", "--search", "-label:bug"},
	{"pr", "view", "1", "-R", "acme/widgets", "-cq", ".title"},
	{"search", "issues", "--repo", "acme/widgets", "--", "is:open"},
	{"pr", "checks", "1", "-R", "acme/widgets", "--required=true"},
	{"pr", "view", "1", "-R", "acme/widgets", "--web=false"},
	{"issue", "list", "-R", "acme/widgets", "-w", "--web=0"},
	{"search", "code", "widget", "--web"},
	{"pr", "view", "1", "-R", "acme/widgets", "--web"},
	{"repo", "view", "-w"},
	{"pr", "view", "1", "-R", "acme/widgets", "-cw"},
	{"issue", "list", "-R", "acme/widgets", "--web=true"},
	{"label", "list", "-R", "acme/widgets", "-w=1"},
	{"release", "view", "v1", "-R", "acme/widgets", "--web=false", "--web"},
	{"workflow", "view", "ci.yaml", "-R", "acme/widgets", "--web=maybe"},
}

var APIReadSpellings = [][]string{
	nil,
	{"--paginate"}, {"--paginate", "--slurp"}, {"--jq", ".[].number"}, {"-q", ".x"},
	{"--template", "{{.}}"}, {"-t", "{{.}}"}, {"--cache", "1h"},
	{"-X", "GET"}, {"--method", "GET"}, {"-H", "Accept: application/vnd.github+json"}, {"--header", "Accept: application/json"},
	{"--paginate", "-q", ".[].number", "--cache", "60m"},
	{"-X", "GET", "-H", "Accept: application/json", "--jq", ".[].number"},
	{"--allow-escape-sequences"}, {"--allow-escape-sequences", "--paginate", "--jq", ".[].number"},
}

var APIReadEndpoints = []string{
	"repos/acme/widgets/pulls", "/repos/acme/widgets/pulls", "repos/acme/widgets/issues?state=open", "repos/acme/widgets/pull%73",
}

var APIGuardedSpellings = [][]string{
	{"-i=false"}, {"-i=f"}, {"-i=F"}, {"-i=FALSE"}, {"-i=False"}, {"-X=GET"}, {"--"},
	{"-q", "", "-q", "-XPOST"}, {"--jq", "", "--jq", "graphql"}, {"-q", ""}, {"--jq", ""}, {"-t", ""}, {"--cache", ""},
	{"--jq=.x"}, {"-q.x"}, {"-iq", ".x"}, {"--jq", "-.x"},
	{"-H", ""}, {"-H", "-x"}, {"--header", ""}, {"-X", ""}, {"--header=Accept: application/json"},
	{"-X", "get"}, {"--method=GET"}, {"--method=get"}, {"-XGET"},
	{"-i"}, {"--silent"}, {"--hostname", "github.com"}, {"--hostname=GITHUB.COM"}, {"-p", "corsair"},
	{"-X", "POST"}, {"-XPOST"}, {"--method=PATCH"}, {"--method", "HEAD"}, {"-X", "GET", "-X", "DELETE"},
	{"-f", "x=y"}, {"-fk=v"}, {"--raw-field=k=v"}, {"-F", "k=v"}, {"--field=k=v"}, {"-iF", "k=v"},
	{"--method", "GET", "-f", "state=open"}, {"--input", "-"}, {"--input=-"},
	{"-H", "X-HTTP-Method-Override: POST"}, {"-H", "X-HTTP-Method: POST"}, {"-H", "X-Method-Override: POST"},
	{"--allow-escape-sequences=true"}, {"--allow-escape-sequences", "-XPOST"}, {"--allow-escape-sequences", "-f", "x=y"},
}

var APIGuardedEndpoints = []string{
	"https://api.github.com/repos/acme/widgets/pulls", "graphql", "/graphql", "GRAPHQL", "%67raphql",
	"https://api.github.com/graphql", "repos/acme/widgets/./pulls", "repos/acme/widgets/pulls/../../../../graphql",
}

func APICalls(options [][]string, endpoints []string) [][]string {
	var calls [][]string
	for _, endpoint := range endpoints {
		for _, option := range options {
			calls = append(calls, slices.Concat([]string{"api"}, option, []string{endpoint}))
			if len(option) > 0 {
				calls = append(calls, slices.Concat([]string{"api", endpoint}, option))
			}
		}
	}
	return calls
}

func ReadCalls() [][]string {
	var calls [][]string
	for _, leaf := range slices.Sorted(maps.Keys(ReadLeafCalls)) {
		calls = append(calls, ReadLeafCalls[leaf])
	}
	calls = append(calls, readLeafSpellings...)
	return append(calls, APICalls(APIReadSpellings, APIReadEndpoints)...)
}

func GuardedAPICalls() [][]string {
	calls := [][]string{{"api", "--", "-XPOST"}}
	for _, option := range APIGuardedSpellings {
		calls = append(calls, slices.Concat([]string{"api"}, option, []string{APIReadEndpoints[0]}))
	}
	for _, endpoint := range APIGuardedEndpoints {
		calls = append(calls, []string{"api", endpoint})
	}
	return calls
}

func GuardedAPICrossProducts() [][]string {
	return slices.Concat(
		APICalls(APIGuardedSpellings, APIReadEndpoints),
		APICalls(APIReadSpellings, APIGuardedEndpoints),
		APICalls(APIGuardedSpellings, APIGuardedEndpoints),
		GuardedAPICalls(),
	)
}

var GuardedCalls = [][]string{
	{"pr", "create", "-R", "acme/widgets", "--title", "a title", "--body", "a body"},
	{"pr", "comment", "1", "-R", "acme/widgets", "--body", "a comment"},
	{"pr", "edit", "1", "-R", "acme/widgets", "--title", "a title"},
	{"issue", "comment", "1", "-R", "acme/widgets", "--body", "a comment"},
	{"release", "create", "v1", "-R", "acme/widgets", "--notes", "the notes"},
	{"label", "create", "bug", "-R", "acme/widgets"},
	{"issue", "create", "-R", "acme/widgets", "--title", "a title", "--body", "a body"},
	{"issue", "close", "1", "-R", "acme/widgets"},
	{"pr", "merge", "1", "-R", "acme/widgets", "--squash"},
	{"pr", "review", "1", "-R", "acme/widgets", "--approve"},
	{"release", "delete", "v1", "-R", "acme/widgets", "--yes"},
	{"repo", "edit", "acme/widgets", "--description", "a description"},
	{"cache", "delete", "123", "-R", "acme/widgets"},
	{"run", "rerun", "5", "-R", "acme/widgets"},
	{"workflow", "run", "ci.yaml", "-R", "acme/widgets"},
	{"browse", "-R", "acme/widgets", "--no-browser"},
	{"pr", "ls", "-R", "acme/widgets"},
	{"-R", "acme/widgets", "pr", "view", "1"},
}

type GraphQLQueryCall struct {
	Argv []string
	Read bool
}

var GraphQLQueryCalls = func() []GraphQLQueryCall {
	graphql := func(words ...string) []string { return append([]string{"api", "graphql"}, words...) }
	const viewer = "query={viewer{login}}"
	const paged = "query=query($endCursor:String){viewer{repositories(first:1,after:$endCursor){nodes{name}pageInfo{hasNextPage endCursor}}}}"
	return []GraphQLQueryCall{
		{graphql("-f", "query=query{...f} fragment f on Query{viewer{login}}"), true},
		{graphql("-f", viewer), true},
		{graphql("-f", `query=query Q{a(x:"""\"""" "){b}} query M{c}`), true},
		{graphql("-f", `query=query Q{a(x:"""\""""" "){b}} query M{c}`), true},
		{graphql("-f", `query=query Q{a(x:"""""" "){b}} query M{c}`), true},
		{graphql("-f", "owner=octocat", "-f", "name=hello", "-f", "query=query($owner:String!,$name:String!){repository(owner:$owner,name:$name){nameWithOwner}}"), true},
		{graphql("-f", "owner=octocat", "-f", "operationName=M", "-f", `query=query Q{nodes(ids:["""\"""" "]){id}} query M{viewer{login}} # """`), true},
		{graphql("-F", "owner=octocat", "-f", "query=query($owner:String!){repositoryOwner(login:$owner){login}}"), true},
		{graphql("-F", "name=hello", "-f", viewer), true},
		{graphql("-H", "Accept: application/json", "-f", viewer), true},
		{graphql("-f", viewer, "-q", ".data"), true},
		{graphql("-f", viewer, "-t", "{{.data}}"), true},
		{graphql("--paginate", "-f", paged), true},
		{graphql("--paginate", "--slurp", "-f", paged), true},
		{graphql("--raw-field", viewer), true},
		{graphql("--field", "name=hello", "-f", viewer), true},
		{graphql("--header", "Accept: application/json", "-f", viewer), true},
		{graphql("-f", viewer, "--jq", ".data"), true},
		{graphql("-f", viewer, "--template", "{{.data}}"), true},
		{graphql("-f", `query=mutation{addStar(input:{starrableId:"x"}){clientMutationId}}`), false},
		{graphql("-f", "query=subscription{x}"), false},
		{graphql("-f", `query=query{viewer{login}} mutation{addStar(input:{starrableId:"x"}){clientMutationId}}`), false},
		{graphql("-f", "query=query{mutation}"), false},
		{graphql("-f", "query=query{a(subscription:1){b}}"), false},
		{graphql("-f", "query=query{viewer{login}} # mutation{addStar}"), false},
		{graphql("-f", "owner=octocat", "-f", "query=query{viewer{login}} # mutation"), false},
		{graphql("-f", "query=# mutation\r\nquery{viewer{login}}"), false},
		{graphql("-f", `query=query{a(x:"mutation{b} \" # \\")}`), false},
		{graphql("-f", "owner=octocat", "-f", `query=query{search(query:"subscription",type:REPOSITORY,first:1){repositoryCount}}`), false},
		{graphql("-f", `query=query{a(x:"""mutation{b}""")}`), false},
		{graphql("-f", "query=query{a(x:\"\"\"line\nmutation{b} \\\"\"\" still the string\"\"\")}"), false},
		{graphql("-f", "owner=octocat", "-f", "name=hello", "-f", "query=query($owner:String!,$name:String!){repository(owner:$owner,name:$name){viewerSubscription}}"), false},
		{graphql("-f", "query=query{a} MUTATION{b}"), false},
		{graphql("-f", "query=query{a} Subscription{b}"), false},
		{graphql("-f", "owner=octocat", "-f", "operationName=M", "-f", "id=x", "-f", `query=query Q{nodes(ids:["""\"""" "]){id}} mutation M($id:ID!){addStar(input:{starrableId:$id}){clientMutationId}} # """`), false},
		{graphql("-f", `query=query Q{a(x:"""\"""" "){b}} mutation M{c}`), false},
		{graphql("-f", `query=query Q{a(x:"""\""""" "){b}} mutation M{c}`), false},
		{graphql("-f", `query=query Q{a(x:"""""" "){b}} mutation M{c}`), false},
		{graphql("-f", `query=query{a(x:"#")} mutation{b}`), false},
		{graphql("-f", "query=query{a} #\rmutation{b}"), false},
		{graphql("-f", "query=query{a} # \"\nmutation{b}"), false},
		{graphql("-f", viewer, "-f", viewer), false},
		{graphql("-f", "owner=octocat"), false},
		{graphql("-f", viewer, "-f", "query[]=mutation{b}"), false},
		{graphql("-f", viewer, "-f", "query[x]=mutation{b}"), false},
		{graphql("-f", viewer, "-f", "query]x=mutation{b}"), false},
		{graphql("-f", viewer, "-f", "[query]=mutation{b}"), false},
		{graphql("-F", viewer), false},
		{graphql("-F", "query={branch}{viewer{login}}"), false},
		{graphql("-F", "query=:branch{viewer{login}}"), false},
		{graphql("-F", "query={repo}{viewer{login}}"), false},
		{graphql("--field", viewer), false},
		{graphql("-F", "query=@f"), false},
		{graphql("-f", viewer, "-F", "x=@f"), false},
		{graphql("-f", viewer, "-F", "x=@-"), false},
		{graphql("-f", viewer, "--input", "f"), false},
		{graphql("-f", viewer, "-X", "GET"), false},
		{graphql("-f", viewer, "--method", "GET"), false},
		{graphql("-f", viewer, "--hostname", "github.com"), false},
		{graphql("-f", viewer, "-H", "X-HTTP-Method-Override: DELETE"), false},
		{graphql("-f", viewer, "-H", " x-http-method : DELETE"), false},
		{graphql("-f", viewer, "-H", "Content-Length: 0"), false},
		{graphql("-fquery={viewer{login}}"), false},
		{graphql("--raw-field=query={viewer{login}}"), false},
		{graphql("--", "-f", viewer), false},
		{graphql("-f", viewer, "-q"), false},
		{[]string{"api", "/graphql", "-f", viewer}, false},
		{[]string{"api", "graphql/", "-f", viewer}, false},
		{[]string{"api", "GraphQL", "-f", viewer}, false},
		{[]string{"-R", "acme/widgets", "api", "graphql", "-f", viewer}, false},
		{[]string{"x", "api", "graphql", "-f", viewer}, false},
		{graphql("-f", viewer, "-f", "owner"), false},
	}
}()
