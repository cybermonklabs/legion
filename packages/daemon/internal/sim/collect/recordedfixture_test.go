package collect

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

const fixtureAdminToken = "synthetic-admin-read-token"
const otherLinkedEvent = `{"id":401,"seq":1,"issue_key":"OTHERB-1","project":"OTHERB","type":"issue.created","actor":{"kind":"person","id":"alice"},"created_at":"2001-03-05T09:20:00Z","payload":{"key":"OTHERB-1","status":"in_progress","priority":1,"resolved_priority":1,"rank":"b","external_links":[{"url":"https://github.com/acme/repo-1/pull/77"}],"blocked_by":[],"changed":["status"]}}`

var fixtureForcedHead = strings.Repeat("2", 40)
var fixtureAliases = regexp.MustCompile(`p([0-9]+):pullRequest`)
var fixtureHeadAliases = regexp.MustCompile(`(c[0-9]+):object\(oid:"([0-9a-f]{40})"\)`)

// recordedFixture adds the paged recorded-fact answers to the shared fixture. Its fields are
// changed only between collections, while neither fake is handling a request.
type recordedFixture struct {
	extra      int
	failHead   bool
	queryError string
	aliasError bool
	orgRuleset bool
	coreLimit  int
	auditLimit int
	queryLimit int
	queryCost  int
	reset      time.Time
	// auditRefused refuses the team family of the audit log, and installationsRefused the
	// organization's installations, each with a 403.
	auditRefused         bool
	installationsRefused bool
	// headAnswer is how the fake's GraphQL answers head10's results: "" with all of them,
	// "suites-next" and "runs-next" with a next page of its check suites or of a suite's runs,
	// "no-app" with a suite of runs that names no App, "null" with no commit and "alias-error"
	// with an error of its alias. Under "null" the REST fake answers each of head10's results with
	// a 404, and under "alias-error" with a 422.
	headAnswer string
	// noStatuses gives head20 no commit status, over GraphQL and REST alike.
	noStatuses bool
}

func (f *fixture) linkedEvent() string {
	if f.recorded == nil {
		return ""
	}
	return "," + otherLinkedEvent
}

func (f *fixture) recordedHeaders(w http.ResponseWriter, r *http.Request) {
	if f.recorded == nil {
		return
	}
	limit, resource := f.recorded.coreLimit, "core"
	if strings.HasSuffix(r.URL.Path, "/audit-log") {
		limit, resource = f.recorded.auditLimit, "audit_log"
	}
	if limit > 0 && r.URL.Path != "/graphql" {
		w.Header().Set("X-RateLimit-Resource", resource)
		w.Header().Set("X-RateLimit-Limit", strconv.Itoa(limit))
		w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(limit-1))
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(f.recorded.reset.Unix(), 10))
	}
}

// sentOwner reads a GraphQL request's owner from its variables, and a REST request's from its
// path, so the same owner-token assertion covers both transports.
func sentOwner(sent request) string {
	if sent.path == "/graphql" {
		var body struct {
			Variables struct {
				Owner string `json:"owner"`
			} `json:"variables"`
		}
		_ = json.Unmarshal([]byte(sent.body), &body)
		return body.Variables.Owner
	}
	parts := strings.Split(strings.TrimPrefix(sent.path, "/"), "/")
	if len(parts) > 1 {
		return parts[1]
	}
	return ""
}

func (f *fixture) serveRecorded(t *testing.T, w http.ResponseWriter, r *http.Request) bool {
	t.Helper()
	if r.URL.Path == "/graphql" {
		f.serveFacts(t, w, r)
		return true
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
	admin := len(parts) > 1 && parts[0] == "orgs"
	if len(parts) > 3 && parts[0] == "repos" {
		admin = parts[3] == "teams" || parts[3] == "collaborators" || parts[3] == "branches" ||
			(parts[3] == "rulesets" && len(parts) == 4)
		if f.recorded != nil && parts[3] == "rulesets" && len(parts) == 5 && r.Header.Get("Authorization") == "Bearer "+fixtureAdminToken {
			admin = true
		}
	}
	if admin {
		if f.recorded == nil || r.Header.Get("Authorization") != "Bearer "+fixtureAdminToken {
			t.Errorf("admin read without the admin grant: %s", r.URL.RequestURI())
			http.Error(w, `{"message":"admin grant required"}`, http.StatusForbidden)
			return true
		}
		return f.serveAdmin(t, w, r)
	}
	if len(parts) < 4 || parts[0] != "repos" {
		return false
	}
	if r.Header.Get("Authorization") != "Bearer "+f.tokens[parts[1]] {
		http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
		return true
	}
	switch {
	case len(parts) == 4 && parts[3] == "pulls":
		if r.URL.Query().Get("state") != "all" || r.URL.Query().Get("sort") != "updated" || r.URL.Query().Get("direction") != "desc" || r.URL.Query().Get("per_page") != "100" {
			t.Errorf("pull listing query: %s", r.URL.RawQuery)
		}
		if f.recorded == nil || parts[1] != "acme" {
			fmt.Fprint(w, `[]`)
			return true
		}
		if r.URL.Query().Get("page") == "2" {
			w.Header().Set("Link", `<`+requestURL(r)+`&page=3>; rel="next"`)
			fmt.Fprint(w, `[{"number":1,"created_at":"2001-01-01T00:00:00Z","updated_at":"2001-03-05T09:59:59Z"}]`)
			return true
		}
		if r.URL.Query().Get("page") != "" {
			t.Error("read past updated_at cutoff")
			fmt.Fprint(w, `[]`)
			return true
		}
		items := []string{`{"number":999,"created_at":"2001-03-06T00:00:00Z","updated_at":"2001-03-06T01:00:00Z"}`}
		count := max(1, f.recorded.extra)
		for n := 88; n < 88+count; n++ {
			items = append(items, f.extraPull(n))
		}
		w.Header().Set("Link", `<`+requestURL(r)+`&page=2>; rel="next"`)
		fmt.Fprint(w, "["+strings.Join(items, ",")+"]")
		return true
	case len(parts) == 6 && parts[3] == "issues" && parts[5] == "timeline":
		n, _ := strconv.Atoi(parts[4])
		if f.recorded != nil && n >= 88 {
			fmt.Fprint(w, `[]`)
			return true
		}
	case len(parts) == 6 && parts[3] == "commits" && (parts[5] == "check-runs" || parts[5] == "statuses"):
		if r.URL.Query().Get("per_page") != "100" {
			t.Error("head listing is not 100 a page")
		}
		if f.recorded != nil && parts[4] == f.head10 && (f.recorded.headAnswer == "null" || f.recorded.headAnswer == "alias-error") {
			status := http.StatusNotFound
			if f.recorded.headAnswer == "alias-error" {
				status = http.StatusUnprocessableEntity
			}
			http.Error(w, `{"message":"No commit found for SHA: synthetic"}`, status)
			return true
		}
		if parts[5] == "statuses" {
			if f.recorded != nil && parts[4] == f.head20 && !f.recorded.noStatuses {
				// GitHub lists a commit's statuses newest first, each one it was ever given.
				fmt.Fprint(w, `[{"context":"ci/status","state":"success","created_at":"2001-03-05T11:01:00Z"},`+
					`{"context":"ci/status","state":"pending","created_at":"2001-03-05T11:00:00Z"}]`)
			} else {
				fmt.Fprint(w, `[]`)
			}
			return true
		}
		if r.URL.Query().Get("filter") != "all" {
			t.Error("check runs omitted filter=all")
			http.Error(w, "latest loses history", 400)
			return true
		}
		if f.recorded != nil && f.recorded.failHead && parts[4] == fixtureForcedHead {
			http.Error(w, `{"message":"synthetic head failure"}`, http.StatusInternalServerError)
			return true
		}
		if f.recorded != nil && parts[4] == f.head10 {
			if r.URL.Query().Get("page") == "" {
				w.Header().Set("Link", `<`+requestURL(r)+`&page=2>; rel="next"`)
				fmt.Fprintf(w, `{"total_count":3,"check_runs":[{"id":1,"name":"ci/test","head_sha":%q,"app":{"id":7,"slug":"legion-reviewer"},"status":"completed","conclusion":"failure","started_at":"2001-03-05T10:00:00Z","completed_at":"2001-03-05T10:01:00Z"}]}`, f.head10)
			} else {
				fmt.Fprintf(w, `{"total_count":3,"check_runs":[{"id":2,"name":"ci/test","head_sha":%q,"app":{"id":7,"slug":"legion-reviewer"},"status":"completed","conclusion":"skipped","started_at":"2001-03-05T10:03:00Z","completed_at":"2001-03-05T10:02:00Z"},`+
					`{"id":3,"name":"ci/lint","head_sha":%q,"app":{"id":15368,"slug":"github-actions"},"status":"in_progress","conclusion":null,"started_at":"2001-03-05T10:04:00Z","completed_at":null}]}`, f.head10, f.head10)
			}
		} else {
			fmt.Fprint(w, `{"total_count":0,"check_runs":[]}`)
		}
		return true
	}
	return false
}

func requestURL(r *http.Request) string { return "http://" + r.Host + r.URL.RequestURI() }

func (f *fixture) extraPull(n int) string {
	return fmt.Sprintf(`{"number":%d,"state":"open","draft":false,"user":{"login":"alice"},"head":{"ref":"topic-%d","sha":"%040x"},"base":{"ref":"main","sha":%q,"repo":{"full_name":"acme/repo-1","default_branch":"main"}},"created_at":"2001-03-05T10:01:00Z","updated_at":"2001-03-05T12:00:00Z","merged_at":null,"closed_at":null,"merge_commit_sha":null}`, n, n, n+10000, f.base1)
}

func (f *fixture) serveFacts(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	body, _ := io.ReadAll(r.Body)
	var posted struct {
		Query     string                     `json:"query"`
		Variables map[string]json.RawMessage `json:"variables"`
	}
	if r.Method != http.MethodPost || json.Unmarshal(body, &posted) != nil {
		t.Error("invalid GraphQL request")
		http.Error(w, "bad query", 400)
		return
	}
	var owner string
	_ = json.Unmarshal(posted.Variables["owner"], &owner)
	probe := posted.Query == rateLimitProbe
	if probe {
		for name, token := range f.tokens {
			if r.Header.Get("Authorization") == "Bearer "+token {
				owner = name
				break
			}
		}
	}
	if r.Header.Get("Authorization") != "Bearer "+f.tokens[owner] {
		http.Error(w, `{"message":"Bad credentials"}`, 401)
		return
	}
	if err := queryOnly(posted.Query); err != nil {
		t.Error(err)
		http.Error(w, "write refused", 400)
		return
	}
	matches := fixtureAliases.FindAllStringSubmatch(posted.Query, -1)
	if len(matches) > factsBatch {
		t.Errorf("batch has %d pulls", len(matches))
	}
	heads := fixtureHeadAliases.FindAllStringSubmatch(posted.Query, -1)
	if len(heads) > headBatch {
		t.Errorf("batch has %d heads", len(heads))
	}
	cost, limit, reset := 1, 100000, f.cfg.Now().Add(time.Hour)
	if f.recorded != nil {
		if f.recorded.queryLimit > 0 {
			limit = f.recorded.queryLimit
		}
		if !probe && f.recorded.queryCost > 0 {
			cost = f.recorded.queryCost
		}
		if !f.recorded.reset.IsZero() {
			reset = f.recorded.reset
		}
		if !probe && f.recorded.queryError == "no-data" {
			fmt.Fprint(w, `{"errors":[{"message":"synthetic no data"}]}`)
			return
		}
	}
	if probe {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"rateLimit": map[string]any{"cost": cost, "remaining": limit - cost, "limit": limit, "resetAt": reset}}})
		return
	}
	selections := map[string]any{}
	var failures []any
	for _, match := range matches {
		n, _ := strconv.Atoi(match[1])
		alias := "p" + match[1]
		if f.recorded != nil && f.recorded.aliasError && n == 20 {
			selections[alias] = nil
			failures = append(failures, map[string]any{"message": "synthetic alias failure", "path": []string{"repository", alias}})
			continue
		}
		base, ref, created := "main", "other", "2001-03-05T09:40:00Z"
		switch n {
		case 10:
			ref = "legion/ACME-1"
		case 20:
			ref = "legion/ACME-1-two"
			if f.deletedBase != "" {
				base = f.deletedBase
			}
		case 40:
			ref, base = "legion/ACME-1-four", f.sharedBranch
		case 30:
			ref, created = "legion/ACME-1-three", "2001-03-05T12:20:00Z"
		case 77:
			created = "2001-03-05T10:50:00Z"
		default:
			created = "2001-03-05T10:01:00Z"
		}
		nodes := []any{}
		hasNext, cursor := false, "last-cursor"
		var stack any
		if f.recorded != nil {
			if n == 10 {
				if _, more := posted.Variables["c10"]; !more {
					nodes = append(nodes, map[string]any{"__typename": "ConvertToDraftEvent", "createdAt": "2001-03-05T10:05:00Z"})
					hasNext, cursor = true, "second-page"
				} else {
					nodes = []any{
						map[string]any{"__typename": "ReadyForReviewEvent", "createdAt": "2001-03-05T10:10:00Z"},
						map[string]any{"__typename": "HeadRefForcePushedEvent", "createdAt": "2001-03-05T10:20:00Z", "beforeCommit": map[string]string{"oid": f.head10}, "afterCommit": map[string]string{"oid": fixtureForcedHead}},
						map[string]any{"__typename": "BaseRefChangedEvent", "createdAt": "2001-03-05T10:25:00Z", "previousRefName": "release", "currentRefName": "main"},
						map[string]any{"__typename": "AddedToStackEvent", "createdAt": "2001-03-05T10:30:00Z", "stackId": "S_7", "stackNumber": 7},
						map[string]any{"__typename": "RemovedFromStackEvent", "createdAt": "2001-03-05T10:35:00Z", "stackId": "S_7", "stackNumber": 7},
						map[string]any{"__typename": "AddedToStackEvent", "createdAt": "2001-03-05T10:40:00Z", "stackId": "S_8", "stackNumber": 8},
						map[string]any{"__typename": "RemovedFromStackEvent", "createdAt": "2001-03-05T10:45:00Z", "stackId": "S_8", "stackNumber": 8},
					}
				}
			}
			if n == 20 {
				stack = map[string]any{"number": 7, "baseRefName": "main"}
			}
		}
		selections[alias] = map[string]any{"isDraft": false, "headRefName": ref, "baseRefName": base, "createdAt": created, "stack": stack,
			"timelineItems": map[string]any{"nodes": nodes, "totalCount": 283, "pageInfo": map[string]any{"hasNextPage": hasNext, "endCursor": cursor}}}
	}
	// Without the recorded answers the fake gives no head's commit, so each is read over REST.
	if f.recorded != nil {
		for _, head := range heads {
			alias, sha := head[1], head[2]
			selection, failed := f.headSelection(sha)
			selections[alias] = selection
			if failed {
				failures = append(failures, map[string]any{"message": "synthetic head failure", "path": []string{"repository", alias}})
			}
		}
	}
	answer := map[string]any{"data": map[string]any{"rateLimit": map[string]any{"cost": cost, "remaining": limit - cost, "limit": limit, "resetAt": reset}, "repository": selections}}
	if len(failures) > 0 {
		answer["errors"] = failures
	}
	if f.recorded != nil && f.recorded.queryError == "errors-with-data" {
		answer["errors"] = []any{map[string]any{"message": "synthetic whole-query failure"}}
	}
	_ = json.NewEncoder(w).Encode(answer)
}

// headSelection is the fake's GraphQL answer of one head's results (headSelection): the check runs
// and the status the REST fake serves of it, and whether the answer names an error of its alias,
// as it does of the forced head under failHead.
func (f *fixture) headSelection(sha string) (any, bool) {
	if f.recorded.failHead && sha == fixtureForcedHead {
		return nil, true
	}
	whole := map[string]any{"hasNextPage": false}
	suites := []any{}
	var status any
	if sha == f.head20 && !f.recorded.noStatuses {
		status = map[string]any{"state": "SUCCESS"}
	}
	suitesNext := false
	if sha == f.head10 {
		switch f.recorded.headAnswer {
		case "null":
			return nil, false
		case "alias-error":
			return nil, true
		}
		suitesNext = f.recorded.headAnswer == "suites-next"
		var app any = map[string]any{"databaseId": 7, "slug": "legion-reviewer"}
		if f.recorded.headAnswer == "no-app" {
			app = nil
		}
		suites = append(suites,
			// The later attempt first: the collector orders a head's runs by their ids.
			map[string]any{"app": app, "checkRuns": map[string]any{
				"pageInfo": map[string]any{"hasNextPage": f.recorded.headAnswer == "runs-next"},
				"nodes": []any{
					map[string]any{"databaseId": 2, "name": "ci/test", "status": "COMPLETED", "conclusion": "SKIPPED",
						"startedAt": "2001-03-05T10:03:00Z", "completedAt": "2001-03-05T10:02:00Z"},
					map[string]any{"databaseId": 1, "name": "ci/test", "status": "COMPLETED", "conclusion": "FAILURE",
						"startedAt": "2001-03-05T10:00:00Z", "completedAt": "2001-03-05T10:01:00Z"},
				}}},
			map[string]any{"app": map[string]any{"databaseId": 15368, "slug": "github-actions"}, "checkRuns": map[string]any{
				"pageInfo": whole,
				"nodes": []any{map[string]any{"databaseId": 3, "name": "ci/lint", "status": "IN_PROGRESS", "conclusion": nil,
					"startedAt": "2001-03-05T10:04:00Z", "completedAt": nil}}}},
			// A suite with no runs, as one GitHub requested and no App answered, names no App.
			map[string]any{"app": nil, "checkRuns": map[string]any{"pageInfo": whole, "nodes": []any{}}})
	}
	return map[string]any{"oid": sha, "status": status,
		"checkSuites": map[string]any{"pageInfo": map[string]any{"hasNextPage": suitesNext}, "nodes": suites}}, false
}

func (f *fixture) serveAdmin(t *testing.T, w http.ResponseWriter, r *http.Request) bool {
	t.Helper()
	p := r.URL.Path
	switch {
	case p == "/repos/acme/repo-1/rulesets":
		if r.URL.Query().Get("includes_parents") != "true" {
			t.Error("parent rulesets not requested")
		}
		extra := ""
		if f.recorded.orgRuleset {
			extra = `,{"id":3,"target":"branch","source_type":"Organization","source":"acme"}`
		}
		fmt.Fprintf(w, `[{"id":%d,"target":"branch","source_type":"Repository","source":"acme/repo-1"},`+
			`{"id":2,"target":"tag","source_type":"Repository","source":"acme/repo-1"}%s]`, fixtureRuleset, extra)
	case p == fmt.Sprintf("/repos/acme/repo-1/rulesets/%d", fixtureRuleset):
		fmt.Fprintf(w, `{"id":%d,"name":"branch checks","target":"branch","source_type":"Repository","enforcement":"active","conditions":{"ref_name":{"include":["refs/heads/**"],"exclude":[]}},"rules":[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"ci/test","integration_id":7}]}}]}`, fixtureRuleset)
	case p == "/repos/acme/repo-1/rulesets/2":
		fmt.Fprint(w, `{"id":2,"name":"tag checks","target":"tag","source_type":"Repository","enforcement":"active","conditions":{"ref_name":{"include":["refs/tags/**"],"exclude":[]}},"rules":[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"tag/only","integration_id":7}]}}]}`)
	case p == "/orgs/acme/rulesets/3":
		http.Error(w, `{"message":"Resource not accessible by integration"}`, 403)
	case p == "/repos/acme/repo-1/branches/main/protection":
		http.Error(w, `{"message":"Branch not protected"}`, 404)
	case p == "/repos/acme/repo-1/branches/release/protection":
		http.Error(w, `{"message":"synthetic branch refusal"}`, 403)
	case p == "/repos/acme/repo-1/collaborators":
		if r.URL.Query().Get("affiliation") != "direct" {
			t.Error("collaborators not direct")
		}
		fmt.Fprint(w, `[{"login":"alice","role_name":"write","permissions":{"push":true}}]`)
	case p == "/repos/acme/repo-1/teams":
		fmt.Fprint(w, `[{"slug":"reviewers","permission":"push","parent":{"slug":"parent-team"}}]`)
	case p == "/orgs/acme/teams/parent-team":
		fmt.Fprint(w, `{"slug":"parent-team","parent":null}`)
	case p == "/orgs/acme/teams/reviewers/members":
		fmt.Fprint(w, `[{"login":"person-2"}]`)
	case p == "/orgs/acme/teams/parent-team/members":
		fmt.Fprint(w, `[{"login":"bob"}]`)
	case p == "/orgs/acme":
		fmt.Fprint(w, `{"default_repository_permission":"read"}`)
	case p == "/orgs/acme/members":
		if r.URL.Query().Get("role") == "admin" {
			fmt.Fprint(w, `[]`)
		} else {
			fmt.Fprint(w, `[{"login":"alice"},{"login":"carol"}]`)
		}
	case p == "/orgs/acme/installations" && f.recorded.installationsRefused:
		http.Error(w, `{"message":"Resource not accessible by integration"}`, 403)
	case p == "/orgs/acme/installations":
		fmt.Fprint(w, `{"total_count":1,"installations":[{"id":70,"app_id":7,"app_slug":"legion-reviewer","repository_selection":"all","permissions":{"contents":"write"},"suspended_at":null}]}`)
	case p == "/orgs/acme/audit-log":
		phrase := r.URL.Query().Get("phrase")
		if r.URL.Query().Get("order") != "asc" || r.URL.Query().Get("per_page") != "100" {
			t.Error("audit ordering or page size")
		}
		switch {
		case strings.HasPrefix(phrase, "action:team ") && f.recorded.auditRefused:
			http.Error(w, `{"message":"synthetic audit refusal"}`, 403)
		case strings.HasPrefix(phrase, "action:repo "):
			if !strings.Contains(phrase, "-action:repo.download_zip") {
				t.Error("missing negated qualifier")
			}
			if r.URL.Query().Get("after") == "" {
				// The second entry stands after the snapshots' read: it is left out, and the
				// page after it is read all the same.
				w.Header().Set("Link", `<`+requestURL(r)+`&after=next-cursor>; rel="next"`)
				fmt.Fprint(w, `[{"@timestamp":983790000000,"action":"repo.update_member","repo":"acme/repo-1","user":"alice","old_repo_permission":"read","new_repo_permission":"write","actor":"must-not-retain","token_id":7},`+
					`{"@timestamp":983800800000,"action":"repo.add_member","repo":"acme/repo-1","user":"carol","permission":"write"}]`)
			} else {
				fmt.Fprint(w, `[]`)
			}
		default:
			fmt.Fprint(w, `[]`)
		}
	default:
		t.Errorf("unexpected admin read: %s", r.URL.RequestURI())
		http.NotFound(w, r)
	}
	return true
}
