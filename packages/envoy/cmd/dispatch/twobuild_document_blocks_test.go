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
	previous := builds.startPrevious(t, upkeepBlockIndexWake())
	project := uniqueProjectKey(t, "BLK")
	previous.createProject(t, project, "Two builds' document blocks")
	settle := func(artifact string) {
		t.Helper()
		waitForSettled(t, builds, artifact)
		wakeTwoBuildBlockIndex(t, builds.database)
		awaitReferencesSettled(t, builds, artifact)
	}
	stated := func(artifact string) (blocks, values int) {
		t.Helper()
		if err := builds.database.Pool.QueryRow(context.Background(), `
			select count(distinct b.id), count(v.seq)
			from artifacts a
			join graph_nodes b on b.kind = 'block' and split_part(b.id, '#', 1) = a.ref_key
			left join graph_tuples v on v.from_kind = b.kind and v.from_id = b.id and v.kind in ('project', 'visibility')
			where a.id = $1::uuid
		`, artifact).Scan(&blocks, &values); err != nil {
			t.Fatalf("count the blocks of %s and the values they state: %v", artifact, err)
		}
		return blocks, values
	}

	const spec = "An opening paragraph.\n\n:::requirement{#r1}\nEvery write is idempotent.\n:::\n"
	type written struct{ by, issue, artifact string }
	var documents []written
	write := func(p *dispatchProcess) string {
		t.Helper()
		issue, artifact := createDocument(t, p, project, "A document of the "+builds.buildName(p), spec)
		p.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			jsonBody(t, map[string]any{"body": "See dispatch://" + issue + "/spec#b-r1."}), http.StatusCreated)
		settle(artifact)
		documents = append(documents, written{builds.buildName(p), issue, artifact})
		return artifact
	}
	old := write(previous)
	blocks, values := stated(old)
	if blocks == 0 || values != 2*blocks {
		t.Fatalf("the %s wrote %d blocks that state %d values, want two for each block: this test counts no rows", builds.previousName(), blocks, values)
	}
	stop(t, previous)

	current := builds.startCurrent(t, upkeepBlockIndexWake())
	appendParagraph(t, current, old, "A block that the "+builds.currentName()+" added.")
	settle(old)
	if after, still := stated(old); after != blocks+1 || still != values {
		t.Errorf("once the %s added a block, the document of the %s has %d blocks that state %d values, want %d and still %d",
			builds.currentName(), builds.previousName(), after, still, blocks+1, values)
	}
	added := write(current)
	if blocks, values := stated(added); blocks == 0 || values != 0 {
		t.Errorf("the %s wrote %d blocks that state %d values, want blocks that state none", builds.currentName(), blocks, values)
	}

	previous = builds.startPrevious(t, upkeepBlockIndexWake())
	appendParagraph(t, previous, added, "A block that the "+builds.previousName()+" added.")
	settle(added)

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
			before, now := answer(previous), answer(current)
			if strings.Contains(path, "/references?to=") && !strings.Contains(now, "/comment/") {
				t.Errorf("GET %s names no comment, so it compares no reference to a block: %s", path, now)
			}
			if before != now {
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
