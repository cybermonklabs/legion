package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

// The issue read answers the issue's queries (R8 of the issue-tree spec): Spec, Verification, Plan
// and Decisions, each the artifact that reads it. On a converted issue that is the query node
// (graphstore.QueryNode), an artifact of the issue whose node carries the supertag `query` and the
// query's name; on an issue that has not converted it is the role document of that name - its
// spec, its Verification document and its plan, as the role predicates find them - and Decisions,
// which no document plays (R11 of the decisions-tree spec), answers only where a query node holds
// it. The issue read's verification_artifact_id and plan_artifact_id answer the same artifacts
// (issueQueryDocumentSQL), so a page and a client of the release before, which read the two
// fields, read what `queries` names.

// issueQuery is one query of an issue as GET /api/v1/issues/{key} answers it: the query's name, the
// artifact that reads it, the supertags it takes and the node its walk starts at. A query node
// answers the two values it holds; a role document of an issue that has not converted answers the
// ones a query node of its name is written with (graphstore.QueryTakes, and the issue's own node).
type issueQuery struct {
	Query      string   `json:"query" enum:"spec,verification,plan,decisions"`
	ArtifactID string   `json:"artifact_id"`
	Takes      []string `json:"takes"`
	Subtree    string   `json:"subtree"`
}

// issueQueryNames is the four queries of an issue, in the order the issue read answers them.
var issueQueryNames = []string{graphstore.QuerySpec, graphstore.QueryVerification, graphstore.QueryPlan, graphstore.QueryDecisions}

// issueQueryRoles is, for each query a role document reads on an issue that has not converted, the
// predicate over the artifacts table aliased `a` that finds that document: the spec is the
// primary document, as primary_artifact_id reads it, and the Verification document and the plan
// are the documents their role predicates find (documentRolePredicate).
var issueQueryRoles = map[string]string{
	graphstore.QuerySpec:         "a.is_primary",
	graphstore.QueryVerification: aliasedVerificationRole,
	graphstore.QueryPlan:         aliasedPlanRole,
}

// issueQueryDocumentSQL is the scalar subquery answering, as text, the id of the artifact that
// reads the query named query of the issue the SQL expression issue names, null where none does:
// the issue's query node of that name that is not retired, the oldest where two stand, else its
// role document of that name (issueQueryRoles), which also answers a role document a rolling
// deploy left on a converted issue with no query node over it. A query no document plays,
// Decisions, answers its query node alone.
func issueQueryDocumentSQL(issue, query string) string {
	return issueQueryDocumentSelecting(issue, query, "", "")
}

// issueQueryDocumentAtCutSQL is issueQueryDocumentSQL in a statement bound at a cut (asof.Bind).
// It takes a query node only where the records give that it was that query node at the cut
// (docs.QueryNodeDatedAtCutSQL), and a role document only where its newest version at the cut
// stored no file's bytes (newestVersionStoresNoBytesSQL). An upload under a role's name after the
// cut makes a file or an image that role's document, or a document a rolling deploy left with no
// role that role's query node (docs.QueueConvertedDocument): the file was no role's document at
// the cut, and the document was the role document the slug arm takes, as it was then.
func issueQueryDocumentAtCutSQL(issue, query string) string {
	return issueQueryDocumentSelecting(issue, query, ` and `+docs.QueryNodeDatedAtCutSQL("n", "a"), ` and `+newestVersionStoresNoBytesSQL("a"))
}

// issueQueryDocumentSelecting is issueQueryDocumentSQL with node, a condition the query node
// meets beside its query, and role, one the role document meets beside its role predicate (""
// for none).
func issueQueryDocumentSelecting(issue, query, node, role string) string {
	held := `(select a.id::text from artifacts a
		join graph_nodes n on ` + graphstore.QueryNodeSQL("n", "a") + `
		where a.issue_key = ` + issue + ` and not exists (select 1 from artifact_retirements r where r.artifact_id = a.id) and n.attributes->>'` + graphstore.AttributeQuery + `' = '` + query + `'` + node + `
		order by a.created_at, a.id limit 1)`
	predicate, played := issueQueryRoles[query]
	if !played {
		return held
	}
	return `coalesce(` + held + `, (select a.id::text from artifacts a where a.issue_key = ` + issue + ` and ` + predicate + role + `))`
}

// issueQueriesStatement reads the queries of the issue $1 (issueQuery), in issueQueryNames' order,
// one row for each query an artifact reads (issueQueryDocumentSQL): the query's name, the
// artifact's id, and the takes and subtree values of its node where that node is a query node,
// null for a role document, which scanIssueQueries answers the values of its query's definition.
// issueQueriesStatementAtCut is the statement of a read at a cut: each query's artifact as
// issueQueryDocumentAtCutSQL takes it, and the values of its node only where the records give that
// the node was its query node at the cut (docs.QueryNodeDatedAtCutSQL), else its query's
// definition, as a role document with no query node over it answered then.
var (
	issueQueriesStatement      = issueQueriesSelecting(issueQueryDocumentSQL, "")
	issueQueriesStatementAtCut = issueQueriesSelecting(issueQueryDocumentAtCutSQL, ` and `+docs.QueryNodeDatedAtCutSQL("node", "a"))
)

// issueQueriesStatementAt is the statement of the issue's queries for a read under ctx:
// issueQueriesStatementAtCut when ctx carries a cut, else issueQueriesStatement.
func issueQueriesStatementAt(ctx context.Context) string {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return issueQueriesStatementAtCut
	}
	return issueQueriesStatement
}

// issueQueriesSelecting is issueQueriesStatement with document, the subquery of each query's
// artifact (issueQueryDocumentSQL or issueQueryDocumentAtCutSQL), and node, a condition the
// artifact's query node meets for its values to be read ("" for none).
func issueQueriesSelecting(document func(issue, query string) string, node string) string {
	arms := make([]string, len(issueQueryNames))
	for position, query := range issueQueryNames {
		arms[position] = `select ` + strconv.Itoa(position) + ` as position, '` + query + `' as query, ` +
			document("$1", query) + ` as id`
	}
	return `
		select held.query, held.id, node.attributes->'` + graphstore.AttributeTakes + `', node.attributes->>'` + graphstore.AttributeSubtree + `'
		from (` + strings.Join(arms, "\n\t\tunion all ") + `) held
		left join artifacts a on a.id = held.id::uuid
		left join graph_nodes node on ` + graphstore.QueryNodeSQL("node", "a") + node + `
		where held.id is not null
		order by held.position`
}

// scanIssueQueries reads the rows issueQueriesStatement returns for the issue issueKey. An issue
// whose queries no artifact reads keeps a non-nil empty list, which the response carries as [].
func scanIssueQueries(rows pgx.Rows, issueKey string) ([]issueQuery, error) {
	queries := []issueQuery{}
	for rows.Next() {
		var query issueQuery
		var takes []byte
		var subtree *string
		if err := rows.Scan(&query.Query, &query.ArtifactID, &takes, &subtree); err != nil {
			return nil, fmt.Errorf("read the queries of %s: %w", issueKey, err)
		}
		query.Takes, query.Subtree = graphstore.QueryTakes(query.Query), graphstore.KindIssue+":"+issueKey
		if takes != nil {
			if err := json.Unmarshal(takes, &query.Takes); err != nil {
				return nil, fmt.Errorf("read the takes of the %s query of %s: %w", query.Query, issueKey, err)
			}
		}
		if subtree != nil {
			query.Subtree = *subtree
		}
		queries = append(queries, query)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the queries of %s: %w", issueKey, err)
	}
	return queries, nil
}
