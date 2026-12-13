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
// must preload pg_stat_statements, and LEGION_READ_COST_SCALE must be unset: the cost stage reads
// the parent read-cost check's shapes at their stated sizes. From packages/envoy:
//
//	export HEAD_SHA=$(git rev-parse HEAD) INCORPORATED_MAIN_SHA=<full id> INCORPORATED_MAIN_ROLLBACK_SHA=<full id>
//	build() { source=$(mktemp -d) && git -C ../.. archive "$1" | tar -x -C "$source" && (cd "$source/packages/envoy" && go build -ldflags "-X main.buildCommit=$1" -o "$2" ./cmd/dispatch); }
//	build "$INCORPORATED_MAIN_SHA" "$TMPDIR/incorporated-main-dispatch"
//	[ "$INCORPORATED_MAIN_ROLLBACK_SHA" = "$INCORPORATED_MAIN_SHA" ] || build "$INCORPORATED_MAIN_ROLLBACK_SHA" "$TMPDIR/incorporated-main-rollback-dispatch"
//	test=TestGraphTransactionWritesAnswerAsTheIncorporatedMainBuildAcrossRollback log="$TMPDIR/$test.log"
//	(
//		set -o pipefail
//		DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" EVIDENCE_DIR="$TMPDIR/evidence" go test -tags basebuild -timeout 180m ./cmd/dispatch -run "^$test\$" -count=1 -v 2>&1 | tee "$log" &&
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
//     its replacement (the outbox's destinations), and each process's registration (its arrival,
//     and protocol 0 advertised);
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
//
// Cost is read on the harness's matched stage, not on the chain (costs): the head and the
// incorporated main build each serve a database of their own, JIT off, holding the three shapes of
// the parent read-cost check that both builds write (seedPredicateCost) and the cost readings'
// issue, written by the same requests through each build's API. Each read is measured in
// rolloutR22Runs series of its own on each side, with the parent's sampling (costInterleaved):
//
//   - the search, the issue read and the coverage read, which R22 lists (c-read-cost's reads, the
//     issue read also among the reads R32 moves), are held to R22's rule against the same read on
//     the incorporated main, at costReadReadings readings to a series (graphCostListedReads);
//   - every other read the visibility cases make is measured and reported with no numeric rule, at
//     costWriteRuns readings to a series: it owes R22's "no read gets slower", and a head slower
//     than its old side is reported as an unresolved finding, never as a pass;
//   - the comment create, the named edit, the ask answer and the issue create are measured after the
//     reads and reported with no numeric rule, R22 bounding reads alone.
//
// The structural bounds these surfaces meet stay in their own modes and placements, each recorded
// with whether this run holds it (costBounds), and so does the background-scan control this group
// does not reach (costControls).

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

// graphRolloutPhases are the chain's four lifecycles.
var graphRolloutPhases = []rolloutPhase{
	{name: "baseline", role: incorporatedMainBuild},
	{name: "upgrade", role: headBuild},
	{name: "rollback", role: incorporatedMainRollbackBuild},
	{name: "reupgrade", role: headBuild},
}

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
	driveRollout(t, run, graphRolloutPhases, headBuild, &graphTransactionGroup{})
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

// seed writes, through the incorporated main build on both corpora, the project, the long-lived
// issue every phase edits, and the controls' issue and comment.
func (g *graphTransactionGroup) seed(t *testing.T, r *rolloutRun) {
	t.Helper()
	kase := g.kase("seed", surfaceLedger, surfaceDeclaration)
	r.exchange(t, kase, "the project "+graphRolloutProject, func(*rolloutArm) rolloutRequest {
		return rolloutRequest{method: http.MethodPost, path: "/api/v1/projects", body: encodeJSON(t, map[string]string{"key": graphRolloutProject, "name": "Graph transaction rollout"})}
	})
	g.createIssue(t, r, kase, "main", graphRolloutProject, "The rollout's long-lived issue", graphRolloutSpec("The rollout's long-lived issue"))
	g.createIssue(t, r, kase, "control", graphRolloutProject, "The rollout's controls", graphControlSpec)
	g.issues = append(g.issues, "main", "control")
	chain, reference := r.exchange(t, kase, "the control comment", func(arm *rolloutArm) rolloutRequest {
		return rolloutRequest{method: http.MethodPost, path: "/api/v1/issues/" + arm.values["control:issue"] + "/comments", body: encodeJSON(t, map[string]string{"body": graphControlComment})}
	})
	registerValue(t, r, "control:comment", chain, reference, http.StatusCreated, "id")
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
		return graphEdit(t, arm.values, "main:spec", "The "+phase+" line.", "The "+phase+" line, edited under a stale token.",
			"The "+phase+" build's stale edit", arm.values["token:"+previous], false)
	})
	r.requireConflict(t, kase, "the edit under a stale token", stale, staleReference)
	ask := "ask:" + previous
	closed, closedReference := r.exchange(t, kase, "an answer to the "+previous+" build's answered ask naming no answer it replaces", func(arm *rolloutArm) rolloutRequest {
		return graphAnswer(t, arm.values, ask, "Drop", nil)
	})
	r.requireConflict(t, kase, "the answer naming no answer it replaces", closed, closedReference)
	never := "2000-01-01T00:00:00Z"
	changed, changedReference := r.exchange(t, kase, "an answer to that ask naming an answer it never held", func(arm *rolloutArm) rolloutRequest {
		return graphAnswer(t, arm.values, ask, "Drop", &never)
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
		return graphAnswer(t, arm.values, ask, "Drop", &at)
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
		return graphEdit(t, arm.values, "main:spec", "The "+phase+" line.", "The "+phase+" line, edited by a person.",
			"The "+phase+" build's person edit", arm.values["token:"+phase], false)
	})
	r.exchange(t, g.kase("session edit", surfaceSavepoint, surfaceLedger), "a session's named edit of the long-lived spec", func(arm *rolloutArm) rolloutRequest {
		return graphEdit(t, arm.values, "main:spec", "The "+phase+" session line.", "The "+phase+" session line, edited by a session.",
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
		return graphOpenAsk(t, arm.values, "issue:"+phase+":issue", "Does the "+phase+" build keep every answer?")
	})
	registerValue(t, r, key, opened, openedReference, http.StatusCreated, "id")
	g.asks = append(g.asks, key)
	answer := g.kase("ask answer", surfaceLedger, surfaceWrapper)
	r.exchange(t, answer, "a person's answer to that ask", func(arm *rolloutArm) rolloutRequest {
		return graphAnswer(t, arm.values, key, "Keep", nil)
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
		edit := graphEdit(t, arm.values, "main:spec", "The "+phase+" race line.", "The "+phase+" race line, won once.", "The "+phase+" build's race", tokens[arm], false)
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

// The names, in the parent read-cost check (predicateCostReads), of the issue read and the search.
const (
	graphCostIssueRead  = "the backlink counts (GET /api/v1/issues/{key})"
	graphCostSearchRead = "search (GET /api/v1/search)"
)

// graphCostListedReads are the reads of the visibility cases that R22 lists, by their names in the
// parent read-cost check, each with the rule R22 gives its family, at costReadReadings readings to
// a series. The issue read is both among c-read-cost's reads and among the reads R32 moves, whose
// rules are one rule.
var graphCostListedReads = map[string]rolloutReadRule{
	graphCostSearchRead: {
		family: "R22: c-read-cost (search)", samples: costReadReadings, p50: true, p90: true, database: true,
	},
	graphCostIssueRead: {
		family:  "R22: c-read-cost (the backlink counts) and the reads R32 moves (GET /api/v1/issues/{key})",
		samples: costReadReadings, p50: true, p90: true, database: true,
	},
	"the coverage read (GET /api/v1/issues/{key}/coverage)": {
		family: "R22: c-read-cost (the coverage read)", samples: costReadReadings, p50: true, p50Free: rolloutR22CoverageFree, p90: true, database: true,
	},
}

// graphCostUnlisted is the rule of every other read the visibility cases make: R22's "no read gets
// slower", which sets no numeric rule.
var graphCostUnlisted = rolloutReadRule{family: "R22: no read gets slower (not listed, no numeric rule)", samples: costWriteRuns}

// graphCostShapeReads are the unlisted reads of the visibility cases, read over each shape.
var graphCostShapeReads = []struct {
	name string
	path func(shape *predicateCostShape) string
}{
	{"the issue's comments (GET /api/v1/issues/{key}/comments)", func(shape *predicateCostShape) string {
		return "/api/v1/issues/" + shape.issue + "/comments"
	}},
	{"the issue's asks (GET /api/v1/issues/{key}/asks?state=all)", func(shape *predicateCostShape) string {
		return "/api/v1/issues/" + shape.issue + "/asks?state=all"
	}},
	{"the issue's decisions (GET /api/v1/issues/{key}/decisions)", func(shape *predicateCostShape) string {
		return "/api/v1/issues/" + shape.issue + "/decisions"
	}},
	{"the issue's results (GET /api/v1/issues/{key}/results)", func(shape *predicateCostShape) string {
		return "/api/v1/issues/" + shape.issue + "/results"
	}},
	{"the document's text (GET /api/v1/artifacts/{id}/text)", func(shape *predicateCostShape) string {
		return "/api/v1/artifacts/" + shape.document + "/text"
	}},
	{"the document's version 1 (GET /api/v1/artifacts/{id}/versions/1)", func(shape *predicateCostShape) string {
		return versionPath("/api/v1", shape.document, 1)
	}},
	{"the document's version 1 with its blocks (GET /api/v1/artifacts/{id}/versions/1?blocks=true)", func(shape *predicateCostShape) string {
		return versionPath("/api/v1", shape.document, 1) + "?blocks=true"
	}},
	{"the document's version 1 on /api/v2 (GET /api/v2/artifacts/{id}/versions/1)", func(shape *predicateCostShape) string {
		return versionPath("/api/v2", shape.document, 1)
	}},
	{"the document's versions on /api/v2 (GET /api/v2/artifacts/{id}/versions)", func(shape *predicateCostShape) string {
		return "/api/v2/artifacts/" + shape.document + "/versions"
	}},
}

// graphCostDeclaredTables are the tables whose counts declare the stage's logical state, equal on
// both builds before the readings and after the writes; graphCostRecordedTables are counted and
// logged, since each build's own code writes them.
var (
	graphCostDeclaredTables = []string{"issues", "comments", "artifacts", "asks"}
	graphCostRecordedTables = []string{"artifact_versions", "document_blocks", "block_refs", "graph_nodes", "graph_tuples"}
)

// costs reads the group's cost on the matched stage. Both builds' databases are seeded by the same
// requests through each build's own API: the parent read-cost check's three shapes, at their stated
// sizes (seedPredicateCost), and the cost readings' issue (seedCost); each is indexed, vacuumed and
// analysed, and its shapes held to their statements (settlePredicateCost). With the block index's
// lease held on both, each read is measured and judged under its rule, then each write is measured
// and reported. The stage's controls and the group's structural bounds follow.
func (g *graphTransactionGroup) costs(t *testing.T, stage *rolloutCostStage) {
	t.Helper()
	sizes := predicateCostSizesOf(t)
	if sizes.scale != 1 {
		couldNotRun(t, fmt.Sprintf("%s=%g: the cost stage reads the parent read-cost check's shapes at their stated sizes; unset it", predicateCostScaleEnv, sizes.scale))
	}
	kase := g.kase("matched corpora", surfaceWrapper, surfaceLedger)
	shapes := map[*costArm][]*predicateCostShape{}
	for _, arm := range stage.arms() {
		shapes[arm] = seedPredicateCost(t, arm, sizes)
		g.seedCost(t, stage, arm)
	}
	for _, arm := range stage.arms() {
		costBlockIndexDrained(t, arm, predicateCostIndexWait)
		arm.vacuumAnalyze(t)
		settlePredicateCost(t, arm, shapes[arm])
	}
	stage.requireEqualCorpora(t, kase, "before the readings", graphCostDeclaredTables, graphCostRecordedTables)
	for _, arm := range stage.arms() {
		defer costHoldBlockIndex(t, arm)()
	}
	reads := g.costReads(t, stage, shapes)
	measured := make([]rolloutCost, 0, len(reads))
	for _, read := range reads {
		measured = append(measured, stage.recordCost(t, stage.measureRead(t, read, "read")))
	}
	for _, write := range g.costWrites(stage) {
		stage.recordCost(t, stage.measureWrite(t, write))
	}
	stage.requireEqualCorpora(t, kase, "after the writes", graphCostDeclaredTables, graphCostRecordedTables)
	g.costControls(t, stage, reads, measured)
	g.costBounds(t, stage.run)
}

// seedCost writes the cost readings' issue on arm through its own API, the same requests on each
// build: its project, the issue with its spec, a second version of the spec, and an ask a session
// opens and the person answers, which the reads of an ask and of a change set read.
func (g *graphTransactionGroup) seedCost(t *testing.T, stage *rolloutCostStage, arm *costArm) {
	t.Helper()
	values := stage.values[arm]
	arm.server.call(t, http.MethodPost, "/api/v1/projects", encodeJSON(t, map[string]string{"key": graphCostProject, "name": "Graph transaction cost readings"}), http.StatusCreated)
	values["cost:issue"], values["cost:spec"] = createCensusIssue(t, arm.server, graphCostProject, "The cost readings' issue", graphCostSpec)
	edit := graphEdit(t, values, "cost:spec", "The cost word is even.", "The cost word is odd.", "The cost readings' second version", "", false)
	arm.server.call(t, edit.method, edit.path, edit.body, http.StatusOK)
	values["cost:word"] = "odd"
	opening := graphOpenAsk(t, values, "cost:issue", "Does the cost stage read an answered ask?")
	opened := arm.server.send(t, opening.method, opening.path, opening.body, opening.header)
	if opened.status != http.StatusCreated {
		t.Fatalf("%s: open the cost readings' ask: %s", arm.name, opened)
	}
	values["cost:read-ask"] = answerField(t, opened, "the cost readings' ask", "id")
	answer := graphAnswer(t, values, "cost:read-ask", "Keep", nil)
	arm.server.call(t, answer.method, answer.path, answer.body, http.StatusOK)
}

// costReads are the reads the stage measures: each read R22 lists, by the path the parent
// read-cost check reads it through, over each shape; each unlisted read of the visibility cases
// over each shape; and the read of an ask and of a change set, over the cost readings' issue.
func (g *graphTransactionGroup) costReads(t *testing.T, stage *rolloutCostStage, shapes map[*costArm][]*predicateCostShape) []rolloutRead {
	t.Helper()
	var reads []rolloutRead
	found := map[string]bool{}
	for _, canonical := range predicateCostReads() {
		rule, listed := graphCostListedReads[canonical.name]
		if !listed {
			continue
		}
		found[canonical.name] = true
		for index, shape := range shapes[stage.head] {
			reads = append(reads, rolloutRead{name: canonical.name, shape: shape.name, rule: rule, path: func(arm *costArm) string {
				return canonical.path(shapes[arm][index])
			}})
		}
	}
	for name := range graphCostListedReads {
		if !found[name] {
			t.Fatalf("the parent read-cost check reads nothing named %q (predicateCostReads)", name)
		}
	}
	for _, unlisted := range graphCostShapeReads {
		for index, shape := range shapes[stage.head] {
			reads = append(reads, rolloutRead{name: unlisted.name, shape: shape.name, rule: graphCostUnlisted, path: func(arm *costArm) string {
				return unlisted.path(shapes[arm][index])
			}})
		}
	}
	issue := "the cost readings' issue"
	return append(reads,
		rolloutRead{name: "an answered ask (GET /api/v1/asks/{id})", shape: issue, rule: graphCostUnlisted, path: func(arm *costArm) string {
			return "/api/v1/asks/" + stage.values[arm]["cost:read-ask"]
		}},
		rolloutRead{name: "a change set (GET /api/v1/artifacts/{id}/changes)", shape: issue, rule: graphCostUnlisted, path: func(arm *costArm) string {
			return "/api/v1/artifacts/" + stage.values[arm]["cost:spec"] + "/changes?from=1&to=2"
		}},
	)
}

// costWrites are the writes whose transaction the protocol wraps, each made on the cost readings'
// issue by the same requests in the same order on both builds.
func (g *graphTransactionGroup) costWrites(stage *rolloutCostStage) []rolloutWrite {
	return []rolloutWrite{
		{name: "comment create (POST /api/v1/issues/{key}/comments)", samples: costWriteRuns, want: http.StatusCreated, request: func(t *testing.T, arm *costArm) rolloutRequest {
			return rolloutRequest{method: http.MethodPost, path: "/api/v1/issues/" + stage.values[arm]["cost:issue"] + "/comments",
				body: encodeJSON(t, map[string]string{"body": fmt.Sprintf("Cost comment %d.", stage.next(arm))})}
		}},
		{name: "named edit (POST /api/v1/artifacts/{id}/edits)", samples: costWriteRuns, want: http.StatusOK, request: func(t *testing.T, arm *costArm) rolloutRequest {
			values := stage.values[arm]
			word, next := values["cost:word"], "odd"
			if word == "odd" {
				next = "even"
			}
			values["cost:word"] = next
			return graphEdit(t, values, "cost:spec", "The cost word is "+word+".", "The cost word is "+next+".", fmt.Sprintf("Cost edit %d", stage.next(arm)), "", false)
		}},
		{name: "ask answer (POST /api/v1/asks/{id}/answer)", samples: costWriteRuns, want: http.StatusOK, request: func(t *testing.T, arm *costArm) rolloutRequest {
			values := stage.values[arm]
			opening := graphOpenAsk(t, values, "cost:issue", fmt.Sprintf("Cost question %d?", stage.next(arm)))
			opened := arm.server.send(t, opening.method, opening.path, opening.body, opening.header)
			if opened.status != http.StatusCreated {
				t.Fatalf("%s: open the cost reading's ask: %s", arm.name, opened)
			}
			values["cost:ask"] = answerField(t, opened, "the cost reading's ask", "id")
			return graphAnswer(t, values, "cost:ask", "Keep", nil)
		}},
		{name: "issue create (POST /api/v1/issues)", samples: costWriteRuns, want: http.StatusCreated, request: func(t *testing.T, arm *costArm) rolloutRequest {
			return rolloutRequest{method: http.MethodPost, path: "/api/v1/issues", body: encodeJSON(t, map[string]any{
				"project": graphCostProject, "title": fmt.Sprintf("Cost issue %d", stage.next(arm)), "spec": graphCostIssueSpec, "force": true,
			})}
		}},
	}
}

// costControls are the stage's controls:
//
//   - search tripled: the head's recorded p50s of the search over the first shape tripled, every
//     other reading as read, which the p50 rule must refuse (the rule's arithmetic);
//   - repeated background full scan: kept, not run, where its run is placed, since no drain of
//     appended tuples runs at this head for this group to reach;
//   - planner denied its indexes: the head's database denying the planner every index and bitmap
//     scan, taken by a restart of its process, during three series of the issue read over the
//     first shape: repeated real database work with the answer unchanged, which the database-time
//     rule must refuse.
func (g *graphTransactionGroup) costControls(t *testing.T, stage *rolloutCostStage, reads []rolloutRead, measured []rolloutCost) {
	t.Helper()
	group := g.name()
	search := slices.IndexFunc(measured, func(cost rolloutCost) bool { return cost.Name == graphCostSearchRead })
	stage.run.control(t, group, "search tripled", "the head's recorded p50s of the search over the first shape tripled, every other reading as read", func() (bool, string) {
		if search < 0 {
			return false, "the stage measured no search"
		}
		slower := measured[search]
		slower.Head.P50s = make([]float64, len(measured[search].Head.P50s))
		for run, p50 := range measured[search].Head.P50s {
			slower.Head.P50s[run] = 3 * p50
		}
		slower.Breaches, slower.Findings, slower.Notes = nil, nil, nil
		slower.judge(measured[search].rule)
		named := slices.ContainsFunc(slower.Breaches, func(breach string) bool { return strings.Contains(breach, "p50") })
		return named, fmt.Sprintf("%s over %q: %s: %q", slower.Name, slower.Shape, slower.Status, slower.Breaches)
	})
	stage.run.controlNotRun(t, group, "repeated background full scan",
		"a repeated full graph scan in the background path, which must fail the applicable database-cost or latency comparison and the drain's rows read in one pass, at most twice the tuples appended since the previous pass plus 10,000",
		"not reached: the graph close is inert at this head and runs no drain of appended tuples for this group's writes to reach; the control runs with c-unchanged's complete producer (TestClientsSeeNoChangeAcrossRolloutAndRollback), where that drain runs")
	issue := slices.IndexFunc(reads, func(read rolloutRead) bool { return read.name == graphCostIssueRead })
	stage.run.control(t, group, "planner denied its indexes", "the head's database denying the planner every index and bitmap scan, which a restart of its process takes, during three series of the issue read over the first shape", func() (bool, string) {
		if issue < 0 {
			return false, "the stage measured no issue read"
		}
		setCostDatabase(t, stage.head.name, stage.head.databaseURL, map[string]string{"enable_indexscan": "off", "enable_indexonlyscan": "off", "enable_bitmapscan": "off"})
		stage.restart(t, stage.head)
		read := reads[issue]
		read.rule.samples = costWriteRuns
		cost := stage.measureRead(t, read, "control")
		named := slices.ContainsFunc(cost.Breaches, func(breach string) bool { return strings.Contains(breach, "database time") })
		return named, fmt.Sprintf("%s over %q: %s: %q", cost.Name, cost.Shape, cost.Status, cost.Breaches)
	})
}

// costBounds keeps each structural bound the group's surfaces meet, in its own mode and at its own
// placement, with whether this run holds it.
func (g *graphTransactionGroup) costBounds(t *testing.T, r *rolloutRun) {
	t.Helper()
	for _, bound := range []rolloutBound{
		{
			Bound:     "an unswitched owner's document write holds its transaction id for two statements, the write phase's one batch and its COMMIT",
			Mode:      "unswitched owners: every owner this group writes, since none switches",
			Placement: "the transaction-id window rows of internal/dispatch/api (storetest.XidBatchedWindow), which trace a write's statements inside its process",
			Status:    "not observed here: a process's transaction ids and statements are not visible from outside it, so the bound is held at its own placement alone",
		},
		{
			Bound:     "a switched owner's write grows its count of statements with the nodes it changes, not with the size of its document",
			Mode:      "switched owners",
			Placement: "the node mode's statement-growth checks",
			Status:    "not reached: no owner switches in this group, the node mode staying off",
		},
		{
			Bound:     "typing into a document in node mode adds no more versions than the same script into the room path",
			Mode:      "an owner in node mode, against the room path",
			Placement: "c-unchanged's typing case, through the test-only fixture loader, in its complete producer",
			Status:    "not reached: this group sets no owner in node mode and types through no live document socket",
		},
		{
			Bound:     "a drain pass reads at most twice the tuples appended since the previous pass, plus 10,000",
			Mode:      "the drain of appended tuples",
			Placement: "c-unchanged's complete producer",
			Status:    "not reached: the graph close is inert at this head and runs no drain",
		},
	} {
		bound.Group = g.name()
		r.bound(t, bound)
	}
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
//     ledger's write comparison, through the head's real write).
//
// The cost controls are the stage's (costControls).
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
			return graphEdit(t, arm.values, "main:spec", line, strings.TrimSuffix(line, ".")+" in a control.", "The refusal control's edit", used, false)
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
			return graphEdit(t, arm.values, "control:spec", "The control savepoint line.", "The control savepoint line, edited.", "The open control's edit", "", false)
		})
		differences := r.controlDifferences(chain, reference)
		return chain.status/100 != 2 && reference.status == http.StatusOK && len(differences) > 0,
			fmt.Sprintf("chain %s, reference %s: %q", answerSummary(chain), answerSummary(reference), differences)
	})
}

// issuePath is the path of the issue the run keeps under name, with suffix.
func issuePath(name, suffix string) func(arm *rolloutArm) string {
	return func(arm *rolloutArm) string { return "/api/v1/issues/" + arm.values[name+":issue"] + suffix }
}

// artifactPath is the path of the document the run keeps under key, with suffix.
func artifactPath(key, suffix string) func(arm *rolloutArm) string {
	return func(arm *rolloutArm) string { return "/api/v1/artifacts/" + arm.values[key] + suffix }
}

// graphEdit is a named edit of the document values holds under spec replacing find with with, under
// the document token token where it names one, as graphRolloutAsker on the agent bearer where
// asSession, and as the test's person otherwise.
func graphEdit(t *testing.T, values map[string]string, spec, find, with, summary, token string, asSession bool) rolloutRequest {
	t.Helper()
	body := map[string]any{"ops": []map[string]string{{"op": "replace", "find": find, "with": with}}, "summary": summary}
	if token != "" {
		body["precondition"] = map[string]string{"document": token}
	}
	request := rolloutRequest{method: http.MethodPost, path: "/api/v1/artifacts/" + values[spec] + "/edits"}
	if asSession {
		body["actor"] = map[string]string{"kind": "session", "id": graphRolloutAsker}
		request.header = graphSessionHeader()
	}
	request.body = encodeJSON(t, body)
	return request
}

// graphOpenAsk opens question, with the options Keep and Drop, on the issue values holds under
// issue, as graphRolloutAsker on the agent bearer.
func graphOpenAsk(t *testing.T, values map[string]string, issue, question string) rolloutRequest {
	t.Helper()
	return rolloutRequest{method: http.MethodPost, path: "/api/v1/issues/" + values[issue] + "/asks", header: graphSessionHeader(), body: encodeJSON(t, map[string]any{
		"question": question, "options": []map[string]string{{"label": "Keep"}, {"label": "Drop"}},
		"actor": map[string]string{"kind": "session", "id": graphRolloutAsker},
	})}
}

// graphAnswer is the test's person's answer selecting selected on the ask values holds under ask,
// replacing the answer at replaces where it names one.
func graphAnswer(t *testing.T, values map[string]string, ask, selected string, replaces *string) rolloutRequest {
	t.Helper()
	body := map[string]any{"selected": []string{selected}, "text": selected + " every answer.", "expected_edited_at": nil}
	if replaces != nil {
		body["expected_answer_at"] = *replaces
	}
	return rolloutRequest{method: http.MethodPost, path: "/api/v1/asks/" + values[ask] + "/answer", body: encodeJSON(t, body)}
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
