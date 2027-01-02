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
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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
	version                   int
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
	s.takeTheVersionOfAState(t, previous)
	s.approve(t, previous)
	s.requireHeld(t, "after the answer", previous)

	s.migrateLane(t, s.executable)
	current := s.startCurrent(t, env)
	both := []*dispatchProcess{previous, current}
	s.requireHeld(t, "beside this build", both...)
	for _, saver := range both {
		s.saveTheSameWords(t, saver)
		s.requireHeld(t, "after a save of the "+s.buildName(saver), both...)
	}
	s.requireRetired(t, current, previous)

	stop(t, previous)
	s.answer(t, current, "later", "North")
	s.requireHeld(t, "after an answer on this build alone", current)
	s.saveTheSameWords(t, current)
	s.requireHeld(t, "after an answer and a save on this build alone", current)

	previous = s.startPrevious(t, env)
	both = []*dispatchProcess{previous, current}
	s.requireHeld(t, "after an answer on this build", both...)
	s.saveTheSameWords(t, previous)
	s.takeTheVersionOfAState(t, previous)
	s.requireHeld(t, "after an answer on this build and a save of the "+s.previousName(), both...)
	s.saveTheSameWords(t, current)
	s.requireHeld(t, "after a save of each build", both...)

	document := s.documents[0]
	for _, side := range s.documentSides(t) {
		s.edit(t, side, document)
	}
	s.requireAnswered(t, "after an edit by each build", document, both...)
	stop(t, current, previous)
	previous = s.startPrevious(t, env)
	s.requireAnswered(t, "once the "+s.previousName()+" runs alone", document, previous)
	s.requireApproved(t, "once the "+s.previousName()+" runs alone", s.documents[1], previous)
}

func (s *questionsScene) requireRetired(t *testing.T, current, previous *dispatchProcess) {
	t.Helper()
	issue := s.documents[0].issue
	retired, _ := uploadText(t, current, "/api/v1/issues/"+issue+"/artifacts", "choices.md", "# Choices\n", nil)
	apitest.RetireTestDocument(t, s.database, retired)
	var listed []struct {
		ID string `json:"id"`
	}
	getJSON(t, previous, "/api/v1/issues/"+issue+"/artifacts", &listed)
	for _, artifact := range listed {
		if artifact.ID == retired {
			t.Errorf("the %s lists a document that this build retired", s.previousName())
		}
	}
}

func askedOn(t *testing.T, p *dispatchProcess, project, approver string) *questionsDocument {
	t.Helper()
	document := &questionsDocument{approver: approver, asks: map[string]string{}, states: map[string]string{}, version: 1}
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
	for _, document := range s.documents {
		answerThrough(t, p, document.asks[block], option, option+" it is.")
		document.states[block] = asks.StateAnswered
	}
	s.awaitSettled(t)
}

func (s *questionsScene) takeTheVersionOfAState(t *testing.T, older *dispatchProcess) {
	t.Helper()
	for _, document := range s.documents {
		version, text := latestVersionOf(t, older, document.artifact)
		if version > document.version+1 || pmdoc.WithoutAskState(text) != twoQuestionsText {
			t.Fatalf("the %s saved version %d of %s after version %d, want one version at most, with the same words:\n%s", s.buildName(older), version, document.issue, document.version, text)
		}
		document.version = version
	}
}

func (s *questionsScene) approve(t *testing.T, p *dispatchProcess) {
	t.Helper()
	approveVersion(t, p, dispatchTestLogin, s.documents[0].artifact, s.documents[0].version)
	p.call(t, http.MethodPatch, "/api/v1/issues/"+s.documents[1].issue, jsonBody(t, map[string]string{"parent": s.documents[0].issue}), http.StatusOK)
	if _, err := s.database.Pool.Exec(testwait.Context(t), `
		insert into artifact_reviews (artifact_id, version, state, kind, carries_version, actor, reason, parent_issue_key)
		values ($1, $2, 'approved', 'parent_owner', null, '{"kind":"session","id":"session-of-the-architect","proven":true}', 'It serves the parent.', $3)`,
		s.documents[1].artifact, s.documents[1].version, s.documents[0].issue); err != nil {
		t.Fatalf("approve version %d for the parent: %v", s.documents[1].version, err)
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

func (s *questionsScene) requireHeld(t *testing.T, when string, readers ...*dispatchProcess) {
	t.Helper()
	for _, document := range s.documents {
		s.requireApproved(t, when, document, readers...)
	}
}

func (s *questionsScene) requireApproved(t *testing.T, when string, document *questionsDocument, readers ...*dispatchProcess) {
	t.Helper()
	s.requireAnswered(t, when, document, readers...)
	for _, reader := range readers {
		var artifact model.Artifact
		getJSON(t, reader, "/api/v1/artifacts/"+document.artifact, &artifact)
		if artifact.Approval == nil || artifact.Approval.State != "approved" {
			t.Errorf("%s the %s reads the approval of %s by %s as %+v, want it approved", when, s.buildName(reader), document.issue, document.approver, artifact.Approval)
		}
	}
}

func (s *questionsScene) requireAnswered(t *testing.T, when string, document *questionsDocument, readers ...*dispatchProcess) {
	t.Helper()
	version := document.version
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

func (s *questionsScene) edit(t *testing.T, side documentSide, document *questionsDocument) {
	t.Helper()
	before := document.version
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
		`select coalesce(array_agg(block_id), '{}') from document_blocks where artifact_id = $1 and type = 'ask' and changed_version > $2`, document.artifact, before).Scan(&changed); err != nil {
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
	document.version = named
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
