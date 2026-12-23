//go:build basebuild

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

type predicateCostShape struct {
	name                         string
	headOnly                     bool
	issue, document, documentRef string
	linksTo                      string
	into, outOf                  string
	phrase                       string
	lenses                       []string
	holds                        func(t *testing.T, arm *costArm, shape *predicateCostShape) []string
	rows                         []string
}

func seedPredicateCost(t *testing.T, arm *costArm, sizes predicateCostSizes) []*predicateCostShape {
	t.Helper()
	started := time.Now()
	arm.server.call(t, http.MethodPost, "/api/v1/projects",
		`{"key":"`+predicateCostProject+`","name":"The predicate and lens read-cost shapes"}`, http.StatusCreated)
	shapes := []*predicateCostShape{
		seedPredicateCostHeavy(t, arm, sizes),
		seedPredicateCostInbound(t, arm, sizes),
		seedPredicateCostHistory(t, arm, sizes),
	}
	t.Logf("%s: the three shapes both builds hold were written in %s", arm.name, time.Since(started).Round(time.Second))
	return shapes
}

func predicateCostIssue(t *testing.T, arm *costArm, title, phrase string) (string, string) {
	t.Helper()
	var spec strings.Builder
	fmt.Fprintf(&spec, "# %s\n\nThe corpus of one cost measurement hangs under this issue.\n\n", title)
	if phrase != "" {
		fmt.Fprintf(&spec, "%s is in this document and in no other of the corpus.\n\n", phrase)
	}
	for index := range predicateCostRequirements {
		fmt.Fprintf(&spec, ":::requirement{#r%d}\nRequirement %d of the issue this shape hangs under.\n:::\n\n",
			index+1, index+1)
	}
	body, err := json.Marshal(map[string]any{
		"project": predicateCostProject, "title": title, "force": true, "spec": spec.String(),
	})
	if err != nil {
		t.Fatalf("encode the issue %q: %v", title, err)
	}
	created := arm.server.call(t, http.MethodPost, "/api/v1/issues", string(body), http.StatusCreated)
	var issue struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	if err := json.Unmarshal(created, &issue); err != nil || issue.Key == "" || issue.PrimaryArtifactID == "" {
		t.Fatalf("%s: create the issue %q: %v: %s", arm.name, title, err, created)
	}
	var checks, tasks strings.Builder
	for index := range predicateCostRequirements {
		serves := fmt.Sprintf("dispatch://%s/spec#b-r%d", issue.Key, index+1)
		fmt.Fprintf(&checks, ":::check{#c%d serves=\"%s\" surface=\"api\" run=\"go test ./...\"}\n"+
			"The check that proves requirement %d.\n:::\n\n", index+1, serves, index+1)
		fmt.Fprintf(&tasks, ":::plan_task{#t%d serves=\"%s\"}\nThe work requirement %d asks for.\n:::\n\n",
			index+1, serves, index+1)
	}
	costUploadDocument(t, arm, issue.Key, "verification.md", checks.String())
	costUploadDocument(t, arm, issue.Key, "plan.md", tasks.String())
	for index := range predicateCostChildren {
		child, err := json.Marshal(map[string]any{
			"project": predicateCostProject, "title": fmt.Sprintf("Child %d of %s", index+1, title),
			"parent": issue.Key, "force": true,
		})
		if err != nil {
			t.Fatalf("encode child %d of the issue %q: %v", index+1, title, err)
		}
		arm.server.call(t, http.MethodPost, "/api/v1/issues", string(child), http.StatusCreated)
	}
	return issue.Key, issue.PrimaryArtifactID
}

func seedPredicateCostHeavy(t *testing.T, arm *costArm, sizes predicateCostSizes) *predicateCostShape {
	t.Helper()
	phrase := predicateCostShapePhrase("heavy")
	issue, _ := predicateCostIssue(t, arm, "The issue of "+predicateCostCount(sizes.heavyBlocks)+" blocks", "")
	pointers := costPointerCount(sizes.heavyBlocks)
	targets := costPointerTargets(t, arm, issue, "heavy-targets.md", pointers)
	document := costUploadDocument(t, arm, issue, "heavy.md",
		costDocumentText(sizes.heavyBlocks-1, writeCostNesting, pointers, targets, 0, -1)+
			"\n"+phrase+" is in this document and in no other of the corpus.\n")
	return &predicateCostShape{
		name:        sizes.heavyName(),
		issue:       issue,
		document:    document,
		documentRef: costDocumentAddress(t, arm, document),
		linksTo:     predicateCostDocumentOf(targets[0]),
		into:        targets[0],
		phrase:      phrase,
		holds: func(t *testing.T, arm *costArm, shape *predicateCostShape) []string {
			t.Helper()
			blocks := costBlockCount(t, arm, shape.document)
			deep := costNestingDepth(t, arm, shape.document)
			if blocks != sizes.heavyBlocks || deep != writeCostNesting {
				t.Fatalf("%s: the main document of %q holds %d block(s) nested %d deep, and the shape states %d nested %d deep",
					arm.name, shape.name, blocks, deep, sizes.heavyBlocks, writeCostNesting)
			}
			return []string{fmt.Sprintf("a main document of %d blocks nested %d deep with %d pointers", blocks, deep, pointers)}
		},
	}
}

func seedPredicateCostInbound(t *testing.T, arm *costArm, sizes predicateCostSizes) *predicateCostShape {
	t.Helper()
	phrase := predicateCostShapePhrase("inbound")
	issue, _ := predicateCostIssue(t, arm, "The node of "+predicateCostCount(sizes.inbound)+" inbound tuples", "")
	target := costPointerTargets(t, arm, issue, "inbound-target.md", 1)[0]
	var text strings.Builder
	text.WriteString("# The document that points at one block\n\n")
	text.WriteString(phrase + " is in this document and in no other of the corpus.\n\n")
	for index := range sizes.inbound {
		fmt.Fprintf(&text, "- item %d points at %s\n", index, target)
	}
	document := costUploadDocument(t, arm, issue, "inbound.md", text.String())
	return &predicateCostShape{
		name:        sizes.inboundName(),
		issue:       issue,
		document:    document,
		documentRef: costDocumentAddress(t, arm, document),
		linksTo:     predicateCostDocumentOf(target),
		into:        target,
		phrase:      phrase,
		holds: func(t *testing.T, arm *costArm, shape *predicateCostShape) []string {
			t.Helper()
			block := predicateCostBlockID(shape.into)
			references := arm.count(t, `
				select count(*) from block_refs r
				join document_blocks b on b.node_id = r.to_id
				join artifacts a on a.id = b.artifact_id
				where r.to_kind = 'block' and a.issue_key = $1 and b.block_id = $2`, shape.issue, block)
			if references != int64(sizes.inbound) {
				t.Fatalf("%s: %d block reference(s) point at the node of %q, and the shape states %d",
					arm.name, references, shape.name, sizes.inbound)
			}
			rows := []string{fmt.Sprintf("%d block reference(s) into the node the tuples-into read reads", references)}
			if !arm.head {
				return rows
			}
			tuples := arm.count(t, `
				select count(*) from graph_tuples g
				join document_blocks b on g.to_kind = 'block' and g.to_id = b.node_id
				join artifacts a on a.id = b.artifact_id
				where g.asserted and a.issue_key = $1 and b.block_id = $2`, shape.issue, block)
			if tuples < int64(sizes.inbound) {
				t.Fatalf("%s: the store holds %d tuple(s) into the node of %q, and the shape states %d",
					arm.name, tuples, shape.name, sizes.inbound)
			}
			return append(rows, fmt.Sprintf("%d asserted tuple(s) into that node", tuples))
		},
	}
}

func seedPredicateCostHistory(t *testing.T, arm *costArm, sizes predicateCostSizes) *predicateCostShape {
	t.Helper()
	phrase := predicateCostShapePhrase("person")
	issue, _ := predicateCostIssue(t, arm,
		"The person read against "+predicateCostCount(sizes.historyRows)+" rows of other history", "")
	pointers := costPointerCount(sizes.historyBlocks)
	targets := costPointerTargets(t, arm, issue, "history-targets.md", pointers)
	for index := range predicateCostHistoryDocuments {
		costUploadDocumentAs(t, arm, readCostOther, issue, fmt.Sprintf("history%d.md", index),
			costDocumentText(sizes.historyBlocks, writeCostNesting, pointers, targets, index, -1))
	}
	document := costUploadDocument(t, arm, issue, "person.md",
		"# The document of the person's own shape\n\n"+
			phrase+" is in this document and in no other of the corpus.\n\n"+
			"A paragraph the person's own page hangs beside.\n")
	for index := range sizes.personComments {
		body, err := json.Marshal(map[string]any{
			"body": fmt.Sprintf("Comment %d of the person whose rows this shape reads.", index),
		})
		if err != nil {
			t.Fatalf("encode the person's comment: %v", err)
		}
		arm.server.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", string(body), http.StatusCreated)
	}
	documentRef := costDocumentAddress(t, arm, document)
	return &predicateCostShape{
		name:        sizes.historyName(),
		issue:       issue,
		document:    document,
		documentRef: documentRef,
		linksTo:     documentRef,
		into:        targets[0],
		phrase:      phrase,
		holds: func(t *testing.T, arm *costArm, shape *predicateCostShape) []string {
			t.Helper()
			history := arm.count(t, `
				select count(*) from document_blocks b join artifacts a on a.id = b.artifact_id
				where a.issue_key = $1 and a.created_by->>'id' = $2`, shape.issue, readCostOther)
			if history < int64(sizes.historyRows) {
				t.Fatalf("%s: %q holds %d document block(s) of %s's, and the shape states %d rows of unrelated history",
					arm.name, shape.name, history, readCostOther, sizes.historyRows)
			}
			return []string{fmt.Sprintf("%d document block(s) of %s's history in %d documents, and the person's own document and %d comments",
				history, readCostOther, predicateCostHistoryDocuments, sizes.personComments)}
		},
	}
}

func seedPredicateCostLenses(t *testing.T, arm *costArm, sizes predicateCostSizes) *predicateCostShape {
	t.Helper()
	started := time.Now()
	phrase := predicateCostShapePhrase("lens")
	issue, spec := predicateCostIssue(t, arm, "The spec with a chain of triggered lenses", phrase)
	specRef := "dispatch://" + issue + "/spec"
	lenses := make([]string, 0, predicateCostChain)
	for index := range predicateCostChain {
		input := map[string]any{
			"on":         specRef,
			"kind":       predicateCostKinds[index%len(predicateCostKinds)],
			"verdict":    fmt.Sprintf("Lens %d of the chain holds.", index+1),
			"findings":   []string{fmt.Sprintf("The finding of lens %d of the chain.", index+1)},
			"visibility": predicateCostVisibility(index),
		}
		if index > 0 {
			input["triggered_by"] = lenses[index-1]
		}
		body, err := json.Marshal(input)
		if err != nil {
			t.Fatalf("encode lens %d of the chain: %v", index+1, err)
		}
		created := arm.server.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/lenses", string(body), http.StatusCreated)
		var lens struct {
			Address string `json:"address"`
		}
		if err := json.Unmarshal(created, &lens); err != nil || lens.Address == "" {
			t.Fatalf("%s: invoke lens %d of the chain: %v: %s", arm.name, index+1, err, created)
		}
		lenses = append(lenses, lens.Address)
	}
	t.Logf("%s: the fourth shape was written in %s", arm.name, time.Since(started).Round(time.Second))
	return &predicateCostShape{
		name:        sizes.lensName(),
		headOnly:    true,
		issue:       issue,
		document:    spec,
		documentRef: specRef,
		linksTo:     specRef,
		into:        specRef,
		outOf:       lenses[predicateCostChain/2],
		phrase:      phrase,
		lenses:      lenses,
		holds:       predicateCostLensesHold,
	}
}

func predicateCostVisibility(index int) string {
	if index%2 == 1 {
		return "author"
	}
	return "project"
}
