package api

import (
	"context"
	"encoding/binary"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Production's census of the tables the references reads read (dispatch://INFRA-6722/artifact/
// baseline-md): block_refs and refs as counted at 2026-11-28T11:06Z, artifacts at
// 2026-11-29T20:38Z. The plant reaches block_refs' count times its scale, and reports where refs'
// and artifacts' land beside theirs.
const (
	plantCensusBlockRefs = 1_303_188
	plantCensusRefs      = 991_424
	plantCensusArtifacts = 110_090
)

// The variables the plant reads. plantEnv must be 1 beside benchtime.DatabaseURLEnv, since the
// plant writes into the database that variable names, which a measurement only reads.
const (
	plantEnv            = "DISPATCH_BENCH_PLANT"
	plantScaleEnv       = "DISPATCH_BENCH_PLANT_SCALE"
	plantZipfEnv        = "DISPATCH_BENCH_PLANT_ZIPF"
	plantIssueCapEnv    = "DISPATCH_BENCH_PLANT_ISSUE_CAP"
	plantExtraLinksEnv  = "DISPATCH_BENCH_PLANT_EXTRA_LINKS"
	plantExtraTopEnv    = "DISPATCH_BENCH_PLANT_EXTRA_TOP"
	plantExtraOwnersEnv = "DISPATCH_BENCH_PLANT_EXTRA_OWNERS"

	// The heavy-keys mode's: how many heavy issues it adds (unset, the mode is off), each one's own
	// documents, its source documents and the paragraph blocks of each, every one of which mentions
	// the issue's node, and its comments and its messages and the paragraphs of each, which do too.
	plantHeavyKeysEnv          = "DISPATCH_BENCH_PLANT_HEAVY_KEYS"
	plantHeavyOwnDocsEnv       = "DISPATCH_BENCH_PLANT_HEAVY_OWN_DOCS"
	plantHeavyDocSourcesEnv    = "DISPATCH_BENCH_PLANT_HEAVY_DOC_SOURCES"
	plantHeavyDocBlocksEnv     = "DISPATCH_BENCH_PLANT_HEAVY_DOC_BLOCKS"
	plantHeavyCommentsEnv      = "DISPATCH_BENCH_PLANT_HEAVY_COMMENTS"
	plantHeavyCommentBlocksEnv = "DISPATCH_BENCH_PLANT_HEAVY_COMMENT_BLOCKS"
	plantHeavyMessagesEnv      = "DISPATCH_BENCH_PLANT_HEAVY_MESSAGES"
	plantHeavyMessageBlocksEnv = "DISPATCH_BENCH_PLANT_HEAVY_MESSAGE_BLOCKS"
)

// Step A's heavy tail: at scale 1 and above, plantHeavyIssues issues each linked into as the large
// issue of TestTheReferencesReadAnswersAnIssueLinkedIntoByTenThousandBlocks is, by
// seedLinkedIntoIssue with plantHeavyOwnDocuments documents of its own and
// plantHeavyLinkingDocuments that link into them, and below scale 1 one, of at least
// plantHeavyMinOwnBlocks own blocks and plantHeavyMinLinks links, so a smoke run on a small seed
// still plants a whole one.
const (
	plantHeavyIssues           = 5
	plantHeavyOwnDocuments     = 40
	plantHeavyLinkingDocuments = 500
	plantHeavyMinOwnBlocks     = 10
	plantHeavyMinLinks         = 20
)

// A planted document of step B holds plantLinks paragraph blocks, each with one link: the first
// plantTargets name targets of their own, of the kinds plantLayout lists in block order, and the
// last plantRepeated mention again the targets of the first plantRepeated, so a document adds
// plantLinks block_refs rows and plantTargets refs rows, which hold one row per target.
const (
	plantLinks    = 16
	plantTargets  = 12
	plantRepeated = plantLinks - plantTargets
)

// plantLayout is the kind of target each of a planted document's first plantTargets blocks
// mentions: seven blocks of an issue's documents, three of its documents, and two issues.
var plantLayout = [plantTargets]string{
	"block", "block", "block", "block", "block", "block", "block",
	"artifact", "artifact", "artifact",
	"issue", "issue",
}

// The rest of step B's shape: the share of planted documents an issue owns, the rest being a
// project's; the most planted documents one issue owns; how many documents a transaction copies;
// how many draws a target may take before the plant gives up on the database; and how many
// planted links the check reads back.
const (
	plantIssueOwnedShare = 0.8
	plantMostOwned       = 50
	plantBatch           = 1_000
	plantDrawAttempts    = 100_000
	plantChecks          = 5
)

// The heavy-keys mode's shape beside its settings: how many seed documents, of sizes spread over
// the seed's, its issues' own documents are copies of, and how many of its comments and messages
// the API writes at once.
const (
	plantHeavyOwnTemplates = 10
	plantHeavyWriters      = 8
)

// The plant draws everything from rand.New(rand.NewPCG(plantSeed, stream)), one stream for each
// sort of draw, so that two plants of one seeded database draw alike.
const (
	plantSeed                = 7284
	plantStreamOwners        = 1
	plantStreamTargets       = 2
	plantStreamIDs           = 3
	plantStreamChecks        = 4
	plantStreamCommentOwners = 5
	plantStreamMessageOwners = 6
)

// plantCensusTables are the tables whose rows and sizes the plant logs when it ends.
var plantCensusTables = []string{
	"refs", "block_refs", "artifacts", "artifact_versions", "document_blocks", "graph_nodes", "graph_tuples",
	"issues", "comments", "messages", "asks", "comment_block_refs", "message_block_refs", "ask_block_refs",
}

// TestReferencesPlantProductionShape plants production's link counts, with a heavy tail, in the
// database benchtime.DatabaseURLEnv names, a database cmd/dispatch-seed seeded. The seed's link
// tables hold about a tenth of production's rows, spread evenly over its issues, and the
// references reads INFRA-7284 measures there cost what the links into an issue and its content
// cost, so a measurement on the seed alone reads neither production's sizes nor its worst issues.
// It runs once on each seeded database, in the Job that seeds it, before the measurement
// (TestReferencesStatementsAtProductionSize), and it refuses a database that already holds a
// planted document (a slug that starts plant-), unless it is adding links (plantExtraLinksEnv) or
// heavy issues (plantHeavyKeysEnv).
//
// Step A, the heavy tail: plantHeavyIssues new issues in SEED1, each linked into as
// seedLinkedIntoIssue links the large issue of
// TestTheReferencesReadAnswersAnIssueLinkedIntoByTenThousandBlocks (seedIssueLinkedInto): 40
// documents of its own of 50 blocks, and 500 documents of another seed project of 20 blocks, each
// block mentioning one of the issue's 2,000, so 10,000 links reach each issue, about the most
// production's worst issue has.
//
// Step B, the density: as many documents of plantLinks links as bring block_refs to production's
// count. The issue each link targets is a Zipf draw over the database's issues, which are ordered
// by md5(key) so that the law's head is no project's first issues, and redrawn past the cap of
// planted links into one issue; a block target is then a block of one of the issue's documents,
// and a document target one of its documents. An issue owns 80% of the documents, drawn by a Zipf
// law of its own over the issues ordered by md5(key || 'source'), so that the issues that link
// most are not the ones linked into most; a project of the seed owns the rest. The first document
// of each owner's kind is written through the API and checked (checkPlantTemplate), and the
// others are copies of its rows (seedDocumentCopies), each with its own owner and targets.
//
// The additive mode, plantExtraLinksEnv set, skips the refusal and both steps, and plants that
// many links more as step B does, each target issue drawn uniformly from the plantExtraTopEnv
// issues with the most links into them and their content: a measurement of how a read grows with
// its worst issues' links reads it after each such run. With plantExtraOwnersEnv set as well, it
// heavies the other end instead: every document it plants is owned by one of that many issues
// with the most links, drawn uniformly and with no bound on how many one issue owns, and its
// targets are drawn as step B draws them, so those issues' own content, which the references
// read's out statement and an issue's edge read read, grows.
//
// The heavy-keys mode, plantHeavyKeysEnv set, skips the refusal and both steps as the additive
// mode does, and adds that many issues of the shape of production's heaviest keys of the
// references read, each of about 200 documents of its own and about 10,000 mentions of the issue's
// node itself from some 1,500 sources: new issues, each made through the API in the database's
// projects in turn, and for each its own documents, copies of seed documents of sizes spread over
// the seed's (heavyOwnDocuments); its source documents, each owned by another open issue drawn as
// step B draws an issue owner, and each of paragraph blocks that each mention the issue's node
// (heavySourceDocuments); and its comments on other open issues and its messages in the threads
// the database holds, each written through the API and each of paragraphs that each mention the
// issue's node (heavyItems).
//
// Every run then reads back plantChecks planted links drawn at random, each listed in the
// references read of its target issue (refs.Closure), and every target of one planted document
// in its own read of its edges out (refs.Edges), and the heavy-keys mode every source of each of
// its issues (checkHeavy). It vacuums and analyzes the database, as dispatch-seed leaves it, logs
// the rows and sizes of the tables the reads read, and appends a line of what it planted to the
// database's comment, the seed's provenance, which names the heavy issues; and it logs each heavy
// issue's key on a line of its own, `heavy key: <key>`, which a later Job greps.
func TestReferencesPlantProductionShape(t *testing.T) {
	t.Parallel()
	databaseURL := os.Getenv(benchtime.DatabaseURLEnv)
	if databaseURL == "" || os.Getenv(plantEnv) != "1" {
		t.Skip(benchtime.DatabaseURLEnv + " must name a database cmd/dispatch-seed seeded and " + plantEnv +
			" be 1: the plant writes production's link counts into that database, and CI sets neither")
	}
	started := time.Now()
	settings := readPlantSettings(t)
	t.Logf("plant settings: %s; targets: block_refs %d, refs %d, artifacts %d", settings,
		settings.target(plantCensusBlockRefs), settings.target(plantCensusRefs), settings.target(plantCensusArtifacts))
	ctx := context.Background()
	database := benchtime.OpenStore(t, databaseURL)

	planted := plantCount(t, database, `select count(*) from artifacts where slug like 'plant-%'`)
	if settings.extraLinks == 0 && settings.heavyKeys == 0 && planted > 0 {
		t.Fatalf("the database already holds %d planted documents (slugs that start plant-): the plant writes production's shape once a database, and %s adds links to one that holds it, %s heavy issues",
			planted, plantExtraLinksEnv, plantHeavyKeysEnv)
	}
	blockRefsBefore := plantCount(t, database, `select count(*) from block_refs`)
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database})
	// Every stream of a run is drawn apart by the planted documents the database held before it,
	// so that each run of the additive or the heavy-keys mode names its copies by uuids of its own.
	p := &plant{database: database, handler: handler, run: uint64(planted)}
	p.ids = plantIDs(p.random(plantStreamIDs))
	p.sample = &plantSample{random: p.random(plantStreamChecks)}

	var heavyIssues []model.Issue
	switch {
	case settings.heavyKeys > 0:
		heavyIssues = p.heavyKeys(t, settings)
	case settings.extraLinks == 0:
		heavy := p.heavyTail(t, settings.scale)
		count := plantCount(t, database, `select count(*) from block_refs`)
		documents := max(0, plantCeil(settings.target(plantCensusBlockRefs)-count, plantLinks))
		t.Logf("step B: block_refs holds %d rows, its target %d, so %d documents of %d links are planted", count,
			settings.target(plantCensusBlockRefs), documents, plantLinks)
		snapshot := readPlantSnapshot(t, database)
		ranks := make([]int, len(snapshot.issues))
		for index := range ranks {
			ranks[index] = index
		}
		draws := newPlantDraws(p.random(plantStreamTargets), snapshot.issues, ranks, settings.zipf, settings.issueCap)
		for key, links := range heavy {
			draws.count(snapshot.index[key], links)
		}
		p.density(t, "step B", "plant-density-", 1, documents, draws, snapshot.owners(p.random(plantStreamOwners), settings.zipf))
	default:
		documents := plantCeil(settings.extraLinks, plantLinks)
		snapshot := readPlantSnapshot(t, database)
		first := plantCount(t, database, `select count(*) from artifacts where slug like 'plant-extra-%'`) + 1
		if settings.extraOwners > 0 {
			owners := snapshot.ownedBy(p.random(plantStreamOwners), readPlantTop(t, database, snapshot.index, settings.extraOwners))
			ranks := make([]int, len(snapshot.issues))
			for index := range ranks {
				ranks[index] = index
			}
			draws := newPlantDraws(p.random(plantStreamTargets), snapshot.issues, ranks, settings.zipf, settings.issueCap)
			t.Logf("extra: %d documents of %d links owned by the %d issues linked into most, numbered from %d", documents, plantLinks, settings.extraOwners, first)
			p.density(t, "extra", "plant-extra-", first, documents, draws, owners)
		} else {
			top := readPlantTop(t, database, snapshot.index, settings.extraTop)
			// The cap bounds the plant's own spread of links, steps A and B; this mode adds links to
			// the issues linked into most, which those steps left at the cap.
			draws := newPlantDraws(p.random(plantStreamTargets), snapshot.issues, top, 0, math.MaxInt)
			t.Logf("extra: %d documents of %d links into the %d issues linked into most, numbered from %d", documents, plantLinks, len(top), first)
			p.density(t, "extra", "plant-extra-", first, documents, draws, snapshot.owners(p.random(plantStreamOwners), settings.zipf))
		}
	}

	vacuumed := time.Now()
	if _, err := database.Pool.Exec(ctx, `vacuum (analyze)`); err != nil {
		t.Fatalf("vacuum and analyze the planted database: %v", err)
	}
	t.Logf("vacuumed and analyzed in %s", time.Since(vacuumed).Round(time.Millisecond))
	if grown := plantCount(t, database, `select count(*) from block_refs`) - blockRefsBefore; grown != p.links {
		t.Fatalf("block_refs grew by %d rows, want the %d links planted", grown, p.links)
	}
	p.check(t)
	p.checkHeavy(t, settings, heavyIssues)

	counts := map[string]int{}
	for _, table := range plantCensusTables {
		var rows, size int64
		var pretty string
		if err := database.Pool.QueryRow(ctx, `select count(*), pg_total_relation_size($1::regclass), pg_size_pretty(pg_total_relation_size($1::regclass)) from `+
			pgx.Identifier{table}.Sanitize(), table).Scan(&rows, &size, &pretty); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		counts[table] = int(rows)
		t.Logf("%s: %d rows, %d bytes (%s)", table, rows, size, pretty)
	}
	var databaseName, databasePretty, old string
	var databaseSize int64
	if err := database.Pool.QueryRow(ctx, `
		select current_database(), pg_database_size(current_database()), pg_size_pretty(pg_database_size(current_database())),
		       coalesce(shobj_description(oid, 'pg_database'), '')
		from pg_database where datname = current_database()
	`).Scan(&databaseName, &databaseSize, &databasePretty, &old); err != nil {
		t.Fatalf("read the database's size and comment: %v", err)
	}
	t.Logf("database %s: %d bytes (%s)", databaseName, databaseSize, databasePretty)
	t.Logf("beside production's census times %g: block_refs %d of %d, refs %d of %d, artifacts %d of %d", settings.scale,
		counts["block_refs"], settings.target(plantCensusBlockRefs), counts["refs"], settings.target(plantCensusRefs),
		counts["artifacts"], settings.target(plantCensusArtifacts))

	// The comment is the seed's provenance: each run appends what it planted, so a measurement
	// read on the database later names the plant it read.
	keys := make([]string, len(heavyIssues))
	for index, issue := range heavyIssues {
		keys[index] = issue.Key
	}
	wrote := fmt.Sprintf("planted %d documents, %d links", p.documents, p.links)
	if len(keys) > 0 {
		wrote += fmt.Sprintf(", %d comments and %d messages; heavy keys %s",
			len(keys)*settings.heavyComments, len(keys)*settings.heavyMessages, strings.Join(keys, " "))
	}
	line := fmt.Sprintf("%s %s: %s; %s; block_refs %d, refs %d, artifacts %d; took %s",
		started.UTC().Format(time.RFC3339), t.Name(), settings, wrote,
		counts["block_refs"], counts["refs"], counts["artifacts"], time.Since(started).Round(time.Second))
	comment := line
	if old != "" {
		comment = old + "\n" + line
	}
	var statement string
	if err := database.Pool.QueryRow(ctx, `select format('comment on database %I is %L', current_database(), $1::text)`, comment).Scan(&statement); err != nil {
		t.Fatalf("write the database's comment: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, statement); err != nil {
		t.Fatalf("comment on the database: %v", err)
	}
	t.Logf("provenance: %s", line)
	for _, key := range keys {
		t.Logf("heavy key: %s", key)
	}
}

// plantSettings are the plant's settings, each read from its variable: the scale of the census
// targets and of step A, the exponent s of both Zipf laws (rank r weighs 1/r^s), the most planted
// links into one issue, the links the additive mode adds (0, unset, outside it), and how many of
// the issues linked into most it adds them to; and the heavy-keys mode's: its issues (0, unset,
// outside it), and for each its own documents, its source documents and their blocks, its
// comments and their blocks, and its messages and their blocks.
type plantSettings struct {
	scale, zipf                                 float64
	issueCap, extraLinks, extraTop, extraOwners int

	heavyKeys, heavyOwnDocs, heavyDocSources, heavyDocBlocks             int
	heavyComments, heavyCommentBlocks, heavyMessages, heavyMessageBlocks int
}

// readPlantSettings reads the plant's settings, failing t on one that does not parse or is out of
// range: a scale above 0, an exponent of 0 or more, and a positive count for each other one set;
// and on the additive and the heavy-keys mode set together, since a run plants one mode.
func readPlantSettings(t *testing.T) plantSettings {
	t.Helper()
	readFloat := func(name string, fallback float64, admits func(float64) bool, want string) float64 {
		raw := os.Getenv(name)
		if raw == "" {
			return fallback
		}
		value, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsInf(value, 0) || math.IsNaN(value) || !admits(value) {
			t.Fatalf("%s=%q: want %s", name, raw, want)
		}
		return value
	}
	readInt := func(name string, fallback int) int {
		raw := os.Getenv(name)
		if raw == "" {
			return fallback
		}
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 {
			t.Fatalf("%s=%q: want a whole number of at least 1", name, raw)
		}
		return value
	}
	settings := plantSettings{
		scale:       readFloat(plantScaleEnv, 1, func(value float64) bool { return value > 0 }, "a number above 0"),
		zipf:        readFloat(plantZipfEnv, 1, func(value float64) bool { return value >= 0 }, "a number of at least 0"),
		issueCap:    readInt(plantIssueCapEnv, 10_000),
		extraLinks:  readInt(plantExtraLinksEnv, 0),
		extraTop:    readInt(plantExtraTopEnv, 100),
		extraOwners: readInt(plantExtraOwnersEnv, 0),

		heavyKeys:          readInt(plantHeavyKeysEnv, 0),
		heavyOwnDocs:       readInt(plantHeavyOwnDocsEnv, 200),
		heavyDocSources:    readInt(plantHeavyDocSourcesEnv, 1_000),
		heavyDocBlocks:     readInt(plantHeavyDocBlocksEnv, 8),
		heavyComments:      readInt(plantHeavyCommentsEnv, 300),
		heavyCommentBlocks: readInt(plantHeavyCommentBlocksEnv, 4),
		heavyMessages:      readInt(plantHeavyMessagesEnv, 200),
		heavyMessageBlocks: readInt(plantHeavyMessageBlocksEnv, 4),
	}
	if settings.heavyKeys > 0 && settings.extraLinks > 0 {
		t.Fatalf("%s and %s are both set: a run plants one mode", plantExtraLinksEnv, plantHeavyKeysEnv)
	}
	return settings
}

func (s plantSettings) String() string {
	extra := "unset"
	if s.extraLinks > 0 {
		extra = strconv.Itoa(s.extraLinks)
	}
	heavy := "unset"
	if s.heavyKeys > 0 {
		heavy = strconv.Itoa(s.heavyKeys)
	}
	return fmt.Sprintf("scale=%g zipf=%g issue_cap=%d extra_links=%s extra_top=%d extra_owners=%d "+
		"heavy_keys=%s heavy_own_docs=%d heavy_doc_sources=%d heavy_doc_blocks=%d heavy_comments=%d heavy_comment_blocks=%d heavy_messages=%d heavy_message_blocks=%d",
		s.scale, s.zipf, s.issueCap, extra, s.extraTop, s.extraOwners,
		heavy, s.heavyOwnDocs, s.heavyDocSources, s.heavyDocBlocks, s.heavyComments, s.heavyCommentBlocks, s.heavyMessages, s.heavyMessageBlocks)
}

// target is a census count times the scale.
func (s plantSettings) target(census int) int {
	return int(math.Round(float64(census) * s.scale))
}

// plantCeil is a divided by b, rounded up, for b above 0.
func plantCeil(a, b int) int {
	if a <= 0 {
		return 0
	}
	return (a + b - 1) / b
}

// plantCount is the one number statement answers.
func plantCount(t *testing.T, database *store.Store, statement string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), statement).Scan(&count); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	return count
}

// plantIDs draws uuids (version 4) from random, so that two plants of one seed name their copies
// and their blocks alike.
func plantIDs(random *rand.Rand) func() string {
	return func() string {
		var id uuid.UUID
		binary.BigEndian.PutUint64(id[:8], random.Uint64())
		binary.BigEndian.PutUint64(id[8:], random.Uint64())
		id[6] = id[6]&0x0f | 0x40
		id[8] = id[8]&0x3f | 0x80
		return id.String()
	}
}

// plant is one run's writer: the database and the server over it, the run that draws its streams
// apart, where its uuids come from, the links it samples for the check, and how many documents
// and links it has planted.
type plant struct {
	database         *store.Store
	handler          http.Handler
	run              uint64
	ids              func() string
	sample           *plantSample
	documents, links int
}

// random is the run's source for one sort of draw.
func (p *plant) random(stream uint64) *rand.Rand {
	return rand.New(rand.NewPCG(plantSeed, stream<<32|p.run))
}

// plantHeavyLayout is step A's shape at scale: how many issues, and the layout of the large issue
// seedLinkedIntoIssue seeds with its own blocks and its links scaled. A document holds as many
// blocks as seedLinkedIntoIssue's do (linkedIntoOwnBlocks, linkedIntoLinkingBlocks), or all of a
// side's where it has fewer.
func plantHeavyLayout(scale float64) (int, linkedIntoLayout) {
	issues := plantHeavyIssues
	ownBlocks := int(math.Round(plantHeavyOwnDocuments * linkedIntoOwnBlocks * scale))
	links := int(math.Round(plantHeavyLinkingDocuments * linkedIntoLinkingBlocks * scale))
	if scale < 1 {
		issues = 1
		ownBlocks = max(ownBlocks, plantHeavyMinOwnBlocks)
		links = max(links, plantHeavyMinLinks)
	}
	ownPerDocument := min(linkedIntoOwnBlocks, ownBlocks)
	linksPerDocument := min(linkedIntoLinkingBlocks, links)
	return issues, linkedIntoLayout{
		ownDocuments: plantCeil(ownBlocks, ownPerDocument), ownBlocks: ownPerDocument,
		linkingDocuments: plantCeil(links, linksPerDocument), linkingBlocks: linksPerDocument,
	}
}

// heavyTail is step A: its issues, each made in SEED1 through the API and linked into by
// documents of a project of its own, SEED2 for the first, SEED3 for the next. It answers how many
// links it planted into each issue, which count toward the issue's cap in step B.
func (p *plant) heavyTail(t *testing.T, scale float64) map[string]int {
	t.Helper()
	issues, layout := plantHeavyLayout(scale)
	links := layout.linkingDocuments * layout.linkingBlocks
	heavy := make(map[string]int, issues)
	for number := range issues {
		started := time.Now()
		response := dispatchRequest(t, p.handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "SEED1", "title": fmt.Sprintf("Planted issue %d of %d that %d blocks link into", number+1, issues, links),
			// The titles differ in a number alone, which the near-copy gate would refuse.
			"force": true,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("step A: create heavy issue %d in SEED1: status=%d body=%s", number+1, response.Code, response.Body.String())
		}
		issue := decodeBody[model.Issue](t, response)
		project := "SEED" + strconv.Itoa(number+2)
		names := linkedIntoNames{own: "plant-own-", linking: "Plant " + issue.Key + " linking document "}
		for _, document := range seedIssueLinkedInto(t, p.handler, p.database, issue, project, layout, names, p.ids) {
			targets := make([]plantTarget, len(document.targets))
			for index, node := range document.targets {
				targets[index] = plantTarget{issue: issue.Key, kind: "block", id: node, node: node}
			}
			p.sample.document(document.id, targets)
		}
		heavy[issue.Key] = links
		p.documents += layout.ownDocuments + layout.linkingDocuments
		p.links += links
		t.Logf("step A: %s holds %d documents of %d blocks, and %d documents of %s of %d blocks link into them: %d links, written in %s",
			issue.Key, layout.ownDocuments, layout.ownBlocks, layout.linkingDocuments, project, layout.linkingBlocks, links,
			time.Since(started).Round(time.Millisecond))
	}
	return heavy
}

// heavyKeys is the heavy-keys mode (plantHeavyKeysEnv): settings.heavyKeys new issues, each made
// through the API in the database's projects in turn (in the order of md5(key)), and for each its
// own documents (heavyOwnDocuments), its source documents (heavySourceDocuments), and its
// comments and messages (heavyItems). Every source is owned by an issue that is open, since the
// API writes neither a document nor a comment of a closed one, and that is no heavy issue. It
// answers the issues.
func (p *plant) heavyKeys(t *testing.T, settings plantSettings) []model.Issue {
	t.Helper()
	started := time.Now()
	rows, err := p.database.Pool.Query(context.Background(), `select key from projects order by md5(key)`)
	if err != nil {
		t.Fatalf("heavy keys: read the projects: %v", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(projects) == 0 {
		t.Fatalf("heavy keys: the database holds %d projects (%v); the plant needs a seeded database", len(projects), err)
	}
	sources := settings.heavyDocSources + settings.heavyComments + settings.heavyMessages
	issues := make([]model.Issue, settings.heavyKeys)
	keys := make([]string, len(issues))
	for number := range issues {
		project := projects[number%len(projects)]
		response := dispatchRequest(t, p.handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": fmt.Sprintf("Planted heavy issue %d of %d that %d sources mention", number+1, len(issues), sources),
			// The titles differ in a number alone, which the near-copy gate would refuse.
			"force": true,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("heavy keys: create heavy issue %d in %s: status=%d body=%s", number+1, project, response.Code, response.Body.String())
		}
		issues[number] = decodeBody[model.Issue](t, response)
		keys[number] = issues[number].Key
	}
	t.Logf("heavy keys: made %s", strings.Join(keys, ", "))
	snapshot := readPlantSnapshot(t, p.database)
	heavy := make(map[int]bool, len(issues))
	for _, issue := range issues {
		index, found := snapshot.index[issue.Key]
		if !found {
			t.Fatalf("heavy keys: the snapshot holds no issue %s, which the API made", issue.Key)
		}
		heavy[index] = true
	}
	admits := func(index int) bool { return !heavy[index] && !snapshot.issues[index].closed }
	p.heavyOwnDocuments(t, settings, snapshot, issues)
	p.heavySourceDocuments(t, settings, snapshot.issueOwners(p.random(plantStreamOwners), settings.zipf, snapshot.owned, admits), issues)
	p.heavyItems(t, settings, snapshot, admits, issues)
	t.Logf("heavy keys: %d issues, each with %d own documents, %d source documents of %d blocks, %d comments of %d blocks and %d messages of %d blocks, planted in %s",
		len(issues), settings.heavyOwnDocs, settings.heavyDocSources, settings.heavyDocBlocks, settings.heavyComments, settings.heavyCommentBlocks,
		settings.heavyMessages, settings.heavyMessageBlocks, time.Since(started).Round(time.Second))
	return issues
}

// plantSeedDocument is a seed document the own documents of a heavy issue are copies of: its
// ref_key, and the size in bytes and the markdown of its latest version.
type plantSeedDocument struct {
	refKey, markdown string
	bytes            int
}

// readPlantSeedDocuments is count seed documents of sizes spread over the seed's: of the issues'
// documents the seed wrote, which the plant's person (plantReader) wrote none of, as the plant
// writes every document and issue it plants, in the order of the size of their latest version,
// cut into count bands of as near one length as ntile cuts them, the middle document of each band.
func readPlantSeedDocuments(t *testing.T, database *store.Store, count int) []plantSeedDocument {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		with sized as (
			select a.id, a.ref_key, octet_length(v.markdown) as bytes,
			       ntile($1) over (order by octet_length(v.markdown), md5(a.ref_key)) as band
			from artifacts a
			cross join lateral (select markdown from artifact_versions where artifact_id = a.id order by number desc limit 1) v
			where a.kind = 'doc' and a.issue_key is not null and a.created_by->>'id' <> $2 and octet_length(v.markdown) > 0
		), placed as (
			select id, ref_key, bytes, band,
			       row_number() over (partition by band order by bytes, md5(ref_key)) as place,
			       count(*) over (partition by band) as size
			from sized
		)
		select p.ref_key, p.bytes, v.markdown from placed p
		cross join lateral (select markdown from artifact_versions where artifact_id = p.id order by number desc limit 1) v
		where p.place = (p.size + 1) / 2
		order by p.band`, count, plantReader.ID)
	if err != nil {
		t.Fatalf("heavy keys: read the seed documents to copy: %v", err)
	}
	documents, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (plantSeedDocument, error) {
		var document plantSeedDocument
		return document, row.Scan(&document.refKey, &document.bytes, &document.markdown)
	})
	if err != nil || len(documents) == 0 {
		t.Fatalf("heavy keys: read %d seed documents to copy (%v); the plant needs a seeded database", len(documents), err)
	}
	return documents
}

// plantHeavyTemplateTexts is the blocks of an own document made from markdown, a seed document's
// latest version, in their order: each block the seed wrote, which its blank lines cut apart, a
// heading or a table (a block that starts with # or | or holds a line feed) whole, and a paragraph
// without its mentions (each word that holds dispatch://), so that the copy links nothing, cut at
// its spaces into paragraphs of at most refs.BlockExcerptRunes runes. A copy's block holds its
// whole text as its excerpt (seedDocumentCopies), and the server's excerpt of a block is the first
// that many runes of it, so only a block no longer is copied as the server writes it.
func plantHeavyTemplateTexts(markdown string) []string {
	var texts []string
	for _, block := range strings.Split(markdown, "\n\n") {
		block = strings.TrimSpace(block)
		switch {
		case block == "":
		case strings.HasPrefix(block, "#") || strings.HasPrefix(block, "|") || strings.Contains(block, "\n"):
			texts = append(texts, block)
		default:
			var paragraph strings.Builder
			runes := 0
			for _, word := range strings.Fields(block) {
				if strings.Contains(word, "dispatch://") {
					continue
				}
				length := utf8.RuneCountInString(word)
				if runes > 0 && runes+1+length > refs.BlockExcerptRunes {
					texts = append(texts, paragraph.String())
					paragraph.Reset()
					runes = 0
				}
				if runes > 0 {
					paragraph.WriteByte(' ')
					runes++
				}
				paragraph.WriteString(word)
				runes += length
			}
			if runes > 0 {
				texts = append(texts, paragraph.String())
			}
		}
	}
	return texts
}

// heavyOwnDocuments writes each heavy issue's settings.heavyOwnDocs own documents, named
// plant-heavy-own-, their number from 1 and ".md": in turn, copies of up to plantHeavyOwnTemplates
// seed documents of sizes spread over the seed's (readPlantSeedDocuments), each made into blocks
// the copy path copies (plantHeavyTemplateTexts). The first issue's first own documents are
// written through the API, a template of each seed document, and every other own document is a
// copy of its template's rows (seedDocumentCopies) with its own uuids and owner.
func (p *plant) heavyOwnDocuments(t *testing.T, settings plantSettings, snapshot plantSnapshot, issues []model.Issue) {
	t.Helper()
	const step = "heavy keys"
	started := time.Now()
	seeds := readPlantSeedDocuments(t, p.database, min(plantHeavyOwnTemplates, settings.heavyOwnDocs))
	texts := make([][]string, len(seeds))
	for index, seed := range seeds {
		texts[index] = plantHeavyTemplateTexts(seed.markdown)
	}
	writers := make([]plantWriter, len(seeds))
	for _, issue := range issues {
		owner := plantOwner{issue: snapshot.index[issue.Key], key: issue.Key, project: issue.Project}
		for number := 1; number <= settings.heavyOwnDocs; number++ {
			seed := (number - 1) % len(seeds)
			document := plantPending{owner: owner, texts: texts[seed], name: "plant-heavy-own-" + strconv.Itoa(number) + ".md"}
			document.slug = model.ArtifactSlug(document.name)
			p.documents++
			writer := &writers[seed]
			if writer.template.ID != "" {
				p.copy(t, step, writer, document, started)
				continue
			}
			p.writeTemplate(t, step, writer, document)
			var links int
			if err := p.database.Pool.QueryRow(context.Background(), `
				select (select count(*) from block_refs where artifact_id = $1)
				     + (select count(*) from refs where from_kind = 'artifact' and from_id = $2)
			`, writer.template.ID, writer.template.ID).Scan(&links); err != nil || links != 0 {
				t.Fatalf("%s: the own document %s, of the text of %s, holds %d links (%v); its copies are written with none",
					step, writer.template.RefKey, seeds[seed].refKey, links, err)
			}
			t.Logf("%s: own document %s holds the text of %s, %d bytes, in %d blocks, and its copies are of it",
				step, writer.template.RefKey, seeds[seed].refKey, seeds[seed].bytes, len(document.texts))
		}
	}
	for index := range writers {
		p.flush(t, step, &writers[index], started)
	}
}

// heavySourceDocuments writes each heavy issue's settings.heavyDocSources source documents, named
// plant-heavy-source-, their number and ".md", numbered on from those the database holds: each of
// settings.heavyDocBlocks paragraph blocks that each mention the issue's node, and owned by an
// issue owners draws. The first is written through the API, the template, and checked
// (checkPlantTemplate), and every other one is a copy of its rows with its own uuids, owner and
// target, as step B writes its documents.
func (p *plant) heavySourceDocuments(t *testing.T, settings plantSettings, owners *plantOwners, issues []model.Issue) {
	t.Helper()
	const step = "heavy keys"
	started := time.Now()
	number := plantCount(t, p.database, `select count(*) from artifacts where slug like 'plant-heavy-source-%'`)
	var writer plantWriter
	for _, issue := range issues {
		target := plantTarget{issue: issue.Key, kind: "issue", id: issue.Key, node: issue.Key, ref: "dispatch://" + issue.Key}
		targets := slices.Repeat([]plantTarget{target}, settings.heavyDocBlocks)
		texts := make([]string, len(targets))
		for index := range texts {
			texts[index] = "Block " + strconv.Itoa(index+1) + " cites " + target.ref + " here."
		}
		for range settings.heavyDocSources {
			number++
			owner, err := owners.draw()
			if err != nil {
				t.Fatalf("%s: the owner of source document %d, of %s: %v", step, number, issue.Key, err)
			}
			document := plantPending{owner: owner, targets: targets, texts: texts, name: "plant-heavy-source-" + strconv.Itoa(number) + ".md"}
			document.slug = model.ArtifactSlug(document.name)
			p.documents++
			p.links += len(texts)
			if writer.template.ID != "" {
				p.copy(t, step, &writer, document, started)
				continue
			}
			p.writeTemplate(t, step, &writer, document)
			checkPlantTemplate(t, p.database, writer.template, writer.blocks, targets)
			p.sample.document(writer.template.ID, targets)
		}
	}
	p.flush(t, step, &writer, started)
}

// heavyItems writes each heavy issue's settings.heavyComments comments and settings.heavyMessages
// messages through the API, one write each (serve), each of paragraphs that each mention the
// issue's node, so the server writes their blocks, their block links and their mentions itself. A
// comment is on an issue the owners' law of the issues admits admits draws (issueOwners); a
// message answers the root of a thread the database holds, drawn uniformly from those of an issue
// such a law draws among the ones that hold a thread, and names no target, as no root it answers
// does, so no delivery is made of it. Each law counts its own draws toward plantMostOwned.
func (p *plant) heavyItems(t *testing.T, settings plantSettings, snapshot plantSnapshot, admits func(int) bool, issues []model.Issue) {
	t.Helper()
	const step = "heavy keys"
	rows, err := p.database.Pool.Query(context.Background(), `
		select id::text, issue_key from messages
		where in_reply_to is null and issue_key is not null and target is null and deleted_at is null
		order by md5(id::text)`)
	if err != nil {
		t.Fatalf("%s: read the threads: %v", step, err)
	}
	threads := make([][]string, len(snapshot.issues))
	roots := 0
	for rows.Next() {
		var id, key string
		if err := rows.Scan(&id, &key); err != nil {
			t.Fatalf("%s: read the threads: %v", step, err)
		}
		if index, found := snapshot.index[key]; found && admits(index) {
			threads[index] = append(threads[index], id)
			roots++
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("%s: read the threads: %v", step, err)
	}
	none := make([]int, len(snapshot.issues))
	commentOwners := snapshot.issueOwners(p.random(plantStreamCommentOwners), settings.zipf, none, admits)
	random := p.random(plantStreamMessageOwners)
	messageOwners := snapshot.issueOwners(random, settings.zipf, none, func(index int) bool { return len(threads[index]) > 0 })
	var writes []plantWrite
	for _, issue := range issues {
		ref := "dispatch://" + issue.Key
		for number := 1; number <= settings.heavyComments; number++ {
			owner, err := commentOwners.draw()
			if err != nil {
				t.Fatalf("%s: the issue of comment %d, of %s: %v", step, number, issue.Key, err)
			}
			body := map[string]any{"body": plantItemBody("comment", number, ref, settings.heavyCommentBlocks)}
			request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+owner.key+"/comments", body, "alice")
			writes = append(writes, plantWrite{what: fmt.Sprintf("comment %d of %s, on %s", number, issue.Key, owner.key), request: request})
		}
		for number := 1; number <= settings.heavyMessages; number++ {
			owner, err := messageOwners.draw()
			if err != nil {
				t.Fatalf("%s: the thread of message %d, of %s: %v", step, number, issue.Key, err)
			}
			root := threads[owner.issue][random.IntN(len(threads[owner.issue]))]
			body := map[string]any{"body": plantItemBody("message", number, ref, settings.heavyMessageBlocks), "in_reply_to": root}
			request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+owner.key+"/messages", body, "alice")
			writes = append(writes, plantWrite{what: fmt.Sprintf("message %d of %s, in thread %s on %s", number, issue.Key, root, owner.key), request: request})
		}
	}
	t.Logf("%s: %d comments of %d blocks and %d messages of %d blocks, the messages in the %d threads of open issues the database holds",
		step, len(issues)*settings.heavyComments, settings.heavyCommentBlocks, len(issues)*settings.heavyMessages, settings.heavyMessageBlocks, roots)
	p.serve(t, step, writes)
}

// plantItemBody is the body of the number-th planted item of kind: blocks paragraphs, a blank
// line apart, where itemblocks.Split cuts an item's blocks, each mentioning ref.
func plantItemBody(kind string, number int, ref string, blocks int) string {
	paragraphs := make([]string, blocks)
	for index := range paragraphs {
		paragraphs[index] = fmt.Sprintf("Paragraph %d of planted %s %d cites %s here.", index+1, kind, number, ref)
	}
	return strings.Join(paragraphs, "\n\n")
}

// plantWrite is a write of the heavy-keys mode through the API: what it writes, its request,
// which the test's goroutine builds (newDispatchRequest), and the answer serve records.
type plantWrite struct {
	what     string
	request  *http.Request
	response *httptest.ResponseRecorder
}

// serve sends writes through the plant's server, plantHeavyWriters at a time, and once they have
// answered fails t naming the first whose answer is not 201 Created. After such an answer it
// sends no more.
func (p *plant) serve(t *testing.T, step string, writes []plantWrite) {
	t.Helper()
	started := time.Now()
	next := make(chan *plantWrite)
	var refused atomic.Bool
	var writers sync.WaitGroup
	for range plantHeavyWriters {
		writers.Go(func() {
			for write := range next {
				if refused.Load() {
					continue
				}
				write.response = httptest.NewRecorder()
				p.handler.ServeHTTP(write.response, write.request)
				if write.response.Code != http.StatusCreated {
					refused.Store(true)
				}
			}
		})
	}
	for index := range writes {
		next <- &writes[index]
	}
	close(next)
	writers.Wait()
	for _, write := range writes {
		if write.response != nil && write.response.Code != http.StatusCreated {
			t.Fatalf("%s: %s: status=%d body=%s", step, write.what, write.response.Code, write.response.Body.String())
		}
	}
	t.Logf("%s: %d writes through the API, %d at a time, in %s", step, len(writes), plantHeavyWriters, time.Since(started).Round(time.Millisecond))
}

// plantSnapshot is the database's issues as a step reads them before it writes: each issue in the
// order of md5(key), its place in that order by key, the order of md5(key || 'source') the owners
// are drawn in, the planted documents each issue already owns, and the projects in the order of
// md5(key).
type plantSnapshot struct {
	issues   []plantIssue
	index    map[string]int
	sources  []int
	owned    []int
	projects []string
}

// plantIssue is an issue of a snapshot: its key and project, its documents, and the current
// blocks of those documents, each in the order of md5 of its ref_key or node id.
type plantIssue struct {
	key, project string
	// closed is whether the issue is closed (closed_at set), which the API refuses a new document
	// of, so a closed issue owns planted documents only as copies (plant.density).
	closed    bool
	documents []plantDocument
	blocks    []plantBlock
}

// plantDocument is an issue's document: its uuid, ref_key and slug.
type plantDocument struct{ id, refKey, slug string }

// plantBlock is a current block of an issue's document: the document's place in the issue's
// documents, and its block id.
type plantBlock struct {
	document int
	id       string
}

// readPlantSnapshot reads the database's issues, their documents and their documents' blocks
// (document_blocks), the planted documents each issue owns, and the projects.
func readPlantSnapshot(t *testing.T, database *store.Store) plantSnapshot {
	t.Helper()
	ctx := context.Background()
	started := time.Now()
	snapshot := plantSnapshot{index: map[string]int{}}
	scan := func(what, statement string, row func(pgx.Rows) error) {
		rows, err := database.Pool.Query(ctx, statement)
		if err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		defer rows.Close()
		for rows.Next() {
			if err := row(rows); err != nil {
				t.Fatalf("read %s: %v", what, err)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
	}
	scan("the issues", `select key, project_key, closed_at is not null from issues order by md5(key)`, func(rows pgx.Rows) error {
		var issue plantIssue
		if err := rows.Scan(&issue.key, &issue.project, &issue.closed); err != nil {
			return err
		}
		snapshot.index[issue.key] = len(snapshot.issues)
		snapshot.issues = append(snapshot.issues, issue)
		return nil
	})
	scan("the issues' sources order", `select key from issues order by md5(key || 'source')`, func(rows pgx.Rows) error {
		var key string
		if err := rows.Scan(&key); err != nil {
			return err
		}
		snapshot.sources = append(snapshot.sources, snapshot.index[key])
		return nil
	})
	// places is each document's issue and its place among the issue's documents, by uuid.
	places := map[string][2]int{}
	documents := 0
	scan("the issues' documents", `
		select issue_key, id::text, ref_key, slug from artifacts
		where issue_key is not null and kind = 'doc' order by md5(ref_key)`, func(rows pgx.Rows) error {
		var key string
		var document plantDocument
		if err := rows.Scan(&key, &document.id, &document.refKey, &document.slug); err != nil {
			return err
		}
		index, found := snapshot.index[key]
		if !found {
			return fmt.Errorf("document %s names issue %s, which no issue row holds", document.refKey, key)
		}
		places[document.id] = [2]int{index, len(snapshot.issues[index].documents)}
		snapshot.issues[index].documents = append(snapshot.issues[index].documents, document)
		documents++
		return nil
	})
	blocks := 0
	scan("the documents' blocks", `
		select d.artifact_id::text, d.block_id from document_blocks d join artifacts a on a.id = d.artifact_id
		where a.issue_key is not null and a.kind = 'doc' order by md5(d.node_id)`, func(rows pgx.Rows) error {
		var document, block string
		if err := rows.Scan(&document, &block); err != nil {
			return err
		}
		place := places[document]
		snapshot.issues[place[0]].blocks = append(snapshot.issues[place[0]].blocks, plantBlock{place[1], block})
		blocks++
		return nil
	})
	snapshot.owned = make([]int, len(snapshot.issues))
	scan("the planted documents each issue owns", `
		select issue_key, count(*) from artifacts where slug like 'plant-%' and issue_key is not null group by issue_key`, func(rows pgx.Rows) error {
		var key string
		var owned int
		if err := rows.Scan(&key, &owned); err != nil {
			return err
		}
		snapshot.owned[snapshot.index[key]] = owned
		return nil
	})
	scan("the projects", `select key from projects order by md5(key)`, func(rows pgx.Rows) error {
		var key string
		if err := rows.Scan(&key); err != nil {
			return err
		}
		snapshot.projects = append(snapshot.projects, key)
		return nil
	})
	if len(snapshot.issues) == 0 || len(snapshot.projects) == 0 {
		t.Fatalf("the database holds %d issues and %d projects; the plant needs a seeded database", len(snapshot.issues), len(snapshot.projects))
	}
	t.Logf("snapshot: %d issues, %d of their documents, %d blocks of those, %d projects, read in %s",
		len(snapshot.issues), documents, blocks, len(snapshot.projects), time.Since(started).Round(time.Millisecond))
	return snapshot
}

// readPlantTop is the place in index of each of the top issues with the most links into them and
// their content: the block_refs and refs rows whose target is the issue, one of its documents or a
// block of one. Ties go in the order of md5(key).
func readPlantTop(t *testing.T, database *store.Store, index map[string]int, top int) []int {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		with nodes (issue, kind, id) as (
			select key, 'issue', key from issues
			union all
			select issue_key, 'artifact', ref_key from artifacts where issue_key is not null
			union all
			select a.issue_key, 'block', d.node_id from document_blocks d join artifacts a on a.id = d.artifact_id where a.issue_key is not null
		), links (kind, id) as (
			select to_kind, to_id from block_refs
			union all
			select to_kind, to_id from refs
		)
		select n.issue, count(*) from nodes n join links l on l.kind = n.kind and l.id = n.id
		group by n.issue order by count(*) desc, md5(n.issue) limit $1
	`, top)
	if err != nil {
		t.Fatalf("read the issues linked into most: %v", err)
	}
	defer rows.Close()
	var places []int
	var first, last int
	for rows.Next() {
		var key string
		var links int
		if err := rows.Scan(&key, &links); err != nil {
			t.Fatalf("read the issues linked into most: %v", err)
		}
		if len(places) == 0 {
			first = links
		}
		last = links
		places = append(places, index[key])
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the issues linked into most: %v", err)
	}
	if len(places) == 0 {
		t.Fatalf("no issue of the database is linked into")
	}
	t.Logf("extra: the %d issues linked into most hold %d to %d links into them and their content", len(places), last, first)
	return places
}

// plantLaw draws an index by weight. A Zipf law over n ranks weighs rank r (from 1) 1/r^s, and a
// closed index weighs 0, which is how a draw redrawn past an issue that can take no more is drawn:
// redrawing until a draw is admitted draws from the law of the admitted indices.
type plantLaw struct {
	weights, cumulative []float64
}

// newPlantLaw is the law over weights, which it keeps.
func newPlantLaw(weights []float64) *plantLaw {
	law := &plantLaw{weights: weights, cumulative: make([]float64, len(weights))}
	law.sum(0)
	return law
}

// zipfWeight is the weight of the rank at index (from 0) under exponent s.
func zipfWeight(index int, exponent float64) float64 {
	return math.Pow(float64(index+1), -exponent)
}

// sum writes the cumulative weights from index from on.
func (l *plantLaw) sum(from int) {
	total := 0.0
	if from > 0 {
		total = l.cumulative[from-1]
	}
	for index := from; index < len(l.weights); index++ {
		total += l.weights[index]
		l.cumulative[index] = total
	}
}

// close leaves index out of every later draw.
func (l *plantLaw) close(index int) {
	if l.weights[index] == 0 {
		return
	}
	l.weights[index] = 0
	l.sum(index)
}

// draw is an index drawn by weight, and false once every index is closed.
func (l *plantLaw) draw(random *rand.Rand) (int, bool) {
	if len(l.cumulative) == 0 || l.cumulative[len(l.cumulative)-1] <= 0 {
		return 0, false
	}
	total := l.cumulative[len(l.cumulative)-1]
	for {
		point := random.Float64() * total
		// The first index whose cumulative weight passes the point holds it, and so weighs more
		// than 0; a point that rounds up to the total holds none and is drawn again.
		if index := sort.Search(len(l.cumulative), func(index int) bool { return l.cumulative[index] > point }); index < len(l.cumulative) {
			return index, true
		}
	}
}

// plantTarget is what one block of a planted document mentions: the issue whose links it counts
// toward, the kind and id block_refs and refs name it by, the id the graph reads name it by (a
// document's uuid, where the link rows name its ref_key), and the reference its text writes.
type plantTarget struct {
	issue, kind, id, node, ref string
}

// plantDraws draws the targets of planted links. candidates is the issue, by its place in issues,
// at each rank of the laws: block, document and issue draw the target issue of a block, a
// document and an issue link, the first two leaving out an issue with no block or no document.
// links counts the planted links into each issue, which may reach cap and no more.
type plantDraws struct {
	random                 *rand.Rand
	issues                 []plantIssue
	candidates             []int
	block, document, issue *plantLaw
	links                  []int
	cap                    int
}

// newPlantDraws draws over candidates by a Zipf law of exponent, under cap.
func newPlantDraws(random *rand.Rand, issues []plantIssue, candidates []int, exponent float64, limit int) *plantDraws {
	law := func(admits func(plantIssue) bool) *plantLaw {
		weights := make([]float64, len(candidates))
		for rank, index := range candidates {
			if admits(issues[index]) {
				weights[rank] = zipfWeight(rank, exponent)
			}
		}
		return newPlantLaw(weights)
	}
	return &plantDraws{
		random: random, issues: issues, candidates: candidates, links: make([]int, len(issues)), cap: limit,
		block:    law(func(issue plantIssue) bool { return len(issue.blocks) > 0 }),
		document: law(func(issue plantIssue) bool { return len(issue.documents) > 0 }),
		issue:    law(func(plantIssue) bool { return true }),
	}
}

// count records links planted into the issue at index before the draws, as step A's are.
func (d *plantDraws) count(index, links int) {
	d.links[index] += links
	if d.links[index] >= d.cap {
		d.closeRank(slices.Index(d.candidates, index))
	}
}

// closeRank leaves the issue at rank out of every law.
func (d *plantDraws) closeRank(rank int) {
	if rank < 0 {
		return
	}
	d.block.close(rank)
	d.document.close(rank)
	d.issue.close(rank)
}

// targets draws the targets of one planted document's blocks, in block order, for a document
// that owner owns (its place in issues, or -1 for a project's). The links of an issue's own
// document into the issue are its own content, which the references read leaves out of the
// issue's linked_from, so no target is of the owner; and within each kind the targets differ, so
// the document mentions each once (refs).
func (d *plantDraws) targets(owner int) ([plantLinks]plantTarget, error) {
	var targets [plantLinks]plantTarget
	for index, kind := range plantLayout {
		// A target of the first plantRepeated blocks is mentioned again by the last ones.
		weight := 1
		if index < plantRepeated {
			weight = 2
		}
		target, err := d.target(kind, weight, owner, targets[:index])
		if err != nil {
			return targets, fmt.Errorf("block %d: %w", index+1, err)
		}
		targets[index] = target
	}
	for index := plantTargets; index < plantLinks; index++ {
		targets[index] = targets[index-plantTargets]
	}
	return targets, nil
}

// target draws one target of kind that weight links will mention, of an issue other than owner
// and none of taken.
func (d *plantDraws) target(kind string, weight, owner int, taken []plantTarget) (plantTarget, error) {
	law := map[string]*plantLaw{"block": d.block, "artifact": d.document, "issue": d.issue}[kind]
	for range plantDrawAttempts {
		rank, open := law.draw(d.random)
		if !open {
			return plantTarget{}, fmt.Errorf("no issue is left that a link to a %s may target: each holds %d planted links, or holds no %s", kind, d.cap, kind)
		}
		index := d.candidates[rank]
		if d.links[index]+weight > d.cap || index == owner {
			continue
		}
		issue := d.issues[index]
		var target plantTarget
		switch kind {
		case "block":
			block := issue.blocks[d.random.IntN(len(issue.blocks))]
			document := issue.documents[block.document]
			id := document.refKey + "#" + block.id
			target = plantTarget{issue: issue.key, kind: kind, id: id, node: id,
				ref: "dispatch://" + issue.key + "/artifact/" + document.slug + "#b-" + text.EncodeBlockID(block.id)}
		case "artifact":
			document := issue.documents[d.random.IntN(len(issue.documents))]
			target = plantTarget{issue: issue.key, kind: kind, id: document.refKey, node: document.id,
				ref: "dispatch://" + issue.key + "/artifact/" + document.slug}
		default:
			target = plantTarget{issue: issue.key, kind: kind, id: issue.key, node: issue.key, ref: "dispatch://" + issue.key}
		}
		if slices.ContainsFunc(taken, func(other plantTarget) bool { return other.id == target.id }) {
			continue
		}
		d.links[index] += weight
		if d.links[index] >= d.cap {
			d.closeRank(rank)
		}
		return target, nil
	}
	return plantTarget{}, fmt.Errorf("%d draws found no %s that is not the owner's, not taken and under the cap", plantDrawAttempts, kind)
}

// plantOwners draws the owners of planted documents and items: an issue for issueShare of them
// (plantIssueOwnedShare, or all of them for a law of issues alone, issueOwners), by a Zipf law over
// the issues in the order of md5(key || 'source'), up to plantMostOwned planted documents or items
// an issue, and otherwise a project drawn uniformly.
type plantOwners struct {
	random   *rand.Rand
	issues   []plantIssue
	sources  []int
	law      *plantLaw
	owned    []int
	projects []string
	// fixed, where it holds issues, is every owner the law draws: each of them, uniformly, by its
	// place in issues, with no bound on how many documents one owns (ownedBy).
	fixed []int
	// issueShare is the share of the draws that are an issue, the others being a project.
	issueShare float64
}

// plantOwner is a planted document's owner: an issue, by its place in the snapshot's issues, and
// its project, or a project alone, whose issue is -1.
type plantOwner struct {
	issue        int
	key, project string
}

// issueKey is the key of the issue that owns the document, or "" for a project's document.
func (o plantOwner) issueKey() string {
	if o.issue < 0 {
		return ""
	}
	return o.key
}

// owners is the law of the snapshot's owners under exponent.
func (s plantSnapshot) owners(random *rand.Rand, exponent float64) *plantOwners {
	owners := s.issueOwners(random, exponent, s.owned, func(int) bool { return true })
	owners.issueShare = plantIssueOwnedShare
	return owners
}

// issueOwners is the law of owners that are issues alone, those admits admits by their places in
// the snapshot's issues, drawn as owners draws an issue: by the Zipf law under exponent, up to
// plantMostOwned draws an issue, owned counting the ones each issue held before the law.
func (s plantSnapshot) issueOwners(random *rand.Rand, exponent float64, owned []int, admits func(index int) bool) *plantOwners {
	weights := make([]float64, len(s.sources))
	for rank, index := range s.sources {
		if owned[index] < plantMostOwned && admits(index) {
			weights[rank] = zipfWeight(rank, exponent)
		}
	}
	return &plantOwners{random: random, issues: s.issues, sources: s.sources, law: newPlantLaw(weights), owned: slices.Clone(owned), projects: s.projects, issueShare: 1}
}

// ownedBy is the law whose every draw is one of issues, by their places in the snapshot's issues,
// uniformly and with no bound on how many documents one owns: the additive mode's owners
// (plantExtraOwnersEnv).
func (s plantSnapshot) ownedBy(random *rand.Rand, issues []int) *plantOwners {
	return &plantOwners{random: random, issues: s.issues, owned: slices.Clone(s.owned), projects: s.projects, fixed: issues}
}

// draw is the owner of the next planted document.
func (o *plantOwners) draw() (plantOwner, error) {
	if len(o.fixed) > 0 {
		index := o.fixed[o.random.IntN(len(o.fixed))]
		o.owned[index]++
		issue := o.issues[index]
		return plantOwner{issue: index, key: issue.key, project: issue.project}, nil
	}
	if o.random.Float64() >= o.issueShare {
		project := o.projects[o.random.IntN(len(o.projects))]
		return plantOwner{issue: -1, key: project, project: project}, nil
	}
	rank, open := o.law.draw(o.random)
	if !open {
		return plantOwner{}, fmt.Errorf("no issue the law may draw is left under %d planted documents or items", plantMostOwned)
	}
	index := o.sources[rank]
	o.owned[index]++
	if o.owned[index] >= plantMostOwned {
		o.law.close(rank)
	}
	issue := o.issues[index]
	return plantOwner{issue: index, key: issue.key, project: issue.project}, nil
}

// plantWriter writes the planted documents of one kind of owner: the first through the API, its
// template, with the ids of the template's blocks, and the others in batches of copies.
type plantWriter struct {
	template model.Artifact
	blocks   []string
	pending  []seededDocument
}

// density plants documents planted documents, numbered from first and named prefix, the number
// and ".md", each owned by an owner owners draws and mentioning the targets draws draws.
func (p *plant) density(t *testing.T, step, prefix string, first, documents int, draws *plantDraws, owners *plantOwners) {
	t.Helper()
	started := time.Now()
	var byIssue, byProject plantWriter
	// waiting holds the documents of closed issues drawn before the issues' template exists: the
	// API writes no document of a closed issue, so the template is the first document of an open
	// one, and these are copies of it.
	var waiting []plantPending
	for number := first; number < first+documents; number++ {
		owner, err := owners.draw()
		if err != nil {
			t.Fatalf("%s: the owner of document %d: %v", step, number, err)
		}
		targets, err := draws.targets(owner.issue)
		if err != nil {
			t.Fatalf("%s: the targets of document %d, owned by %s: %v", step, number, owner.key, err)
		}
		document := plantPending{owner: owner, targets: targets[:], texts: make([]string, plantLinks), name: prefix + strconv.Itoa(number) + ".md"}
		for index, target := range targets {
			document.texts[index] = "Block " + strconv.Itoa(index+1) + " cites " + target.ref + " here."
		}
		document.slug = model.ArtifactSlug(document.name)
		writer := &byIssue
		if owner.issue < 0 {
			writer = &byProject
		}
		p.documents++
		p.links += plantLinks
		switch {
		case writer.template.ID == "" && owner.issue >= 0 && owners.issues[owner.issue].closed:
			waiting = append(waiting, document)
		case writer.template.ID == "":
			p.writeTemplate(t, step, writer, document)
			checkPlantTemplate(t, p.database, writer.template, writer.blocks, targets[:])
			p.sample.document(writer.template.ID, targets[:])
			if writer == &byIssue {
				for _, waited := range waiting {
					p.copy(t, step, writer, waited, started)
				}
				waiting = nil
			}
		default:
			p.copy(t, step, writer, document, started)
		}
	}
	if len(waiting) > 0 {
		t.Fatalf("%s: every issue that owns one of %d planted documents is closed, so the API writes none of them to copy", step, len(waiting))
	}
	p.flush(t, step, &byIssue, started)
	p.flush(t, step, &byProject, started)
}

// plantPending is a planted document before it is written: its owner, its targets, one for each
// of its blocks or none for a document that links nothing, the text of each of its blocks, and its
// name and slug.
type plantPending struct {
	owner      plantOwner
	targets    []plantTarget
	texts      []string
	name, slug string
}

// copy adds document to writer's copies of its template, and copies them once a batch is full.
func (p *plant) copy(t *testing.T, step string, writer *plantWriter, document plantPending, started time.Time) {
	t.Helper()
	copied := seededDocument{
		id: p.ids(), slug: document.slug, name: document.name, refKey: document.owner.key + "/" + document.slug,
		markdown: paragraphsMarkdown(document.texts), issueKey: document.owner.issueKey(), projectKey: document.owner.project,
		blocks: make([]seededBlock, len(document.texts)),
	}
	for index := range document.texts {
		copied.blocks[index] = seededBlock{template: writer.blocks[index], id: p.ids(), text: document.texts[index]}
		if len(document.targets) > 0 {
			copied.blocks[index].target = document.targets[index].id
		}
	}
	p.sample.document(copied.id, document.targets)
	writer.pending = append(writer.pending, copied)
	if len(writer.pending) == plantBatch {
		p.flush(t, step, writer, started)
	}
}

// writeTemplate writes document, the first planted document of writer's kind, through the API as
// writer's template, failing t unless the API names it as its copies are named, and reads the ids
// of the blocks the API wrote for its texts.
func (p *plant) writeTemplate(t *testing.T, step string, writer *plantWriter, document plantPending) {
	t.Helper()
	markdown := paragraphsMarkdown(document.texts)
	if document.owner.issue < 0 {
		writer.template = createProjectDocument(t, p.handler, document.owner.project, document.name, markdown)
	} else {
		writer.template = uploadDocument(t, p.handler, "/api/v1/issues/"+document.owner.key, document.name, markdown).Artifact
	}
	if refKey := document.owner.key + "/" + document.slug; writer.template.Slug != document.slug || writer.template.RefKey != refKey {
		t.Fatalf("%s: the API wrote %s as slug %q, ref_key %q; its copies are written as slug %q, ref_key %q",
			step, document.name, writer.template.Slug, writer.template.RefKey, document.slug, refKey)
	}
	writer.blocks = templateBlockIDs(t, p.database, writer.template.ID, document.texts)
}

// flush copies the documents writer holds in one transaction.
func (p *plant) flush(t *testing.T, step string, writer *plantWriter, started time.Time) {
	t.Helper()
	if len(writer.pending) == 0 {
		return
	}
	links := 0
	for _, document := range writer.pending {
		for _, block := range document.blocks {
			if block.target != "" {
				links++
			}
		}
	}
	copied := time.Now()
	seedDocumentCopies(t, p.database, writer.template, writer.pending)
	t.Logf("%s: copied %d documents of %s (%d links) in %s; %d documents and %d links planted, %s in",
		step, len(writer.pending), writer.template.RefKey, links, time.Since(copied).Round(time.Millisecond),
		p.documents, p.links, time.Since(started).Round(time.Second))
	writer.pending = writer.pending[:0]
}

// checkPlantTemplate fails t unless the rows the API wrote for template, the first planted
// document of its kind of owner, are the rows its copies are written from, each in its place:
// block j's one link names targets[j] in block_refs and in the block's mention tuple
// (graph_tuples), and the document's mentions (refs) are its distinct targets, each with the
// excerpt of a block that mentions it. A copy writes each such row with the target of its own block
// in that place, so a row the API wrote otherwise would make every copy's wrong.
func checkPlantTemplate(t *testing.T, database *store.Store, template model.Artifact, blocks []string, targets []plantTarget) {
	t.Helper()
	ctx := context.Background()
	places := make(map[string]int, len(blocks))
	for index, id := range blocks {
		places[id] = index
	}
	rows, err := database.Pool.Query(ctx, `select block_id, kind, to_kind, to_id from block_refs where artifact_id = $1`, template.ID)
	if err != nil {
		t.Fatalf("read the links of %s: %v", template.RefKey, err)
	}
	links := 0
	for rows.Next() {
		var block, kind, toKind, toID string
		if err := rows.Scan(&block, &kind, &toKind, &toID); err != nil {
			t.Fatalf("read the links of %s: %v", template.RefKey, err)
		}
		index, found := places[block]
		if !found || kind != "mentions" || toKind != targets[index].kind || toID != targets[index].id {
			t.Fatalf("%s's block %s links %s %s %s; want block %d's one mention of %s %s", template.RefKey, block, kind, toKind, toID,
				index+1, targets[index].kind, targets[index].id)
		}
		links++
	}
	rows.Close()
	if err := rows.Err(); err != nil || links != len(blocks) {
		t.Fatalf("%s holds %d block links (%v), want %d, one each block", template.RefKey, links, err, len(blocks))
	}

	from, kinds, ids := make([]string, len(blocks)), make([]string, len(blocks)), make([]string, len(blocks))
	for index, block := range blocks {
		from[index], kinds[index], ids[index] = template.RefKey+"#"+block, targets[index].kind, targets[index].id
	}
	var tuples int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from unnest($1::text[], $2::text[], $3::text[]) w (from_id, to_kind, to_id)
		where exists (select from graph_tuples g where g.from_kind = 'block' and g.from_id = w.from_id
		              and g.kind = 'mentions' and g.to_kind = w.to_kind and g.to_id = w.to_id)
	`, from, kinds, ids).Scan(&tuples); err != nil || tuples != len(blocks) {
		t.Fatalf("%d of the %d blocks of %s hold a mention tuple of their target (%v), want each", tuples, len(blocks), template.RefKey, err)
	}

	distinct := map[[2]string]bool{}
	for _, target := range targets {
		distinct[[2]string{target.kind, target.id}] = true
	}
	rows, err = database.Pool.Query(ctx, `select kind, to_kind, to_id, excerpt_block_id from refs where from_kind = 'artifact' and from_id = $1`, template.ID)
	if err != nil {
		t.Fatalf("read the mentions of %s: %v", template.RefKey, err)
	}
	mentions := 0
	for rows.Next() {
		var kind, toKind, toID string
		var excerpt *string
		if err := rows.Scan(&kind, &toKind, &toID, &excerpt); err != nil {
			t.Fatalf("read the mentions of %s: %v", template.RefKey, err)
		}
		index, found := -1, false
		if excerpt != nil {
			index, found = places[*excerpt]
		}
		if !found || kind != "mentions" || toKind != targets[index].kind || toID != targets[index].id {
			t.Fatalf("%s mentions %s %s %s with the excerpt of block %v; want each target mentioned with the excerpt of a block that links it",
				template.RefKey, kind, toKind, toID, excerpt)
		}
		mentions++
	}
	rows.Close()
	if err := rows.Err(); err != nil || mentions != len(distinct) {
		t.Fatalf("%s holds %d mentions (%v), want %d, one each distinct target", template.RefKey, mentions, err, len(distinct))
	}
	t.Logf("template %s: %d block links, %d mention tuples and %d mentions, each of its target", template.RefKey, links, tuples, mentions)
}

// plantSample holds plantChecks links drawn uniformly from every link the run planted, by
// reservoir sampling, each with the document that holds it and every target of that document.
type plantSample struct {
	random *rand.Rand
	seen   int
	links  []plantSampled
}

// plantSampled is a sampled link: the uuid of the document that holds it, its target, and every
// target of that document.
type plantSampled struct {
	document string
	target   plantTarget
	targets  []plantTarget
}

// document offers the links of a planted document, whose uuid is id, to the sample.
func (s *plantSample) document(id string, targets []plantTarget) {
	var kept []plantTarget
	for _, target := range targets {
		slot := s.seen
		if slot >= plantChecks {
			slot = s.random.IntN(s.seen + 1)
		}
		s.seen++
		if slot >= plantChecks {
			continue
		}
		if kept == nil {
			kept = slices.Clone(targets)
		}
		sampled := plantSampled{document: id, target: target, targets: kept}
		if slot < len(s.links) {
			s.links[slot] = sampled
		} else {
			s.links = append(s.links, sampled)
		}
	}
}

// plantReader is who the plant's checks read as: a person who may see every seed project.
var plantReader = model.Actor{Kind: "user", ID: "alice", Proven: true}

// check fails t unless the references read of each sampled link's target issue lists the link's
// document in linked_from, and the read of the edges out of the first sampled link's document
// lists each of its targets, as a person who may see every seed project reads them.
func (p *plant) check(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if len(p.sample.links) == 0 {
		t.Fatalf("the run planted no link to read back")
	}
	who := plantReader
	for _, link := range p.sample.links {
		started := time.Now()
		references, err := refs.Closure(ctx, p.database.Pool, who, link.target.issue, text.Origins{})
		if err != nil {
			t.Fatalf("read the references of %s: %v", link.target.issue, err)
		}
		if !slices.ContainsFunc(references.LinkedFrom, func(row model.ReferenceLink) bool {
			return row.Node.Kind == "artifact" && row.Node.ID == link.document
		}) {
			t.Errorf("the references of %s list %d nodes in linked_from and not document %s, which links %s %s",
				link.target.issue, len(references.LinkedFrom), link.document, link.target.kind, link.target.id)
			continue
		}
		t.Logf("check: the references of %s, read in %s, list document %s, which links %s %s, among %d nodes in linked_from",
			link.target.issue, time.Since(started).Round(time.Millisecond), link.document, link.target.kind, link.target.id, len(references.LinkedFrom))
	}
	document := p.sample.links[0]
	edges, err := refs.Edges(ctx, p.database.Pool, who, refs.Query{Direction: "out", Kind: "artifact", ID: document.document})
	if err != nil {
		t.Fatalf("read the edges out of %s: %v", document.document, err)
	}
	listed := make(map[[2]string]bool, len(edges))
	for _, edge := range edges {
		listed[[2]string{edge.Node.Kind, edge.Node.ID}] = true
	}
	var missing []string
	for _, target := range document.targets {
		if !listed[[2]string{target.kind, target.node}] {
			missing = append(missing, target.kind+" "+target.node)
		}
	}
	if len(missing) > 0 {
		t.Errorf("the edges out of %s list %d edges and none to %v, which its blocks link", document.document, len(edges), missing)
		return
	}
	t.Logf("check: the %d edges out of %s list each of its %d links' targets", len(edges), document.document, len(document.targets))
}

// checkHeavy fails t unless the references read of each heavy issue lists each of its sources
// once in linked_from, one row a node (settings.heavyDocSources documents, settings.heavyComments
// comments and settings.heavyMessages messages), and the read of the mentions into its node lists
// each block of theirs that mentions it, one edge a mention row, counted by the kind of the
// block's document or item, as plantReader reads them; it names the issue and the counts otherwise.
func (p *plant) checkHeavy(t *testing.T, settings plantSettings, issues []model.Issue) {
	t.Helper()
	ctx := context.Background()
	wantLinked := map[string]int{"artifact": settings.heavyDocSources, "comment": settings.heavyComments, "message": settings.heavyMessages}
	wantMentions := map[string]int{
		"artifact": settings.heavyDocSources * settings.heavyDocBlocks,
		"comment":  settings.heavyComments * settings.heavyCommentBlocks,
		"message":  settings.heavyMessages * settings.heavyMessageBlocks,
	}
	for _, issue := range issues {
		started := time.Now()
		references, err := refs.Closure(ctx, p.database.Pool, plantReader, issue.Key, text.Origins{})
		if err != nil {
			t.Fatalf("heavy check: read the references of %s: %v", issue.Key, err)
		}
		closure := time.Since(started)
		linked := map[string]int{}
		for _, row := range references.LinkedFrom {
			linked[row.Node.Kind]++
		}
		started = time.Now()
		edges, err := refs.Edges(ctx, p.database.Pool, plantReader, refs.Query{Direction: "in", Kind: "issue", ID: issue.Key, Kinds: []string{"mentions"}})
		if err != nil {
			t.Fatalf("heavy check: read the mentions into %s: %v", issue.Key, err)
		}
		// A mention's edge names the block that holds it, whose parent is its document or its item.
		mentions := map[string]int{}
		for _, edge := range edges {
			from := edge.Node.Kind
			if edge.Node.Parent != nil {
				from = edge.Node.Parent.Kind
			}
			mentions[from]++
		}
		if !maps.Equal(linked, wantLinked) {
			t.Errorf("heavy check: the references of %s list %d nodes in linked_from, by kind %v, want %v", issue.Key, len(references.LinkedFrom), linked, wantLinked)
		}
		if !maps.Equal(mentions, wantMentions) {
			t.Errorf("heavy check: the mentions into %s are %d edges, by the kind of their source %v, want %v", issue.Key, len(edges), mentions, wantMentions)
		}
		t.Logf("heavy check: %s: linked_from lists %d nodes, by kind %v, read in %s; the mentions into it are %d edges, by the kind of their source %v, read in %s",
			issue.Key, len(references.LinkedFrom), linked, closure.Round(time.Millisecond), len(edges), mentions, time.Since(started).Round(time.Millisecond))
	}
}
