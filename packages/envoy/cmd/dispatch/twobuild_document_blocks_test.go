//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestTwoBuildsReadTheBlocksOfEachOthersDocumentsAlike(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	builds.startPrevious(t, nil)
	builds.startCurrent(t, nil)
	previous, current := builds.previous(), builds.current()
	project := uniqueProjectKey(t, "BLK")
	previous.createProject(t, project, "Two builds' document blocks")

	const spec = "An opening paragraph.\n\n:::requirement{#r1}\nEvery write is idempotent.\n:::\n"
	type written struct{ by, issue, artifact string }
	var documents []written
	for _, pair := range [][2]*dispatchProcess{{previous, current}, {current, previous}} {
		writer, other := pair[0], pair[1]
		by := builds.buildName(writer)
		issue, artifact := createDocument(t, writer, project, "A document of the "+by, spec)
		appendParagraph(t, other, artifact, "A block that the "+builds.buildName(other)+" added.")
		waitForSettled(t, builds, artifact)
		awaitReferencesSettled(t, builds, artifact)
		documents = append(documents, written{by, issue, artifact})
	}

	ownValues := func(marker string) int {
		t.Helper()
		var rows int
		if err := builds.database.Pool.QueryRow(context.Background(), `
			select count(*) from graph_tuples t
			join document_blocks b on b.node_kind = t.from_kind and b.node_address = t.from_id
			where t.kind in ('project', 'visibility') and b.excerpt like '%' || $1 || '%' and b.project_key = $2
		`, marker, project).Scan(&rows); err != nil {
			t.Fatalf("count the values that the blocks of %q state: %v", marker, err)
		}
		return rows
	}
	if rows := ownValues("the " + builds.currentName() + " added"); rows != 0 {
		t.Errorf("a block that this build added to the previous build's document states %d values of its own, want none", rows)
	}
	t.Logf("a block that the %s added states %d values of its own", builds.previousName(), ownValues("the "+builds.previousName()+" added"))

	cut := databaseCutNow(t, builds.database)
	for _, document := range documents {
		blocks, text := "/api/v1/issues/"+document.issue+"/artifacts/spec/blocks", "/api/v1/artifacts/"+document.artifact+"/text?blocks=true"
		requirement, past := url.QueryEscape("dispatch://"+document.issue+"/spec#b-r1"), "as_of="+url.QueryEscape(cut.String())
		for _, path := range []string{
			blocks, blocks + "?" + past, text, text + "&" + past,
			"/api/v1/references?to=" + requirement, "/api/v1/references?from=" + requirement,
		} {
			answer := func(p *dispatchProcess) string {
				t.Helper()
				got := p.send(t, http.MethodGet, path, "", asUser(dispatchTestLogin))
				if got.status != http.StatusOK {
					t.Fatalf("the %s answers GET %s with %s, want 200", builds.buildName(p), path, got)
				}
				var body any
				if err := json.Unmarshal(got.body, &body); err != nil {
					t.Fatalf("the %s answers GET %s with no JSON: %v", builds.buildName(p), path, err)
				}
				held, _ := json.Marshal(body)
				return string(held)
			}
			if before, now := answer(previous), answer(current); before != now {
				t.Errorf("%s of the document of the %s: the %s answers\n  %s\nand the %s\n  %s",
					path, document.by, builds.previousName(), before, builds.currentName(), now)
			}
		}
	}

	requireBlockValuesLine(t, runTwoBuildStoreCensus(t, builds), "rows_without_a_node=0", "nodes_without_a_row=0")
	if tag, err := builds.database.Pool.Exec(context.Background(), `
		update graph_nodes set visibility = 'author' where kind = 'block' and id = (select ref_key || '#r1' from artifacts where id = $1::uuid)
	`, documents[0].artifact); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("write another visibility in the row of a block of %s: %d rows (%v)", documents[0].issue, tag.RowsAffected(), err)
	}
	requireBlockValuesLine(t, runTwoBuildStoreCensus(t, builds), "rows_without_a_node=1", "nodes_without_a_row=0")
}

func requireBlockValuesLine(t *testing.T, census string, want ...string) {
	t.Helper()
	for line := range strings.SplitSeq(census, "\n") {
		if !strings.HasPrefix(line, "census: store kind=block_visibility_project nodes=") {
			continue
		}
		if strings.Contains(line, " rows=0 ") {
			t.Errorf("the census read no block of a document: %q", line)
		}
		for _, field := range want {
			if !strings.Contains(line, " "+field+" ") {
				t.Errorf("the census reads %q, want %s", line, field)
			}
		}
		return
	}
	t.Errorf("the census printed no line of the kind block_visibility_project:\n%s", census)
}
