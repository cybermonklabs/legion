//go:build twobuild && testhooks

package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

const twoQuestionsText = `# Two questions

Context.

:::ask{#region urgency="med" multiple="false"}
Which region goes first?

- East: The quiet one.
- West: The busy one.
:::

:::ask{#later urgency="med" multiple="false"}
Which region goes second?

- North: The cold one.
- South: The warm one.
:::
`

type questionsDocument struct {
	approver, issue, artifact string
	asks, states              map[string]string
}

type questionsScene struct {
	*twoBuilds
	documents []*questionsDocument
}

func TestThePreviousReleaseAndThisOneReadOneStateOfEachQuestion(t *testing.T) {
	t.Parallel()
	readOneStateOfEachQuestion(t, openPreviousBuild(t))
}

func TestTheRollbackFloorAndThisOneReadOneStateOfEachQuestion(t *testing.T) {
	t.Parallel()
	readOneStateOfEachQuestion(t, openRollbackFloorBuild(t))
}

func readOneStateOfEachQuestion(t *testing.T, build previousBuild) {
	s := &questionsScene{twoBuilds: twoBuildsOn(t, build, twoBuildCurrentBeside(t, build), previousOnlyDatabase(t, build))}
	dispatchSlots.reserve(t, 2)
	env := map[string]string{blockIndexWakeSetting: "1", "DISPATCH_TEST_EDIT_NOTICE_QUIET": "100ms"}
	previous := s.startPrevious(t, env)
	project := uniqueProjectKey(t, "QS")
	previous.createProject(t, project, "One state of each question")
	for _, approver := range []string{"a person", "the parent's architect"} {
		s.documents = append(s.documents, askedOn(t, previous, project, approver))
	}
	s.awaitSettled(t)
	s.answer(t, previous, "region", "East")
	s.approve(t, previous, 2)
	s.requireHeld(t, "after the answer", 2, previous)

	s.migrateLane(t, s.executable)
	current := s.startCurrent(t, env)
	both := []*dispatchProcess{previous, current}
	s.requireHeld(t, "beside this build", 2, both...)
	for _, saver := range both {
		s.saveTheSameWords(t, saver)
		s.requireHeld(t, "after a save of the "+s.buildName(saver), 2, both...)
	}

	s.answer(t, current, "later", "North")
	s.requireHeld(t, "after an answer on this build", 3, both...)
	s.saveTheSameWords(t, previous)
	s.requireHeld(t, "after an answer on this build and a save of the "+s.previousName(), 3, both...)

	s.retireTheDecisions(t, current, previous)

	document, version := s.documents[0], 3
	for _, side := range s.documentSides(t) {
		version = s.edit(t, side, document, version)
	}
	s.requireAnswered(t, "after an edit by each build", document, version, both...)
	stop(t, current, previous)
	previous = s.startPrevious(t, env)
	s.requireAnswered(t, "once the "+s.previousName()+" runs alone", document, version, previous)
	s.requireApproved(t, "once the "+s.previousName()+" runs alone", s.documents[1], 3, previous)
}

func (s *questionsScene) retireTheDecisions(t *testing.T, current, previous *dispatchProcess) {
	t.Helper()
	issue := s.documents[0].issue
	decisions, _ := uploadText(t, current, "/api/v1/issues/"+issue+"/artifacts", "choices.md", "# Decisions\n", nil)
	if _, err := s.database.Pool.Exec(testwait.Context(t), `update artifacts set slug = 'decisions-md', name = 'decisions.md' where id = $1`, decisions); err != nil {
		t.Fatalf("name the document as the decisions of %s: %v", issue, err)
	}
	named := func() *string {
		var read struct {
			Decisions *string `json:"decisions_artifact_id"`
		}
		getJSON(t, previous, "/api/v1/issues/"+issue, &read)
		return read.Decisions
	}
	before := named()
	if before != nil && *before != decisions {
		t.Fatalf("the %s names %q as the decisions of %s, want %s", s.previousName(), *before, issue, decisions)
	}
	apitest.RetireTestDocument(t, s.database, decisions)
	if after := named(); before != nil && *after != "" {
		t.Errorf("the %s names %q as the decisions of %s, want none: this build retired the document", s.previousName(), *after, issue)
	}
	var listed []struct {
		ID string `json:"id"`
	}
	getJSON(t, previous, "/api/v1/issues/"+issue+"/artifacts", &listed)
	for _, artifact := range listed {
		if artifact.ID == decisions {
			t.Errorf("the %s lists a document that this build retired", s.previousName())
		}
	}
}

func askedOn(t *testing.T, p *dispatchProcess, project, approver string) *questionsDocument {
	t.Helper()
	document := &questionsDocument{approver: approver, asks: map[string]string{}, states: map[string]string{}}
	document.issue, document.artifact = createDocument(t, p, project, "Approved by "+approver, twoQuestionsText)
	for _, block := range []string{"region", "later"} {
		document.asks[block] = blockAskOf(t, p, document.issue, block)
		document.states[block] = asks.StateOpen
	}
	return document
}

func (s *questionsScene) awaitSettled(t *testing.T) {
	t.Helper()
	for _, document := range s.documents {
		waitForSettlementOwed(t, s.database, document.artifact, false)
	}
}

func (s *questionsScene) answer(t *testing.T, p *dispatchProcess, block, option string) {
	t.Helper()
	before := map[string]int{}
	for _, document := range s.documents {
		before[document.artifact], _ = latestVersionOf(t, p, document.artifact)
		answerThrough(t, p, document.asks[block], option, option+" it is.")
		document.states[block] = asks.StateAnswered
	}
	for _, document := range s.documents {
		testwait.Until(t, fmt.Sprintf("the answer to %s on the %s to be in a version of %s", block, s.buildName(p), document.issue), func() (int, bool) {
			version, _ := latestVersionOf(t, p, document.artifact)
			return version, version > before[document.artifact]
		})
	}
	s.awaitSettled(t)
}

func (s *questionsScene) approve(t *testing.T, p *dispatchProcess, version int) {
	t.Helper()
	approveVersion(t, p, dispatchTestLogin, s.documents[0].artifact, version)
	p.call(t, http.MethodPatch, "/api/v1/issues/"+s.documents[1].issue, jsonBody(t, map[string]string{"parent": s.documents[0].issue}), http.StatusOK)
	if _, err := s.database.Pool.Exec(testwait.Context(t), `
		insert into artifact_reviews (artifact_id, version, state, kind, carries_version, actor, reason, parent_issue_key)
		values ($1, $2, 'approved', 'parent_owner', null, '{"kind":"session","id":"session-of-the-architect","proven":true}', 'It serves the parent.', $3)`,
		s.documents[1].artifact, version, s.documents[0].issue); err != nil {
		t.Fatalf("approve version %d for the parent: %v", version, err)
	}
}

func (s *questionsScene) saveTheSameWords(t *testing.T, p *dispatchProcess) {
	t.Helper()
	for _, document := range s.documents {
		stored := s.updates(t, document)
		p.call(t, http.MethodPost, "/api/v1/issues/"+document.issue+"/comments",
			jsonBody(t, map[string]any{"body": "From the " + s.buildName(p), "anchor": map[string]string{"artifact": "spec", "quote": "Context."}}), http.StatusCreated)
		if after := s.updates(t, document); after == stored {
			t.Fatalf("the comment on the %s wrote nothing to the document %s, want its mark to save", s.buildName(p), document.issue)
		}
	}
	s.awaitSettled(t)
}

func (s *questionsScene) updates(t *testing.T, document *questionsDocument) (last int64) {
	t.Helper()
	if err := s.database.Pool.QueryRow(testwait.Context(t),
		`select coalesce(max(version), 0) from doc_updates where artifact_id = $1`, document.artifact).Scan(&last); err != nil {
		t.Fatalf("read the updates of %s: %v", document.issue, err)
	}
	return last
}

func (s *questionsScene) requireHeld(t *testing.T, when string, version int, readers ...*dispatchProcess) {
	t.Helper()
	for _, document := range s.documents {
		s.requireApproved(t, when, document, version, readers...)
	}
}

func (s *questionsScene) requireApproved(t *testing.T, when string, document *questionsDocument, version int, readers ...*dispatchProcess) {
	t.Helper()
	s.requireAnswered(t, when, document, version, readers...)
	for _, reader := range readers {
		var artifact model.Artifact
		getJSON(t, reader, "/api/v1/artifacts/"+document.artifact, &artifact)
		if artifact.Approval == nil || artifact.Approval.State != "approved" {
			t.Errorf("%s the %s reads the approval of %s by %s as %+v, want it approved", when, s.buildName(reader), document.issue, document.approver, artifact.Approval)
		}
	}
}

func (s *questionsScene) requireAnswered(t *testing.T, when string, document *questionsDocument, version int, readers ...*dispatchProcess) {
	t.Helper()
	for _, reader := range readers {
		name := s.buildName(reader)
		if latest, text := latestVersionOf(t, reader, document.artifact); latest != version {
			t.Fatalf("%s the %s reads version %d of %s, want %d and no version for a state alone:\n%s", when, name, latest, document.issue, version, text)
		}
		var text struct {
			Version   *int `json:"version"`
			Unsettled bool `json:"unsettled"`
		}
		getJSON(t, reader, "/api/v1/artifacts/"+document.artifact+"/text", &text)
		if text.Version == nil || *text.Version != version || text.Unsettled {
			t.Errorf("%s the %s reads the text of %s as %+v, want the text of version %d, unchanged since", when, name, document.issue, text, version)
		}
		states := map[string]string{}
		for block, id := range document.asks {
			var read struct {
				Ask model.Ask `json:"ask"`
			}
			getJSON(t, reader, "/api/v1/asks/"+id, &read)
			states[block] = read.Ask.State
		}
		if !maps.Equal(states, document.states) {
			t.Errorf("%s the %s reads the questions of %s as %v, want %v", when, name, document.issue, states, document.states)
		}
	}
	var repaired int
	if err := s.database.Pool.QueryRow(testwait.Context(t),
		`select count(*) from events where type = 'block.repaired' and payload->>'block_id' = any($1)`, slices.Collect(maps.Keys(document.asks))).Scan(&repaired); err != nil {
		t.Fatalf("count the repairs of a block: %v", err)
	}
	if repaired != 0 {
		t.Errorf("%s %d events say that a block was repaired, want none", when, repaired)
	}
}

func (s *questionsScene) edit(t *testing.T, side documentSide, document *questionsDocument, before int) int {
	t.Helper()
	paragraph := "Typed on the " + side.name + "."
	version, typed := settleThroughTheSocket(t, s.twoBuilds, side, document.artifact, "Context.", paragraph)
	if !typed {
		appendParagraph(t, side.process, document.artifact, paragraph)
		waitForSettlementOwed(t, s.database, document.artifact, false)
		version, _ = latestVersionOf(t, side.process, document.artifact)
	}
	if version != before+1 {
		t.Fatalf("the edit on the %s wrote version %d, want %d", side.name, version, before+1)
	}
	waitForSettlementOwed(t, s.database, document.artifact, false)
	for _, reader := range []*dispatchProcess{s.previous(), s.current()} {
		var changes struct {
			Unchanged bool              `json:"unchanged"`
			Blocks    []json.RawMessage `json:"blocks"`
		}
		answer := getJSON(t, reader, "/api/v1/artifacts/"+document.artifact+"/changes?from="+strconv.Itoa(before)+"&to="+strconv.Itoa(version), &changes)
		if changes.Unchanged || len(changes.Blocks) > 0 {
			t.Errorf("the %s's comparison of the versions reads\n%s\nwant a change, and none of a question", s.buildName(reader), answer)
		}
	}
	if typed {
		requireNamesTheEditAlone(t, "the notice of the edit on the "+side.name, s.awaitDiff(t, document, model.ArtifactHumanEdited.Type(), version), paragraph)
	}
	var changed []string
	if err := s.database.Pool.QueryRow(testwait.Context(t),
		`select coalesce(array_agg(block_id), '{}') from document_blocks where artifact_id = $1 and type = 'ask' and changed_version > 3`, document.artifact).Scan(&changed); err != nil {
		t.Fatalf("read the changed blocks: %v", err)
	}
	if len(changed) > 0 {
		t.Errorf("after the edit on the %s the questions %v count as changed, want none", side.name, changed)
	}
	named := nameVersion(t, side.process, document.artifact, "Named on the "+side.name)
	waitForSettlementOwed(t, s.database, document.artifact, false)
	if diff := s.awaitDiff(t, document, model.ArtifactVersion.Type(), named); named == version {
		requireNamesTheEditAlone(t, "the event of the version named on the "+side.name, diff, paragraph)
	} else if strings.Contains(diff, "ask") {
		t.Errorf("the event of the version named on the %s names a question:\n%s", side.name, diff)
	}
	return named
}

func (s *questionsScene) awaitDiff(t *testing.T, document *questionsDocument, eventType string, version int) string {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("an event %s of version %d of %s", eventType, version, document.issue), func() (string, bool) {
		rows, err := s.database.Pool.Query(testwait.Context(t), `select payload from events where type = $1 and issue_key = $2 order by seq desc`, eventType, document.issue)
		if err != nil {
			t.Fatalf("read the events: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
			var payload []byte
			if err := rows.Scan(&payload); err != nil {
				t.Fatalf("read an event: %v", err)
			}
			var event struct {
				ToVersion int     `json:"to_version"`
				Diff      *string `json:"diff"`
				Version   struct {
					Number int `json:"number"`
				} `json:"version"`
			}
			if err := json.Unmarshal(payload, &event); err != nil {
				t.Fatalf("decode an event: %v: %s", err, payload)
			}
			if event.Diff != nil && (event.ToVersion == version || event.Version.Number == version) {
				return *event.Diff, true
			}
		}
		return "", false
	})
}

func requireNamesTheEditAlone(t *testing.T, what, text, paragraph string) {
	t.Helper()
	if !strings.Contains(text, paragraph) || strings.Contains(text, "answered") || strings.Contains(text, "-:::ask") || strings.Contains(text, "+:::ask") {
		t.Errorf("%s reads\n%s\nwant it to name %q and no question", what, text, paragraph)
	}
}
