//go:build testhooks

package issuelists_test

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/access"
	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/issues/lists"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest/issuelistseed"
	"github.com/cybermonklabs/legion/internal/testkit/explaintest"
)

const (
	keySetWalkReader = "largest-project-reader@example.com"
	keySetCutReader  = "every-project-but-one-reader@example.com"
)

var (
	priorityKeySets = []string{"priority_inherited", "issue_resolved"}
	advancesKeySets = []string{"advancing"}
)

const keySetTenfoldIssues = 163710

type keySetRead struct {
	reader, target string
	sets           []string
}

// A priority= or advances= read tests each issue against its key set read once, not once for each
// issue it tests: in each plan of each listing text the read sends (an /api/v2 text the builder
// wrote, or /api/v1's listing), every scan of a key set of the read (priorityKeySets,
// advancesKeySets: a term of the text, or issue_resolved, whose rows a stored priority= read tests
// each issue against), or of a term read from one, runs at most once, and so does each node above
// it up to the subplan it runs under, that subplan's root included. A subplan that is not hashed
// runs again for each issue it tests, and so does the inner side of a nested loop.
// advances=none's stored text tests no key set (issueListAdvancesFilterV2Stored): each node that
// runs builds no advancing, a reader whose chain is cut reads advances_tainted once, and a node that
// reads priority_members once for each issue is a probe of its issue_key index
// (storedNoneProbeFaults).
//
// The reads are those whose key sets are the largest, on Production's corpus, on both routes:
// priority=none, every level and none at once, which keeps every issue, the four levels without
// none, which keep most issues but not all, and advances=none, each as keySetWalkReader, as
// person-0 and as keySetCutReader. Each is made with pinned=true over issues every reader pinned,
// when /api/v2 sends the walking terms, and without it, when it sends the stored texts. A page of
// /api/v1's listing of the largest project and of every project, which reads the stored priority, is
// read beside them, once before any project is private and once after, since the listing has a text
// for each (access.SeesEveryRow). The two readers whose chains are cut are full members that most
// projects are hidden from: a limited member reads no strategic priority, so advances=none tests no
// key set for one.
//
// Each statement is run under the plan made for its arguments, an /api/v2 text under the generic
// plan too, and each again under the plan made for its arguments at the work_mem the server runs it
// at, cut by the corpus's issues over keySetTenfoldIssues: the work_mem of a plain read's transaction
// (inPlainReadSnapshot), which a plain /api/v2 read and an /api/v1 page both run in. Postgres hashes a
// subplan only while its estimated rows, at their width, fit in hash_mem, a multiple of work_mem,
// and its estimates grow with the issues, so that plan is the one the server's statement gets over
// Tenfold's issues. Both run the plan made for their arguments alone.
//
// It is a scale test, which issue_list_scale_test and the Job's scale-tests mode run with
// DISPATCH_ISSUE_LIST_SCALE_TESTS=1 set (requireIssueListScaleTests). TestPriorityAndAdvancesReadEachKeySetOnceOnAccessTree
// holds the same reads and readers to the same rule on AccessTree's corpus, at the same cut
// of work_mem and no lower than Postgres's 64 kB, but for the reads of priority=none alone: every
// issue of AccessTree's resolves a priority, so those answer none, and the reads of every level
// hold the none arm's key sets there.
//
//nolint:paralleltest // its reads run side by side already, and a case beside them would share their processors.
func TestPriorityAndAdvancesReadEachKeySetOnceNotOncePerIssue(t *testing.T) {
	requireIssueListScaleTests(t)
	priorityAndAdvancesReadEachKeySetOnce(t, issuelistseed.Production, true)
}

func TestPriorityAndAdvancesReadEachKeySetOnceOnAccessTree(t *testing.T) {
	t.Parallel()
	priorityAndAdvancesReadEachKeySetOnce(t, issuelistseed.AccessTree, false)
}

const keySetServers = 4

func priorityAndAdvancesReadEachKeySetOnce(t *testing.T, profile issuelistseed.Profile, noneAlone bool) {
	t.Helper()
	ctx := t.Context()
	database, corpus := openSeededCorpus(t, profile)
	apitest.SeedExec(t, database, "two full members", `insert into people (email, member_kind) values ($1, 'full'), ($2, 'full')`,
		keySetWalkReader, keySetCutReader)
	resolve := func(login string) model.Viewer {
		t.Helper()
		viewer, err := access.Resolve(ctx, database.Pool, model.Actor{Kind: "user", ID: login, Credential: core.PersonCredentialForTest, Proven: true})
		if err != nil {
			t.Fatalf("resolve %s: %v", login, err)
		}
		return viewer
	}
	listings := []keySetRead{
		{issuelistseed.Login(0), "/api/v1/issues?project=" + corpus.LargestProject + "&priority=none&limit=250", priorityKeySets},
		{issuelistseed.Login(0), "/api/v1/issues?priority=none&limit=250", priorityKeySets},
	}
	if noneAlone {
		if !access.SeesEveryRow(resolve(issuelistseed.Login(0))) {
			t.Fatalf("%s reads the listing's text for a deployment with a private project", issuelistseed.Login(0))
		}
		vacuumV2PageCorpus(t, database)
		t.Run("with no private project", func(t *testing.T) { eachKeySetReadOnce(t, database, corpus, listings) })
	}
	apitest.SeedExec(t, database, "every project but the largest as person-0's private one", `
		update projects set owner = $1, visibility = 'private' where key <> $2`, issuelistseed.Login(0), corpus.LargestProject)
	apitest.SeedExec(t, database, "the cut reader on every access list but the smallest project's", `
		insert into project_access (project_key, principal_kind, principal, added_by)
		select p.key, 'person', $1, jsonb_build_object('kind', 'user', 'id', $2::text)
		from projects p
		where p.key <> (select key from projects order by next_number, key limit 1)`,
		keySetCutReader, issuelistseed.Login(0))
	apitest.SeedExec(t, database, "every issue pinned by each reader", `
		insert into user_issue_state (login, issue_key, pinned)
		select reader.login, i.key, true from issues i cross join unnest($1::text[]) as reader(login)
		on conflict (login, issue_key) do update set pinned = true`,
		[]string{keySetWalkReader, issuelistseed.Login(0), keySetCutReader})
	vacuumV2PageCorpus(t, database)
	for _, reader := range []struct {
		login, clause string
	}{{keySetWalkReader, lists.V2ReaderCutsForTest}, {keySetCutReader, lists.V2ReaderCutsForTest}} {
		viewer := resolve(reader.login)
		var holds bool
		if err := database.Pool.QueryRow(ctx, `select `+strings.ReplaceAll(reader.clause, "$19", "$1"), access.VisibilityArgument(viewer)).Scan(&holds); err != nil || !holds {
			t.Fatalf("%s, who sees %v, reads as the clause the test reads it by: %t (%v), want true", reader.login, viewer.Sees, holds, err)
		}
	}
	if viewer := resolve(keySetWalkReader); !slices.Equal(viewer.Sees, []string{corpus.LargestProject}) {
		t.Fatalf("%s sees %v, want %s alone", keySetWalkReader, viewer.Sees, corpus.LargestProject)
	}
	if access.SeesEveryRow(resolve(issuelistseed.Login(0))) {
		t.Fatalf("%s reads the listing's text for a deployment with no private project", issuelistseed.Login(0))
	}

	everyLevel := "priority=0&priority=1&priority=2&priority=3&priority=none"
	fourLevels := "priority=0&priority=1&priority=2&priority=3"
	var reads []keySetRead
	for _, route := range []string{"/api/v2/issues", "/api/v2/projects/" + corpus.LargestProject + "/issues"} {
		for _, page := range []string{"&limit=250", "&limit=250&pinned=true"} {
			if noneAlone {
				reads = append(reads, keySetRead{keySetWalkReader, route + "?priority=none" + page, priorityKeySets})
			}
			for _, reader := range []string{keySetWalkReader, issuelistseed.Login(0), keySetCutReader} {
				reads = append(reads,
					keySetRead{reader, route + "?" + everyLevel + page, priorityKeySets},
					keySetRead{reader, route + "?" + fourLevels + page, priorityKeySets},
					keySetRead{reader, route + "?advances=none" + page, advancesKeySets},
				)
			}
		}
	}
	if noneAlone {
		reads = append(reads, listings...)
	}
	eachKeySetReadOnce(t, database, corpus, reads)
}

func eachKeySetReadOnce(t *testing.T, database *store.Store, corpus issuelistseed.Corpus, reads []keySetRead) {
	t.Helper()
	ctx := t.Context()
	names := testserver.V2TextNames()
	run, wait := apitest.SideBySide(t)
	defer wait()
	servers := min(keySetServers, len(reads))
	for server := range servers {
		run(fmt.Sprintf("server %d of %d", server+1, servers), func(t *testing.T) {
			trace := &testserver.SpeedTrace{}
			handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database, Tracer: trace, Identity: apitest.HeaderIdentity(database)})
			var plainWorkMem int64
			if err := api.ServerInPlainReadSnapshotForTest(served, ctx, func(tx pgx.Tx) error {
				plainWorkMem = workMemOf(t, ctx, tx)
				return nil
			}); err != nil {
				t.Fatalf("read a plain read's work_mem: %v", err)
			}
			for place := server; place < len(reads); place += keySetServers {
				read := reads[place]
				v2 := strings.HasPrefix(read.target, "/api/v2/")
				storedText := v2 && !strings.Contains(read.target, "pinned=true")
				stressed := fmt.Sprintf("set local work_mem = '%dkB'", max(64, plainWorkMem*int64(corpus.Issues)/keySetTenfoldIssues/1024))
				for _, statement := range keySetStatements(t, handler, trace, names, read) {
					name := cmp.Or(names[statement.Sql], "the /api/v1 listing")
					if stored := strings.Contains(name, "_stored"); stored != storedText {
						t.Errorf("%s as %s sent %s, a stored text %t, want %t", read.target, read.reader, name, stored, storedText)
					}
					for _, plan := range keySetPlans(t, database, statement, stressed) {
						if !v2 && plan.kind == "generic" {
							continue
						}
						what := fmt.Sprintf("%s as %s, %s under the %s plan", read.target, read.reader, name, plan.kind)
						if storedText && strings.Contains(read.target, "advances=none") {
							if faults := storedNoneProbeFaults(plan.nodes, read.reader != issuelistseed.Login(0)); len(faults) > 0 {
								t.Errorf("%s does not probe the stored membership for each issue:\n%s\n%s", what, strings.Join(faults, "\n"), plan.outline)
							}
							continue
						}
						if keySetScans(plan.nodes, read.sets) == 0 {
							t.Errorf("%s reads none of %v, so it proves nothing:\n%s", what, read.sets, plan.outline)
						}
						if repeated := keySetReadsPerIssue(plan.nodes, read.sets); len(repeated) > 0 {
							t.Errorf("%s reads its key set once for each issue it tests:\n%s\n%s", what, strings.Join(repeated, "\n"), plan.outline)
						}
					}
				}
			}
		})
	}
}

func workMemOf(t *testing.T, ctx context.Context, queryer explaintest.Queryer) int64 {
	t.Helper()
	var workMem int64
	if err := queryer.QueryRow(ctx, `select pg_size_bytes(current_setting('work_mem'))`).Scan(&workMem); err != nil {
		t.Fatalf("read work_mem: %v", err)
	}
	return workMem
}

func keySetStatements(t *testing.T, handler http.Handler, trace *testserver.SpeedTrace, names map[string]string, read keySetRead) []apitest.SpeedStatement {
	t.Helper()
	trace.Take()
	request := apitest.NewDispatchRequest(t, http.MethodGet, read.target, nil, read.reader)
	request = request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s: status=%d body=%.300s", read.target, read.reader, response.Code, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), `"key":`) {
		t.Fatalf("GET %s as %s answered no issue, so its plans prove nothing: %.300s", read.target, read.reader, response.Body.String())
	}
	sent, _ := trace.Take()
	named := slices.DeleteFunc(sent, func(statement apitest.SpeedStatement) bool {
		if names[statement.Sql] == "" && strings.HasPrefix(read.target, "/api/v2/") {
			return true
		}
		return !slices.ContainsFunc(read.sets, func(set string) bool {
			return regexp.MustCompile(`\b` + regexp.QuoteMeta(set) + `\b`).MatchString(statement.Sql)
		})
	})
	if len(named) == 0 {
		t.Fatalf("GET %s as %s sent no statement that names %v, of the %d it sent", read.target, read.reader, read.sets, len(sent))
	}
	return named
}

func keySetPlans(t *testing.T, database *store.Store, statement apitest.SpeedStatement, stressed string) []v2StatementPlan {
	t.Helper()
	plan := explaintest.AnalyzedPlanUnder(t, t.Context(), database.Pool, statement.Sql, []string{stressed}, statement.Arguments...)
	return append(readV2StatementPlans(t, database, statement), v2StatementPlan{
		kind: "custom (" + stressed + ")", nodes: explaintest.Nodes(t, plan), outline: explaintest.Outline(t, plan),
	})
}

func keySetTerms(nodes []explaintest.Node, sets []string) map[string]bool {
	terms := map[string]bool{}
	for _, set := range sets {
		terms[set] = true
	}
	for grown := true; grown; {
		grown = false
		for root, node := range nodes {
			term, ok := strings.CutPrefix(node.SubplanName, "CTE ")
			if !ok || terms[term] {
				continue
			}
			for _, at := range explaintest.Subtree(nodes, root) {
				if keySetReads(terms, nodes[at]) && nodes[at].Subplan == "" {
					terms[term], grown = true, true
					break
				}
			}
		}
	}
	return terms
}

func keySetReads(terms map[string]bool, node explaintest.Node) bool {
	return terms[node.CTE] || terms[node.Relation]
}

func keySetScans(nodes []explaintest.Node, sets []string) int {
	terms := keySetTerms(nodes, sets)
	scans := 0
	for _, node := range nodes {
		if keySetReads(terms, node) {
			scans++
		}
	}
	return scans
}

func keySetReadsPerIssue(nodes []explaintest.Node, sets []string) []string {
	terms := keySetTerms(nodes, sets)
	var repeated []string
	named := map[int]bool{}
	for scan, node := range nodes {
		if !keySetReads(terms, node) || node.Type == "WorkTable Scan" {
			continue
		}
		for at := scan; at >= 0; at = nodes[at].Parent {
			above := nodes[at]
			if above.Loops > 1 && !named[at] {
				named[at] = true
				repeated = append(repeated, fmt.Sprintf("%s runs %.0f times, reading %s", above, above.Loops, cmp.Or(node.CTE, node.Relation)))
			}
			if above.SubplanName != "" && (above.Subplan == above.SubplanName || strings.HasPrefix(above.SubplanName, "CTE ")) {
				break
			}
		}
	}
	return repeated
}

var probeOfAnIssue = regexp.MustCompile(`issue_key = i(_\d+)?\.key`)

func storedNoneProbeFaults(nodes []explaintest.Node, cut bool) []string {
	var faults []string
	for _, node := range nodes {
		if node.CTE == "advancing" && node.Loops > 0 {
			faults = append(faults, fmt.Sprintf("%s runs %.0f times: the text builds advancing", node, node.Loops))
		}
	}
	if cut {
		if keySetScans(nodes, []string{"advances_tainted"}) == 0 {
			faults = append(faults, "it reads no advances_tainted, so it proves nothing")
		}
		faults = append(faults, keySetReadsPerIssue(nodes, []string{"advances_tainted"})...)
	}
	for at, node := range nodes {
		if node.Relation != "priority_members" || node.Loops <= 1 || insideTerm(nodes, at) {
			continue
		}
		if !strings.HasPrefix(node.Type, "Index") || !probeOfAnIssue.MatchString(node.IndexCond) {
			faults = append(faults, fmt.Sprintf("%s runs %.0f times, not as a probe of its issue_key index", node, node.Loops))
		}
	}
	return faults
}

func insideTerm(nodes []explaintest.Node, at int) bool {
	for ; at >= 0; at = nodes[at].Parent {
		if strings.HasPrefix(nodes[at].SubplanName, "CTE ") {
			return true
		}
	}
	return false
}
