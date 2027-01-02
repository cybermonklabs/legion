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

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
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

func (w *lateQuestionWorld) addQuestionThatThePreviousBuildReadsFirst(t *testing.T, writer, current *dispatchProcess) {
	t.Helper()
	release := holdWorkerLeases(t, "before the question of "+w.issue+" is written", w.builds.database, []string{docs.RefsFormsLease}, current)
	w.addQuestion(t, writer)
	wakeTwoBuildBlockIndexUntil(t, w.builds.database, fmt.Sprintf("the previous build to read the texts of %s before this build does (what waits in its queue)", w.issue), func() (string, bool) {
		waiting := queryRows(t, w.builds, "read the document's scope in the previous build's queue",
			`select kind from refs_grammar_owed where kind = 'scope' and id = $1::uuid`, w.spec)
		return fmt.Sprint(waiting), len(waiting) == 0
	})
	release()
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

// TestTextsThatNameAQuestionWrittenLaterKeepTheirLinksAcrossBuilds lets the previous build read the
// texts first where one of them is a message. Only that order promises the message's link after a
// return to that build: both builds record in document_scope_questions which questions a document's
// texts were read against, and this build reads the message's comment and writes no link of the message.
func TestTextsThatNameAQuestionWrittenLaterKeepTheirLinksAcrossBuilds(t *testing.T) {
	t.Parallel()
	builds := newTwoBuildsOnThePreviousSchema(t)
	dispatchSlots.reserve(t, 2)
	env := map[string]string{blockIndexWakeSetting: "1"}
	previous := builds.startPrevious(t, env)
	project := uniqueProjectKey(t, "LATE")
	previous.createProject(t, project, "Questions written after the texts that name them")
	target, _ := createDocument(t, previous, project, "The issue each text names", "Context\n")
	before := newLateQuestionWorld(t, builds, previous, project, target)

	builds.migrateLane(t, builds.executable)
	current := builds.startCurrent(t, env)
	before.addQuestionThatThePreviousBuildReadsFirst(t, previous, current)
	before.requireLinked(t, "written by the previous build before this build started", current)

	worlds := []*lateQuestionWorld{before}
	for _, writer := range []*dispatchProcess{previous, current} {
		reader := current
		if writer == current {
			reader = previous
		}
		w := newLateQuestionWorld(t, builds, writer, project, target)
		if writer == previous {
			w.addQuestionThatThePreviousBuildReadsFirst(t, writer, current)
		} else {
			w.addQuestion(t, writer)
		}
		w.nameTheTargetInTheDocument(t, writer)
		w.requireLinked(t, "written by the "+builds.buildName(writer)+" beside the other", reader)
		worlds = append(worlds, w)
	}

	stop(t, current, previous)
	previous = builds.startPrevious(t, env)
	for _, w := range worlds {
		w.requireLinked(t, "after a return to the previous build", previous)
	}
	alone := newLateQuestionWorld(t, builds, previous, project, target)
	alone.addQuestion(t, previous)
	alone.nameTheTargetInTheDocument(t, previous)
	alone.requireLinked(t, "written after a return to the previous build", previous)
	for line := range strings.Lines(previous.Output.String()) {
		if !strings.Contains(line, "does not exist (SQLSTATE") {
			continue
		}
		if strings.Contains(line, "refs_") || strings.Contains(line, "block_grammar_") {
			t.Errorf("the previous build misses a thing of the queues of references: %s", line)
		}
	}
}

func TestTextsThatWaitInThePreviousBuildsQueueAreReadAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		kept bool
	}{
		{"its rows stand", true},
		{"control: its rows are gone", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			builds := newTwoBuildsOnThePreviousSchema(t)
			dispatchSlots.reserve(t, 1)
			env := map[string]string{blockIndexWakeSetting: "1"}
			previous := builds.startPrevious(t, env)
			project := uniqueProjectKey(t, "WAIT")
			previous.createProject(t, project, "Texts that wait in a queue of the previous build")
			target, _ := createDocument(t, previous, project, "The issue each text names", "Context\n")
			w := newLateQuestionWorld(t, builds, previous, project, target)
			release := holdWorkerLeases(t, "before the question is written", builds.database, append([]string{docs.BlockIndexLease}, formsLeases...), previous)
			w.addQuestion(t, previous)
			stop(t, previous)
			if waiting := queryRows(t, builds, "read the document's scope in the previous build's queue",
				`select kind from refs_grammar_owed where kind = 'scope' and id = $1::uuid`, w.spec); len(waiting) != 1 {
				t.Fatalf("the previous build's queue holds %d scopes of the document, want 1: this row proves nothing", len(waiting))
			}
			if _, err := builds.database.Pool.Exec(testwait.Context(t), `
				with seeded as (delete from refs_one_source_seed_owed)
				update refs_one_source_seed_cursor set done_at = now() where done_at is null
			`); err != nil {
				t.Fatalf("end the previous build's seed, so that the scope alone owes the texts: %v", err)
			}
			if !row.kept {
				if _, err := builds.database.Pool.Exec(testwait.Context(t), `with grammar as (delete from refs_grammar_owed) delete from refs_forms_owed where kind = 'scope'`); err != nil {
					t.Fatalf("take the scope from each queue that holds it: %v", err)
				}
			}
			release()

			builds.migrateLane(t, builds.executable)
			current := builds.startCurrent(t, env)
			if row.kept {
				w.requireLinked(t, "owed by the previous build alone", current)
				return
			}
			awaitNothingOwed(t, builds.database)
			want := []string{"ask to ask " + w.question, "comment to ask " + w.question, "message to ask " + w.question}
			if missing := w.unlinked(t, current); !slices.Equal(missing, want) {
				t.Fatalf("with the scope in no queue, the texts miss the links %v, want %v", missing, want)
			}
		})
	}
}
