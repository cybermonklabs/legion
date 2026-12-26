package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestCommentHydrationAccountingRejectsSeparatedSourceAndVisibilityReads(t *testing.T) {
	t.Parallel()
	_, handler, database, _ := browserDocumentServer(t)
	issue := createInteractionIssue(t, handler, "READBOUND", "A cold page's hydration accounting", "The body scope.\n")
	selected := createThreadComment(t, handler, issue.Key, map[string]any{"body": "A selected ordinary comment."}, "alice")
	offPage := createThreadComment(t, handler, issue.Key, map[string]any{"body": "An ordinary comment outside the selected page."}, "alice")
	message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "An unrelated post."}, "alice")
	document := createProjectDocument(t, handler, "READBOUND", "approval-notes.md", "The approval scope.\n")
	approval := requestApproval(t, handler, document.ID)
	discussion := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments", map[string]any{
		"body": "An approval reply outside the selected issue page.", "ask_id": approval.ID,
	}, "alice")
	wantStatus(t, "create the approval metadata's off-page reply", discussion, http.StatusCreated)
	rig := newRecordedRig(t, database, testServerOptions{}, nil)
	response, statements := rig.serve(t, newDispatchRequest(t, http.MethodGet,
		"/api/v2/issues/"+issue.Key+"/comments?limit=1&offset=0", nil, "alice"))
	wantStatus(t, "read the cold accounting control page", response, http.StatusOK)
	if page := decodeBody[commentsPage](t, response); len(page.Items) != 1 || page.Items[0].ID != selected.ID {
		t.Fatalf("the accounting control did not select its ordinary comment: %+v", page)
	}
	reads := measureRequest(t, database, statements)
	if !t.Run("unmodified request", func(t *testing.T) {
		requireCommentHydrationBudget(t, reads, "the unchanged cold request", 1, 0, 0, 0, true)
	}) {
		return
	}

	for _, control := range []struct {
		name, sql                       string
		key                             any
		repeats, quoted, direct, legacy int
	}{
		{"source selected by a literal instead of C.id", `select page_legacy_reply.id from messages page_legacy_reply where page_legacy_reply.id = $1::uuid`, message.ID, 1, 1, 1, 1},
		{"unclassified standalone visibility", `select extra_visibility.id from graph_nodes extra_visibility where extra_visibility.kind = 'message' and extra_visibility.id = $1`, message.ID, 1, 0, 0, 0},
		{"standalone artifact reads", `select extra_document.id from artifacts extra_document where extra_document.id = $1::uuid`, issue.PrimaryArtifactID, 3, 0, 0, 0},
		{"standalone off-page comment read", `select extra_comment.id from comments extra_comment where extra_comment.id = $1::uuid`, offPage.ID, 1, 0, 0, 0},
		{"owner approval metadata reads an off-page reply", openApprovalAsksStatement, []string{document.ID}, 1, 0, 0, 0},
	} {
		t.Run(control.name, func(t *testing.T) {
			sent := &storetest.SentStatements{}
			recorded := storetest.SentStore(t, database, sent)
			for range control.repeats {
				rows, err := recorded.Pool.Query(context.Background(), control.sql, control.key)
				if err != nil {
					t.Fatal(err)
				}
				for rows.Next() {
				}
				rows.Close()
				if err := rows.Err(); err != nil {
					t.Fatal(err)
				}
			}
			extra := measureRequest(t, database, sent.Statements())
			if control.sql == openApprovalAsksStatement {
				for _, plan := range extra.plans() {
					read := plan.reads[commentsTable]
					if read == nil || read.heap == 0 && read.entries == 0 && read.scans == 0 {
						t.Fatalf("approval metadata control on %s did not access comments: %s", plan.name, plan.reads)
					}
				}
			}
			for _, before := range []bool{false, true} {
				mutated := requestReads{custom: planReads{}, generic: planReads{}}
				mutated.statements = slices.Concat(reads.statements, extra.statements)
				if before {
					mutated.statements = slices.Concat(extra.statements, reads.statements)
				}
				for _, statement := range mutated.statements {
					if statement.skipped == "" {
						for relation, read := range statement.custom {
							addReads(mutated.custom.of(relation), read)
						}
						for relation, read := range statement.generic {
							addReads(mutated.generic.of(relation), read)
						}
					}
				}
				explaintest.RequireControlFails(t, control.name, fmt.Sprintf("separate hydration statements before page=%t", before),
					"the complete request from one with extra hydration reads", json.RawMessage(`{}`), func(tb testing.TB) {
						requireCommentHydrationBudget(tb, mutated, control.name, 1, control.quoted, control.direct, control.legacy, true)
					})
			}
		})
	}
}

const commentScopeFactsTable = "comment_scope_facts"

func commentHydrationPlanFailures(reads planReads, limit int, keyed bool) []string {
	var failures []string
	if read := reads[commentsTable]; read != nil && (read.heap != 0 || read.entries != 0 || read.scans != 0) {
		failures = append(failures, fmt.Sprintf("comments: %.0f heap rows, %.0f index entries, %.0f hydration scans/probes, want none",
			read.heap, read.entries, read.scans))
	}
	if keyed {
		for _, relation := range []string{commentScopeFactsTable, "artifacts"} {
			read := reads[relation]
			if read == nil {
				continue
			}
			if read.seqScan || read.heap > float64(2*limit) || read.entries > float64(2*limit) || read.scans > float64(2*limit) {
				failures = append(failures, fmt.Sprintf("%s: %.0f heap rows, %.0f index entries, %.0f scans/probes, seqscan=%t; bound %d keyed facts/document reads",
					relation, read.heap, read.entries, read.scans, read.seqScan, 2*limit))
			}
		}
	}
	return failures
}

func requireCommentHydrationBudget(t testing.TB, reads requestReads, what string, limit, quoted, directQuotes, legacyMessages int, keyed bool) {
	t.Helper()
	if legacyMessages < 0 || legacyMessages > directQuotes || directQuotes > quoted || quoted > limit {
		t.Errorf("%s: invalid selected quote counts Qm=%d Qam=%d Q=%d L=%d", what, legacyMessages, directQuotes, quoted, limit)
	}
	pageAt := -1
	for at, statement := range reads.statements {
		if statement.sql == issueCommentPageQuery || statement.sql == anchorCommentPageQuery || statement.sql == documentCommentPageQuery {
			if pageAt >= 0 {
				t.Errorf("%s: multiple captured comment-page selections", what)
			}
			pageAt = at
		}
	}
	if pageAt < 0 {
		t.Errorf("%s: no captured comment-page selection; hydration boundary is unknown", what)
		return
	}
	boundaries := commentHydrationBoundaryStatements(t)
	categories := []struct {
		name  string
		bound int
	}{
		{"page_legacy_reply", legacyMessages},
		{"page_legacy_post", legacyMessages},
		{"page_direct_scope", directQuotes},
		{"page_artifact_visibility", 2 * limit},
		{"page_quote_admission", quoted},
		{"page_quote_scope", directQuotes},
	}
	for index, plan := range reads.plans() {
		hydration, attributed := planReads{}, planReads{}
		classified := map[string]planReads{}
		exempted := map[string]bool{}
		for number, statement := range reads.statements {
			if statement.skipped != "" {
				if number >= pageAt && readVerbs[statementVerb(statement.sql)] {
					t.Errorf("%s on %s: unmeasured page/hydration read (%s): %s", what, plan.name, statement.skipped, oneLine(statement.sql))
				}
				continue
			}
			measured, nodes := statement.custom, statement.customNodes
			if index == 1 {
				measured, nodes = statement.generic, statement.genericNodes
			}
			if number == pageAt {
				for _, node := range nodes {
					if node.Loops > 0 && (node.Relation == "asks" || node.Relation == "messages" || node.Relation == "graph_nodes" ||
						node.Relation == "artifacts" || node.Relation == commentScopeFactsTable) {
						t.Errorf("%s on %s: page selection also executes hydration relation %s", what, plan.name, node)
					}
				}
				continue
			}
			if number < pageAt {
				if boundary, held := boundaries[statement.sql]; held && !exempted[statement.sql] {
					if read := measured[commentsTable]; read != nil {
						addReads(hydration.of(commentsTable), read)
					}
					exempted[statement.sql] = true
					t.Logf("%s on %s: pre-page %s excluded except comments accesses: %s", what, plan.name, boundary, measured)
					continue
				}
				if !commentHydrationRelations(measured, nodes) {
					continue
				}
			}
			for relation, read := range measured {
				addReads(hydration.of(relation), read)
			}
			if !keyed {
				continue
			}
			for at, node := range nodes {
				if node.Loops == 0 {
					continue
				}
				origin := at
				if node.Type == "Bitmap Index Scan" {
					for origin = node.Parent; origin >= 0 && nodes[origin].Type != "Bitmap Heap Scan"; origin = nodes[origin].Parent {
					}
					if origin < 0 {
						t.Errorf("%s on %s: orphan bitmap index read %s", what, plan.name, node)
						continue
					}
				}
				relation := nodes[origin].Relation
				if relation != "asks" && relation != "messages" && relation != "graph_nodes" {
					continue
				}
				one := planReads{}
				countPlanRead(nodes, at, one)
				read := one[relation]
				if read == nil {
					t.Errorf("%s on %s: unsupported hydration source/visibility plan node %s", what, plan.name, node)
					continue
				}
				alias := nodes[origin].Alias
				category := pageSourceCategory(alias, relation)
				point := false
				if relation == "graph_nodes" {
					category = pagePlanCategory(alias, "page_artifact_visibility", "page_quote_admission", "page_quote_scope")
					point = pageVisibilityPointCondition(node.IndexCond+" "+node.RecheckCond, alias, category)
				} else {
					point = pageSourcePointLookup(nodes, at, category)
				}
				if category == "" {
					t.Errorf("%s on %s: unclassified %s read %s (alias %q)", what, plan.name, relation, node, alias)
					category = "unclassified"
				}
				if !point || read.seqScan {
					t.Errorf("%s on %s: %s is not keyed by its required input: %s, index %q, recheck %q",
						what, plan.name, category, node, node.IndexCond, node.RecheckCond)
				}
				if classified[category] == nil {
					classified[category] = planReads{}
				}
				addReads(classified[category].of(relation), read)
				addReads(attributed.of(relation), read)
				t.Logf("%s on %s: attributed %s alias %q node %d (%s), index %q, recheck %q: %s",
					what, plan.name, category, alias, at, node, node.IndexCond, node.RecheckCond, one)
			}
		}
		t.Logf("%s hydration budget on %s: %s; diagnostic asks+messages bound Qam+2Qm=%d (not pooled)",
			what, plan.name, hydration, directQuotes+2*legacyMessages)
		for _, failure := range commentHydrationPlanFailures(hydration, limit, keyed) {
			t.Errorf("%s on %s: %s", what, plan.name, failure)
		}
		if !keyed {
			continue
		}
		for _, category := range categories {
			budget := classified[category.name]
			t.Logf("%s %s on %s: %s; independent bound %d", what, category.name, plan.name, budget, category.bound)
			total := &relationReads{}
			for _, read := range budget {
				total.heap += read.heap
				total.entries += read.entries
				total.scans += read.scans
			}
			if total.heap > float64(category.bound) || total.entries > float64(category.bound) || total.scans > float64(category.bound) {
				t.Errorf("%s on %s: %s exceeds its own bound %d: %s", what, plan.name, category.name, category.bound, budget)
			}
		}
		for _, relation := range []string{"asks", "messages", "graph_nodes"} {
			total, assigned := hydration.of(relation), attributed.of(relation)
			t.Logf("%s on %s: %s relation/attributed heap %.2f/%.2f, entries %.2f/%.2f, scans/probes %.2f/%.2f",
				what, plan.name, relation, total.heap, assigned.heap, total.entries, assigned.entries, total.scans, assigned.scans)
			if math.Abs(total.heap-assigned.heap) > 1e-9 || math.Abs(total.entries-assigned.entries) > 1e-9 || math.Abs(total.scans-assigned.scans) > 1e-9 {
				t.Errorf("%s on %s: %s relation totals do not equal attributed reads: total %+v, attributed %+v", what, plan.name, relation, total, assigned)
			}
		}
	}
}

type commentHydrationSQLCapture struct {
	queryer
	sql string
}

func (capture *commentHydrationSQLCapture) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	capture.sql = sql
	return commentHydrationNoRow{}
}

type commentHydrationNoRow struct{}

func (commentHydrationNoRow) Scan(...any) error { return pgx.ErrNoRows }

func commentHydrationBoundaryStatements(t testing.TB) map[string]string {
	t.Helper()
	capture := &commentHydrationSQLCapture{}
	if _, err := loadArtifactRowByID(context.Background(), capture, "00000000-0000-4000-8000-000000000001"); err == nil || capture.sql == "" {
		t.Errorf("capture the actual owner-artifact row statement: sql=%q err=%v", capture.sql, err)
	}
	return map[string]string{
		access.VisibleProjectsSQL:     "route viewer resolution",
		sightIssueStatement:           "route issue authorization",
		sightArtifactStatement:        "route artifact authorization",
		issueCommentListBasisQuery:    "issue list identity",
		artifactCommentListBasisQuery: "document list identity",
		capture.sql:                   "owner artifact metadata",
		artifactVersionsStatement:     "owner artifact versions",
		latestReviewsStatement:        "owner artifact review",
		openApprovalAsksStatement:     "owner artifact approval request",
	}
}

func commentHydrationRelations(reads planReads, nodes []explaintest.Node) bool {
	for _, relation := range []string{commentsTable, "asks", "messages", "graph_nodes", "artifacts", commentScopeFactsTable,
		"comment_blocks", "ask_blocks", "message_blocks", "comment_deliveries", "comment_mentions"} {
		if reads[relation] != nil {
			return true
		}
		for _, node := range nodes {
			if node.Relation == relation && node.Loops > 0 {
				return true
			}
		}
	}
	return false
}

func pagePlanCategory(alias string, categories ...string) string {
	for _, category := range categories {
		if alias == category {
			return category
		}
		if suffix, found := strings.CutPrefix(alias, category+"_"); found {
			if number, err := strconv.Atoi(suffix); err == nil && number >= 0 {
				return category
			}
		}
	}
	return ""
}

func pageSourceCategory(alias, relation string) string {
	category := pagePlanCategory(alias, "page_legacy_reply", "page_legacy_post", "page_direct_scope")
	if relation == "messages" || relation == "asks" && category == "page_direct_scope" {
		return category
	}
	return ""
}

var pagePlanCasts = regexp.MustCompile(`::(?:pg_catalog\.)?(?:text|uuid|integer)\b`)

func pagePlanExpression(expression string) string {
	expression = pagePlanCasts.ReplaceAllString(expression, "")
	return strings.Join(strings.Fields(strings.NewReplacer("(", "", ")", "", `"`, "").Replace(expression)), "")
}

func pagePlanConjuncts(condition string) []string {
	condition = strings.TrimSpace(condition)
	for strings.HasPrefix(condition, "(") && strings.HasSuffix(condition, ")") {
		depth, closesAtEnd := 0, true
		quoted := false
		for index, character := range condition {
			if character == '\'' {
				quoted = !quoted
			}
			if quoted {
				continue
			}
			switch character {
			case '(':
				depth++
			case ')':
				depth--
				if depth == 0 && index != len(condition)-1 {
					closesAtEnd = false
				}
			}
		}
		if !closesAtEnd {
			break
		}
		condition = strings.TrimSpace(condition[1 : len(condition)-1])
	}
	depth, start := 0, 0
	quoted := false
	var parts []string
	for index := 0; index < len(condition); index++ {
		if condition[index] == '\'' {
			quoted = !quoted
		}
		if quoted {
			continue
		}
		switch condition[index] {
		case '(':
			depth++
		case ')':
			depth--
		}
		if depth == 0 && strings.HasPrefix(condition[index:], " OR ") {
			return []string{condition}
		}
		if depth == 0 && strings.HasPrefix(condition[index:], " AND ") {
			parts = append(parts, pagePlanConjuncts(condition[start:index])...)
			start = index + len(" AND ")
			index = start - 1
		}
	}
	if start == 0 {
		return []string{condition}
	}
	return append(parts, pagePlanConjuncts(condition[start:])...)
}

func pagePlanComparison(condition, left, operator, right string) bool {
	want := pagePlanExpression(left) + operator + pagePlanExpression(right)
	reverse := pagePlanExpression(right) + operator + pagePlanExpression(left)
	for _, part := range pagePlanConjuncts(condition) {
		got := pagePlanExpression(part)
		if got == want || operator == "=" && got == reverse {
			return true
		}
	}
	return false
}

const pageOriginalSourceExpression = `CASE WHEN pg_input_is_valid(split_part(split_part(r.node_id, '/', 2), '#', 1), 'uuid')
	THEN (split_part(split_part(r.node_id, '/', 2), '#', 1))::uuid ELSE NULL::uuid END`

func pagePlanOutputFrom(nodes []explaintest.Node, at int, output, source string) bool {
	for position, expression := range nodes[at].Output {
		if pagePlanExpression(expression) != pagePlanExpression(output) {
			continue
		}
		for _, child := range explaintest.Subtree(nodes, at)[1:] {
			if nodes[child].Parent == at && pagePlanOutputAt(nodes, child, position, source) {
				return true
			}
		}
	}
	return false
}

var pagePlanColumn = regexp.MustCompile(`^[a-z_][a-z_0-9]*\.[a-z_][a-z_0-9]*$`)

func pagePlanOutputAt(nodes []explaintest.Node, at, position int, source string) bool {
	node := nodes[at]
	if position >= len(node.Output) {
		return false
	}
	output := pagePlanExpression(node.Output[position])
	if output == pagePlanExpression(source) {
		return true
	}
	if !pagePlanColumn.MatchString(output) || node.Type != "Subquery Scan" && node.Type != "Limit" && node.Type != "Sort" &&
		node.Type != "Materialize" && node.Type != "Memoize" {
		return false
	}
	child := -1
	for _, candidate := range explaintest.Subtree(nodes, at)[1:] {
		if nodes[candidate].Parent == at {
			if child >= 0 {
				return false
			}
			child = candidate
		}
	}
	return child >= 0 && pagePlanOutputAt(nodes, child, position, source)
}

func pageSourceKeys(nodes []explaintest.Node, category string) []string {
	var keys []string
	for at, node := range nodes {
		switch category {
		case "page_legacy_reply":
			if node.Type == "Function Scan" && node.Alias == "r" && slices.Contains(node.Output, "r.id") && slices.Contains(node.Output, "r.node_id") {
				keys = append(keys, "r.id")
			}
		case "page_legacy_post":
			if node.Relation == "message_blocks" && pagePlanCategory(node.Alias, "selected_block") != "" {
				keys = append(keys, node.Alias+".message_id")
			}
			if node.Type == "Subquery Scan" && node.Alias == "b" {
				for _, child := range explaintest.Subtree(nodes, at) {
					if nodes[child].Relation == "message_blocks" && pagePlanOutputFrom(nodes, at, "b.message_id", nodes[child].Alias+".message_id") {
						keys = append(keys, "b.message_id")
						break
					}
				}
			}
		case "page_direct_scope":
			if node.Type == "Subquery Scan" && node.Alias == "original" &&
				pagePlanOutputFrom(nodes, at, "original.source_id", pageOriginalSourceExpression) {
				keys = append(keys, "original.source_id")
			}
			for _, output := range node.Output {
				if pagePlanExpression(output) == pagePlanExpression(pageOriginalSourceExpression) {
					keys = append(keys, pageOriginalSourceExpression)
				}
			}
		}
	}
	return keys
}

func pageSourcePointLookup(nodes []explaintest.Node, at int, category string) bool {
	node := nodes[at]
	if node.Type != "Index Scan" && node.Type != "Index Only Scan" && node.Type != "Bitmap Heap Scan" && node.Type != "Bitmap Index Scan" {
		return false
	}
	alias := node.Alias
	if node.Type == "Bitmap Index Scan" {
		for parent := node.Parent; parent >= 0; parent = nodes[parent].Parent {
			if nodes[parent].Type == "Bitmap Heap Scan" {
				alias = nodes[parent].Alias
				break
			}
		}
	}
	condition := node.IndexCond
	if node.Type == "Bitmap Heap Scan" {
		condition = node.RecheckCond
	}
	for _, key := range pageSourceKeys(nodes, category) {
		if pagePlanComparison(condition, alias+".id", "=", key) {
			return true
		}
		if (node.Type != "Index Scan" && node.Type != "Index Only Scan") || !pagePlanComparison(condition, alias+".id", ">=", key) {
			continue
		}
		limit := node.Parent
		for limit >= 0 && (nodes[limit].Type == "Result" || nodes[limit].Type == "Memoize") {
			limit = nodes[limit].Parent
		}
		if limit < 0 || nodes[limit].Type != "Limit" || nodes[limit].Rows > 1 ||
			node.Rows+node.RowsRemovedByFilter+node.RowsRemovedByIndexRecheck > 1 {
			continue
		}
		aliases := []string{alias}
		for parent := nodes[limit].Parent; parent >= 0; parent = nodes[parent].Parent {
			ancestor := nodes[parent]
			if ancestor.Type == "Subquery Scan" && pagePlanOutputFrom(nodes, parent, ancestor.Alias+".id", alias+".id") {
				aliases = append(aliases, ancestor.Alias)
			}
			for _, output := range aliases {
				for _, predicate := range []string{ancestor.Filter, ancestor.JoinFilter, ancestor.HashCond, ancestor.MergeCond} {
					if pagePlanComparison(predicate, output+".id", "=", key) {
						return true
					}
				}
			}
		}
	}
	return false
}

var pageVisibilityKindEquality = regexp.MustCompile(`(?:^|[\s(])(?:[a-z_][a-z_0-9]*\.)?kind = '(artifact|comment|ask|message)'::text`)

func pageVisibilityPointCondition(condition, alias, category string) bool {
	kinds := pageVisibilityKindEquality.FindAllStringSubmatch(condition, -1)
	if len(kinds) != 1 || strings.Contains(condition, " OR ") {
		return false
	}
	switch category {
	case "page_artifact_visibility":
		if kinds[0][1] != "artifact" {
			return false
		}
	case "page_quote_scope":
		if kinds[0][1] != "ask" && kinds[0][1] != "message" {
			return false
		}
	case "page_quote_admission":
		if kinds[0][1] == "artifact" {
			return false
		}
	default:
		return false
	}
	id := regexp.MustCompile(`(?:^|[\s(])(?:` + regexp.QuoteMeta(alias) + `\.)?id = ([^=<>]+)`).FindStringSubmatch(condition)
	if len(id) != 2 {
		return false
	}
	right := strings.TrimSpace(id[1])
	return !strings.HasPrefix(right, "ANY") && !strings.HasPrefix(right, "ALL") &&
		!strings.HasPrefix(right, alias+".id") && !strings.HasPrefix(right, "id")
}

func selectedPageQuoteCounts(comments []model.Comment) (quoted, direct, legacy int) {
	for _, comment := range comments {
		if comment.RepliesToBlock == nil {
			continue
		}
		quoted++
		if strings.HasPrefix(*comment.RepliesToBlock, "ask/") || strings.HasPrefix(*comment.RepliesToBlock, "message/") {
			direct++
		}
		if strings.HasPrefix(*comment.RepliesToBlock, "message/") {
			legacy++
		}
	}
	return quoted, direct, legacy
}

func requireLiveCommentScopeWalkFailsBudget(t *testing.T, rig recordedRig, owned owner, offset, limit int) {
	t.Helper()
	ctx := context.Background()
	comments, err := readOwnerComments(ctx, rig.database.Pool, owned, "")
	if err != nil {
		t.Fatalf("read control comments: %v", err)
	}
	selected := comments[offset:min(offset+limit, len(comments))]
	sent := &storetest.SentStatements{}
	recording := storetest.SentStore(t, rig.database, sent)
	if _, err := hydrateCommentSides(ctx, recording.Pool, new(privateNodeAuthor()), selected); err != nil {
		t.Fatalf("run the old live scope walk control: %v", err)
	}
	reads := measureRequest(t, rig.database, sent.Statements())
	for _, plan := range reads.plans() {
		if failures := commentHydrationPlanFailures(plan.reads, limit, false); len(failures) == 0 {
			t.Fatalf("negative control did not detect the old live ancestry walk on %s: %s", plan.name, plan.reads)
		}
	}
	t.Logf("negative control, old live scope walk: %s", reads)
}
