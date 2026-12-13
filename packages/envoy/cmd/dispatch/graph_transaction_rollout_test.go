//go:build basebuild

// The graph transaction protocol's surfaces, compared between this head and the incorporated main
// build, the commit of main the head was built on, across an upgrade, a rollback to that build and
// a second upgrade. The test is TestGraphTransactionWritesAnswerAsTheIncorporatedMainBuildAcrossRollback;
// its harness is rollout_harness_test.go, and its run, inputs and pass rule are
// named_builds_test.go's. It compares the surfaces this group names and no others: it is a
// supporting comparison, and no pass of it is a pass of the clients' whole no-change check.
//
// The run takes three builds. The head is this checkout's, of HEAD_SHA. The incorporated main
// build of INCORPORATED_MAIN_SHA, at $TMPDIR/incorporated-main-dispatch, serves the baseline phase
// and the reference corpus in every phase. The rollback build of INCORPORATED_MAIN_ROLLBACK_SHA,
// at $TMPDIR/incorporated-main-rollback-dispatch, serves the rollback phase: a role of its own,
// whose commit may be INCORPORATED_MAIN_SHA's, and then it runs that build's binary, built once,
// in a process lifecycle of its own. Each commit is the input the run names and is checked to be
// an ancestor of HEAD_SHA; none is read from a branch. The server DISPATCH_TEST_DATABASE_URL names
// must preload pg_stat_statements. From packages/envoy:
//
//	export HEAD_SHA=$(git rev-parse HEAD) INCORPORATED_MAIN_SHA=<full id> INCORPORATED_MAIN_ROLLBACK_SHA=<full id>
//	build() { source=$(mktemp -d) && git -C ../.. archive "$1" | tar -x -C "$source" && (cd "$source/packages/envoy" && go build -ldflags "-X main.buildCommit=$1" -o "$2" ./cmd/dispatch); }
//	build "$INCORPORATED_MAIN_SHA" "$TMPDIR/incorporated-main-dispatch"
//	[ "$INCORPORATED_MAIN_ROLLBACK_SHA" = "$INCORPORATED_MAIN_SHA" ] || build "$INCORPORATED_MAIN_ROLLBACK_SHA" "$TMPDIR/incorporated-main-rollback-dispatch"
//	test=TestGraphTransactionWritesAnswerAsTheIncorporatedMainBuildAcrossRollback log="$TMPDIR/$test.log"
//	(
//		set -o pipefail
//		DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" EVIDENCE_DIR="$TMPDIR/evidence" go test -tags basebuild -timeout 60m ./cmd/dispatch -run "^$test\$" -count=1 -v 2>&1 | tee "$log" &&
//			grep -q "^--- PASS: $test " "$log" &&
//			! grep -q -- '--- SKIP' "$log"
//	)
//
// The phases are baseline (the incorporated main build), upgrade (the head), rollback (the
// rollback build, on the schema and rows the head left) and reupgrade (the head, on what the
// rollback left). Each surface is observed through these cases, each held to the reference:
//
//   - the transaction wrapper and its commit path, which flushes the deferred constraint groups
//     before its seal: the mention (comment_deliveries' and comments' deferred watermarks, the
//     delivery attempts and the outbox's destinations, which a pool transaction now records), the
//     issue create (the deferred priority, resolution and session-title groups), the ask answer and
//     its replacement (the outbox's destinations), each process's registration (its arrival, and
//     protocol 0 advertised), and the cost readings;
//   - the savepoint boundary: the named edit, whose superseded-approval advice rolls its savepoint
//     back before the document ledger opens the graph transaction, the session's edit, whose write
//     advice runs behind a savepoint of its own, and the search, whose meaning statement reads
//     behind one;
//   - the ledger's enabling of the protocol: every document write above, with the person or
//     session it records as the writer of each graph identity the head opens, and no identity
//     the rollback build opens;
//   - the declarations of a graph plan: the issue create, which declares its spec exclusive and
//     plans the author nodes of a decision and a reading with no author, the anchored comments,
//     whose marks name the spec's gate, the two concurrent edits under one token, and the edits and
//     answers each build sends against the state the build before it left.
//
// Every phase reads, before its writes and after them, each issue, its comments, asks, decisions,
// coverage and results, its spec's text, each of its versions on both APIs and with its blocks,
// its change set, each ask and the search. The controls, run in the last phase, are listed at
// controls.

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

var (
	// incorporatedMainBuild is the incorporated main build: the baseline phase's and the
	// reference's.
	incorporatedMainBuild = buildRole{
		name: "incorporated-main", variable: "INCORPORATED_MAIN_SHA",
		release: "incorporated-main-dispatch", what: "incorporated main build",
	}
	// incorporatedMainRollbackBuild is the build the rollback phase serves, a role of its own.
	incorporatedMainRollbackBuild = buildRole{
		name: "incorporated-main-rollback", variable: "INCORPORATED_MAIN_ROLLBACK_SHA",
		release: "incorporated-main-rollback-dispatch", what: "incorporated main rollback build",
		sameBuildAs: "incorporated-main",
	}
)

// graphRolloutPhases are the chain's four lifecycles, and graphRolloutMeasured the phases whose
// cost the run reads: those the head serves.
var (
	graphRolloutPhases = []rolloutPhase{
		{name: "baseline", role: incorporatedMainBuild},
		{name: "upgrade", role: headBuild},
		{name: "rollback", role: incorporatedMainRollbackBuild},
		{name: "reupgrade", role: headBuild},
	}
	graphRolloutMeasured = map[string]bool{"upgrade": true, "reupgrade": true}
)

// The surfaces each case names.
const (
	surfaceWrapper     = "transaction wrapper"
	surfaceSavepoint   = "savepoint boundary"
	surfaceLedger      = "ledger enabling"
	surfaceDeclaration = "declarations"
)

const (
	graphRolloutProject = "GTX"
	graphCostProject    = "GCOST"
	// graphRolloutAsker is the session that opens the asks and writes the session's edits, and
	// graphRolloutReached the session the mentions name.
	graphRolloutAsker   = "019a2b3c-4444-7000-8000-000000000001"
	graphRolloutReached = "019a2b3c-4444-7000-8000-000000000002"
	// graphRolloutWord is the word each phase's spec holds once, which an anchored comment quotes
	// and the search looks for.
	graphRolloutWord    = "zircon"
	graphControlComment = "The control comment."
	graphControlSpec    = "# The rollout's controls\n\nThe control line.\n\nThe control savepoint line.\n"
	graphCostSpec       = "# The cost readings\n\nThe cost word is even.\n"
	graphCostIssueSpec  = "# A cost reading's issue\n\n:::decision{#d1}\nKeep the cost readings apart.\n:::\n"
)

func TestGraphTransactionWritesAnswerAsTheIncorporatedMainBuildAcrossRollback(t *testing.T) {
	if strings.TrimSpace(os.Getenv(evidenceVariable)) == "" {
		couldNotRun(t, "EVIDENCE_DIR is unset: name a directory outside the checkout for the answers, comparisons, facts, costs and controls")
	}
	builds := prepareBuilds(t, headBuild, incorporatedMainBuild, incorporatedMainRollbackBuild)
	requireIncorporatedMain(t, builds)
	run := newRolloutRun(t, builds, incorporatedMainBuild)
	driveRollout(t, run, graphRolloutPhases, graphRolloutMeasured, &graphTransactionGroup{})
}

// requireIncorporatedMain fails the run as one that could not run unless each incorporated main
// role's commit is an ancestor of the head's, and logs the roles' identities.
func requireIncorporatedMain(t *testing.T, builds *namedBuildRun) {
	t.Helper()
	head := builds.build(t, headBuild)
	incorporated := builds.build(t, incorporatedMainBuild)
	rollback := builds.build(t, incorporatedMainRollbackBuild)
	checkout := openCheckout(t)
	for _, build := range []*namedBuild{incorporated, rollback} {
		if _, err := checkout.read(nil, "merge-base", "--is-ancestor", build.Commit, head.Commit); err != nil {
			couldNotRun(t, fmt.Sprintf("%s=%s is no ancestor of %s=%s (%v): an incorporated main build is a commit the head holds",
				build.role.variable, build.Commit, headBuild.variable, head.Commit, err))
		}
	}
	t.Logf("the baseline and the reference run the incorporated main build, %s=%s (binary sha256 %s); the rollback runs %s=%s (binary sha256 %s, one artifact with the baseline: %t); the head is %s=%s",
		incorporated.role.variable, incorporated.Commit, incorporated.BinarySHA256, rollback.role.variable, rollback.Commit, rollback.BinarySHA256,
		rollback.SameBuildAs == incorporated.Role, headBuild.variable, head.Commit)
}

// graphTransactionGroup is the graph transaction protocol's case group: the value prefixes of the
// issues every phase reads ("main", "control", and "issue:<phase>" for each phase's own issue)
// and the value names of the asks it reads.
type graphTransactionGroup struct {
	issues []string
	asks   []string
}

func (g *graphTransactionGroup) name() string { return "graph-transaction" }

func (g *graphTransactionGroup) kase(name string, surfaces ...string) rolloutCase {
	return rolloutCase{group: g.name(), name: name, surfaces: surfaces}
}

// graphRolloutSpec is a spec holding the word anchored comments quote, a requirement, a decision
// with a reading and no author, and for each phase the lines that phase's person, session and race
// edit, each once.
func graphRolloutSpec(title string) string {
	var spec strings.Builder
	fmt.Fprintf(&spec, "# %s\n\nThe %s paragraph, which an anchored comment quotes.\n\n", title, graphRolloutWord)
	spec.WriteString(":::requirement{#r1}\nEvery answer stays the same across the rollout.\n:::\n\n")
	spec.WriteString("::::decision{#d1}\nKeep the graph close inert in this release.\n\n:::reading{#g1}\nThe agent reads the close as inert.\n:::\n::::\n")
	for _, phase := range graphRolloutPhases {
		for _, line := range []string{"line", "session line", "race line"} {
			fmt.Fprintf(&spec, "\nThe %s %s.\n", phase.name, line)
		}
	}
	return spec.String()
}

// seed writes, through the incorporated main build on both corpora, the two projects, the
// long-lived issue every phase edits, the controls' issue and comment, and the cost readings'
// issue.
func (g *graphTransactionGroup) seed(t *testing.T, r *rolloutRun) {
	t.Helper()
	kase := g.kase("seed", surfaceLedger, surfaceDeclaration)
	for _, project := range []struct{ key, name string }{
		{graphRolloutProject, "Graph transaction rollout"}, {graphCostProject, "Graph transaction cost readings"},
	} {
		r.exchange(t, kase, "the project "+project.key, func(*rolloutArm) rolloutRequest {
			return rolloutRequest{method: http.MethodPost, path: "/api/v1/projects", body: encodeJSON(t, map[string]string{"key": project.key, "name": project.name})}
		})
	}
	g.createIssue(t, r, kase, "main", graphRolloutProject, "The rollout's long-lived issue", graphRolloutSpec("The rollout's long-lived issue"))
	g.createIssue(t, r, kase, "control", graphRolloutProject, "The rollout's controls", graphControlSpec)
	g.issues = append(g.issues, "main", "control")
	chain, reference := r.exchange(t, kase, "the control comment", func(arm *rolloutArm) rolloutRequest {
		return rolloutRequest{method: http.MethodPost, path: "/api/v1/issues/" + arm.values["control:issue"] + "/comments", body: encodeJSON(t, map[string]string{"body": graphControlComment})}
	})
	registerValue(t, r, "control:comment", chain, reference, http.StatusCreated, "id")
	g.createIssue(t, r, kase, "cost", graphCostProject, "The cost readings' issue", graphCostSpec)
	for _, arm := range r.arms() {
		arm.values["cost:word"] = "even"
	}
}

// phase runs the group's cases in the phase the run is in: the reads of what the builds before
// wrote, the writes against the state the build before left, this build's own issue, edits,
// comments, ask and race, the reads of all of it, and the protocol's facts.
func (g *graphTransactionGroup) phase(t *testing.T, r *rolloutRun) {
	t.Helper()
	phase := r.phase.name
	mark := g.protocolMark(t, r)
	g.reads(t, r, "as the "+phase+" build starts")
	if r.previous.name != "" {
		g.conflicts(t, r)
	}
	g.createIssue(t, r, g.kase("issue create", surfaceDeclaration, surfaceLedger, surfaceWrapper),
		"issue:"+phase, graphRolloutProject, "The "+phase+" build's issue", graphRolloutSpec("The "+phase+" build's issue"))
	g.issues = append(g.issues, "issue:"+phase)
	g.edits(t, r)
	g.comments(t, r)
	g.ask(t, r)
	g.race(t, r)
	g.reads(t, r, "after the "+phase+" build wrote")
	g.protocolFacts(t, r, mark)
}

// createIssue creates the issue title of project with spec on both corpora, as the test's person,
// and keeps its key and its spec's id under name.
func (g *graphTransactionGroup) createIssue(t *testing.T, r *rolloutRun, kase rolloutCase, name, project, title, spec string) {
	t.Helper()
	chain, reference := r.exchange(t, kase, "the issue "+name, func(*rolloutArm) rolloutRequest {
		return rolloutRequest{method: http.MethodPost, path: "/api/v1/issues", body: encodeJSON(t, map[string]any{
			"project": project, "title": title, "spec": spec, "force": true,
		})}
	})
	registerValue(t, r, name+":issue", chain, reference, http.StatusCreated, "key")
	registerValue(t, r, name+":spec", chain, reference, http.StatusCreated, "primary_artifact_id")
}

// reads holds every read of the group's issues, documents, asks and search, when naming the
// moment.
func (g *graphTransactionGroup) reads(t *testing.T, r *rolloutRun, when string) {
	t.Helper()
	kase := g.kase("visibility", surfaceLedger, surfaceDeclaration, surfaceSavepoint)
	for _, issue := range g.issues {
		for _, read := range []struct{ what, suffix string }{
			{"the issue", ""}, {"its comments", "/comments"}, {"its asks", "/asks?state=all"}, {"its decisions", "/decisions"},
			{"its coverage", "/coverage"}, {"its results", "/results"},
		} {
			r.requireSameRead(t, kase, fmt.Sprintf("%s, %s of %s", when, read.what, issue), issuePath(issue, read.suffix))
		}
		g.documentReads(t, r, kase, when, issue)
	}
	for _, ask := range g.asks {
		r.requireSameRead(t, kase, fmt.Sprintf("%s, the ask %s", when, ask), func(arm *rolloutArm) string {
			return "/api/v1/asks/" + arm.values[ask]
		})
	}
	r.requireSameRead(t, g.kase("search", surfaceSavepoint), when+", the search for "+graphRolloutWord, func(*rolloutArm) string {
		return "/api/v1/search?q=" + graphRolloutWord
	})
}

// documentReads holds the text of issue's spec, each of its versions on /api/v1, with its blocks
// and on /api/v2, its versions' list and its change set from the first version to the last.
func (g *graphTransactionGroup) documentReads(t *testing.T, r *rolloutRun, kase rolloutCase, when, issue string) {
	t.Helper()
	spec := issue + ":spec"
	text, _ := r.requireSameRead(t, kase, fmt.Sprintf("%s, the text of %s's spec", when, issue), artifactPath(spec, "/text"))
	versions := documentVersion(text)
	for number := 1; number <= versions; number++ {
		for _, form := range []struct{ what, api, query string }{
			{"version %d of %s's spec", "/api/v1", ""},
			{"version %d of %s's spec with its blocks", "/api/v1", "?blocks=true"},
			{"version %d of %s's spec on /api/v2", "/api/v2", ""},
		} {
			r.requireSameRead(t, kase, when+", "+fmt.Sprintf(form.what, number, issue), func(arm *rolloutArm) string {
				return versionPath(form.api, arm.values[spec], number) + form.query
			})
		}
	}
	r.requireSameRead(t, kase, fmt.Sprintf("%s, the versions of %s's spec on /api/v2", when, issue), func(arm *rolloutArm) string {
		return "/api/v2/artifacts/" + arm.values[spec] + "/versions"
	})
	if versions > 1 {
		r.requireSameRead(t, kase, fmt.Sprintf("%s, the change set of %s's spec from version 1 to %d", when, issue, versions), func(arm *rolloutArm) string {
			return fmt.Sprintf("/api/v1/artifacts/%s/changes?from=1&to=%d", arm.values[spec], versions)
		})
	}
}

// conflicts sends, against what the build before this phase's wrote, an edit under the document
// token that build's edit made stale, two answers to its answered ask that replace no answer it
// holds, and a replacement of its answer that names that answer.
func (g *graphTransactionGroup) conflicts(t *testing.T, r *rolloutRun) {
	t.Helper()
	phase, previous := r.phase.name, r.previous.name
	kase := g.kase("conflicting writes", surfaceDeclaration, surfaceLedger)
	stale, staleReference := r.exchange(t, kase, "an edit of the long-lived spec under the token the "+previous+" build's edit made stale", func(arm *rolloutArm) rolloutRequest {
		return graphEdit(t, arm, "main:spec", "The "+phase+" line.", "The "+phase+" line, edited under a stale token.",
			"The "+phase+" build's stale edit", arm.values["token:"+previous], false)
	})
	r.requireConflict(t, kase, "the edit under a stale token", stale, staleReference)
	ask := "ask:" + previous
	closed, closedReference := r.exchange(t, kase, "an answer to the "+previous+" build's answered ask naming no answer it replaces", func(arm *rolloutArm) rolloutRequest {
		return graphAnswer(t, arm, ask, "Drop", nil)
	})
	r.requireConflict(t, kase, "the answer naming no answer it replaces", closed, closedReference)
	never := "2000-01-01T00:00:00Z"
	changed, changedReference := r.exchange(t, kase, "an answer to that ask naming an answer it never held", func(arm *rolloutArm) rolloutRequest {
		return graphAnswer(t, arm, ask, "Drop", &never)
	})
	r.requireConflict(t, kase, "the answer naming an answer the ask never held", changed, changedReference)
	replacement := g.kase("answer replacement", surfaceLedger, surfaceWrapper)
	current, currentReference := r.requireSameRead(t, replacement, "the "+previous+" build's ask before its answer is replaced", func(arm *rolloutArm) string {
		return "/api/v1/asks/" + arm.values[ask]
	})
	r.chain.values["at:"+previous] = answerField(t, current, "the answer of "+ask, "ask", "answer", "at")
	r.reference.values["at:"+previous] = answerField(t, currentReference, "the answer of "+ask, "ask", "answer", "at")
	r.exchange(t, replacement, "a person's replacement of the answer the "+previous+" build recorded", func(arm *rolloutArm) rolloutRequest {
		at := arm.values["at:"+previous]
		return graphAnswer(t, arm, ask, "Drop", &at)
	})
	r.requireSameRecipients(t, replacement, "ask.answered", ask)
}

// edits reads the long-lived spec's token, keeps it as this phase's, and sends a person's named
// edit under it and a session's named edit.
func (g *graphTransactionGroup) edits(t *testing.T, r *rolloutRun) {
	t.Helper()
	phase := r.phase.name
	named := g.kase("named edit", surfaceSavepoint, surfaceLedger)
	chain, reference := r.requireSameRead(t, named, "the long-lived spec's text before the "+phase+" build's edits", artifactPath("main:spec", "/text"))
	r.chain.values["token:"+phase] = answerField(t, chain, "the long-lived spec's text", "token")
	r.reference.values["token:"+phase] = answerField(t, reference, "the long-lived spec's text", "token")
	r.exchange(t, named, "a person's named edit of the long-lived spec under its document token", func(arm *rolloutArm) rolloutRequest {
		return graphEdit(t, arm, "main:spec", "The "+phase+" line.", "The "+phase+" line, edited by a person.",
			"The "+phase+" build's person edit", arm.values["token:"+phase], false)
	})
	r.exchange(t, g.kase("session edit", surfaceSavepoint, surfaceLedger), "a session's named edit of the long-lived spec", func(arm *rolloutArm) rolloutRequest {
		return graphEdit(t, arm, "main:spec", "The "+phase+" session line.", "The "+phase+" session line, edited by a session.",
			"The "+phase+" build's session edit", "", true)
	})
}

// comments writes a comment on the long-lived issue naming graphRolloutReached, holds its delivery
// attempts, its listener's sends and its outbox destinations, and writes two anchored comments:
// one on the long-lived spec's line this phase's person edited, one on this phase's own spec.
func (g *graphTransactionGroup) comments(t *testing.T, r *rolloutRun) {
	t.Helper()
	phase := r.phase.name
	mention := g.kase("mention", surfaceWrapper, surfaceLedger)
	marks := r.marks()
	chain, reference := r.exchange(t, mention, "a person's comment on the long-lived issue naming a session", func(arm *rolloutArm) rolloutRequest {
		return rolloutRequest{method: http.MethodPost, path: "/api/v1/issues/" + arm.values["main:issue"] + "/comments", body: encodeJSON(t, map[string]any{
			"body": "The " + phase + " build's mention.", "mentions": []map[string]string{{"target": "session:" + graphRolloutReached}},
		})}
	})
	key := "mention:" + phase
	registerValue(t, r, key, chain, reference, http.StatusCreated, "id")
	r.requireSameDeliveries(t, mention, key, marks)
	r.requireSameRecipients(t, mention, "comment.created", key)
	anchored := g.kase("anchored comment", surfaceDeclaration, surfaceLedger)
	for _, anchor := range []struct{ issue, quote string }{
		{"main", "The " + phase + " line, edited by a person."},
		{"issue:" + phase, "The " + graphRolloutWord + " paragraph"},
	} {
		r.exchange(t, anchored, fmt.Sprintf("a comment anchored to %q in %s's spec", anchor.quote, anchor.issue), func(arm *rolloutArm) rolloutRequest {
			return rolloutRequest{method: http.MethodPost, path: "/api/v1/issues/" + arm.values[anchor.issue+":issue"] + "/comments", body: encodeJSON(t, map[string]any{
				"body": "The " + phase + " build's anchored comment.", "anchor": map[string]string{"artifact": "spec", "quote": anchor.quote},
			})}
		})
	}
}

// ask opens an ask on this phase's issue as graphRolloutAsker, answers it as the test's person and
// holds the answer's outbox destinations.
func (g *graphTransactionGroup) ask(t *testing.T, r *rolloutRun) {
	t.Helper()
	phase := r.phase.name
	key := "ask:" + phase
	opened, openedReference := r.exchange(t, g.kase("ask open", surfaceLedger), "a session's ask on the "+phase+" build's issue", func(arm *rolloutArm) rolloutRequest {
		return graphOpenAsk(t, arm, "issue:"+phase+":issue", "Does the "+phase+" build keep every answer?")
	})
	registerValue(t, r, key, opened, openedReference, http.StatusCreated, "id")
	g.asks = append(g.asks, key)
	answer := g.kase("ask answer", surfaceLedger, surfaceWrapper)
	r.exchange(t, answer, "a person's answer to that ask", func(arm *rolloutArm) rolloutRequest {
		return graphAnswer(t, arm, key, "Keep", nil)
	})
	r.requireSameRecipients(t, answer, "ask.answered", key)
}

// race sends two edits of the long-lived spec at once under its one current token, on each
// corpus: one applies and the other is refused.
func (g *graphTransactionGroup) race(t *testing.T, r *rolloutRun) {
	t.Helper()
	phase := r.phase.name
	kase := g.kase("concurrent edits", surfaceDeclaration, surfaceLedger)
	chain, reference := r.requireSameRead(t, kase, "the long-lived spec's text before the "+phase+" build's race", artifactPath("main:spec", "/text"))
	tokens := map[*rolloutArm]string{
		r.chain:     answerField(t, chain, "the long-lived spec's text", "token"),
		r.reference: answerField(t, reference, "the long-lived spec's text", "token"),
	}
	answers := r.requireSameRace(t, kase, "two edits of the long-lived spec under one document token", func(arm *rolloutArm) [2]rolloutRequest {
		edit := graphEdit(t, arm, "main:spec", "The "+phase+" race line.", "The "+phase+" race line, won once.", "The "+phase+" build's race", tokens[arm], false)
		return [2]rolloutRequest{edit, edit}
	})
	for _, arm := range r.arms() {
		pair := answers[arm]
		r.requireFact(t, kase, "the "+arm.name+" corpus applied one of the two edits and refused the other 409",
			pair[0].status == http.StatusOK && pair[1].status == http.StatusConflict, answerSummary(pair[0])+" and "+answerSummary(pair[1]))
	}
}

// graphProtocolMark is where the chain's graph protocol stood as a phase began: the database's
// clock, whether its tables are there and how many identities they hold.
type graphProtocolMark struct {
	at         time.Time
	tables     bool
	identities int
}

// protocolMark reads where the chain's protocol stands, and requires the schema each phase serves:
// one schema on both corpora with no protocol table at the baseline, the head's migrations forward
// of it at the upgrade, and the schema the build before left at the rollback and the reupgrade.
func (g *graphTransactionGroup) protocolMark(t *testing.T, r *rolloutRun) graphProtocolMark {
	t.Helper()
	kase := g.kase("protocol state", surfaceWrapper, surfaceLedger)
	var mark graphProtocolMark
	r.chain.scan(t, "read the database's clock and whether the graph protocol's tables are there",
		`select clock_timestamp(), to_regclass('public.graph_transactions') is not null`, nil, &mark.at, &mark.tables)
	if mark.tables {
		r.chain.scan(t, "count the graph identities", `select count(*)::int from graph_transactions`, nil, &mark.identities)
	}
	current := r.schemaOf(r.phase.name, r.chain)
	describe := func(schema rolloutSchema) string {
		return fmt.Sprintf("%d migration(s) to %s, graph protocol tables %t", schema.MigrationsApplied, schema.NewestMigration, schema.GraphTables)
	}
	switch r.phase.name {
	case "baseline":
		reference := r.schemaOf(r.phase.name, r.reference)
		r.requireFact(t, kase, "both corpora start at one schema, which holds no graph protocol table",
			current.MigrationsApplied == reference.MigrationsApplied && current.NewestMigration == reference.NewestMigration && !current.GraphTables,
			"chain "+describe(current)+"; reference "+describe(reference))
	case "upgrade":
		baseline := r.schemaOf("baseline", r.chain)
		r.requireFact(t, kase, "the head migrated the incorporated main's schema forward to the graph protocol's tables",
			current.GraphTables && current.MigrationsApplied > baseline.MigrationsApplied, "baseline "+describe(baseline)+"; head "+describe(current))
	default:
		before := r.schemaOf(r.previous.name, r.chain)
		r.requireFact(t, kase, "the "+r.phase.role.name+" build serves the schema the "+r.previous.role.name+" build left",
			current.GraphTables && current.MigrationsApplied == before.MigrationsApplied && current.NewestMigration == before.NewestMigration,
			r.previous.name+" "+describe(before)+"; "+r.phase.name+" "+describe(current))
	}
	return mark
}

// protocolFacts requires what the chain's protocol records of the phase: no table where the phase
// began with none; a graph identity for the person's and for the session's document writes, each
// at protocol 0, where the head serves; no identity where the rollback build serves; and, wherever
// the tables are there, the arrival of the serving process's registration and protocol 0 on its
// row.
func (g *graphTransactionGroup) protocolFacts(t *testing.T, r *rolloutRun, mark graphProtocolMark) {
	t.Helper()
	kase := g.kase("protocol state", surfaceWrapper, surfaceLedger)
	switch {
	case !mark.tables:
		var tables bool
		r.chain.scan(t, "read whether the graph protocol's tables are there", `select to_regclass('public.graph_transactions') is not null`, nil, &tables)
		r.requireFact(t, kase, "the "+r.phase.role.name+" build wrote no graph protocol table", !tables, fmt.Sprintf("graph_transactions there: %t", tables))
		return
	case r.phase.role == headBuild:
		var person, session, raised int
		r.chain.scan(t, "count the graph identities opened in this phase", `
			select (count(*) filter (where writer_kind = 'person' and person_id = $2))::int,
				(count(*) filter (where writer_kind = 'session' and session_id = $3))::int,
				(count(*) filter (where protocol <> 0))::int
			from graph_transactions where opened_at >= $1`, []any{mark.at, dispatchTestLogin, graphRolloutAsker}, &person, &session, &raised)
		r.requireFact(t, kase, "the head opened a graph identity whose writer is the person for the person's document writes", person > 0, fmt.Sprintf("%d identity(ies)", person))
		r.requireFact(t, kase, "the head opened a graph identity whose writer is the session for the session's document writes", session > 0, fmt.Sprintf("%d identity(ies)", session))
		r.requireFact(t, kase, "every graph identity opened in this phase records protocol 0", raised == 0, fmt.Sprintf("%d at another protocol", raised))
	default:
		var identities int
		r.chain.scan(t, "count the graph identities", `select count(*)::int from graph_transactions`, nil, &identities)
		r.requireFact(t, kase, "the "+r.phase.role.name+" build opened no graph identity", identities == mark.identities,
			fmt.Sprintf("%d identity(ies) as it started, %d after its writes", mark.identities, identities))
	}
	instance := r.chain.registration("instance")
	var arrived bool
	var protocol int
	r.chain.scan(t, "read the serving process's arrival and advertised protocol", `
		select exists (select 1 from graph_legacy_arrivals where kind = 'process' and id = $1),
			coalesce((select graph_transaction_protocol from server_processes where instance::text = $1), -1)`,
		[]any{instance}, &arrived, &protocol)
	r.requireFact(t, kase, "the serving process's registration recorded its arrival", arrived, "instance "+instance)
	r.requireFact(t, kase, "the serving process advertises graph protocol 0", protocol == 0, fmt.Sprintf("instance %s advertises %d", instance, protocol))
}

// costPaths are the writes whose transaction the protocol wraps, each the head's against the
// incorporated main's on the cost readings' issue, and the search, whose meaning statement reads
// behind a savepoint.
func (g *graphTransactionGroup) costPaths() []rolloutCostPath {
	return []rolloutCostPath{
		{name: "comment create", readings: costWriteRuns, want: http.StatusCreated, request: func(t *testing.T, arm *rolloutArm) rolloutRequest {
			arm.costCount++
			return rolloutRequest{method: http.MethodPost, path: "/api/v1/issues/" + arm.values["cost:issue"] + "/comments",
				body: encodeJSON(t, map[string]string{"body": fmt.Sprintf("Cost comment %d.", arm.costCount)})}
		}},
		{name: "named edit", readings: costWriteRuns, want: http.StatusOK, request: func(t *testing.T, arm *rolloutArm) rolloutRequest {
			arm.costCount++
			word, next := arm.values["cost:word"], "odd"
			if word == "odd" {
				next = "even"
			}
			arm.values["cost:word"] = next
			return graphEdit(t, arm, "cost:spec", "The cost word is "+word+".", "The cost word is "+next+".", fmt.Sprintf("Cost edit %d", arm.costCount), "", false)
		}},
		{name: "ask answer", readings: costWriteRuns, want: http.StatusOK, request: func(t *testing.T, arm *rolloutArm) rolloutRequest {
			arm.costCount++
			opening := graphOpenAsk(t, arm, "cost:issue", fmt.Sprintf("Cost question %d?", arm.costCount))
			opened := arm.serving.process.send(t, opening.method, opening.path, opening.body, opening.header)
			if opened.status != http.StatusCreated {
				t.Fatalf("the %s corpus: open the cost reading's ask: %s", arm.name, opened)
			}
			arm.values["cost:ask"] = answerField(t, opened, "the cost reading's ask", "id")
			return graphAnswer(t, arm, "cost:ask", "Keep", nil)
		}},
		{name: "issue create", readings: costWriteRuns, want: http.StatusCreated, request: func(t *testing.T, arm *rolloutArm) rolloutRequest {
			arm.costCount++
			return rolloutRequest{method: http.MethodPost, path: "/api/v1/issues", body: encodeJSON(t, map[string]any{
				"project": graphCostProject, "title": fmt.Sprintf("Cost issue %d", arm.costCount), "spec": graphCostIssueSpec, "force": true,
			})}
		}},
		{name: "search", readings: costReadReadings, want: http.StatusOK, request: func(*testing.T, *rolloutArm) rolloutRequest {
			return rolloutRequest{method: http.MethodGet, path: "/api/v1/search?q=" + graphRolloutWord}
		}},
	}
}

// costPath is the cost path name.
func (g *graphTransactionGroup) costPath(t *testing.T, name string) rolloutCostPath {
	t.Helper()
	for _, path := range g.costPaths() {
		if path.name == name {
			return path
		}
	}
	t.Fatalf("the group reads no cost path %q", name)
	return rolloutCostPath{}
}

// controls breaks each comparison of the group once, in the last phase, and requires it to fail:
//
//   - response value: the chain's answer of the controls' comments, with the control comment's body
//     changed, against the reference's (the response comparison);
//   - identifier swap: the chain's answer of the long-lived issue's comments with two comments'
//     ids swapped (the pairing of identifiers);
//   - refusal removed: the chain's edit under its current token against the reference's under a
//     stale one (the refusal comparison);
//   - visibility lost: the control comment deleted on the chain alone (the visibility comparison);
//   - recipient lost: a mention while the chain's listener knows no session (the delivery
//     comparison);
//   - graph open refused: the chain's database refusing every graph identity as the open refuses
//     one inside a savepoint, GX004, during a named edit (the savepoint boundary's and the
//     ledger's write comparison, through the head's real write);
//   - repeated full graph scan: the chain's database scanning graph_tuples 5,000 times on each
//     event insert during a cost reading (the cost bounds, through real readings);
//   - search slowed: the recorded search readings of the chain tripled (the latency bound's rule).
func (g *graphTransactionGroup) controls(t *testing.T, r *rolloutRun) {
	t.Helper()
	group := g.name()
	r.control(t, group, "response value", "the chain's answer of the controls' comments with the control comment's body changed", func() (bool, string) {
		chain, reference := r.readOnce(t, issuePath("control", "/comments"))
		unbroken := r.controlDifferences(chain, reference)
		broken := chain
		broken.body = bytes.Replace(chain.body, []byte(graphControlComment), []byte(graphControlComment+" Changed."), 1)
		differences := r.controlDifferences(broken, reference)
		named := slices.ContainsFunc(differences, func(difference string) bool { return strings.Contains(difference, ".body") })
		return len(unbroken) == 0 && !bytes.Equal(broken.body, chain.body) && named, fmt.Sprintf("unbroken: %q; broken: %q", unbroken, differences)
	})
	r.control(t, group, "identifier swap", "the chain's answer of the long-lived issue's comments with its first two comments' ids swapped", func() (bool, string) {
		chain, reference := r.readOnce(t, issuePath("main", "/comments"))
		unbroken := r.controlDifferences(chain, reference)
		tree, ok := decodeAnswer(chain.body)
		comments, isList := tree.([]any)
		if !ok || !isList || len(comments) < 2 {
			return false, "the long-lived issue holds fewer than two comments to swap: " + chain.String()
		}
		first, firstOK := comments[0].(map[string]any)
		second, secondOK := comments[1].(map[string]any)
		if !firstOK || !secondOK {
			return false, "the long-lived issue's comments are no objects: " + chain.String()
		}
		first["id"], second["id"] = second["id"], first["id"]
		broken := chain
		broken.body = []byte(encodeJSON(t, comments))
		differences := r.controlDifferences(broken, reference)
		return len(unbroken) == 0 && len(differences) > 0, fmt.Sprintf("unbroken: %q; broken: %q", unbroken, differences)
	})
	r.control(t, group, "refusal removed", "the chain's edit of the long-lived spec under its current token where the reference's names the token the baseline's edit made stale", func() (bool, string) {
		current, _ := r.readOnce(t, artifactPath("main:spec", "/text"))
		token := answerField(t, current, "the long-lived spec's text", "token")
		line := "The " + r.phase.name + " race line, won once."
		chain, reference := r.sendOnce(t, func(arm *rolloutArm) rolloutRequest {
			used := arm.values["token:baseline"]
			if arm == r.chain {
				used = token
			}
			return graphEdit(t, arm, "main:spec", line, strings.TrimSuffix(line, ".")+" in a control.", "The refusal control's edit", used, false)
		})
		differences := r.controlDifferences(chain, reference)
		named := slices.ContainsFunc(differences, func(difference string) bool { return strings.HasPrefix(difference, "status:") })
		return chain.status == http.StatusOK && reference.status == http.StatusConflict && named,
			fmt.Sprintf("chain %s, reference %s: %q", answerSummary(chain), answerSummary(reference), differences)
	})
	r.control(t, group, "visibility lost", "the control comment deleted on the chain alone", func() (bool, string) {
		deleted := r.chain.serving.send(t, http.MethodDelete, "/api/v1/comments/"+r.chain.values["control:comment"], "", asUser(dispatchTestLogin))
		if deleted.status/100 != 2 {
			return false, "the chain refused the control comment's delete: " + deleted.String()
		}
		chain, reference := r.readOnce(t, issuePath("control", "/comments"))
		differences := r.controlDifferences(chain, reference)
		return len(differences) > 0, fmt.Sprintf("%q", differences)
	})
	r.control(t, group, "recipient lost", "a mention on the controls' issue while the chain's listener knows no session", func() (bool, string) {
		r.chain.listener.setClosed(true)
		defer r.chain.listener.setClosed(false)
		marks := r.marks()
		chain, reference := r.sendOnce(t, func(arm *rolloutArm) rolloutRequest {
			return rolloutRequest{method: http.MethodPost, path: "/api/v1/issues/" + arm.values["control:issue"] + "/comments", body: encodeJSON(t, map[string]any{
				"body": "The recipient control's mention.", "mentions": []map[string]string{{"target": "session:" + graphRolloutReached}},
			})}
		})
		if chain.status != http.StatusCreated || reference.status != http.StatusCreated {
			differences := r.controlDifferences(chain, reference)
			return len(differences) > 0, fmt.Sprintf("the mention answered chain %s, reference %s: %q", answerSummary(chain), answerSummary(reference), differences)
		}
		referenceAttempts, referenceErr := r.reference.deliveries(t, answerField(t, reference, "the recipient control's mention", "id"), true)
		if referenceErr != nil {
			return false, referenceErr.Error()
		}
		chainAttempts, chainErr := r.chain.deliveries(t, answerField(t, chain, "the recipient control's mention", "id"), false)
		if chainErr != nil {
			return true, fmt.Sprintf("the reference settled %q, and %v", referenceAttempts, chainErr)
		}
		chainSends, referenceSends := r.chain.listener.since(marks[r.chain]), r.reference.listener.since(marks[r.reference])
		lost := !slices.Equal(chainAttempts, referenceAttempts) || !slices.Equal(chainSends, referenceSends)
		return lost, fmt.Sprintf("attempts: chain %q, reference %q; sends: chain %q, reference %q", chainAttempts, referenceAttempts, chainSends, referenceSends)
	})
	r.control(t, group, "graph open refused", "the chain's database refusing every graph identity, as the open refuses one inside a savepoint (GX004), during a named edit", func() (bool, string) {
		r.chain.exec(t, "install the control's refusal of every graph identity", `
			create function public.rollout_control_refuse_open() returns trigger language plpgsql as $$
			begin
				raise exception using errcode = 'GX004', message = 'graph transaction cannot open inside a savepoint';
			end $$`)
		r.chain.exec(t, "install the control's refusal of every graph identity",
			`create trigger rollout_control_refuse_open before insert on public.graph_transactions for each row execute function public.rollout_control_refuse_open()`)
		defer func() {
			r.chain.exec(t, "remove the control's refusal of every graph identity", `drop trigger rollout_control_refuse_open on public.graph_transactions`)
			r.chain.exec(t, "remove the control's refusal of every graph identity", `drop function public.rollout_control_refuse_open()`)
		}()
		chain, reference := r.sendOnce(t, func(arm *rolloutArm) rolloutRequest {
			return graphEdit(t, arm, "control:spec", "The control savepoint line.", "The control savepoint line, edited.", "The open control's edit", "", false)
		})
		differences := r.controlDifferences(chain, reference)
		return chain.status/100 != 2 && reference.status == http.StatusOK && len(differences) > 0,
			fmt.Sprintf("chain %s, reference %s: %q", answerSummary(chain), answerSummary(reference), differences)
	})
	r.control(t, group, "repeated full graph scan", "the chain's database reading graph_tuples whole 5,000 times on each event insert, during a cost reading of the comment create", func() (bool, string) {
		r.chain.exec(t, "install the control's scan", `
			create function public.rollout_control_scan() returns trigger language plpgsql as $$
			begin
				for i in 1..5000 loop
					perform count(*) from public.graph_tuples;
				end loop;
				return null;
			end $$`)
		r.chain.exec(t, "install the control's scan",
			`create trigger rollout_control_scan after insert on public.events for each row execute function public.rollout_control_scan()`)
		defer func() {
			r.chain.exec(t, "remove the control's scan", `drop trigger rollout_control_scan on public.events`)
			r.chain.exec(t, "remove the control's scan", `drop function public.rollout_control_scan()`)
		}()
		path := g.costPath(t, "comment create")
		path.readings = 5
		result := r.measure(t, path, 1)
		return len(result.Breaches) > 0, fmt.Sprintf("p50 %.1f ms against %.1f ms, database %.2f ms against %.2f ms: %q",
			result.ChainP50, result.ReferenceP50, result.ChainDB, result.ReferenceDB, result.Breaches)
	})
	r.control(t, group, "search slowed", "the chain's recorded search readings tripled", func() (bool, string) {
		for _, result := range slices.Backward(r.costs) {
			if result.Path != "search" {
				continue
			}
			slower := make([]time.Duration, len(result.chain.p50s))
			for index, p50 := range result.chain.p50s {
				slower[index] = 3 * p50
			}
			breaches := rolloutCostBreaches(medianDuration(slower), medianDuration(result.against.p50s),
				medianDuration(result.chain.databases), medianDuration(result.against.databases))
			return len(breaches) > 0, fmt.Sprintf("%s's search: %q", result.Phase, breaches)
		}
		return false, "no search cost reading was recorded"
	})
}

// issuePath is the path of the issue the corpus holds under prefix, with suffix.
func issuePath(prefix, suffix string) func(arm *rolloutArm) string {
	return func(arm *rolloutArm) string { return "/api/v1/issues/" + arm.values[prefix+":issue"] + suffix }
}

// artifactPath is the path of the document the corpus holds under key, with suffix.
func artifactPath(key, suffix string) func(arm *rolloutArm) string {
	return func(arm *rolloutArm) string { return "/api/v1/artifacts/" + arm.values[key] + suffix }
}

// graphEdit is a named edit of the document arm holds under spec replacing find with with, under
// the document token token where it names one, as graphRolloutAsker on the agent bearer where
// asSession, and as the test's person otherwise.
func graphEdit(t *testing.T, arm *rolloutArm, spec, find, with, summary, token string, asSession bool) rolloutRequest {
	t.Helper()
	body := map[string]any{"ops": []map[string]string{{"op": "replace", "find": find, "with": with}}, "summary": summary}
	if token != "" {
		body["precondition"] = map[string]string{"document": token}
	}
	request := rolloutRequest{method: http.MethodPost, path: "/api/v1/artifacts/" + arm.values[spec] + "/edits"}
	if asSession {
		body["actor"] = map[string]string{"kind": "session", "id": graphRolloutAsker}
		request.header = graphSessionHeader()
	}
	request.body = encodeJSON(t, body)
	return request
}

// graphOpenAsk opens question, with the options Keep and Drop, on the issue arm holds under issue,
// as graphRolloutAsker on the agent bearer.
func graphOpenAsk(t *testing.T, arm *rolloutArm, issue, question string) rolloutRequest {
	t.Helper()
	return rolloutRequest{method: http.MethodPost, path: "/api/v1/issues/" + arm.values[issue] + "/asks", header: graphSessionHeader(), body: encodeJSON(t, map[string]any{
		"question": question, "options": []map[string]string{{"label": "Keep"}, {"label": "Drop"}},
		"actor": map[string]string{"kind": "session", "id": graphRolloutAsker},
	})}
}

// graphAnswer is the test's person's answer selecting selected on the ask arm holds under ask,
// replacing the answer at replaces where it names one.
func graphAnswer(t *testing.T, arm *rolloutArm, ask, selected string, replaces *string) rolloutRequest {
	t.Helper()
	body := map[string]any{"selected": []string{selected}, "text": selected + " every answer.", "expected_edited_at": nil}
	if replaces != nil {
		body["expected_answer_at"] = *replaces
	}
	return rolloutRequest{method: http.MethodPost, path: "/api/v1/asks/" + arm.values[ask] + "/answer", body: encodeJSON(t, body)}
}

// graphSessionHeader is the shared agent bearer, which writes as the session its body names.
func graphSessionHeader() http.Header {
	return http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}}
}

// registerValue keeps, under name, the member path names in each corpus's answer, which must have
// answered want: the cases that read it cannot go on otherwise.
func registerValue(t *testing.T, r *rolloutRun, name string, chain, reference httpAnswer, want int, path ...string) {
	t.Helper()
	for _, side := range []struct {
		arm    *rolloutArm
		answer httpAnswer
	}{{r.chain, chain}, {r.reference, reference}} {
		if side.answer.status != want {
			t.Fatalf("%s: the %s corpus answered %s for %s, want %d: the cases that read it cannot go on", r.phase.name, side.arm.name, side.answer, name, want)
		}
		side.arm.values[name] = answerField(t, side.answer, name, path...)
	}
}

// answerField is the string or number at path in answer's JSON body, as text.
func answerField(t *testing.T, answer httpAnswer, what string, path ...string) string {
	t.Helper()
	value, ok := decodeAnswer(answer.body)
	if !ok {
		t.Fatalf("%s: the answer is no JSON: %s", what, answer)
	}
	for _, key := range path {
		object, isObject := value.(map[string]any)
		if !isObject {
			t.Fatalf("%s: the answer holds no %s: %s", what, strings.Join(path, "."), answer)
		}
		value = object[key]
	}
	switch v := value.(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	}
	t.Fatalf("%s: the answer holds no text or number at %s: %s", what, strings.Join(path, "."), answer)
	return ""
}

// documentVersion is the version a document's text answer names, 0 where it names none.
func documentVersion(answer httpAnswer) int {
	var text struct {
		Version *int `json:"version"`
	}
	if err := json.Unmarshal(answer.body, &text); err != nil || text.Version == nil {
		return 0
	}
	return *text.Version
}
