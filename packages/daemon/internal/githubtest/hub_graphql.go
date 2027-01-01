package githubtest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"time"
)

func (h *Hub) graphQL(w http.ResponseWriter, r *http.Request, auth hubCredential) bool {
	var body struct {
		Query, OperationName string
		Variables            map[string]any
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body) != nil {
		return hubGraphError(w, "invalid request", false)
	}
	fields, err := hubGraphParse(body.Query, body.OperationName, body.Variables)
	if err != nil {
		return hubGraphError(w, err.Error(), false)
	}
	for _, field := range fields {
		switch field.name {
		case "viewer", "user", "repositoryOwner", "organization", "repository", "node", "nodes", "search", "rateLimit", "__type",
			"createPullRequest", "mergePullRequest", "updatePullRequest", "closePullRequest", "reopenPullRequest",
			"addPullRequestReview", "addComment", "dequeuePullRequest":
		default:
			return hubGraphError(w, "fake GitHub does not serve "+field.name, false)
		}
	}
	if auth.kind == "invalid" {
		return hubGraphError(w, "Bad credentials", true)
	}
	data := map[string]any{}
	for _, field := range fields {
		var value any
		switch field.name {
		case "viewer":
			value = h.graphViewer(auth, field.fields)
		case "user", "repositoryOwner", "organization":
			value = hubGraphUser(hubString(field.args["login"]))
		case "repository":
			key := strings.ToLower(hubString(field.args["owner"]) + "/" + hubString(field.args["name"]))
			if g := h.repos[key]; g != nil && auth.allows(g) {
				value = g.graphRepository(field.fields)
			}
		case "node":
			value = h.graphNode(auth, hubString(field.args["id"]), field.fields)
		case "nodes":
			ids, _ := field.args["ids"].([]any)
			nodes := make([]any, 0, len(ids))
			for _, id := range ids {
				nodes = append(nodes, h.graphNode(auth, hubString(id), field.fields))
			}
			value = nodes
		case "search":
			value = h.graphSearch(auth, field)
		case "__type":
			value = hubGraphType(hubString(field.args["name"]))
		case "rateLimit":
			value = map[string]any{"limit": 5000, "remaining": 4999, "used": 1, "cost": 1}
		default:
			value, err = h.graphMutation(r, field, auth)
			if err != nil {
				return hubGraphError(w, err.Error(), true)
			}
		}
		data[field.key] = hubGraphAliases(value, field.fields)
	}
	hubJSON(w, 200, map[string]any{"data": data})
	return true
}

func hubGraphError(w http.ResponseWriter, message string, served bool) bool {
	hubJSON(w, 200, map[string]any{"errors": []map[string]string{{"message": message}}})
	return served
}

func hubGraphType(name string) any {
	var fields []string
	switch name {
	case "PullRequest":
		fields = strings.Fields("id number title body url state author isDraft baseRefName headRefName headRefOid commits files reviews reviewDecision mergeStateStatus mergeQueueEntry autoMergeRequest statusCheckRollup")
	case "StatusCheckRollupContextConnection":
		fields = strings.Fields("nodes edges pageInfo totalCount checkRunCount statusContextCount")
	case "WorkflowRun":
		fields = strings.Fields("databaseId workflow url event status conclusion")
	default:
		return nil
	}
	rows := make([]any, 0, len(fields))
	for _, field := range fields {
		rows = append(rows, map[string]any{"name": field})
	}
	return map[string]any{"name": name, "kind": "OBJECT", "fields": rows}
}

func hubString(v any) string {
	value, _ := v.(string)
	return value
}

func hubNumber(v any) int {
	switch value := v.(type) {
	case float64:
		return int(value)
	case string:
		n, _ := strconv.Atoi(value)
		return n
	case int:
		return value
	}
	return 0
}

func hubGraphAliases(value any, fields []hubGraphField) any {
	if len(fields) == 0 {
		return value
	}
	switch v := value.(type) {
	case map[string]any:
		if v == nil {
			return nil
		}
		out := make(map[string]any, len(fields))
		for _, field := range fields {
			if value, ok := v[field.key]; ok {
				out[field.key] = hubGraphAliases(value, field.fields)
			} else if value, ok := v[field.name]; ok {
				out[field.key] = hubGraphAliases(value, field.fields)
			}
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = hubGraphAliases(item, fields)
		}
		return out
	default:
		return value
	}
}

func hubConnection(nodes []any, args map[string]any) map[string]any {
	total := len(nodes)
	start, end := 0, total
	if cursor := hubString(args["after"]); cursor != "" {
		start = min(max(0, hubNumber(cursor)), end)
	}
	if cursor := hubString(args["before"]); cursor != "" {
		end = max(start, min(end, hubNumber(cursor)-1))
	}
	if first := hubNumber(args["first"]); first > 0 {
		end = start + min(first, end-start)
	}
	if last := hubNumber(args["last"]); last > 0 {
		start = end - min(last, end-start)
	}
	edges := make([]any, 0, end-start)
	for i, node := range nodes[start:end] {
		edges = append(edges, map[string]any{"node": node, "cursor": strconv.Itoa(start + i + 1)})
	}
	return map[string]any{"nodes": nodes[start:end], "edges": edges, "totalCount": total, "issueCount": total,
		"pageInfo": map[string]any{"hasNextPage": end < total, "hasPreviousPage": start > 0, "startCursor": strconv.Itoa(start + 1), "endCursor": strconv.Itoa(end)}}
}

func hubNoNodes() map[string]any { return hubConnection([]any{}, nil) }

func hubGraphUser(login string) map[string]any {
	u := hubUser(login)
	u["databaseId"], u["id"], u["url"] = u["id"], "U_hub_"+login, u["html_url"]
	u["name"], u["__typename"], u["isViewer"] = login, u["type"], false
	return u
}

func (h *Hub) graphViewer(auth hubCredential, fields []hubGraphField) map[string]any {
	user := hubGraphUser(auth.actor)
	user["isViewer"] = true
	for _, field := range fields {
		if field.name == "repositories" {
			rows := []any{}
			for _, repo := range h.installationRepos(auth.owner, auth.repositories) {
				rows = append(rows, repo)
			}
			user[field.key] = hubConnection(rows, field.args)
		}
	}
	return user
}

func (g *hubRepository) graphRepoInfo() map[string]any {
	return map[string]any{"__typename": "Repository", "id": g.nodeID(), "databaseId": g.id, "name": g.name, "nameWithOwner": g.fullName(),
		"owner": map[string]any{"login": g.owner, "id": "O_hub_" + g.owner, "__typename": "Organization"}, "url": g.webURL(),
		"sshUrl": "git@github.com:" + g.fullName() + ".git", "isPrivate": false, "visibility": "PUBLIC", "viewerPermission": "ADMIN",
		"isFork": false, "isArchived": false, "isEmpty": false, "parent": nil, "hasIssuesEnabled": true, "hasWikiEnabled": true,
		"hasProjectsEnabled": false, "autoMergeAllowed": false, "mergeCommitAllowed": true, "squashMergeAllowed": true, "rebaseMergeAllowed": true,
		"deleteBranchOnMerge": false, "mergeQueue": nil, "isMergeQueueEnabled": false, "description": "", "homepageUrl": "",
		"stargazerCount": 0, "forkCount": 0, "primaryLanguage": nil, "repositoryTopics": hubNoNodes(), "labels": hubNoNodes(),
		"assignableUsers": hubNoNodes(), "mentionableUsers": hubNoNodes(), "milestones": hubNoNodes(), "projectsV2": hubNoNodes()}
}

func (g *hubRepository) graphRepository(fields []hubGraphField) map[string]any {
	g.mu.Lock()
	defer g.mu.Unlock()
	repo := g.graphRepoInfo()
	repo["defaultBranchRef"] = g.graphRef(g.defaultBranch)
	for _, field := range fields {
		switch field.name {
		case "pullRequest", "issueOrPullRequest":
			if p, found := g.pullNumbered(strconv.Itoa(hubNumber(field.args["number"]))); found {
				repo[field.key] = g.graphPull(g.currentPull(p), field.fields)
			} else {
				repo[field.key] = nil
			}
		case "pullRequests":
			rows := []any{}
			for _, p := range slices.Backward(g.pulls) {
				if hubGraphPullMatches(p, field.args) {
					rows = append(rows, g.graphPull(g.currentPull(p), hubGraphNodeFields(field)))
				}
			}
			repo[field.key] = hubConnection(rows, field.args)
		case "object":
			ref := hubString(field.args["oid"])
			if ref == "" {
				ref = strings.TrimPrefix(hubString(field.args["expression"]), "refs/heads/")
			}
			head, _ := g.commitOf(ref)
			if head != "" {
				repo[field.key] = g.graphCommit(head)
			} else {
				repo[field.key] = nil
			}
		case "ref":
			repo[field.key] = g.graphRef(strings.TrimPrefix(hubString(field.args["qualifiedName"]), "refs/heads/"))
		case "refs":
			rows := []any{}
			for _, branch := range slices.Sorted(maps.Keys(g.heads())) {
				rows = append(rows, g.graphRef(branch))
			}
			repo[field.key] = hubConnection(rows, field.args)
		case "label", "milestone", "issue":
			repo[field.key] = nil
		}
	}
	return repo
}

func (g *hubRepository) graphRef(branch string) map[string]any {
	head, _ := g.head(branch)
	if head == "" {
		return nil
	}
	var rule any
	if branch == g.defaultBranch && len(g.required) != 0 {
		rule = map[string]any{"requiresStatusChecks": true, "requiresStrictStatusChecks": true, "requiredStatusCheckContexts": g.required,
			"requiresApprovingReviews": false, "requiredApprovingReviewCount": 0, "requiresMergeQueue": false}
	}
	return map[string]any{"__typename": "Ref", "id": "REF_hub_" + strconv.FormatInt(g.id, 10) + "_" + branch, "name": branch,
		"branchProtectionRule": rule, "refUpdateRule": rule, "target": g.graphCommit(head), "repository": g.graphRepoInfo()}
}

func hubPullState(p PullRequest) string {
	if p.Merged {
		return "MERGED"
	}
	return strings.ToUpper(p.State)
}

func hubGraphPullMatches(p PullRequest, args map[string]any) bool {
	for key, actual := range map[string]string{"headRefName": p.Head, "baseRefName": p.Base} {
		if want := hubString(args[key]); want != "" && want != actual {
			return false
		}
	}
	if states, ok := args["states"].([]any); ok && len(states) > 0 {
		return slices.Contains(states, any(hubPullState(p)))
	}
	return hubString(args["states"]) == "" || hubString(args["states"]) == hubPullState(p)
}

func hubGraphNodeFields(field hubGraphField) []hubGraphField {
	var fields []hubGraphField
	for _, child := range field.fields {
		if child.name == "nodes" {
			fields = append(fields, child.fields...)
		}
		if child.name == "edges" {
			for _, edge := range child.fields {
				if edge.name == "node" {
					fields = append(fields, edge.fields...)
				}
			}
		}
	}
	return fields
}

func (h *Hub) graphSearch(auth hubCredential, field hubGraphField) map[string]any {
	query := hubString(field.args["query"])
	rows := []any{}
	for _, key := range slices.Sorted(maps.Keys(h.repos)) {
		g := h.repos[key]
		if !auth.allows(g) || (strings.Contains(query, "repo:") && !strings.Contains(strings.ToLower(query), "repo:"+key)) {
			continue
		}
		g.mu.Lock()
		for _, p := range slices.Backward(g.pulls) {
			if (strings.Contains(query, "is:open") && p.State != "open") || (strings.Contains(query, "is:merged") && !p.Merged) ||
				(strings.Contains(query, "is:closed") && p.State != "closed") {
				continue
			}
			rows = append(rows, g.graphPull(g.currentPull(p), hubGraphNodeFields(field)))
		}
		g.mu.Unlock()
	}
	return hubConnection(rows, field.args)
}

// graphNode answers nil, as GitHub's NOT_FOUND does, for a node in a repository the
// credential cannot read.
func (h *Hub) graphNode(auth hubCredential, id string, fields []hubGraphField) any {
	for _, g := range h.repos {
		if !auth.allows(g) {
			continue
		}
		if id == g.nodeID() {
			return g.graphRepository(fields)
		}
		prefix := "REF_hub_" + strconv.FormatInt(g.id, 10) + "_"
		if branch, ok := strings.CutPrefix(id, prefix); ok {
			g.mu.Lock()
			defer g.mu.Unlock()
			return g.graphRef(branch)
		}
		g.mu.Lock()
		for _, p := range g.pulls {
			if id == g.pullID(p.Number) {
				result := g.graphPull(g.currentPull(p), fields)
				g.mu.Unlock()
				return result
			}
		}
		g.mu.Unlock()
	}
	return nil
}

func (g *hubRepository) graphPull(p PullRequest, fields []hubGraphField) map[string]any {
	url := fmt.Sprintf("%s/pull/%d", g.webURL(), p.Number)
	var mergedAt, closedAt, mergeCommit any
	if !p.closedAt.IsZero() {
		closedAt = p.closedAt
	}
	if p.Merged {
		mergedAt, mergeCommit = p.MergedAt, map[string]any{"oid": p.MergeCommitSHA}
	}
	mergeable := "CONFLICTING"
	canMerge := g.mergeable(p)
	if canMerge {
		mergeable = "MERGEABLE"
	}
	latest := map[string]string{}
	for _, review := range g.reviews[p.Number] {
		if state := hubString(review["state"]); state != "COMMENTED" {
			latest[hubString(review["user"].(map[string]any)["login"])] = state
		}
	}
	decision := ""
	for _, state := range latest {
		if state == "CHANGES_REQUESTED" {
			decision = state
			break
		}
		decision = state
	}
	result := map[string]any{"__typename": "PullRequest", "id": g.pullID(p.Number), "databaseId": g.id*10000 + int64(p.Number), "number": p.Number,
		"title": p.Title, "body": p.Body, "bodyText": p.Body, "bodyHTML": p.Body, "url": url, "state": hubPullState(p),
		"isDraft": p.draft, "merged": p.Merged, "closed": p.State == "closed", "mergedAt": mergedAt, "closedAt": closedAt, "mergeCommit": mergeCommit,
		"headRefName": p.Head, "headRefOid": p.headSHA, "baseRefName": p.Base, "baseRefOid": p.baseSHA, "headRepository": g.graphRepoInfo(),
		"headRepositoryOwner": map[string]any{"login": g.owner}, "baseRepository": g.graphRepoInfo(), "repository": g.graphRepoInfo(),
		"isCrossRepository": false, "maintainerCanModify": true, "mergeable": mergeable, "mergeStateStatus": strings.ToUpper(g.mergeState(p, canMerge)),
		"isInMergeQueue": false, "mergeQueueEntry": nil, "autoMergeRequest": nil,
		"author": hubGraphUser(p.author), "viewerDidAuthor": false, "reviewDecision": decision, "reviewThreads": hubNoNodes(),
		"reviewRequests": hubNoNodes(), "assignees": hubNoNodes(), "labels": hubNoNodes(), "projectItems": hubNoNodes(), "milestone": nil,
		"closingIssuesReferences": hubNoNodes(), "createdAt": p.createdAt, "updatedAt": p.updatedAt, "additions": 0, "deletions": 0}
	for _, field := range fields {
		switch field.name {
		case "headRef":
			result[field.key] = g.graphRef(p.Head)
		case "baseRef":
			result[field.key] = g.graphRef(p.Base)
		case "changedFiles":
			files, _ := g.pullFiles(p)
			result[field.key] = len(files)
		case "commits":
			commits, _ := g.PullCommits(p.baseSHA, p.headSHA)
			nodes := []any{}
			for _, row := range commits {
				nodes = append(nodes, map[string]any{"commit": g.graphCommit(hubString(row["sha"]))})
			}
			result[field.key] = hubConnection(nodes, field.args)
		case "statusCheckRollup":
			result[field.key] = g.graphChecks(p.headSHA, field.fields)
		case "reviews", "latestReviews", "latestOpinionatedReviews", "comments":
			rows := g.reviews[p.Number]
			if field.name == "comments" {
				rows = g.comments[p.Number]
			}
			if field.name == "latestReviews" || field.name == "latestOpinionatedReviews" {
				seen := map[string]bool{}
				rows = []map[string]any{}
				for _, row := range slices.Backward(g.reviews[p.Number]) {
					login := hubString(row["user"].(map[string]any)["login"])
					if !seen[login] && (field.name != "latestOpinionatedReviews" || row["state"] != "COMMENTED") {
						seen[login] = true
						rows = append(rows, row)
					}
				}
			}
			nodes := []any{}
			for _, row := range rows {
				nodes = append(nodes, hubGraphMessage(row))
			}
			result[field.key] = hubConnection(nodes, field.args)
		case "files":
			files, _ := g.pullFiles(p)
			nodes := []any{}
			for _, file := range files {
				nodes = append(nodes, map[string]any{"path": file["filename"], "changeType": strings.ToUpper(file["status"]), "additions": 0, "deletions": 0})
			}
			result[field.key] = hubConnection(nodes, field.args)
		case "timelineItems", "timeline":
			nodes := []any{}
			types, _ := field.args["itemTypes"].([]any)
			if len(types) == 0 || slices.Contains(types, any("PULL_REQUEST_REVIEW")) {
				for _, review := range g.reviews[p.Number] {
					row := hubGraphMessage(review)
					row["__typename"], row["createdAt"] = "PullRequestReview", review["submitted_at"]
					nodes = append(nodes, row)
				}
			}
			for _, event := range g.events[p.Number] {
				if len(types) > 0 && !slices.Contains(types, any(strings.ToUpper(hubString(event["event"]))+"_EVENT")) {
					continue
				}
				typename := map[string]string{"closed": "ClosedEvent", "merged": "MergedEvent", "reopened": "ReopenedEvent"}[hubString(event["event"])]
				nodes = append(nodes, map[string]any{"__typename": typename, "createdAt": event["created_at"], "actor": hubGraphUser(hubString(event["actor"].(map[string]any)["login"])), "commit": map[string]any{"oid": event["commit_id"]}, "mergeRefName": p.Base})
			}
			slices.SortStableFunc(nodes, func(a, b any) int {
				return a.(map[string]any)["createdAt"].(time.Time).Compare(b.(map[string]any)["createdAt"].(time.Time))
			})
			result[field.key] = hubConnection(nodes, field.args)
		}
	}
	return result
}

func hubGraphMessage(row map[string]any) map[string]any {
	return map[string]any{"id": row["node_id"], "databaseId": row["id"], "body": row["body"], "author": hubGraphUser(hubString(row["user"].(map[string]any)["login"])),
		"url": row["html_url"], "state": row["state"], "submittedAt": row["submitted_at"], "createdAt": row["created_at"], "updatedAt": row["updated_at"],
		"commit": map[string]any{"oid": row["commit_id"]}, "includesCreatedEdit": false, "authorAssociation": "MEMBER", "viewerDidAuthor": false}
}

func (g *hubRepository) graphCommit(sha string) map[string]any {
	out, _ := g.git("show", "-s", "--format=%H%n%cI%n%aI%n%s%n%B", sha)
	f := strings.SplitN(out, "\n", 5)
	result := map[string]any{"__typename": "Commit", "oid": sha, "id": "C_hub_" + sha, "url": g.webURL() + "/commit/" + sha,
		"statusCheckRollup": g.graphChecks(sha, nil), "status": nil, "checkSuites": hubNoNodes()}
	if len(f) == 5 {
		result["committedDate"], result["authoredDate"], result["messageHeadline"], result["message"] = f[1], f[2], f[3], f[4]
		result["messageBody"] = strings.TrimSpace(strings.TrimPrefix(f[4], f[3]))
	}
	for _, ci := range slices.Backward(g.ci) {
		if ci.head == sha {
			result["checkSuites"] = hubConnection([]any{map[string]any{"id": "CS_hub_" + strconv.FormatInt(ci.suiteID, 10),
				"databaseId": ci.suiteID, "status": "COMPLETED", "conclusion": strings.ToUpper(ci.conclusion), "app": map[string]any{"databaseId": hubActionsAppID, "slug": "github-actions"}}}, nil)
			break
		}
	}
	return result
}

func (g *hubRepository) graphChecks(sha string, fields []hubGraphField) map[string]any {
	for _, ci := range slices.Backward(g.ci) {
		if ci.head != sha {
			continue
		}
		check := ci.check(g)
		node := map[string]any{"__typename": "CheckRun", "name": "gate", "status": "COMPLETED", "conclusion": strings.ToUpper(ci.conclusion),
			"startedAt": ci.at, "completedAt": ci.at, "detailsUrl": check["details_url"], "url": check["html_url"], "isRequired": slices.Contains(g.required, "gate"),
			"checkSuite": map[string]any{"workflowRun": map[string]any{"databaseId": ci.runID, "event": "pull_request",
				"url": ci.run(g)["html_url"], "workflow": map[string]any{"name": "CI"}}}}
		nodes := []any{node}
		state := map[string]any{"state": strings.ToUpper(ci.conclusion), "contexts": hubConnection(nodes, nil)}
		for _, f := range fields {
			if f.name == "contexts" {
				state[f.key] = hubConnection(nodes, f.args)
			}
		}
		return state
	}
	return nil
}

func (h *Hub) graphMutation(r *http.Request, field hubGraphField, auth hubCredential) (any, error) {
	actor := auth.actor
	input, _ := field.args["input"].(map[string]any)
	if input == nil {
		return nil, fmt.Errorf("missing input for %s", field.name)
	}
	var repo *hubRepository
	var number int
	for _, g := range h.repos {
		if field.name == "createPullRequest" && input["repositoryId"] == g.nodeID() {
			repo = g
			break
		}
		id := hubString(input["pullRequestId"])
		if field.name == "addComment" {
			id = hubString(input["subjectId"])
		}
		if n, ok := strings.CutPrefix(id, fmt.Sprintf("PR_hub_%d_", g.id)); ok {
			repo, number = g, hubNumber(n)
			break
		}
	}
	if repo == nil || !auth.allows(repo) {
		return nil, fmt.Errorf("could not resolve the repository or pull request for %s", field.name)
	}
	var method, path string
	var requestBody map[string]any
	switch field.name {
	case "createPullRequest":
		method, requestBody = http.MethodPost, map[string]any{"head": input["headRefName"], "base": input["baseRefName"],
			"title": input["title"], "body": input["body"], "draft": input["draft"]}
	case "mergePullRequest":
		method, path = http.MethodPut, fmt.Sprintf("%d/merge", number)
		sha := hubString(input["expectedHeadOid"])
		if sha == "" {
			repo.mu.Lock()
			p, _ := repo.pullNumbered(strconv.Itoa(number))
			sha = repo.currentPull(p).headSHA
			repo.mu.Unlock()
		}
		requestBody = map[string]any{"sha": sha, "merge_method": strings.ToLower(hubString(input["mergeMethod"])), "commit_title": input["commitHeadline"], "commit_message": input["commitBody"]}
	case "addPullRequestReview":
		method, path = http.MethodPost, fmt.Sprintf("%d/reviews", number)
		requestBody = map[string]any{"body": input["body"], "event": input["event"], "commit_id": input["commitOID"]}
	case "updatePullRequest", "closePullRequest", "reopenPullRequest":
		method, path = http.MethodPatch, strconv.Itoa(number)
		requestBody = map[string]any{"base": input["baseRefName"], "title": input["title"], "body": input["body"], "state": strings.ToLower(hubString(input["state"]))}
		if field.name == "closePullRequest" {
			requestBody["state"] = "closed"
		}
		if field.name == "reopenPullRequest" {
			requestBody["state"] = "open"
		}
	case "dequeuePullRequest", "addComment":
		repo.mu.Lock()
		defer repo.mu.Unlock()
		p, found := repo.pullNumbered(strconv.Itoa(number))
		if !found {
			return nil, fmt.Errorf("could not resolve pull request %d", number)
		}
		if field.name == "dequeuePullRequest" {
			return map[string]any{"pullRequest": repo.graphPull(repo.currentPull(p), nil)}, nil
		}
		comment := h.addComment(repo, p, hubString(input["body"]), actor)
		return map[string]any{"clientMutationId": input["clientMutationId"], "commentEdge": map[string]any{"node": hubGraphMessage(comment)}, "subject": repo.graphPull(repo.currentPull(p), nil)}, nil
	}
	for key, value := range requestBody {
		if value == nil || (key == "state" && value == "") {
			delete(requestBody, key)
		}
	}
	body, err := json.Marshal(requestBody)
	if err != nil {
		return nil, err
	}
	request := httptest.NewRequestWithContext(r.Context(), method, "/"+path, bytes.NewReader(body))
	request.Header = r.Header.Clone()
	answer := httptest.NewRecorder()
	h.servePull(answer, request, repo, path, actor)
	if answer.Code >= 300 {
		var refusal struct {
			Message string
			Errors  []struct{ Message string }
		}
		_ = json.Unmarshal(answer.Body.Bytes(), &refusal)
		if len(refusal.Errors) > 0 && refusal.Errors[0].Message != "" {
			refusal.Message = refusal.Errors[0].Message
		}
		return nil, fmt.Errorf("%s (%s)", refusal.Message, field.name)
	}
	repo.mu.Lock()
	defer repo.mu.Unlock()
	if number == 0 {
		number = len(repo.pulls)
	}
	p, _ := repo.pullNumbered(strconv.Itoa(number))
	out := map[string]any{"clientMutationId": input["clientMutationId"]}
	for _, subfield := range field.fields {
		if subfield.name == "pullRequest" {
			out[subfield.key] = repo.graphPull(repo.currentPull(p), subfield.fields)
		}
	}
	if field.name == "addPullRequestReview" {
		reviews := repo.reviews[number]
		out["pullRequestReview"] = hubGraphMessage(reviews[len(reviews)-1])
	}
	return out, nil
}
