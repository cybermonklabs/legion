package api

// A throwaway probe for the embeddings_cosine measurements (not for merge). On a small synthetic
// corpus where every walk reaches every window its cheap filters keep, it runs each meaning
// statement that can read embeddings_cosine under main's indexes (S0), under main's indexes less
// embeddings_cosine (S1), and under S1 with each candidate path's two indexes for the document and
// comment windows (P1, P2, P3), and compares every answer with S0's row for row.

import (
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// cosineProbeOutEnv names the directory TestCosineProbePathsAnswerMainsRows writes its records to.
const cosineProbeOutEnv = "COSINE_PROBE_OUT"

// cosineProbeCounts is the probe's corpus: three projects, and of each kind fewer windows than the
// arm at a cut takes (contracts.SearchKindDepth issue windows, searchWindowCandidates of each other
// kind), so that a walk that reaches every window its cheap filters keep is never cut by its limit.
var cosineProbeCounts = asOfSyntheticCounts{
	projects: 3, issues: 120,
	documents: 60, files: 4, images: 2, versions: 150, versionedDocuments: 40,
	issueComments: 300, documentComments: 10,
	messages: 80, messageAnswers: 10,
	asks: 40, askAnswers: 20, askEdits: 8, askResolutions: 6,
	issueUpdates: 150, issueCloses: 30, issueClaims: 20, issueReleases: 8,
	results: 40, childStatuses: 10, handoffs: 10,
	issueWindows: 90, documentWindows: 700, commentWindows: 500,
	messageWindows: 150, askWindows: 80,
}

// The streams of the probe's random draws, apart from the corpus's own (1, 2 and
// asOfSyntheticWindowStream onwards).
const (
	cosineProbeClusters     = 3
	cosineProbeCenterStream = 1<<40 + 1
	cosineProbeWindowStream = 1<<40 + 2
	cosineProbeQueryStream  = 1<<40 + 3
)

// cosineProbeUnit is a random unit vector of embed.Dimension.
func cosineProbeUnit(random *rand.Rand) []float64 {
	components := make([]float64, embed.Dimension)
	asOfSyntheticUnit(random, components)
	return components
}

// cosineProbeWindowVector writes into out, in pgvector's binary form after its four-byte header,
// a unit vector whose cosine with center is similarity: center times similarity, and a random
// direction orthogonal to center for the rest of its length.
func cosineProbeWindowVector(random *rand.Rand, center []float64, similarity float64, out []byte) {
	other := cosineProbeUnit(random)
	dot := 0.0
	for index := range other {
		dot += other[index] * center[index]
	}
	length := 0.0
	for index := range other {
		other[index] -= dot * center[index]
		length += other[index] * other[index]
	}
	length = math.Sqrt(length)
	rest := math.Sqrt(1 - similarity*similarity)
	for index := range other {
		value := similarity*center[index] + rest*other[index]/length
		binary.BigEndian.PutUint32(out[4+4*index:], math.Float32bits(float32(value)))
	}
}

// cosineProbeLoadWindows writes one row of embeddings for each window of corpus (windowKinds), as
// loadCutReadsWindows does, with a vector of one of centers at random, at a cosine of 0.3 to 0.45
// with it: windows cluster, and a query at a center finds the windows of its cluster above
// searchMeaningFloor. The spread is narrow because pgvector's HNSW graph of a wider one leaves
// windows no walk reaches: over 1,520 such vectors with cosines of 0.3 to 0.95, an iterative walk
// (relaxed_order, ef_search 400) reached 465 of 616 windows of one kind, the same windows for every
// query; at 0.3 to 0.45 it reached all of them.
func cosineProbeLoadWindows(t *testing.T, database *store.Store, corpus *asOfSyntheticCorpus, identity string, centers [][]float64) {
	t.Helper()
	kinds := corpus.windowKinds()
	random := rand.New(rand.NewPCG(asOfSyntheticSeed, cosineProbeWindowStream))
	vector := make([]byte, 4+4*embed.Dimension)
	binary.BigEndian.PutUint16(vector, embed.Dimension)
	kind, index := 0, 0
	rows := pgx.CopyFromFunc(func() ([]any, error) {
		for kind < len(kinds) && index == kinds[kind].count {
			kind, index = kind+1, 0
		}
		if kind == len(kinds) {
			return nil, nil
		}
		of := kinds[kind]
		window := of.window(index%of.owners, index/of.owners+1, random)
		index++
		center := centers[random.IntN(len(centers))]
		cosineProbeWindowVector(random, center, 0.3+0.15*random.Float64(), vector)
		return corpus.windowRow(random, of.kind, window, identity, vector), nil
	})
	if _, err := database.Pool.CopyFrom(t.Context(), pgx.Identifier{"public", "embeddings"}, asOfSyntheticWindowColumns, rows); err != nil {
		t.Fatalf("load the windows: %v", err)
	}
}

// cosineProbeQuery is one query the probe searches: its text, which the keyword legs read, and
// its vector, which the meaning arms read.
type cosineProbeQuery struct {
	name, text string
	vector     []float32
}

func cosineProbeVector(components []float64) []float32 {
	length := 0.0
	for _, component := range components {
		length += component * component
	}
	length = math.Sqrt(length)
	vector := make([]float32, len(components))
	for index, component := range components {
		vector[index] = float32(component / length)
	}
	return vector
}

// cosineProbeCorpus is the corpus newCosineProbeCorpus built.
type cosineProbeCorpus struct {
	database *store.Store
	identity string
	queries  []cosineProbeQuery
	// cuts are the plan's two cuts (asOfCostCuts) and the corpus's newest event.
	cuts []asof.Cut
	// projects are the corpus's projects, the one with the most issues first.
	projects []string
	// status is the commonest status of the issues, the status filter of the filtered shapes.
	status string
	// excluded is an issue of projects[0], which the related check's excluding statements leave out.
	excluded string
	newest   time.Time
}

// newCosineProbeCorpus builds the synthetic corpus at cosineProbeCounts as newCutReadsCorpus
// builds its own, with clustered windows (cosineProbeLoadWindows) and no vector index, and picks
// the queries: at the first center under a text no item holds, at the second center under a word
// of an issue's title, between the first and the third centers, and at a random vector no window
// is near.
func newCosineProbeCorpus(t *testing.T) cosineProbeCorpus {
	t.Helper()
	ctx := t.Context()
	database := storetest.Open(t)
	database.TextVersionsReachMargin = asOfReachMargin
	corpus := newAsOfSyntheticCorpus(t, cosineProbeCounts)
	corpus.copyEvents(t, database)
	if derived, _ := deriveAsOfCorpus(t, database); !derived {
		t.Fatalf("derived no present table from corpus.events")
	}
	if _, err := database.Pool.Exec(ctx, `
		update public.events e
		   set published_destinations = array[$1 || (a.author->>'id')]
		  from public.asks a
		 where e.type = 'ask.answered' and e.payload->>'id' = a.id::text and a.author->>'kind' = 'session'`,
		contracts.LegacyAgentSubject("")); err != nil {
		t.Fatalf("record the destinations of the answers: %v", err)
	}
	fillTextVersionsPast(t, database, asof.CutAt(time.UnixMicro(corpus.newest)))
	dropAsOfSyntheticVectorIndexes(t, database)
	identity := asOfSyntheticEmbedder(nil).Identity()
	centers := make([][]float64, cosineProbeClusters)
	centerRandom := rand.New(rand.NewPCG(asOfSyntheticSeed, cosineProbeCenterStream))
	for index := range centers {
		centers[index] = cosineProbeUnit(centerRandom)
	}
	cosineProbeLoadWindows(t, database, corpus, identity, centers)
	recordEmbeddingProjectKeyFill(t, database, true)
	if _, err := database.Pool.Exec(ctx, `do $$
		declare
			r record;
		begin
			for r in select c.oid::regclass as rel from pg_class c
				where c.relkind = 'r' and c.relpersistence = 'p'
				  and c.relnamespace::regnamespace::text !~ '^pg_' and c.relnamespace <> 'information_schema'::regnamespace
			loop
				execute format('alter table %s set (autovacuum_enabled = false, toast.autovacuum_enabled = false)', r.rel);
			end loop;
		end $$`); err != nil {
		t.Fatalf("turn autovacuum off: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, "vacuum analyze"); err != nil {
		t.Fatalf("vacuum the corpus database: %v", err)
	}
	built := cosineProbeCorpus{database: database, identity: identity, newest: time.UnixMicro(corpus.newest).UTC()}
	// The plan's two cuts, the time by which three in five windows were embedded (the first of the
	// plan's cuts holds few or none on a corpus this small), and the corpus's newest event.
	var middle time.Time
	if err := database.Pool.QueryRow(ctx, `select percentile_disc(0.6) within group (order by embedded_at) from public.embeddings`).Scan(&middle); err != nil {
		t.Fatal(err)
	}
	built.cuts = append(asOfCostFixedCuts(t), asof.CutAt(middle.Truncate(time.Second)), asof.CutAt(built.newest))
	rows, err := database.Pool.Query(ctx, `select project_key from public.issues group by 1 order by count(*) desc, 1`)
	if err != nil {
		t.Fatal(err)
	}
	built.projects, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(built.projects) < 2 {
		t.Fatalf("read the projects: %v (%d)", err, len(built.projects))
	}
	var word string
	if err := database.Pool.QueryRow(ctx, `
		select (select status from public.issues group by 1 order by count(*) desc, 1 limit 1),
		       (select key from public.issues where project_key = $1 order by key limit 1),
		       (select split_part(title, ' ', 1) from public.issues order by key limit 1)`, built.projects[0]).
		Scan(&built.status, &built.excluded, &word); err != nil {
		t.Fatal(err)
	}
	queryRandom := rand.New(rand.NewPCG(asOfSyntheticSeed, cosineProbeQueryStream))
	between := make([]float64, embed.Dimension)
	for index := range between {
		between[index] = centers[0][index] + centers[2][index]
	}
	built.queries = []cosineProbeQuery{
		{"center0", "wibbleflorp", cosineProbeVector(centers[0])},
		{"center1-titleword", word, cosineProbeVector(centers[1])},
		{"between0and2", "zorblaxquint", cosineProbeVector(between)},
		{"random", "quaggleborp", cosineProbeVector(cosineProbeUnit(queryRandom))},
	}
	return built
}

// cosineProbeSet is one set of the HNSW indexes of embeddings, and the walk the document and
// comment arms at a cut take under it (searchAsOfProbeWalk) with its pools.
type cosineProbeSet struct {
	name      string
	indexes   []string
	walk      string
	pools     []int
	cutReads  bool
	otherRead bool
}

var cosineProbeMainIndexes = []string{"embeddings_cosine", "embeddings_cosine_issue", "embeddings_cosine_ask_part", "embeddings_cosine_message_block"}

// cosineProbePathIndex is the statement that creates the index of path for kind, as the
// architect's Design writes it.
func cosineProbePathIndex(path, kind string) (string, string) {
	switch path {
	case "P1":
		return "embeddings_cosine_" + kind, "create index embeddings_cosine_" + kind +
			" on public.embeddings using hnsw (embedding vector_cosine_ops) where kind = '" + kind + "' and embedding is not null"
	case "P2":
		return "embeddings_halfvec_" + kind, "create index embeddings_halfvec_" + kind +
			" on public.embeddings using hnsw ((embedding::halfvec(1536)) halfvec_cosine_ops) where kind = '" + kind + "' and embedding is not null"
	default:
		return "embeddings_bit_" + kind, "create index embeddings_bit_" + kind +
			" on public.embeddings using hnsw ((binary_quantize(embedding)::bit(1536)) bit_hamming_ops) where kind = '" + kind + "' and embedding is not null"
	}
}

var cosineProbeUnindexedKinds = []string{"document_block", "comment_block"}

// cosineProbeSets is S0, S1 and S1 with each path's indexes, and every index's create statement.
func cosineProbeSets(t *testing.T) ([]cosineProbeSet, map[string]string) {
	t.Helper()
	creates := map[string]string{}
	for _, name := range cosineProbeMainIndexes {
		creates[name] = asOfMigrationIndex(t, name)
	}
	s1 := cosineProbeMainIndexes[1:]
	sets := []cosineProbeSet{
		{name: "S0", indexes: cosineProbeMainIndexes, pools: []int{0}, cutReads: true, otherRead: true},
		{name: "S1", indexes: s1, pools: []int{0}, otherRead: true},
	}
	for _, path := range []struct{ name, walk string }{{"P1", ""}, {"P2", "halfvec"}, {"P3", "bit"}} {
		set := cosineProbeSet{name: "S1+" + path.name, indexes: slices.Clone(s1), walk: path.walk, pools: []int{0}, cutReads: true, otherRead: true}
		if path.name == "P3" {
			set.pools = []int{2000, 5000, 10000}
		}
		for _, kind := range cosineProbeUnindexedKinds {
			name, create := cosineProbePathIndex(path.name, kind)
			creates[name] = create
			set.indexes = append(set.indexes, name)
		}
		sets = append(sets, set)
	}
	return sets, creates
}

// cosineProbeHNSWIndexes is the HNSW indexes embeddings holds now.
func cosineProbeHNSWIndexes(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select indexname from pg_indexes
		where schemaname = 'public' and tablename = 'embeddings' and indexdef ilike '% using hnsw %' order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return names
}

// cosineProbeUseIndexes drops each HNSW index of embeddings that want does not hold and creates
// each it holds that is missing, then analyzes embeddings. It answers each index's size and the
// time of each build.
func cosineProbeUseIndexes(t *testing.T, database *store.Store, want []string, creates map[string]string) []string {
	t.Helper()
	ctx := t.Context()
	have := cosineProbeHNSWIndexes(t, database)
	var notes []string
	for _, name := range have {
		if !slices.Contains(want, name) {
			if _, err := database.Pool.Exec(ctx, "drop index public."+name); err != nil {
				t.Fatalf("drop %s: %v", name, err)
			}
		}
	}
	for _, name := range want {
		if slices.Contains(have, name) {
			continue
		}
		started := time.Now()
		if _, err := database.Pool.Exec(ctx, creates[name]); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		notes = append(notes, fmt.Sprintf("built %s in %v", name, time.Since(started).Round(time.Millisecond)))
	}
	if _, err := database.Pool.Exec(ctx, "analyze public.embeddings"); err != nil {
		t.Fatal(err)
	}
	for _, name := range want {
		var size int64
		if err := database.Pool.QueryRow(ctx, "select pg_relation_size(to_regclass('public.' || $1))", name).Scan(&size); err != nil {
			t.Fatal(err)
		}
		notes = append(notes, fmt.Sprintf("%s %d bytes", name, size))
	}
	return notes
}

// cosineProbeCase is one statement the probe runs: which statement and shape, for which query, at
// which cut ("present" for a statement of the present) and which page, with its text and arguments.
type cosineProbeCase struct {
	statement, shape, query, cut, page string
	// cutLiteral is the cut as the statement's text writes it, empty for the present, and scoped
	// whether the statement's walks read the windows of $2 alone.
	cutLiteral string
	scoped     bool
	sql        string
	arguments  []any
}

func (c cosineProbeCase) key() string {
	return strings.Join([]string{c.statement, c.shape, c.query, c.cut, c.page}, " | ")
}

// cosineProbePresentCases is every statement of the present the probe runs, for each query: search's
// seven meaning shapes over the bm25 read's answer, at the default page and at a page of 1,000 rows,
// which holds every row the statement ranks; the related check's six meaning statements at its page of
// suggestionSearchDepth rows and at 1,000; and relatedOtherProjectsSQL.
func cosineProbePresentCases(t *testing.T, c cosineProbeCorpus) []cosineProbeCase {
	t.Helper()
	ctx := t.Context()
	statements := searchKinds(0).statements()
	who := model.Actor{Kind: "user", ID: "probe@example.invalid"}
	end := c.newest
	project, several := c.projects[0], c.projects[:2]
	type form struct {
		name  string
		sql   string
		scope func(*searchParameters)
	}
	forms := []form{
		{"meaningEvery", statements.meaningEvery, nil},
		{"meaningScoped", statements.meaningScoped, func(p *searchParameters) { p.project = project }},
		{"meaningJoined", statements.meaningJoined, func(p *searchParameters) { p.project, p.status = project, c.status }},
		{"meaningSeveral", statements.meaningSeveral, func(p *searchParameters) { p.projects = several }},
		{"meaningSeveralJoined", statements.meaningSeveralJoined, func(p *searchParameters) { p.projects, p.status = several, c.status }},
		{"meaningJoinedUntil", statements.meaningJoinedUntil, func(p *searchParameters) { p.project, p.until = project, &end }},
		{"meaningSeveralJoinedUntil", statements.meaningSeveralJoinedUntil, func(p *searchParameters) { p.projects, p.until = several, &end }},
	}
	var cases []cosineProbeCase
	for _, query := range c.queries {
		for _, f := range forms {
			for _, limit := range []int{searchDefaultLimit, 1000} {
				parameters := searchParameters{text: query.text, limit: limit, who: who, viewer: everyProjectViewer}
				if f.scope != nil {
					f.scope(&parameters)
				}
				arguments := presentSearchArguments(t, ctx, c.database, parameters, searchMeaningQueryArguments(parameters, query.vector, c.identity))
				cases = append(cases, cosineProbeCase{statement: "present search", shape: f.name, query: query.name, cut: "present",
					page: fmt.Sprintf("limit %d", limit), sql: f.sql, arguments: arguments})
			}
		}
		related := []struct {
			name, sql, project string
			excluding          bool
		}{
			{"meaning", relatedMeaningQuery, "", false},
			{"meaningExcluding", relatedMeaningExcludingQuery, "", true},
			{"meaningScoped", relatedMeaningScopedQuery, project, false},
			{"meaningScopedExcluding", relatedMeaningScopedExcludingQuery, project, true},
			{"meaningJoined", relatedMeaningJoinedQuery, project, false},
			{"meaningJoinedExcluding", relatedMeaningJoinedExcludingQuery, project, true},
		}
		for _, r := range related {
			for _, limit := range []int{suggestionSearchDepth, 1000} {
				arguments := []any{"'" + query.text + "'", r.project, limit, query.text, headlineOptions, 0, contracts.SearchKindDepth, searchFusionK,
					embed.Literal(query.vector), searchMeaningFloor, c.identity, []string{query.text}, []float64{2.5}}
				if r.excluding {
					arguments = append(arguments, []string{c.excluded})
				}
				arguments = append(arguments, refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(everyProjectViewer))
				cases = append(cases, cosineProbeCase{statement: "related check", shape: r.name, query: query.name, cut: "present",
					page: fmt.Sprintf("limit %d", limit), sql: r.sql, arguments: arguments})
			}
		}
		cases = append(cases, cosineProbeCase{statement: "relatedOtherProjectsSQL", shape: "plain", query: query.name, cut: "present",
			page: "limit 100", sql: relatedOtherProjectsSQL, arguments: relatedOtherProjectsArguments(query.vector, project, c.identity, everyProjectViewer)})
	}
	return cases
}

// cosineProbeCutCases is both statements of a search at a cut in both their readings of the posts,
// for each query and cut, at the default page and at 1,000 rows, built under the walk the switch
// holds now (searchAsOfProbeWalk): the statement that reads every project's windows naming no
// project, the scoped one naming the project with the most issues, and the reading of whole posts
// narrowed by the commonest status.
func cosineProbeCutCases(t *testing.T, c cosineProbeCorpus) []cosineProbeCase {
	t.Helper()
	who := model.Actor{Kind: "user", ID: "probe@example.invalid"}
	var cases []cosineProbeCase
	for _, cut := range c.cuts {
		versions := store.TextVersions{Cut: cut.Time()}
		for _, shape := range []struct {
			name               string
			scoped, ranksFirst bool
		}{{"meaning ranksFirst", false, true}, {"meaning readWhole", false, false}, {"meaningScoped ranksFirst", true, true}, {"meaningScoped readWhole", true, false}} {
			sql := searchAsOfMeaningQuery(versions, shape.ranksFirst, 0)
			if shape.scoped {
				sql = searchAsOfMeaningScopedQuery(versions, shape.ranksFirst, 0)
			}
			bound, err := asof.Bind(sql, cut)
			if err != nil {
				t.Fatal(err)
			}
			for _, query := range c.queries {
				for _, limit := range []int{searchDefaultLimit, 1000} {
					parameters := searchParameters{text: query.text, limit: limit, who: who, viewer: everyProjectViewer}
					if shape.scoped {
						parameters.project = c.projects[0]
					}
					if !shape.ranksFirst {
						parameters.status = c.status
					}
					cases = append(cases, cosineProbeCase{statement: "search at a cut", shape: shape.name, query: query.name, cut: cut.String(),
						page: fmt.Sprintf("limit %d", limit), cutLiteral: cut.Literal(), scoped: shape.scoped,
						sql: bound, arguments: searchMeaningQueryArguments(parameters, query.vector, c.identity)})
				}
			}
		}
	}
	return cases
}

// cosineProbeRows runs sql bound to arguments in a transaction of its own under settings and
// answers its rows' values.
func cosineProbeRows(ctx context.Context, database *store.Store, sql string, arguments []any, settings []string) ([][]any, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return nil, fmt.Errorf("%s: %w", setting, err)
		}
	}
	rows, err := tx.Query(ctx, sql, arguments...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var values [][]any
	for rows.Next() {
		row, err := rows.Values()
		if err != nil {
			return nil, err
		}
		values = append(values, row)
	}
	return values, rows.Err()
}

// cosineProbeExplain is EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) of sql under settings.
func cosineProbeExplain(ctx context.Context, database *store.Store, sql string, arguments []any, settings []string, analyze bool) ([]byte, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return nil, fmt.Errorf("%s: %w", setting, err)
		}
	}
	options := "format json"
	if analyze {
		options = "analyze, buffers, format json"
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain ("+options+") "+sql, arguments...).Scan(&raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// cosineProbeNode is the part of a plan node the probe reads.
type cosineProbeNode struct {
	NodeType    string            `json:"Node Type"`
	Relation    string            `json:"Relation Name"`
	IndexName   string            `json:"Index Name"`
	IndexCond   string            `json:"Index Cond"`
	OrderBy     string            `json:"Order By"`
	Filter      string            `json:"Filter"`
	RecheckCond string            `json:"Recheck Cond"`
	SubplanName string            `json:"Subplan Name"`
	ActualRows  float64           `json:"Actual Rows"`
	ActualLoops float64           `json:"Actual Loops"`
	Plans       []cosineProbeNode `json:"Plans"`
}

var cosineProbeKindLiteral = regexp.MustCompile(`kind = '([a-z_]+)'::text`)

// cosineProbeIndexKinds is the kind each per-kind index holds; embeddings_cosine holds every kind.
func cosineProbeIndexKind(index string) string {
	for _, kind := range []string{"issue", "ask_part", "message_block", "document_block", "comment_block"} {
		if strings.HasSuffix(index, "_"+kind) {
			return kind
		}
	}
	return ""
}

// cosineProbeScans is each scan of embeddings in plan, as "kind: how it read (index) rows×loops",
// sorted and with repeats counted: the kind its filter or its index's predicate names, "?" where
// neither does.
func cosineProbeScans(raw []byte) (string, error) {
	text, _, err := cosineProbeScanRows(raw)
	return text, err
}

// cosineProbeScan is one scan of embeddings in a plan: the kind it reads, by which index, and the
// rows it answered over all its loops.
type cosineProbeScan struct {
	kind, index string
	rows        float64
}

// cosineProbeScanRows is cosineProbeScans with each scan of embeddings as a cosineProbeScan.
func cosineProbeScanRows(raw []byte) (string, []cosineProbeScan, error) {
	var found []cosineProbeScan
	var plans []struct {
		Plan cosineProbeNode `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		return "", nil, fmt.Errorf("decode the plan: %v", err)
	}
	counted := map[string]int{}
	var walk func(node cosineProbeNode)
	walk = func(node cosineProbeNode) {
		if node.Relation == "embeddings" {
			kind := cosineProbeIndexKind(node.IndexName)
			for _, text := range []string{node.IndexCond, node.Filter, node.RecheckCond} {
				if match := cosineProbeKindLiteral.FindStringSubmatch(text); kind == "" && match != nil {
					kind = match[1]
				}
			}
			kind = cosineProbeOr(kind, "?")
			how := node.NodeType
			if node.IndexName != "" {
				how += " " + node.IndexName
			}
			if node.OrderBy != "" {
				how += " ordered"
			}
			if node.ActualLoops == 0 {
				how += " (never run)"
			} else {
				how += fmt.Sprintf(" (%.0f rows x %.0f)", node.ActualRows, node.ActualLoops)
			}
			counted[kind+": "+how]++
			found = append(found, cosineProbeScan{kind: kind, index: node.IndexName, rows: node.ActualRows * node.ActualLoops})
		}
		for _, child := range node.Plans {
			walk(child)
		}
	}
	walk(plans[0].Plan)
	var scans []string
	for scan, count := range counted {
		if count > 1 {
			scan += fmt.Sprintf(" [%d scans]", count)
		}
		scans = append(scans, scan)
	}
	sort.Strings(scans)
	return strings.Join(scans, "; "), found, nil
}

func cosineProbeOr(value, otherwise string) string {
	if value == "" {
		return otherwise
	}
	return value
}

// cosineProbeDiff compares got with want row for row: every value equal, floats to 1e-6. It answers
// the first row that differs, with both rows.
func cosineProbeDiff(want, got [][]any) (bool, string) {
	for index := range max(len(want), len(got)) {
		if index >= len(got) {
			return false, fmt.Sprintf("row %d: %d rows, want %d; missing row %s", index+1, len(got), len(want), cosineProbeRowText(want[index]))
		}
		if index >= len(want) {
			return false, fmt.Sprintf("row %d: %d rows, want %d; extra row %s", index+1, len(got), len(want), cosineProbeRowText(got[index]))
		}
		if !cosineProbeRowEqual(want[index], got[index]) {
			return false, fmt.Sprintf("row %d: got %s; want %s", index+1, cosineProbeRowText(got[index]), cosineProbeRowText(want[index]))
		}
	}
	return true, ""
}

func cosineProbeRowEqual(want, got []any) bool {
	if len(want) != len(got) {
		return false
	}
	for index := range want {
		a, aFloat := cosineProbeFloat(want[index])
		b, bFloat := cosineProbeFloat(got[index])
		if aFloat && bFloat {
			if math.Abs(a-b) > 1e-6 {
				return false
			}
			continue
		}
		if fmt.Sprint(want[index]) != fmt.Sprint(got[index]) {
			return false
		}
	}
	return true
}

func cosineProbeFloat(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	}
	return 0, false
}

func cosineProbeRowText(row []any) string {
	text := fmt.Sprint(row...)
	if len(text) > 300 {
		text = text[:300] + "…"
	}
	return strings.ReplaceAll(text, "\n", " ")
}

// cosineProbeKinds counts the rows of each kind in an answer of search's statements (the kind is
// the third column), or the rows of an answer of relatedOtherProjectsSQL.
func cosineProbeKinds(statement string, rows [][]any) string {
	if statement == "relatedOtherProjectsSQL" {
		return fmt.Sprintf("ask %d", len(rows))
	}
	counted := map[string]int{}
	for _, row := range rows {
		if len(row) > 2 && row[2] != nil {
			counted[fmt.Sprint(row[2])]++
		}
	}
	var kinds []string
	for kind, count := range counted {
		kinds = append(kinds, fmt.Sprintf("%s %d", kind, count))
	}
	sort.Strings(kinds)
	return strings.Join(kinds, ", ")
}

// cosineProbeRecord is one run of one case under one index set and one mode.
type cosineProbeRecord struct {
	Set, Pool, Mode                       string
	Statement, Shape, Query, Cut, Page    string
	Rows                                  int
	Kinds                                 string
	Equal                                 bool
	FirstDifference, Error, Scans, Millis string
	// EqualSameMode is whether the answer equals S0's under the same mode, and SameModeDifference
	// its first differing row where it does not.
	EqualSameMode      bool
	SameModeDifference string
	// Reach is, for each walk of a statement at a cut, the rows its scan of embeddings answered
	// against the windows its cheap filters keep.
	Reach string
}

// cosineProbeWalkRecord is one walk compared with the exact order of the same windows.
type cosineProbeWalkRecord struct {
	Set, Index, Order, Kind, Scope, Cut, Query string
	Walked, Exact                              int
	SameSet, SameOrder                         bool
	TieSwaps                                   int
	ReorderedSame                              bool
	PlanIndexes, Detail                        string
}

// cosineProbeWalkSQL is the walk of the windows of kind its cheap filters keep (the inner level of
// searchAsOfWindows), at cut where it is not empty and of the project $3 where scoped, ordered by
// order: "vector" main's and P1's, "halfvec" P2's, "bit" P3's pool of pool windows ordered by the
// stored vector, "exact" the stored vector's distance and the id.
func cosineProbeWalkSQL(kind, cut string, scoped bool, order string, pool int) string {
	where := "x.kind = '" + kind + "' and x.embedding is not null and x.model = $2"
	if cut != "" {
		where += " and x.embedded_at <= " + cut
	}
	if scoped {
		where += " and x.project_key = $3"
	}
	switch order {
	case "halfvec":
		return "select x.id, x.embedding <=> $1::vector as distance from embeddings x where " + where +
			" order by x.embedding::halfvec(1536) <=> $1::halfvec(1536)"
	case "bit":
		return "select p.id, p.embedding <=> $1::vector as distance from (select x.id, x.embedding from embeddings x where " + where +
			" order by binary_quantize(x.embedding)::bit(1536) <~> binary_quantize($1::vector) limit " + fmt.Sprint(pool) + ") p order by p.embedding <=> $1::vector"
	case "exact":
		return "select x.id, x.embedding <=> $1::vector as distance from embeddings x where " + where + " order by x.embedding <=> $1::vector, x.id"
	}
	return "select x.id, x.embedding <=> $1::vector as distance from embeddings x where " + where + " order by x.embedding <=> $1::vector"
}

// cosineProbeWalk runs a walk with only one HNSW index in place, the others dropped inside its
// transaction, under the meaning scan's settings and with sequential scans off, or the exact order
// with index scans off where only is empty. It answers the ids and distances in the order read,
// and the indexes the plan read embeddings by.
func cosineProbeWalk(ctx context.Context, database *store.Store, sql string, arguments []any, only string, hnsw []string) ([]string, []float64, string, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return nil, nil, "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	settings := append([]string{}, searchMeaningScan...)
	if only == "" {
		settings = append(settings, "set local enable_indexscan = off", "set local enable_bitmapscan = off")
	} else {
		settings = append(settings, "set local enable_seqscan = off", "set local enable_sort = off", "set local enable_bitmapscan = off")
		for _, index := range hnsw {
			if index != only {
				settings = append(settings, "drop index public."+index)
			}
		}
	}
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return nil, nil, "", fmt.Errorf("%s: %w", setting, err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (format json) "+sql, arguments...).Scan(&raw); err != nil {
		return nil, nil, "", err
	}
	var plans []struct {
		Plan cosineProbeNode `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil {
		return nil, nil, "", err
	}
	var indexes []string
	var walk func(node cosineProbeNode)
	walk = func(node cosineProbeNode) {
		if node.Relation == "embeddings" {
			indexes = append(indexes, cosineProbeOr(node.IndexName, node.NodeType))
		}
		for _, child := range node.Plans {
			walk(child)
		}
	}
	walk(plans[0].Plan)
	rows, err := tx.Query(ctx, sql, arguments...)
	if err != nil {
		return nil, nil, "", err
	}
	defer rows.Close()
	var ids []string
	var distances []float64
	for rows.Next() {
		var id string
		var distance float64
		if err := rows.Scan(&id, &distance); err != nil {
			return nil, nil, "", err
		}
		ids, distances = append(ids, id), append(distances, distance)
	}
	if only != "" && !slices.Contains(indexes, only) {
		return nil, nil, "", fmt.Errorf("the walk's plan read embeddings by %v, not %s", indexes, only)
	}
	return ids, distances, strings.Join(indexes, ","), rows.Err()
}

// cosineProbeCompareWalk compares a walk with the exact order: the same windows, the same order
// but for windows of equal distance swapped (tie swaps), and the walk's windows ordered by their
// distance and id against the exact order.
func cosineProbeCompareWalk(record *cosineProbeWalkRecord, ids []string, distances []float64, exactIDs []string, exactDistances []float64) {
	record.Walked, record.Exact = len(ids), len(exactIDs)
	sortedWalk, sortedExact := slices.Clone(ids), slices.Clone(exactIDs)
	slices.Sort(sortedWalk)
	slices.Sort(sortedExact)
	record.SameSet = slices.Equal(sortedWalk, sortedExact)
	record.SameOrder = len(ids) == len(exactIDs)
	for index := range min(len(ids), len(exactIDs)) {
		if ids[index] != exactIDs[index] {
			if math.Abs(distances[index]-exactDistances[index]) < 1e-12 {
				record.TieSwaps++
				continue
			}
			if record.SameOrder {
				record.Detail = fmt.Sprintf("first out of order at %d: %s (%.9f), exact %s (%.9f)", index+1, ids[index], distances[index], exactIDs[index], exactDistances[index])
			}
			record.SameOrder = false
		}
	}
	type window struct {
		id       string
		distance float64
	}
	reordered := make([]window, len(ids))
	for index := range ids {
		reordered[index] = window{ids[index], distances[index]}
	}
	slices.SortStableFunc(reordered, func(a, b window) int {
		if a.distance != b.distance {
			if a.distance < b.distance {
				return -1
			}
			return 1
		}
		return strings.Compare(a.id, b.id)
	})
	record.ReorderedSame = len(reordered) == len(exactIDs)
	for index := range min(len(reordered), len(exactIDs)) {
		if reordered[index].id != exactIDs[index] {
			record.ReorderedSame = false
			break
		}
	}
	if !record.SameSet && record.Detail == "" {
		missing := 0
		for _, id := range sortedExact {
			if _, found := slices.BinarySearch(sortedWalk, id); !found {
				missing++
			}
		}
		record.Detail = fmt.Sprintf("the walk misses %d of the exact order's %d windows", missing, len(exactIDs))
	}
}

// TestCosineProbePathsAnswerMainsRows is the probe (cosine_probe_test.go's head says what it
// compares). It writes its records to the directory COSINE_PROBE_OUT names.
func TestCosineProbePathsAnswerMainsRows(t *testing.T) {
	out := os.Getenv(cosineProbeOutEnv)
	if out == "" {
		t.Skip(cosineProbeOutEnv + " names no directory")
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	ctx := context.Background()
	c := newCosineProbeCorpus(t)
	t.Logf("corpus built in %v", time.Since(started).Round(time.Millisecond))
	var server, vector string
	if err := c.database.Pool.QueryRow(ctx, `select version(), (select extversion from pg_extension where extname = 'vector')`).Scan(&server, &vector); err != nil {
		t.Fatal(err)
	}
	var report strings.Builder
	fmt.Fprintf(&report, "server: %s\npgvector: %s\nprojects (most issues first): %v\nstatus filter: %s\nexcluded issue: %s\nnewest event: %s\ncuts: %v\n",
		server, vector, c.projects, c.status, c.excluded, c.newest.Format(time.RFC3339Nano), c.cuts)
	for _, query := range c.queries {
		fmt.Fprintf(&report, "query %s: text %q\n", query.name, query.text)
	}
	counts, err := c.database.Pool.Query(ctx, `
		select 'windows ' || kind, count(*) from public.embeddings group by kind
		union all select 'windows ' || kind || ' of ' || project_key, count(*) from public.embeddings group by kind, project_key
		union all select 'issues', count(*) from public.issues
		union all select 'artifacts', count(*) from public.artifacts
		union all select 'comments', count(*) from public.comments
		union all select 'messages', count(*) from public.messages
		union all select 'asks', count(*) from public.asks
		union all select 'events', count(*) from public.events
		union all select 'search_text_versions', count(*) from public.search_text_versions
		order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	for counts.Next() {
		var what string
		var count int64
		if err := counts.Scan(&what, &count); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&report, "%s: %d\n", what, count)
	}
	counts.Close()
	for _, cut := range c.cuts {
		var line string
		if err := c.database.Pool.QueryRow(ctx, `select coalesce(string_agg(kind || ' ' || n, ', ' order by kind), 'none') from (
			select kind, count(*) as n from public.embeddings where embedded_at <= $1 group by kind) k`, cut.Time()).Scan(&line); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&report, "windows embedded at or before %s: %s\n", cut, line)
	}
	for _, query := range c.queries {
		var line string
		if err := c.database.Pool.QueryRow(ctx, `select coalesce(string_agg(kind || ' ' || n, ', ' order by kind), 'none') from (
			select kind, count(*) as n from public.embeddings where 1 - (embedding <=> $1::vector) >= $2 group by kind) k`,
			embed.Literal(query.vector), searchMeaningFloor).Scan(&line); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&report, "windows at or above the floor for %s: %s\n", query.name, cosineProbeOr(line, "none"))
	}

	// The texts of the search at a cut under P2's and P3's walks (searchAsOfProbeWalk), bound to the
	// cut the texts of main are bound to (cosineProbeSQLCut), P3's at a pool of 2,000.
	cut, err := asof.ParseCut(cosineProbeSQLCut)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(out, "path-sql"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, walk := range []string{"halfvec", "bit"} {
		searchAsOfProbeWalk, searchAsOfProbeBitPool = walk, 2000
		for _, shape := range []struct {
			name               string
			scoped, ranksFirst bool
		}{{"meaning-ranksFirst", false, true}, {"meaning-readWhole", false, false}, {"meaningScoped-ranksFirst", true, true}, {"meaningScoped-readWhole", true, false}} {
			versions := store.TextVersions{Cut: cut.Time()}
			sql := searchAsOfMeaningQuery(versions, shape.ranksFirst, 0)
			if shape.scoped {
				sql = searchAsOfMeaningScopedQuery(versions, shape.ranksFirst, 0)
			}
			bound, err := asof.Bind(sql, cut)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(out, "path-sql", "search-at-a-cut-"+shape.name+"-"+walk+".sql"), []byte(bound+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	searchAsOfProbeWalk, searchAsOfProbeBitPool = "", 2000

	sets, creates := cosineProbeSets(t)
	presentCases := cosineProbePresentCases(t, c)
	natural := searchScanSettings(searchMeaningScan, searchStatementBound)
	forced := append(slices.Clone(natural), "set local enable_seqscan = off", "set local enable_sort = off")
	modes := []struct {
		name     string
		settings []string
	}{{"natural", natural}, {"forced", forced}}
	defer func() { searchAsOfProbeWalk, searchAsOfProbeBitPool = "", 2000 }()

	plans, err := os.Create(filepath.Join(out, "plans.jsonl.gz"))
	if err != nil {
		t.Fatal(err)
	}
	zipped := gzip.NewWriter(plans)
	encoder := json.NewEncoder(zipped)
	var records []cosineProbeRecord
	var walks []cosineProbeWalkRecord
	reference := map[string][][]any{}
	scopes := []struct {
		name   string
		scoped bool
	}{{"every project", false}, {c.projects[0], true}}
	cutLiterals := []struct{ name, literal string }{{"present", ""}}
	for _, cut := range c.cuts {
		cutLiterals = append(cutLiterals, struct{ name, literal string }{cut.String(), cut.Literal()})
	}
	// qualifying is how many windows of kind a walk's cheap filters keep at the cut cutLiteral (every
	// window where it is empty), of the project with the most issues where scoped.
	qualifyingCounts := map[string]int{}
	qualifying := func(kind, cutLiteral string, scoped bool) int {
		key := fmt.Sprint(kind, "|", cutLiteral, "|", scoped)
		if count, held := qualifyingCounts[key]; held {
			return count
		}
		sql := "select count(*) from public.embeddings x where x.kind = $1 and x.embedding is not null and x.model = $2"
		arguments := []any{kind, c.identity}
		if cutLiteral != "" {
			sql += " and x.embedded_at <= " + cutLiteral
		}
		if scoped {
			sql += " and x.project_key = $3"
			arguments = append(arguments, c.projects[0])
		}
		var count int
		if err := c.database.Pool.QueryRow(ctx, sql, arguments...).Scan(&count); err != nil {
			t.Fatal(err)
		}
		qualifyingCounts[key] = count
		return count
	}

	for _, set := range sets {
		setStarted := time.Now()
		notes := cosineProbeUseIndexes(t, c.database, set.indexes, creates)
		fmt.Fprintf(&report, "\nindex set %s: %s\n", set.name, strings.Join(notes, "; "))
		hnsw := cosineProbeHNSWIndexes(t, c.database)
		// Each walk this set can take, through each HNSW index that holds its kind, against the
		// exact order of the same windows.
		for _, kind := range []string{"issue", "document_block", "comment_block", "ask_part", "message_block"} {
			for _, index := range hnsw {
				if own := cosineProbeIndexKind(index); own != "" && own != kind {
					continue
				}
				if set.name != "S0" && index == "embeddings_cosine" {
					continue
				}
				if set.name != "S0" && !slices.Contains(cosineProbeUnindexedKinds, kind) {
					continue
				}
				order, pools := "vector", []int{0}
				switch {
				case strings.HasPrefix(index, "embeddings_halfvec_"):
					order = "halfvec"
				case strings.HasPrefix(index, "embeddings_bit_"):
					order, pools = "bit", set.pools
				}
				for _, pool := range pools {
					for _, scope := range scopes {
						for _, cut := range cutLiterals {
							for _, query := range c.queries {
								arguments := []any{embed.Literal(query.vector), c.identity}
								if scope.scoped {
									arguments = append(arguments, c.projects[0])
								}
								exactIDs, exactDistances, _, err := cosineProbeWalk(ctx, c.database, cosineProbeWalkSQL(kind, cut.literal, scope.scoped, "exact", 0), arguments, "", hnsw)
								if err != nil {
									t.Fatalf("the exact order of %s: %v", kind, err)
								}
								ids, distances, read, err := cosineProbeWalk(ctx, c.database, cosineProbeWalkSQL(kind, cut.literal, scope.scoped, order, pool), arguments, index, hnsw)
								record := cosineProbeWalkRecord{Set: set.name, Index: index, Order: order, Kind: kind, Scope: scope.name, Cut: cut.name, Query: query.name, PlanIndexes: read}
								if pool > 0 {
									record.Order = fmt.Sprintf("bit pool %d", pool)
								}
								if err != nil {
									record.Detail = "error: " + err.Error()
								} else {
									cosineProbeCompareWalk(&record, ids, distances, exactIDs, exactDistances)
								}
								walks = append(walks, record)
							}
						}
					}
				}
			}
		}
		for _, pool := range set.pools {
			searchAsOfProbeWalk, searchAsOfProbeBitPool = set.walk, max(pool, 2000)
			var cases []cosineProbeCase
			if pool == set.pools[0] && set.otherRead {
				cases = append(cases, presentCases...)
			}
			if set.cutReads {
				cases = append(cases, cosineProbeCutCases(t, c)...)
			}
			poolName := ""
			if pool > 0 {
				poolName = fmt.Sprint(pool)
			}
			for _, mode := range modes {
				for _, probe := range cases {
					record := cosineProbeRecord{Set: set.name, Pool: poolName, Mode: mode.name, Statement: probe.statement, Shape: probe.shape,
						Query: probe.query, Cut: probe.cut, Page: probe.page}
					began := time.Now()
					rows, err := cosineProbeRows(ctx, c.database, probe.sql, probe.arguments, mode.settings)
					record.Millis = fmt.Sprint(time.Since(began).Milliseconds())
					if err != nil {
						record.Error = err.Error()
					} else {
						record.Rows, record.Kinds = len(rows), cosineProbeKinds(probe.statement, rows)
						if set.name == "S0" {
							reference[mode.name+" | "+probe.key()] = rows
						}
						want, held := reference["natural | "+probe.key()]
						same, sameHeld := reference[mode.name+" | "+probe.key()]
						if !held || !sameHeld {
							t.Fatalf("no S0 answer for %s", probe.key())
						}
						record.Equal, record.FirstDifference = cosineProbeDiff(want, rows)
						record.EqualSameMode, record.SameModeDifference = cosineProbeDiff(same, rows)
					}
					if probe.page == "limit 1000" || probe.statement == "relatedOtherProjectsSQL" {
						raw, err := cosineProbeExplain(ctx, c.database, probe.sql, probe.arguments, mode.settings, true)
						if err != nil {
							record.Scans = "explain failed: " + err.Error()
						} else {
							var scans []cosineProbeScan
							if record.Scans, scans, err = cosineProbeScanRows(raw); err != nil {
								record.Scans = err.Error()
							}
							if probe.statement == "search at a cut" {
								var reach []string
								for _, scan := range scans {
									if scan.kind == "?" {
										continue
									}
									reach = append(reach, fmt.Sprintf("%s %.0f/%d", scan.kind, scan.rows, qualifying(scan.kind, probe.cutLiteral, probe.scoped)))
								}
								sort.Strings(reach)
								record.Reach = strings.Join(reach, ", ")
							}
						}
						if err := encoder.Encode(map[string]any{"set": set.name, "pool": poolName, "mode": mode.name, "case": probe.key(), "plan": json.RawMessage(raw)}); err != nil {
							t.Fatal(err)
						}
					}
					records = append(records, record)
				}
			}
		}
		if set.name == "S1" {
			// S1 alone holds no index of the document and comment windows: the one plan of a
			// statement at a cut there, which reads those kinds with no index condition.
			searchAsOfProbeWalk = ""
			atCut := cosineProbeCutCases(t, c)
			probe := atCut[len(atCut)-len(atCut)/len(c.cuts)+1]
			raw, err := cosineProbeExplain(ctx, c.database, probe.sql, probe.arguments, natural, false)
			if err != nil {
				t.Fatalf("explain the statement at a cut under S1: %v", err)
			}
			if err := os.WriteFile(filepath.Join(out, "s1-cut-explain.json"), raw, 0o644); err != nil {
				t.Fatal(err)
			}
			scans, _ := cosineProbeScans(raw)
			fmt.Fprintf(&report, "S1 alone, %s: %s\n", probe.key(), scans)
		}
		fmt.Fprintf(&report, "index set %s ran in %v\n", set.name, time.Since(setStarted).Round(time.Millisecond))
	}
	if err := zipped.Close(); err != nil {
		t.Fatal(err)
	}
	if err := plans.Close(); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]any{"cases.json": records, "walks.json": walks} {
		encoded, err := json.MarshalIndent(value, "", " ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, name), encoded, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	equal, sameMode, total, failed := 0, 0, 0, 0
	for _, record := range records {
		total++
		if record.Equal {
			equal++
		}
		if record.EqualSameMode {
			sameMode++
		}
		if record.Error != "" {
			failed++
		}
	}
	reached := 0
	for _, walk := range walks {
		if walk.SameSet {
			reached++
		}
	}
	fmt.Fprintf(&report, "\n%d of %d runs equal S0's natural answer, %d equal S0's answer under the same mode, %d failed; %d of %d walks reached every window of the exact order\nran in %v\n",
		equal, total, sameMode, failed, reached, len(walks), time.Since(started).Round(time.Millisecond))
	if err := os.WriteFile(filepath.Join(out, "report.txt"), []byte(report.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Log(report.String())
}
