//go:build twobuild

package main

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const lateQuestion = "q1"

type lateQuestionWorld struct {
	builds        *twoBuilds
	project       string
	target        string
	issue, spec   string
	texts         map[string]string
	question      string
	documentNamed bool
}

func newLateQuestionWorld(t *testing.T, builds *twoBuilds, writer *dispatchProcess, project, target string) *lateQuestionWorld {
	t.Helper()
	w := &lateQuestionWorld{builds: builds, project: project, target: target}
	w.issue, w.spec = createDocument(t, writer, project, "Texts that name a question before it stands", "Context\n")
	body := "Answered by #" + lateQuestion + ", as dispatch://" + target + " says."
	issue, actor := "/api/v1/issues/"+w.issue, seedSession("twobuild-late-question")
	ref := func(kind string, answer []byte) string {
		return "dispatch://" + w.issue + "/" + kind + "/" + seededID(t, "the "+kind, answer)
	}
	post := "message"
	if writer == builds.b {
		post = "comment"
	}
	w.texts = map[string]string{
		"comment": ref("comment", seedAgentCall(t, writer, http.MethodPost, issue+"/comments", map[string]any{"body": body, "actor": actor}, http.StatusCreated)),
		"message": ref(post, writer.call(t, http.MethodPost, issue+"/messages", jsonBody(t, map[string]any{"body": body}), http.StatusCreated)),
		"ask":     ref("ask", seedAgentCall(t, writer, http.MethodPost, issue+"/asks", map[string]any{"question": body, "actor": actor}, http.StatusCreated)),
	}
	return w
}

func (w *lateQuestionWorld) addQuestion(t *testing.T, writer *dispatchProcess) {
	t.Helper()
	writer.call(t, http.MethodPost, "/api/v1/artifacts/"+w.spec+"/edits",
		jsonBody(t, map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": ":::ask{#" + lateQuestion + "}\nWhich way?\n:::\n"}}}), http.StatusOK)
	w.question = blockAskOf(t, writer, w.issue, lateQuestion)
	waitForSettlementOwed(t, w.builds.database, w.spec, false)
}

func (w *lateQuestionWorld) nameTheTargetInTheDocument(t *testing.T, writer *dispatchProcess) {
	t.Helper()
	appendParagraph(t, writer, w.spec, "See dispatch://"+w.target+".")
	w.documentNamed = true
}

func (w *lateQuestionWorld) unlinked(t *testing.T, reader *dispatchProcess) []string {
	t.Helper()
	var missing []string
	require := func(what, ref string, wanted ...string) {
		var read model.GraphReferences
		getJSON(t, reader, "/api/v1/references?"+url.Values{"from": {ref}}.Encode(), &read)
		held := map[string]bool{}
		for _, edge := range read.Edges {
			if edge.Direction == "out" {
				held[edge.Node.Kind+" "+edge.Node.ID] = true
			}
		}
		for _, one := range wanted {
			if !held[one] {
				missing = append(missing, what+" to "+one)
			}
		}
	}
	for _, what := range slices.Sorted(maps.Keys(w.texts)) {
		require(what, w.texts[what], "ask "+w.question, "issue "+w.target)
	}
	if w.documentNamed {
		require("document", "dispatch://"+w.issue+"/spec", "issue "+w.target)
	}
	return missing
}

func (w *lateQuestionWorld) requireLinked(t *testing.T, when string, reader *dispatchProcess) {
	t.Helper()
	wakeTwoBuildBlockIndexUntil(t, w.builds.database, fmt.Sprintf("%s: the %s to read each text of %s with its links (the links it has not)",
		when, w.builds.buildName(reader), w.issue), func() (string, bool) {
		missing := w.unlinked(t, reader)
		return strings.Join(missing, ", "), len(missing) == 0
	})
}

func forEachOlderBuild(t *testing.T, check func(*testing.T, previousBuild)) {
	t.Helper()
	t.Run("previous-release", func(t *testing.T) { t.Parallel(); check(t, openPreviousBuild(t)) })
	t.Run("rollback-floor", func(t *testing.T) { t.Parallel(); check(t, openRollbackFloorBuild(t)) })
}
func onTheSchemaOf(t *testing.T, build previousBuild) *twoBuilds {
	t.Helper()
	b := twoBuildsOn(t, build, twoBuildCurrentBeside(t, build), previousOnlyDatabase(t, build))
	requireEarlierBuildAlone(t, b.database, build.commit)
	return b
}
func TestZZAMessageKeepsItsLinkWhicheverBuildReadsTheQuestionFirst(t *testing.T) {
	t.Parallel()
	forEachOlderBuild(t, func(t *testing.T, older previousBuild) {
		for _, row := range []struct {
			name       string
			olderFirst bool
		}{
			{"this build reads the question first", false},
			{"control: the older build reads the question first", true},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				builds := onTheSchemaOf(t, older)
				dispatchSlots.reserve(t, 1)
				env := map[string]string{blockIndexWakeSetting: "1"}
				previous := builds.startPrevious(t, env)
				project := uniqueProjectKey(t, "FIRST")
				previous.createProject(t, project, "A message that names a later question")
				target, _ := createDocument(t, previous, project, "The issue each text names", "Context\n")
				w, witness := newLateQuestionWorld(t, builds, previous, project, target), newLateQuestionWorld(t, builds, previous, project, target)
				owes := func(what string, tables ...string) {
					wakeTwoBuildBlockIndexUntil(t, builds.database, what, func() (string, bool) {
						var left []string
						for _, table := range tables {
							left = append(left, queryRows(t, builds, "read "+table, `select '`+table+` ' || kind || ' ' || id from `+table)...)
						}
						return strings.Join(left, ", "), len(left) == 0
					})
				}
				owes("the older build to read each text once", "refs_grammar_owed", "refs_one_source_owed", "refs_one_source_seed_owed")
				builds.migrateLane(t, builds.executable)
				if row.olderFirst {
					w.addQuestion(t, previous)
					w.requireLinked(t, "the older build alone, before this build starts", previous)
				}
				stop(t, previous)
				current := builds.startCurrent(t, env)
				if !row.olderFirst {
					w.addQuestion(t, current)
				}
				w.requireLinked(t, "this build alone", current)
				wakeTwoBuildBlockIndexUntil(t, builds.database, "this build to keep the questions it settled the document against", func() (string, bool) {
					kept := queryRows(t, builds, "read the questions kept", `select questions::text from document_scope_questions where artifact_id = $1::uuid`, w.spec)
					return strings.Join(kept, ", "), strings.Contains(strings.Join(kept, ","), lateQuestion)
				})
				stop(t, current)
				t.Logf("OWED to the older build as it starts again: %v", queryRows(t, builds, "read its queue", `select kind || ' ' || case when id = $1::uuid then 'the document' else id::text end from refs_grammar_owed`, w.spec))
				previous = builds.startPrevious(t, env)
				witness.addQuestion(t, previous)
				witness.requireLinked(t, "the witness, whose question the older build alone read", previous)
				owes("the older build to read all it is owed", "refs_grammar_owed")
				missing := w.unlinked(t, previous)
				t.Logf("MISSING %s, back on %s: %v", row.name, builds.previousName(), missing)
				if len(missing) > 0 {
					t.Errorf("the older build has read all it is owed, and its texts miss the links %v", missing)
				}
			})
		}
	})
}
