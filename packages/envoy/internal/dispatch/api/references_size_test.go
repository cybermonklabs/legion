package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestReferencesStatementsAtProductionSize is Phase M of dispatch://INFRA-7284: it measures every
// statement the references reads send, on a database of production's size, so that the plan's
// rule (plan.md, "The design") picks the change from numbers rather than from a guess. The
// database is a cmd/dispatch-seed seed with TestReferencesPlantProductionShape's plant on it,
// which a build Job restores; DISPATCH_BENCH_DATABASE_URL names it, and CI leaves the variable
// unset, so CI never runs a measurement, as with TestStatementTimings.
//
// It reads the statements as each route sends them, through a queryer that records them:
// refs.Closure and the members' document reads of GET /api/v1/issues/{key}/references and its
// /api/v2 form, refs.Edges of GET /api/v1/references and /api/v2/references, and the two reads
// of GET /api/v1/artifacts/{id}/references. It then explains each recorded statement with
// ANALYZE, BUFFERS and SETTINGS. A warm pass runs a statement three times before it explains it,
// and explains it under the plan made for its values and under the generic plan a prepared
// statement settles on; a cold pass, which the Job runs first, right after Postgres starts,
// explains each statement once, under the plan made for its values. Its report gives the band
// check against production's means, then each statement family's gate. It fails only on an
// error of its own: a family past its gate is a finding of the report, not a failure.
//
// Its issue sample is the issues with the most links and others at random, or, where
// DISPATCH_BENCH_REFERENCES_ISSUES names issues, those in its order in the place of the ones with
// the most links, as TestReferencesPlantProductionShape's heavy-keys mode logs their keys, each
// refused where the database holds no such issue.
//
// Where DISPATCH_BENCH_REFERENCES_PLANS names a directory, after the timed pass it writes the
// whole explained plan and statement (SQL and bound arguments) of each family's slowest call under
// each plan mode of the pass, and of every call whose subject DISPATCH_BENCH_REFERENCES_PLANS_SUBJECTS
// names (comma-separated, as the records' subject spells them). Each written plan comes from its
// own EXPLAIN (ANALYZE, BUFFERS, VERBOSE, SETTINGS, FORMAT JSON) in the same kind of transaction
// and under the same plan mode, run only for the written calls so the timed readings stay unchanged.
func TestReferencesStatementsAtProductionSize(t *testing.T) {
	// Not parallel: its readings are times on the one measurement database, and a test beside it would load the server they time (EXPLAIN ANALYZE).
	databaseURL := os.Getenv(benchtime.DatabaseURLEnv)
	if databaseURL == "" {
		t.Skip(benchtime.DatabaseURLEnv + " must name the seeded and planted measurement database; CI leaves it unset")
	}
	settings := readReferencesSizeSettings(t)
	ctx := context.Background()
	config, err := store.ConnConfig(databaseURL)
	if err != nil {
		t.Fatalf("read %s: %v", benchtime.DatabaseURLEnv, err)
	}
	// As benchtime.Open connects: every run is planned again rather than from a statement pgx
	// prepared and cached, and JIT is off, as Cloud SQL runs it.
	config.DefaultQueryExecMode = pgx.QueryExecModeDescribeExec
	config.RuntimeParams["jit"] = "off"
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect to the measurement database: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })

	started := time.Now().UTC()
	run := &referencesSizeRun{t: t, ctx: ctx, conn: conn, settings: settings, measured: map[string][]referencesSizeReading{}}
	sample := run.readSample()
	run.recordCalls(sample)
	run.measure()
	report := run.report(sample, started, time.Now().UTC())
	t.Log("\n" + report)
	if settings.out != "" {
		if err := os.WriteFile(settings.out+".md", []byte(report), 0o644); err != nil {
			t.Fatalf("write the report: %v", err)
		}
		if err := os.WriteFile(settings.out+".jsonl", run.jsonLines(), 0o644); err != nil {
			t.Fatalf("write the readings: %v", err)
		}
	}
	if settings.plans != "" {
		run.writePlans()
	}
}

// referencesSizeForm is one form of a references route that the measurement reads. Every form
// sends the statements of one read (read), so two forms of one read share their statements, and
// each is measured once.
type referencesSizeForm struct {
	Route string
	Form  string
	read  string
}

// The reads a form sends. An edge read is `edges in` or `edges out`, and a form that narrows it
// adds its variant (sizeEdgeVariants): `edges in since` is GET /api/v1/references?to=…&since=….
const (
	sizeReadBacklinks       = "backlinks"
	sizeReadBacklinksLatest = "backlinks latest"
	sizeReadBacklinksV2     = "backlinks v2"
	sizeReadEdgesIn         = "edges in"
	sizeReadEdgesOut        = "edges out"
	sizeReadArtifact        = "artifact references"
)

// sizeEdgeVariants are the forms of the edge read beside its default: `since`, a position in the
// event log that the route bounds at its safe horizon too (Since and Through); `kind=`, which
// narrows the edge kinds and drops the route's default exclusions, where `kind=mentions` turns a
// comment's folding of its answers off and `kind=replies_to` keeps it on (foldsAnswers); and the
// two together, which is a statement of its own.
var sizeEdgeVariants = []string{"since", "kind=mentions", "kind=replies_to", "since kind=mentions", "since kind=replies_to"}

// referencesSizeForms is every form of the references routes the measurement reads, and the
// program reads these and no list of its own. GET /api/v2/references pages, filters by `before`
// and sorts in Go after the read (listReferencesV2), so each of those parameters sends the
// statements of GET /api/v1/references for the same node, direction, kinds and position, and its
// `after` is the read's `since`. GET /api/v1/artifacts/{id}/references has no /api/v2 form.
var referencesSizeForms = []referencesSizeForm{
	{"GET /api/v1/issues/{key}/references", "versions absent", sizeReadBacklinks},
	{"GET /api/v1/issues/{key}/references", "versions=all", sizeReadBacklinks},
	{"GET /api/v1/issues/{key}/references", "versions=latest", sizeReadBacklinksLatest},
	{"GET /api/v2/issues/{key}/references", "relation=members", sizeReadBacklinksV2},
	{"GET /api/v2/issues/{key}/references", "relation=links", sizeReadBacklinksV2},
	{"GET /api/v2/issues/{key}/references", "relation=linked_from", sizeReadBacklinksV2},
	{"GET /api/v1/references", "to", sizeReadEdgesIn},
	{"GET /api/v1/references", "from", sizeReadEdgesOut},
	{"GET /api/v1/references", "to, since", sizeReadEdgesIn + " since"},
	{"GET /api/v1/references", "from, since", sizeReadEdgesOut + " since"},
	{"GET /api/v1/references", "to, kind=mentions", sizeReadEdgesIn + " kind=mentions"},
	{"GET /api/v1/references", "from, kind=mentions", sizeReadEdgesOut + " kind=mentions"},
	{"GET /api/v1/references", "to, kind=replies_to", sizeReadEdgesIn + " kind=replies_to"},
	{"GET /api/v1/references", "from, kind=replies_to", sizeReadEdgesOut + " kind=replies_to"},
	{"GET /api/v1/references", "to, since, kind=mentions", sizeReadEdgesIn + " since kind=mentions"},
	{"GET /api/v1/references", "from, since, kind=mentions", sizeReadEdgesOut + " since kind=mentions"},
	{"GET /api/v1/references", "to, since, kind=replies_to", sizeReadEdgesIn + " since kind=replies_to"},
	{"GET /api/v1/references", "from, since, kind=replies_to", sizeReadEdgesOut + " since kind=replies_to"},
	{"GET /api/v2/references", "to, with before, sort, limit and offset", sizeReadEdgesIn},
	{"GET /api/v2/references", "from, with before, sort, limit and offset", sizeReadEdgesOut},
	{"GET /api/v2/references", "to, after", sizeReadEdgesIn + " since"},
	{"GET /api/v2/references", "from, after", sizeReadEdgesOut + " since"},
	{"GET /api/v2/references", "to, kind=mentions", sizeReadEdgesIn + " kind=mentions"},
	{"GET /api/v2/references", "from, kind=mentions", sizeReadEdgesOut + " kind=mentions"},
	{"GET /api/v2/references", "to, kind=replies_to", sizeReadEdgesIn + " kind=replies_to"},
	{"GET /api/v2/references", "from, kind=replies_to", sizeReadEdgesOut + " kind=replies_to"},
	{"GET /api/v2/references", "to, after, kind=mentions", sizeReadEdgesIn + " since kind=mentions"},
	{"GET /api/v2/references", "from, after, kind=mentions", sizeReadEdgesOut + " since kind=mentions"},
	{"GET /api/v2/references", "to, after, kind=replies_to", sizeReadEdgesIn + " since kind=replies_to"},
	{"GET /api/v2/references", "from, after, kind=replies_to", sizeReadEdgesOut + " since kind=replies_to"},
	{"GET /api/v1/artifacts/{id}/references", "outgoing and referenced_by", sizeReadArtifact},
}

// The statement families of the report. Each statement a read sends belongs to one.
const (
	familyClosureOut      = "closure out"
	familyClosureIn       = "closure in"
	familyClosureLoads    = "closure node loads"
	familyMembersAll      = "members all"
	familyMembersLatest   = "members latest"
	familyV2DocumentRows  = "v2 document rows"
	familyEdgeLoads       = "edge node loads"
	familyWholeDocuments  = "edge read in artifact whole-documents"
	familyArtifactOutward = "artifact outgoing"
)

// The gate of plan.md's "The design": a family's p95 of planning plus execution at most a fifth
// of R1's 300 ms, and no call past 400 ms.
const (
	sizeGateP95 = 60.0
	sizeGateMax = 400.0
	// sizeBoundMS is the backlinks read's bound, referencesClosureBound: a call whose closure
	// statements sum past it would answer 503.
	sizeBoundMS = 2000.0
	// sizeRouteP95 is R1's limit, against which each backlinks call's whole statement time is read.
	sizeRouteP95 = 300.0
	// sizeSinceWindow is how many of the newest event ids a `since` form reads after: about the
	// last 1.2% of production's 1,671,455 events (dispatch://INFRA-6722/artifact/baseline-md), a
	// window an agent that polls a node's new mentions reads.
	sizeSinceWindow = 20000
)

// The plan modes a statement is explained under.
const (
	planCustom  = "custom"
	planGeneric = "generic"
)

// sizeProductionMeans are Query Insights' mean times a call of the three statements in
// production (dispatch://INFRA-6722/artifact/baseline-md, 24 h from 2026-11-30T04:00Z): the
// closure's two statements and the edge read. The database the measurement reads costs what
// production costs when each of these lands within a factor of two of its mean (the architect's
// D4, dispatch://INFRA-7284/comment/052141a9-d108-4d88-9346-af4fd68da64a).
var sizeProductionMeans = []struct {
	name     string
	families []string
	mean     float64
}{
	{"closure out", []string{familyClosureOut}, 202},
	{"closure in", []string{familyClosureIn}, 143},
	{"edge read of an issue, in and out", []string{edgeFamily("in", "issue"), edgeFamily("out", "issue")}, 278},
}

func edgeFamily(direction, kind string) string { return "edge read " + direction + " " + kind }

// referencesSizeSettings are what the Job sets, each read from the environment.
type referencesSizeSettings struct {
	pass   string
	out    string
	top    int
	random int
	head   string
	// issues, where it holds keys (DISPATCH_BENCH_REFERENCES_ISSUES), is the issue sample in its
	// order, in the place of the issues with the most links.
	issues []string
	// plans, where set (DISPATCH_BENCH_REFERENCES_PLANS), names the directory where each family's
	// slowest plan under each plan mode, and every call's plan for planSubjects, are written.
	plans string
	// planSubjects, where set (DISPATCH_BENCH_REFERENCES_PLANS_SUBJECTS), are the subjects, as the
	// records' subject field spells them, whose every call's plan is written into plans.
	planSubjects []string
}

func readReferencesSizeSettings(t *testing.T) referencesSizeSettings {
	t.Helper()
	settings := referencesSizeSettings{
		pass:   cmp.Or(os.Getenv("DISPATCH_BENCH_REFERENCES_PASS"), "warm"),
		out:    os.Getenv("DISPATCH_BENCH_REFERENCES_OUT"),
		plans:  os.Getenv("DISPATCH_BENCH_REFERENCES_PLANS"),
		top:    20,
		random: 200,
		head:   cmp.Or(os.Getenv("DISPATCH_BENCH_HEAD"), "unknown"),
	}
	if settings.pass != "warm" && settings.pass != "cold" {
		t.Fatalf("DISPATCH_BENCH_REFERENCES_PASS is %q; it is cold or warm", settings.pass)
	}
	for name, value := range map[string]*int{"DISPATCH_BENCH_REFERENCES_TOP": &settings.top, "DISPATCH_BENCH_REFERENCES_RANDOM": &settings.random} {
		if raw := os.Getenv(name); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil || parsed < 0 {
				t.Fatalf("%s is %q; it is a count", name, raw)
			}
			*value = parsed
		}
	}
	if raw := os.Getenv("DISPATCH_BENCH_REFERENCES_ISSUES"); raw != "" {
		for key := range strings.SplitSeq(raw, ",") {
			key = strings.TrimSpace(key)
			if key == "" || slices.Contains(settings.issues, key) {
				t.Fatalf("DISPATCH_BENCH_REFERENCES_ISSUES is %q; it is issue keys, comma-separated, each named once", raw)
			}
			settings.issues = append(settings.issues, key)
		}
	}
	if raw := os.Getenv("DISPATCH_BENCH_REFERENCES_PLANS_SUBJECTS"); raw != "" {
		if settings.plans == "" {
			t.Fatal("DISPATCH_BENCH_REFERENCES_PLANS_SUBJECTS requires DISPATCH_BENCH_REFERENCES_PLANS")
		}
		for subject := range strings.SplitSeq(raw, ",") {
			subject = strings.TrimSpace(subject)
			if subject == "" || slices.Contains(settings.planSubjects, subject) {
				t.Fatalf("DISPATCH_BENCH_REFERENCES_PLANS_SUBJECTS is %q; it is subjects, comma-separated, each named once", raw)
			}
			settings.planSubjects = append(settings.planSubjects, subject)
		}
	}
	return settings
}

// referencesSizeReader is one reader the statements are bound for. Only refs.VisibilityArg of the
// actor reaches SQL, which is a person's login, a proven session's id, or null for a credential
// that proves nobody, so these three are every value the statements are bound with.
type referencesSizeReader struct {
	name string
	who  model.Actor
}

var referencesSizeReaders = []referencesSizeReader{
	{"person", model.Actor{Kind: "user", ID: "bench-reader@seed.invalid"}},
	{"session", model.Actor{Kind: "session", ID: "seed-session-00001", Proven: true}},
	{"nobody", model.Actor{}},
}

// sizeOrigins are the server origins the seed writes every mention under.
var sizeOrigins = text.NewOrigins("https://dispatch.seed.invalid")

// referencesSizeSample is what the measurement reads.
type referencesSizeSample struct {
	topIssues, randomIssues []string
	// named is whether topIssues are the issues DISPATCH_BENCH_REFERENCES_ISSUES names, rather
	// than the issues with the most links.
	named bool
	// nodes are the edge read's subjects: each sampled issue in and out, and for every other
	// node kind the nodes with the most edges in, the most out, and others at random.
	nodes []sizeNode
	// documents are the subjects of the document's references read.
	documents []sizeDocument
	kinds     []string
	// since and through are the window a `since` form reads: the last sizeSinceWindow ids of the
	// event log, up to its newest id, which stands for the safe horizon on a database no one
	// writes to.
	since, through int64
}

// issueSample names the head of the issue sample: the issues with the most links, or the named
// ones, each by its key.
func (s referencesSizeSample) issueSample() string {
	if s.named {
		return fmt.Sprintf("the %d issues DISPATCH_BENCH_REFERENCES_ISSUES names (%s)", len(s.topIssues), strings.Join(s.topIssues, ", "))
	}
	return fmt.Sprintf("%d issues with the most links", len(s.topIssues))
}

type sizeNode struct {
	direction, kind, id, why string
}

type sizeDocument struct {
	id, refKey string
}

// referencesSizeRun holds one run's connection, its calls and its readings.
type referencesSizeRun struct {
	t        *testing.T
	ctx      context.Context
	conn     *pgx.Conn
	settings referencesSizeSettings
	calls    []sizeCall
	// measured holds each statement's readings by its key (sizeStatementKey): one statement two
	// forms send is measured once.
	measured map[string][]referencesSizeReading
}

// sizeCall is one call of one subject by one reader: the forms it stands for, and the statements
// it sent, each with its family.
type sizeCall struct {
	id         int
	form       string
	subject    string
	reader     string
	statements []sizeRecorded
}

type sizeRecorded struct {
	family string
	sql    string
	args   []any
}

// referencesSizeReading is one explained run of one statement.
type referencesSizeReading struct {
	Family      string   `json:"family"`
	StatementID string   `json:"statement_id"`
	Subject     string   `json:"subject"`
	Reader      string   `json:"reader"`
	Form        string   `json:"form"`
	Pass        string   `json:"pass"`
	Plan        string   `json:"plan_mode"`
	PlanningMS  float64  `json:"planning_ms"`
	ExecutionMS float64  `json:"execution_ms"`
	SharedHit   int64    `json:"shared_hit"`
	SharedRead  int64    `json:"shared_read"`
	TopNodes    []string `json:"top_nodes"`
	Error       string   `json:"error,omitempty"`
	call        int
}

func (r referencesSizeReading) total() float64 { return r.PlanningMS + r.ExecutionMS }

// readSample draws the subjects, each list in an order the data alone decides (by count, then by
// md5 of the key), so two runs over one database read the same subjects.
func (run *referencesSizeRun) readSample() referencesSizeSample {
	run.t.Helper()
	var sample referencesSizeSample
	if len(run.settings.issues) > 0 {
		// The named issues take the place of the issues with the most links, each refused where
		// the database holds no such issue.
		var held []string
		run.strings(&held, `select key from issues where key = any($1)`, run.settings.issues)
		for _, key := range run.settings.issues {
			if !slices.Contains(held, key) {
				run.t.Fatalf("DISPATCH_BENCH_REFERENCES_ISSUES names %s, and the database holds no issue of that key", key)
			}
		}
		sample.topIssues, sample.named = slices.Clone(run.settings.issues), true
	} else {
		// Every link that ends at an issue, one of its documents, a block of one, one of its items
		// or a block of one, or that starts at one of its documents or items, counted to the issue.
		run.strings(&sample.topIssues, `
			with own (issue_key, kind, id) as (
				select key, 'issue', key from issues
				union all select issue_key, 'artifact', ref_key from artifacts where issue_key is not null
				union all select a.issue_key, 'block', d.node_id from artifacts a join document_blocks d on d.artifact_id = a.id where a.issue_key is not null
				union all select issue_key, 'comment', id::text from comments where issue_key is not null
				union all select issue_key, 'message', id::text from messages where issue_key is not null
				union all select issue_key, 'ask', id::text from asks where issue_key is not null
			),
			links (kind, id) as (
				select to_kind, to_id from refs
				union all select from_kind, from_id from refs
				union all select to_kind, to_id from block_refs
				union all select 'artifact', artifact_id::text from block_refs
				union all select to_kind, to_id from comment_block_refs
				union all select to_kind, to_id from message_block_refs
				union all select to_kind, to_id from ask_block_refs
			)
			select o.issue_key from own o join links l on l.kind = o.kind and l.id = o.id
			group by o.issue_key order by count(*) desc, md5(o.issue_key) limit $1`, run.settings.top)
	}
	run.strings(&sample.randomIssues, `select key from issues where not (key = any($1)) order by md5(key) limit $2`, sample.topIssues, run.settings.random)
	if len(sample.topIssues)+len(sample.randomIssues) == 0 {
		run.t.Fatal("the database holds no issue to sample")
	}
	for _, key := range append(slices.Clone(sample.topIssues), sample.randomIssues...) {
		sample.nodes = append(sample.nodes, sizeNode{"in", "issue", key, "issue sample"}, sizeNode{"out", "issue", key, "issue sample"})
	}
	// Every node kind refs holds a visibility predicate for; a kind whose edge read sends no
	// statement (a kind with no loader, which readEdgeRows answers nothing for) is dropped when
	// its calls are recorded.
	sample.kinds = refs.VisibilityKinds()
	if err := run.conn.QueryRow(run.ctx, `select coalesce(max(id), 0) from events`).Scan(&sample.through); err != nil {
		run.t.Fatalf("read the newest event: %v", err)
	}
	sample.since = max(0, sample.through-sizeSinceWindow)
	for _, kind := range sample.kinds {
		if kind == "issue" {
			continue
		}
		for _, direction := range []string{"in", "out"} {
			end := "to"
			if direction == "out" {
				end = "from"
			}
			var top, random []string
			run.strings(&top, `select `+end+`_id from graph_edges where `+end+`_kind = $1
				group by `+end+`_id order by count(*) desc, md5(`+end+`_id) limit $2`, kind, run.settings.top)
			run.strings(&random, `select id from (select distinct `+end+`_id as id from graph_edges where `+end+`_kind = $1) ids
				where not (id = any($2)) order by md5(id) limit $3`, kind, top, run.settings.random)
			for _, id := range top {
				sample.nodes = append(sample.nodes, sizeNode{direction, kind, id, "most edges " + direction})
			}
			for _, id := range random {
				sample.nodes = append(sample.nodes, sizeNode{direction, kind, id, "random"})
			}
		}
	}
	// The documents with the most edges in, then others at random, for the document's read.
	rows, err := run.conn.Query(run.ctx, `
		(select a.id::text, a.ref_key from artifacts a
			join (select to_id, count(*) as n from graph_edges where to_kind = 'artifact' group by to_id) e on e.to_id = a.ref_key
			order by e.n desc, md5(a.ref_key) limit $1)
		union all
		(select a.id::text, a.ref_key from artifacts a where a.ref_key is not null order by md5(a.ref_key) limit $2)`,
		run.settings.top, run.settings.random)
	if err != nil {
		run.t.Fatalf("read the sampled documents: %v", err)
	}
	documents, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (sizeDocument, error) {
		var document sizeDocument
		return document, row.Scan(&document.id, &document.refKey)
	})
	if err != nil {
		run.t.Fatalf("read the sampled documents: %v", err)
	}
	seen := map[string]bool{}
	for _, document := range documents {
		if !seen[document.id] {
			seen[document.id] = true
			sample.documents = append(sample.documents, document)
		}
	}
	run.t.Logf("sample: %s, %d at random, %d edge read subjects, %d documents",
		sample.issueSample(), len(sample.randomIssues), len(sample.nodes), len(sample.documents))
	return sample
}

// strings reads one column of text rows into into.
func (run *referencesSizeRun) strings(into *[]string, sql string, args ...any) {
	run.t.Helper()
	rows, err := run.conn.Query(run.ctx, sql, args...)
	if err != nil {
		run.t.Fatalf("read the sample: %v\n%s", err, sql)
	}
	values, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		run.t.Fatalf("read the sample: %v\n%s", err, sql)
	}
	*into = values
}

// recordCalls runs, for every subject, each read that some form of referencesSizeForms sends,
// once, through sizeRecorder, in a read-only transaction of its own that it rolls back, with no
// statement_timeout, so a statement past the route's bound is read whole. Forms that send the same
// read share its call, and the call names every one of them. The three backlinks reads share one
// call too: each runs refs.Closure, so the call sends the closure once and then each read's own
// documents' statement. Each issue is read by each reader; each node of the edge read and each
// document by one reader, in turn, since a reader changes no more of those statements than the
// one value they bind.
func (run *referencesSizeRun) recordCalls(sample referencesSizeSample) {
	run.t.Helper()
	known := []string{sizeReadBacklinks, sizeReadBacklinksLatest, sizeReadBacklinksV2, sizeReadEdgesIn, sizeReadEdgesOut, sizeReadArtifact}
	for _, variant := range sizeEdgeVariants {
		known = append(known, sizeReadEdgesIn+" "+variant, sizeReadEdgesOut+" "+variant)
	}
	formsOf := map[string][]string{}
	for _, form := range referencesSizeForms {
		if !slices.Contains(known, form.read) {
			run.t.Fatalf("the form %s %s reads %q, which the measurement does not know", form.Route, form.Form, form.read)
		}
		formsOf[form.read] = append(formsOf[form.read], form.Route+" "+form.Form)
	}
	turn := 0
	nextReader := func() referencesSizeReader {
		reader := referencesSizeReaders[turn%len(referencesSizeReaders)]
		turn++
		return reader
	}
	var backlinks []string
	for _, read := range []string{sizeReadBacklinks, sizeReadBacklinksLatest, sizeReadBacklinksV2} {
		if len(formsOf[read]) > 0 {
			backlinks = append(backlinks, read)
		}
	}
	if len(backlinks) > 0 {
		var forms []string
		for _, read := range backlinks {
			forms = append(forms, formsOf[read]...)
		}
		for _, key := range append(slices.Clone(sample.topIssues), sample.randomIssues...) {
			for _, reader := range referencesSizeReaders {
				run.record(strings.Join(forms, "; "), key, reader, func(q *sizeRecorder) error {
					return backlinksReads(run.ctx, q, backlinks, key, reader.who)
				})
			}
		}
	}
	// Each node is read in its default form; the nodes of the issue sample and those with the most
	// edges are read in each variant too, which keeps the run to hours.
	for _, node := range sample.nodes {
		for _, variant := range append([]string{""}, sizeEdgeVariants...) {
			read, family := "edges "+node.direction, edgeFamily(node.direction, node.kind)
			if variant != "" {
				if node.why == "random" {
					continue
				}
				read, family = read+" "+variant, family+" "+variant
			}
			forms := formsOf[read]
			if len(forms) == 0 {
				continue
			}
			reader, query := nextReader(), sizeEdgeQuery(node, variant, sample)
			run.record(strings.Join(forms, "; "), node.kind+" "+node.id+" ("+node.why+")", reader, func(q *sizeRecorder) error {
				q.edgeFamily = family
				_, err := refs.Edges(run.ctx, q, reader.who, query)
				return err
			})
		}
	}
	if forms := formsOf[sizeReadArtifact]; len(forms) > 0 {
		for _, document := range sample.documents {
			reader := nextReader()
			run.record(strings.Join(forms, "; "), document.refKey, reader, func(q *sizeRecorder) error {
				q.edgeFamily = familyArtifactOutward
				if _, err := refs.Outgoing(run.ctx, q, reader.who, document.id); err != nil {
					return err
				}
				q.edgeFamily = familyWholeDocuments
				_, err := refs.ReferencedBy(run.ctx, q, reader.who, document.refKey, sizeOrigins)
				return err
			})
		}
	}
	run.t.Logf("recorded %d calls", len(run.calls))
}

// sizeEdgeQuery is the edge query the references routes build for node in variant (one of
// sizeEdgeVariants, or "" for the default form): its kind and id as graph_edges stores them on
// that end (a document by its ref_key at the to end and by its uuid at the from end, as
// getReferences resolves it), with the route's default exclusions where the form names no kind
// (referencesQueryFor, api/references.go): an ask's in read leaves out its clarification thread
// and its parts, and a document's, an ask's, a comment's or a message's read leaves out the
// part_of edges of its blocks. A `since` form reads from sample.since up to sample.through, as
// readReferences bounds a since at the log's safe horizon. The query is built here rather than
// through referencesQueryFor because a block of an item and the store's own kinds have no
// dispatch:// address that names them as graph_edges stores them.
func sizeEdgeQuery(node sizeNode, variant string, sample referencesSizeSample) refs.Query {
	query := refs.Query{Origins: sizeOrigins, Direction: node.direction, Kind: node.kind, ID: node.id}
	narrowing, since := strings.CutPrefix(variant, "since")
	narrowing = strings.TrimSpace(narrowing)
	if since {
		from, through := sample.since, sample.through
		query.Since, query.Through = &from, &through
	}
	if kind, narrowed := strings.CutPrefix(narrowing, "kind="); narrowed {
		query.Kinds = []string{kind}
		return query
	}
	switch {
	case node.direction == "in" && node.kind == "ask":
		query.ExcludeKinds = refs.AskBacklinkExclusions
	case node.kind == "artifact" || node.kind == "ask" || node.kind == "comment" || node.kind == "message":
		query.ExcludeKinds = []string{"part_of"}
	}
	return query
}

// backlinksReads sends what the backlinks reads send after their issue's own read: refs.Closure
// once, then for each of reads its documents' statement: the members' documents of
// GET /api/v1/issues/{key}/references (loadArtifactsByRefKey), every version of each
// (sizeReadBacklinks) or the latest alone (sizeReadBacklinksLatest, versions=latest), and the
// documents of the rows of its /api/v2 form (sizeReadBacklinksV2, loadReferenceRowsV2).
func backlinksReads(ctx context.Context, q *sizeRecorder, reads []string, key string, who model.Actor) error {
	q.closure = true
	closure, err := refs.Closure(ctx, q, who, key, sizeOrigins)
	q.closure = false
	if err != nil {
		return err
	}
	refKeys := make([]string, len(closure.Members))
	for index, member := range closure.Members {
		refKeys[index] = member.RefKey
	}
	for _, read := range reads {
		switch read {
		case sizeReadBacklinksV2:
			q.family = familyV2DocumentRows
			var ids []string
			for _, link := range closure.Links {
				if link.Node.Kind == "artifact" {
					ids = append(ids, link.Node.ID)
				}
			}
			_, err = loadReferenceRowsV2(ctx, q, ids)
		case sizeReadBacklinksLatest:
			q.family = familyMembersLatest
			_, err = (&server{}).loadArtifactsByRefKey(ctx, q, refKeys, true)
		default:
			q.family = familyMembersAll
			_, err = (&server{}).loadArtifactsByRefKey(ctx, q, refKeys, false)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// sizeRecorder is the transaction a recorded read runs in, as store.Queryer and api's queryer: it
// passes every statement on and records it with its family.
type sizeRecorder struct {
	tx         pgx.Tx
	recorded   []sizeRecorded
	closure    bool
	closureAt  int
	edgeFamily string
	family     string
}

// familyOf is the family of the statement sql the recorder is passing on now. The closure's
// first statement is its out statement and its second its in statement (refs.Closure sends
// them in that order); every later one of it is a node load. An edge read's statement starts
// with refs.EdgesTag, and every other statement of refs.Edges is a node load.
func (r *sizeRecorder) familyOf(sql string) string {
	switch {
	case r.closure:
		r.closureAt++
		switch r.closureAt {
		case 1:
			return familyClosureOut
		case 2:
			return familyClosureIn
		}
		return familyClosureLoads
	case r.edgeFamily == familyArtifactOutward:
		return familyArtifactOutward
	case r.edgeFamily != "" && strings.HasPrefix(sql, refs.EdgesTag):
		return r.edgeFamily
	case r.edgeFamily != "":
		return familyEdgeLoads
	}
	return r.family
}

func (r *sizeRecorder) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	r.recorded = append(r.recorded, sizeRecorded{r.familyOf(sql), sql, args})
	return r.tx.Query(ctx, sql, args...)
}

func (r *sizeRecorder) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	r.recorded = append(r.recorded, sizeRecorded{r.familyOf(sql), sql, args})
	return r.tx.QueryRow(ctx, sql, args...)
}

func (r *sizeRecorder) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	for _, queued := range batch.QueuedQueries {
		r.recorded = append(r.recorded, sizeRecorded{r.familyOf(queued.SQL), queued.SQL, queued.Arguments})
	}
	return r.tx.SendBatch(ctx, batch)
}

// record runs one call through a recorder in a read-only transaction it rolls back, and keeps
// what it sent.
func (run *referencesSizeRun) record(form, subject string, reader referencesSizeReader, send func(*sizeRecorder) error) {
	run.t.Helper()
	tx, err := run.conn.BeginTx(run.ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		run.t.Fatalf("begin a recorded call: %v", err)
	}
	defer func() { _ = tx.Rollback(run.ctx) }()
	recorder := &sizeRecorder{tx: tx}
	if err := send(recorder); err != nil {
		run.t.Fatalf("%s of %s as %s: %v", form, subject, reader.name, err)
	}
	if len(recorder.recorded) == 0 {
		// A kind readEdgeRows answers nothing for sends no statement: no node of it is a
		// subject of the edge read.
		return
	}
	run.calls = append(run.calls, sizeCall{
		id: len(run.calls), form: form, subject: subject, reader: reader.name, statements: recorder.recorded,
	})
}

// sizeStatementKey names one statement with its arguments, so a statement two forms send is
// measured once.
func sizeStatementKey(sql string, args []any) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "%s\x00%#v", sql, args)
	return hex.EncodeToString(hash.Sum(nil))
}

// sizeStatementID names a statement's text alone, the first 12 hex characters of its sha256,
// so the report gives each statement of a family apart: the tag refs.Closure starts the
// closure's node loads too.
func sizeStatementID(sql string) string {
	sum := sha256.Sum256([]byte(sql))
	return hex.EncodeToString(sum[:])[:12]
}

// measure explains each statement every call sent, once for each statement and its arguments,
// in the order the calls sent them.
func (run *referencesSizeRun) measure() {
	run.t.Helper()
	total := 0
	for _, call := range run.calls {
		total += len(call.statements)
	}
	done, startedAt := 0, time.Now()
	for _, call := range run.calls {
		for _, statement := range call.statements {
			done++
			key := sizeStatementKey(statement.sql, statement.args)
			if _, seen := run.measured[key]; seen {
				continue
			}
			var readings []referencesSizeReading
			modes := []string{planCustom}
			if run.settings.pass == "warm" {
				run.warm(statement)
				modes = append(modes, planGeneric)
			}
			for _, mode := range modes {
				reading := run.explain(statement, mode)
				reading.Family, reading.StatementID, reading.Pass, reading.Plan = statement.family, sizeStatementID(statement.sql), run.settings.pass, mode
				readings = append(readings, reading)
			}
			run.measured[key] = readings
			if done%500 == 0 {
				run.t.Logf("measured %d of %d statements in %s", done, total, time.Since(startedAt).Round(time.Second))
			}
		}
	}
}

// warm runs statement three times and reads its rows, so its pages are in the cache and the
// planner's statistics in the backend before the measured run.
func (run *referencesSizeRun) warm(statement sizeRecorded) {
	run.t.Helper()
	for range 3 {
		tx, err := run.conn.BeginTx(run.ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err != nil {
			run.t.Fatalf("begin a warm run: %v", err)
		}
		rows, err := tx.Query(run.ctx, statement.sql, statement.args...)
		if err == nil {
			for rows.Next() {
			}
			rows.Close()
			err = rows.Err()
		}
		_ = tx.Rollback(run.ctx)
		if err != nil {
			run.t.Fatalf("warm the %s statement %s: %v", statement.family, sizeStatementID(statement.sql), err)
		}
	}
}

// explain runs statement under EXPLAIN (ANALYZE, BUFFERS, SETTINGS, FORMAT JSON) in a
// transaction it rolls back. Under planCustom it binds the arguments, so Postgres plans for their
// values. Under planGeneric it reads the plan a prepared statement settles on, as
// benchtime's generic readings do: the statement is prepared, plan_cache_mode is
// force_generic_plan for the transaction, and EXPLAIN runs its EXECUTE, which takes no bound
// parameter, so each argument is written into it as a literal (sizeLiteral). A prepared statement
// belongs to the session, so it is deallocated after the rollback. A statement Postgres refuses
// to explain is a failure of the measurement.
func (run *referencesSizeRun) explain(statement sizeRecorded, mode string) referencesSizeReading {
	run.t.Helper()
	raw := run.explainRaw(statement, mode, false)
	reading, err := readSizeExplain(raw)
	if err != nil {
		run.t.Fatalf("read the plan of the %s statement %s: %v", statement.family, sizeStatementID(statement.sql), err)
	}
	return reading
}

// explainRaw runs statement under EXPLAIN (ANALYZE, BUFFERS, [VERBOSE,] SETTINGS, FORMAT JSON)
// in a read-only transaction it rolls back, under mode (planCustom or planGeneric), and returns
// the raw JSON EXPLAIN answered.
func (run *referencesSizeRun) explainRaw(statement sizeRecorded, mode string, verbose bool) []byte {
	run.t.Helper()
	tx, err := run.conn.BeginTx(run.ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		run.t.Fatalf("begin an explain: %v", err)
	}
	explain := "explain (analyze, buffers, settings, format json) "
	if verbose {
		explain = "explain (analyze, buffers, verbose, settings, format json) "
	}
	var raw []byte
	switch mode {
	case planCustom:
		err = tx.QueryRow(run.ctx, explain+statement.sql, statement.args...).Scan(&raw)
	case planGeneric:
		bound := sizeBoundArguments(statement.args)
		literals := make([]string, len(bound))
		for index, argument := range bound {
			literal, literalErr := sizeLiteral(argument)
			if literalErr != nil {
				_ = tx.Rollback(run.ctx)
				run.t.Fatalf("the %s statement %s: the argument $%d: %v", statement.family, sizeStatementID(statement.sql), index+1, literalErr)
			}
			literals[index] = literal
		}
		execute := "execute references_size"
		if len(literals) > 0 {
			execute += "(" + strings.Join(literals, ", ") + ")"
		}
		if _, err = tx.Exec(run.ctx, "set local plan_cache_mode = force_generic_plan"); err == nil {
			if _, err = tx.Exec(run.ctx, "prepare references_size as "+statement.sql); err == nil {
				err = tx.QueryRow(run.ctx, explain+execute).Scan(&raw)
			}
		}
	}
	if rollback := tx.Rollback(run.ctx); rollback != nil && err == nil {
		err = rollback
	}
	if mode == planGeneric {
		if _, deallocate := run.conn.Exec(run.ctx, "deallocate all"); deallocate != nil && err == nil {
			err = deallocate
		}
	}
	if err != nil {
		run.t.Fatalf("explain the %s statement %s (%s plan): %v\n%s", statement.family, sizeStatementID(statement.sql), mode, err, statement.sql)
	}
	return raw
}

// referencesSizePlanDump is one explained plan and its statement written into
// DISPATCH_BENCH_REFERENCES_PLANS.
type referencesSizePlanDump struct {
	Family      string          `json:"family"`
	PlanMode    string          `json:"plan_mode"`
	Subject     string          `json:"subject"`
	Reader      string          `json:"reader"`
	Form        string          `json:"form"`
	StatementID string          `json:"statement_id"`
	PlanningMS  float64         `json:"planning_ms"`
	ExecutionMS float64         `json:"execution_ms"`
	SQL         string          `json:"sql"`
	Args        []any           `json:"args"`
	Plan        json.RawMessage `json:"plan"`
}

// writePlans writes, into run.settings.plans, the whole verbose explained plan and statement of
// each family's slowest call under each plan mode of the pass, and of every call whose subject
// run.settings.planSubjects names. Each plan is read from its own EXPLAIN (ANALYZE, BUFFERS,
// VERBOSE, SETTINGS, FORMAT JSON) in the same kind of transaction and under the same plan mode,
// run once per distinct statement and plan mode among the calls written.
func (run *referencesSizeRun) writePlans() {
	run.t.Helper()
	if err := os.MkdirAll(run.settings.plans, 0o755); err != nil {
		run.t.Fatalf("create %s: %v", run.settings.plans, err)
	}
	type planEntry struct {
		reading   referencesSizeReading
		statement sizeRecorded
		key       string
		stmtIndex int
	}
	type familyMode struct {
		family, mode string
	}
	wantSubject := map[string]bool{}
	for _, subject := range run.settings.planSubjects {
		wantSubject[subject] = true
	}
	slowest := map[familyMode]planEntry{}
	var subjectEntries []planEntry
	for _, call := range run.calls {
		for stmtIndex, statement := range call.statements {
			key := sizeStatementKey(statement.sql, statement.args)
			for _, reading := range run.measured[key] {
				reading.Subject, reading.Reader, reading.Form, reading.call = call.subject, call.reader, call.form, call.id
				entry := planEntry{reading: reading, statement: statement, key: key, stmtIndex: stmtIndex}
				fm := familyMode{reading.Family, reading.Plan}
				if current, ok := slowest[fm]; !ok || reading.total() > current.reading.total() {
					slowest[fm] = entry
				}
				if wantSubject[call.subject] {
					subjectEntries = append(subjectEntries, entry)
				}
			}
		}
	}
	type stmtMode struct {
		key, mode string
	}
	verbosePlans := map[stmtMode]json.RawMessage{}
	explainVerbose := func(entry planEntry) json.RawMessage {
		sm := stmtMode{entry.key, entry.reading.Plan}
		if raw, ok := verbosePlans[sm]; ok {
			return raw
		}
		raw := json.RawMessage(slices.Clone(run.explainRaw(entry.statement, entry.reading.Plan, true)))
		verbosePlans[sm] = raw
		return raw
	}
	writeDump := func(name string, entry planEntry) {
		dump := referencesSizePlanDump{
			Family:      entry.reading.Family,
			PlanMode:    entry.reading.Plan,
			Subject:     entry.reading.Subject,
			Reader:      entry.reading.Reader,
			Form:        entry.reading.Form,
			StatementID: entry.reading.StatementID,
			PlanningMS:  entry.reading.PlanningMS,
			ExecutionMS: entry.reading.ExecutionMS,
			SQL:         entry.statement.sql,
			Args:        sizeJSONArguments(entry.statement.args),
			Plan:        explainVerbose(entry),
		}
		var buf strings.Builder
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(dump); err != nil {
			run.t.Fatalf("encode plan %s: %v", name, err)
		}
		if err := os.WriteFile(filepath.Join(run.settings.plans, name), []byte(buf.String()), 0o644); err != nil {
			run.t.Fatalf("write plan %s: %v", name, err)
		}
	}
	keys := make([]familyMode, 0, len(slowest))
	for fm := range slowest {
		keys = append(keys, fm)
	}
	slices.SortFunc(keys, func(left, right familyMode) int {
		if c := cmp.Compare(left.family, right.family); c != 0 {
			return c
		}
		return cmp.Compare(left.mode, right.mode)
	})
	for _, fm := range keys {
		name := fmt.Sprintf("%s-%s-%s.json", run.settings.pass, strings.ReplaceAll(fm.family, " ", "-"), fm.mode)
		writeDump(name, slowest[fm])
	}
	for _, entry := range subjectEntries {
		name := fmt.Sprintf("subject-%s-%s-%s-%s-%s-c%d-s%d.json",
			sizeSubjectFilenamePart(entry.reading.Subject),
			run.settings.pass,
			strings.ReplaceAll(entry.reading.Family, " ", "-"),
			entry.reading.Plan,
			entry.reading.Reader,
			entry.reading.call,
			entry.stmtIndex,
		)
		writeDump(name, entry)
	}
	run.t.Logf("wrote %d slowest plans and %d subject plans (%d verbose explains) to %s",
		len(keys), len(subjectEntries), len(verbosePlans), run.settings.plans)
}

// sizeJSONArguments is the bound arguments of a statement (without pgx's query options) shaped
// for readable JSON output: byte slices and non-JSON-marshaling fmt.Stringers become strings.
func sizeJSONArguments(args []any) []any {
	bound := sizeBoundArguments(args)
	out := make([]any, len(bound))
	for index, argument := range bound {
		switch value := argument.(type) {
		case []byte:
			out[index] = string(value)
		case json.Marshaler:
			out[index] = value
		case fmt.Stringer:
			out[index] = value.String()
		default:
			out[index] = value
		}
	}
	return out
}

// sizeSubjectFilenamePart turns a reading's subject into a path-safe filename component.
func sizeSubjectFilenamePart(subject string) string {
	var out strings.Builder
	dash := false
	for _, r := range subject {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '=' || r == '-' {
			out.WriteRune(r)
			dash = r == '-'
		} else if !dash && out.Len() > 0 {
			out.WriteByte('-')
			dash = true
		}
	}
	part := strings.TrimRight(out.String(), "-")
	if part == "" {
		return "subject"
	}
	return part
}

// sizeBoundArguments is args without the options pgx reads from an argument list rather than
// binding (a loader passes pgx.QueryExecModeDescribeExec first, refs' blockNodesAddressed), so
// each value left is one parameter of the statement.
func sizeBoundArguments(args []any) []any {
	bound := make([]any, 0, len(args))
	for _, argument := range args {
		switch argument.(type) {
		case pgx.QueryExecMode, pgx.QueryResultFormats, pgx.QueryResultFormatsByOID:
			continue
		}
		bound = append(bound, argument)
	}
	return bound
}

// sizeLiteral is argument as SQL text an EXECUTE takes in place of a bound parameter. A string,
// a JSON document and an array are written as untyped quoted literals, which Postgres reads as
// the type it inferred for the parameter when it prepared the statement, so no type is named
// here that the statement does not name itself.
func sizeLiteral(argument any) (string, error) {
	switch value := argument.(type) {
	case nil:
		return "null", nil
	case string:
		return store.QuoteLiteral(value), nil
	case []byte:
		return store.QuoteLiteral(string(value)), nil
	case []string:
		elements := make([]string, len(value))
		for index, element := range value {
			elements[index] = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(element) + `"`
		}
		return store.QuoteLiteral("{" + strings.Join(elements, ",") + "}"), nil
	case bool:
		return strconv.FormatBool(value), nil
	case int:
		return strconv.Itoa(value), nil
	case int32:
		return strconv.FormatInt(int64(value), 10), nil
	case int64:
		return strconv.FormatInt(value, 10), nil
	case *int64:
		if value == nil {
			return "null", nil
		}
		return strconv.FormatInt(*value, 10), nil
	case time.Time:
		return store.QuoteLiteral(value.UTC().Format(time.RFC3339Nano)), nil
	case fmt.Stringer:
		return store.QuoteLiteral(value.String()), nil
	}
	return "", fmt.Errorf("no literal is written for a value of type %T", argument)
}

// sizeExplain is the part of EXPLAIN's JSON the report reads.
type sizeExplain struct {
	Plan     sizePlanNode `json:"Plan"`
	Planning struct {
		Hit  int64 `json:"Shared Hit Blocks"`
		Read int64 `json:"Shared Read Blocks"`
	} `json:"Planning"`
	PlanningTime  *float64 `json:"Planning Time"`
	ExecutionTime *float64 `json:"Execution Time"`
}

type sizePlanNode struct {
	NodeType string         `json:"Node Type"`
	Relation string         `json:"Relation Name"`
	Index    string         `json:"Index Name"`
	Alias    string         `json:"Alias"`
	Total    float64        `json:"Actual Total Time"`
	Loops    float64        `json:"Actual Loops"`
	Hit      int64          `json:"Shared Hit Blocks"`
	Read     int64          `json:"Shared Read Blocks"`
	Plans    []sizePlanNode `json:"Plans"`
}

// readSizeExplain reads one EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) answer: its planning and
// execution time, the shared buffers its planning and its top node hit and read, and the three
// plan nodes that spent the most time of their own.
func readSizeExplain(raw []byte) (referencesSizeReading, error) {
	var plans []sizeExplain
	if err := json.Unmarshal(raw, &plans); err != nil {
		return referencesSizeReading{}, err
	}
	if len(plans) != 1 || plans[0].PlanningTime == nil || plans[0].ExecutionTime == nil {
		return referencesSizeReading{}, errors.New("the plan holds no planning or execution time")
	}
	plan := plans[0]
	type own struct {
		label string
		ms    float64
	}
	var nodes []own
	var walk func(node sizePlanNode)
	walk = func(node sizePlanNode) {
		self := node.Total * node.Loops
		for _, child := range node.Plans {
			self -= child.Total * child.Loops
			walk(child)
		}
		label := node.NodeType
		if name := cmp.Or(node.Relation, node.Index); name != "" {
			label += " on " + name
		}
		if node.Alias != "" && node.Alias != node.Relation {
			label += " " + node.Alias
		}
		nodes = append(nodes, own{label, math.Max(self, 0)})
	}
	walk(plan.Plan)
	slices.SortStableFunc(nodes, func(left, right own) int { return cmp.Compare(right.ms, left.ms) })
	var top []string
	for _, node := range nodes[:min(3, len(nodes))] {
		top = append(top, fmt.Sprintf("%s %.2f ms", node.label, node.ms))
	}
	return referencesSizeReading{
		PlanningMS:  *plan.PlanningTime,
		ExecutionMS: *plan.ExecutionTime,
		SharedHit:   plan.Planning.Hit + plan.Plan.Hit,
		SharedRead:  plan.Planning.Read + plan.Plan.Read,
		TopNodes:    top,
	}, nil
}

// readings is every reading of the run, each with the call, form, subject and reader it was
// recorded under: a statement two calls sent is listed under each, with the one measurement.
func (run *referencesSizeRun) readings() []referencesSizeReading {
	var all []referencesSizeReading
	for _, call := range run.calls {
		for _, statement := range call.statements {
			for _, reading := range run.measured[sizeStatementKey(statement.sql, statement.args)] {
				reading.Subject, reading.Reader, reading.Form, reading.call = call.subject, call.reader, call.form, call.id
				all = append(all, reading)
			}
		}
	}
	return all
}

func (run *referencesSizeRun) jsonLines() []byte {
	var lines strings.Builder
	for _, reading := range run.readings() {
		encoded, err := json.Marshal(reading)
		if err != nil {
			run.t.Fatalf("encode a reading: %v", err)
		}
		lines.Write(encoded)
		lines.WriteByte('\n')
	}
	return []byte(lines.String())
}

// sizeStats are the figures of a list of times.
type sizeStats struct {
	n                       int
	mean, p50, p95, highest float64
}

func statsOf(values []float64) sizeStats {
	if len(values) == 0 {
		return sizeStats{}
	}
	sorted := slices.Sorted(slices.Values(values))
	sum := 0.0
	for _, value := range sorted {
		sum += value
	}
	// Nearest rank: the smallest value at or above the fraction of the list.
	rank := func(fraction float64) float64 {
		return sorted[max(0, int(math.Ceil(fraction*float64(len(sorted))))-1)]
	}
	return sizeStats{n: len(sorted), mean: sum / float64(len(sorted)), p50: rank(0.5), p95: rank(0.95), highest: sorted[len(sorted)-1]}
}

func (s sizeStats) String() string {
	return fmt.Sprintf("n %d, mean %.1f, p50 %.1f, p95 %.1f, max %.1f ms", s.n, s.mean, s.p50, s.p95, s.highest)
}

// report is the run's report: its header, the band check, the gate of each family under each
// plan mode with its statements and its slowest calls, and the backlinks calls' sums.
func (run *referencesSizeRun) report(sample referencesSizeSample, started, ended time.Time) string {
	run.t.Helper()
	var out strings.Builder
	fmt.Fprintf(&out, "# Phase M of dispatch://INFRA-7284: the references reads at production's size, %s pass\n\n", run.settings.pass)
	fmt.Fprintf(&out, "Head %s; started %s, ended %s.\n\n", run.settings.head, started.Format(time.RFC3339), ended.Format(time.RFC3339))
	out.WriteString("## The database\n\n")
	var provenance *string
	var size int64
	if err := run.conn.QueryRow(run.ctx, `select shobj_description(oid, 'pg_database'), pg_database_size(oid) from pg_database where datname = current_database()`).Scan(&provenance, &size); err != nil {
		run.t.Fatalf("read the database's provenance: %v", err)
	}
	fmt.Fprintf(&out, "Database size %d bytes (%.1f GiB). Provenance:\n\n```\n%s\n```\n\n", size, float64(size)/(1<<30), cmp.Or(deref(provenance), "(none recorded)"))
	out.WriteString("| Table | Rows | Bytes |\n| --- | ---: | ---: |\n")
	for _, table := range []string{"refs", "block_refs", "artifacts", "artifact_versions", "document_blocks", "graph_nodes", "graph_tuples", "issues", "comments", "messages", "asks", "comment_block_refs", "message_block_refs", "ask_block_refs"} {
		var rows, bytes int64
		if err := run.conn.QueryRow(run.ctx, `select (select count(*) from `+table+`), pg_total_relation_size('public.`+table+`')`).Scan(&rows, &bytes); err != nil {
			run.t.Fatalf("count %s: %v", table, err)
		}
		fmt.Fprintf(&out, "| %s | %d | %d |\n", table, rows, bytes)
	}
	out.WriteString("\n| Setting | Value |\n| --- | --- |\n")
	for _, setting := range []string{"server_version", "shared_buffers", "effective_cache_size", "work_mem", "random_page_cost", "jit", "max_parallel_workers_per_gather", "plan_cache_mode"} {
		var value string
		if err := run.conn.QueryRow(run.ctx, `select current_setting($1)`, setting).Scan(&value); err != nil {
			run.t.Fatalf("read %s: %v", setting, err)
		}
		fmt.Fprintf(&out, "| %s | %s |\n", setting, value)
	}
	fmt.Fprintf(&out, "\nSample: %s, %d at random, %d edge read subjects, %d documents; %d calls, %d distinct statements measured.\n\n",
		sample.issueSample(), len(sample.randomIssues), len(sample.nodes), len(sample.documents), len(run.calls), len(run.measured))

	readings := run.readings()
	byFamily := map[string]map[string][]referencesSizeReading{}
	for _, reading := range readings {
		if byFamily[reading.Family] == nil {
			byFamily[reading.Family] = map[string][]referencesSizeReading{}
		}
		byFamily[reading.Family][reading.Plan] = append(byFamily[reading.Family][reading.Plan], reading)
	}

	// Production's mean weighs each issue by how often it is read, which no record this pod reads
	// gives, so the check reads the mean over the whole issue sample and over the issues with the
	// most links alone, the heavy end those reads lean on, or over the named issues alone where
	// DISPATCH_BENCH_REFERENCES_ISSUES names them.
	heavyEnd := "most links"
	if sample.named {
		heavyEnd = "named"
	}
	top := map[string]bool{}
	for _, key := range sample.topIssues {
		top[key] = true
	}
	onTopIssue := func(subject string) bool {
		key, _, _ := strings.Cut(strings.TrimPrefix(subject, "issue "), " ")
		return top[key]
	}
	fmt.Fprintf(&out, "## The band check (%s pass, %s plans)\n\n", run.settings.pass, planCustom)
	out.WriteString("| Statement | Issues | Mean here | Production's mean | Band | Verdict |\n| --- | --- | ---: | ---: | --- | --- |\n")
	for _, production := range sizeProductionMeans {
		for _, issues := range []string{"all sampled", heavyEnd} {
			var times []float64
			for _, family := range production.families {
				for _, reading := range byFamily[family][planCustom] {
					if issues == "all sampled" || onTopIssue(reading.Subject) {
						times = append(times, reading.total())
					}
				}
			}
			stats := statsOf(times)
			verdict := "in band"
			switch {
			case stats.n == 0:
				verdict = "no reading"
			case stats.mean < production.mean/2:
				verdict = "below band"
			case stats.mean > production.mean*2:
				verdict = "above band"
			}
			fmt.Fprintf(&out, "| %s | %s | %.1f ms (n %d) | %.0f ms | %.1f to %.0f ms | %s |\n",
				production.name, issues, stats.mean, stats.n, production.mean, production.mean/2, production.mean*2, verdict)
		}
	}

	out.WriteString("\n## The gate: p95 at most 60 ms and no call past 400 ms\n\n")
	out.WriteString("| Family | Plan | Figures | Shared read p95 | Gate |\n| --- | --- | --- | ---: | --- |\n")
	families := slices.Sorted(func(yield func(string) bool) {
		for family := range byFamily {
			if !yield(family) {
				return
			}
		}
	})
	for _, family := range families {
		for _, mode := range []string{planCustom, planGeneric} {
			list := byFamily[family][mode]
			if len(list) == 0 {
				continue
			}
			stats, reads := sizeFamilyStats(list)
			gate := "meets"
			switch {
			case stats.p95 > sizeGateP95 && stats.highest > sizeGateMax:
				gate = fmt.Sprintf("misses: p95 %.1f ms and max %.1f ms", stats.p95, stats.highest)
			case stats.p95 > sizeGateP95:
				gate = fmt.Sprintf("misses: p95 %.1f ms", stats.p95)
			case stats.highest > sizeGateMax:
				gate = fmt.Sprintf("misses: max %.1f ms", stats.highest)
			}
			fmt.Fprintf(&out, "| %s | %s | %s | %.0f | %s |\n", family, mode, stats, reads.p95, gate)
		}
	}
	for _, family := range families {
		fmt.Fprintf(&out, "\n### %s\n\n", family)
		for _, mode := range []string{planCustom, planGeneric} {
			list := byFamily[family][mode]
			if len(list) == 0 {
				continue
			}
			fmt.Fprintf(&out, "%s plans, by statement:\n\n", mode)
			byStatement := map[string][]float64{}
			for _, reading := range list {
				byStatement[reading.StatementID] = append(byStatement[reading.StatementID], reading.total())
			}
			for _, id := range slices.Sorted(func(yield func(string) bool) {
				for id := range byStatement {
					if !yield(id) {
						return
					}
				}
			}) {
				fmt.Fprintf(&out, "- `%s`: %s\n", id, statsOf(byStatement[id]))
			}
			slowest := slices.Clone(list)
			slices.SortStableFunc(slowest, func(left, right referencesSizeReading) int { return cmp.Compare(right.total(), left.total()) })
			fmt.Fprintf(&out, "\n%s plans, the five slowest calls:\n\n", mode)
			for _, reading := range slowest[:min(5, len(slowest))] {
				fmt.Fprintf(&out, "- %.1f ms (planning %.1f), `%s`, %s, %s, %s: %s\n", reading.total(), reading.PlanningMS, reading.StatementID,
					reading.Subject, reading.Reader, reading.Form, strings.Join(reading.TopNodes, "; "))
			}
			out.WriteString("\n")
		}
	}

	out.WriteString("## The backlinks calls: each call's statements together\n\n")
	out.WriteString("The closure's statements and the members' documents of `versions=latest`, the CLI's form, under the plan made for their values.\n\n")
	sums := map[int]float64{}
	closures := map[int]float64{}
	for _, reading := range readings {
		if reading.Plan != planCustom {
			continue
		}
		switch reading.Family {
		case familyClosureOut, familyClosureIn, familyClosureLoads:
			closures[reading.call] += reading.total()
			sums[reading.call] += reading.total()
		case familyMembersLatest:
			sums[reading.call] += reading.total()
		}
	}
	var callTimes []float64
	for _, sum := range sums {
		callTimes = append(callTimes, sum)
	}
	pastBound := 0
	for _, sum := range closures {
		if sum > sizeBoundMS {
			pastBound++
		}
	}
	stats := statsOf(callTimes)
	fmt.Fprintf(&out, "- Calls: %s; R1's p95 limit is %.0f ms.\n", stats, sizeRouteP95)
	fmt.Fprintf(&out, "- Calls whose closure statements sum past the 2,000 ms bound (they would answer 503): %d of %d.\n", pastBound, len(closures))
	return out.String()
}

// sizeFamilyStats are the figures of a family's readings, and of their shared buffer reads.
func sizeFamilyStats(list []referencesSizeReading) (sizeStats, sizeStats) {
	times := make([]float64, len(list))
	reads := make([]float64, len(list))
	for index, reading := range list {
		times[index] = reading.total()
		reads[index] = float64(reading.SharedRead)
	}
	return statsOf(times), statsOf(reads)
}
