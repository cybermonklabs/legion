//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestTwoBuildsReadTheBlocksOfEachOthersDocumentsAlike(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	execV1(t, builds.database, "pause the key fill before it begins, so that graph-copies may delete", `update key_fill_control set paused = true`)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, upkeepBlockIndexWake())
	current := builds.startCurrent(t, upkeepBlockIndexWake())
	project := uniqueProjectKey(t, "BLK")
	current.createProject(t, project, "Two builds' document blocks")
	writers := map[string]*dispatchProcess{}
	requireValues := func(artifact string, writer *dispatchProcess) (added int) {
		t.Helper()
		rows, err := builds.database.Pool.Query(context.Background(), `
			select b.id, count(v.seq)
			from artifacts a
			join graph_nodes b on b.kind = 'block' and split_part(b.id, '#', 1) = a.ref_key
			left join graph_tuples v on v.from_kind = b.kind and v.from_id = b.id and v.kind in ('project', 'visibility')
			where a.id = $1::uuid
			group by b.id
		`, artifact)
		if err != nil {
			t.Fatalf("read the blocks of %s and the values they state: %v", artifact, err)
		}
		var block string
		var values int
		if _, err := pgx.ForEachRow(rows, []any{&block, &values}, func() error {
			if writers[block] == nil {
				writers[block] = writer
				added++
			}
			if values != 0 && (writers[block] != previous || values != 2) {
				t.Errorf("the block %s of the %s states %d values, want none, or two from the previous build", block, builds.buildName(writers[block]), values)
			}
			return nil
		}); err != nil {
			t.Fatalf("read the blocks of %s and the values they state: %v", artifact, err)
		}
		return added
	}

	const spec = "An opening paragraph.\n\n:::requirement{#r1}\nEvery write is idempotent.\n:::\n"
	type written struct{ by, issue, artifact string }
	var documents []written
	for _, build := range []struct{ writer, other *dispatchProcess }{{previous, current}, {current, previous}} {
		by, other := builds.buildName(build.writer), builds.buildName(build.other)
		issue, artifact := createDocument(t, build.writer, project, "A document of the "+by, spec)
		documents = append(documents, written{by, issue, artifact})
		if requireValues(artifact, build.writer) == 0 {
			t.Fatalf("the %s wrote no block of its document", by)
		}
		appendParagraph(t, build.other, artifact, "A block that the "+other+" added.")
		if added := requireValues(artifact, build.other); added != 1 {
			t.Errorf("the %s added %d blocks to the document of the %s, want 1", other, added, by)
		}
		build.writer.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			jsonBody(t, map[string]any{"body": "See dispatch://" + issue + "/spec#b-r1."}), http.StatusCreated)
	}
	for _, document := range documents {
		waitForSettlementOwed(t, builds.database, document.artifact, false)
	}
	wakeTwoBuildBlockIndex(t, builds.database)
	for _, document := range documents {
		awaitReferencesSettled(t, builds, document.artifact)
	}
	waitForNoOwnerOwedWindows(t, builds.database)

	cut := databaseCutNow(t, builds.database)
	read := func() map[string]string {
		t.Helper()
		answers := map[string]string{}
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
				answers[path] = now
				if strings.Contains(path, "/references?to=") && !strings.Contains(now, "/comment/") {
					t.Errorf("GET %s names no comment, so it compares no reference to a block: %s", path, now)
				}
				if before != now {
					t.Errorf("%s of the document of the %s: the %s answers\n  %s\nand the %s\n  %s",
						path, document.by, builds.previousName(), before, builds.currentName(), now)
				}
			}
		}
		return answers
	}
	answers := read()

	requireBlockValuesLine(t, runTwoBuildStoreCensus(t, builds), "rows_without_a_node=0", "nodes_without_a_row=0")
	runCurrentCommand(t, builds, []int{0}, "graph-copies", "--delete")
	for _, document := range documents {
		var blocks, values int
		if err := builds.database.Pool.QueryRow(context.Background(), `
			select count(distinct b.id), count(v.seq)
			from artifacts a
			join graph_nodes b on b.kind = 'block' and split_part(b.id, '#', 1) = a.ref_key
			left join graph_tuples v on v.from_kind = b.kind and v.from_id = b.id and v.kind in ('project', 'visibility')
			where a.id = $1::uuid
		`, document.artifact).Scan(&blocks, &values); err != nil {
			t.Fatalf("count the blocks of %s and the values they state: %v", document.artifact, err)
		}
		if blocks == 0 || values != 0 {
			t.Errorf("after the command, the document of the %s has %d blocks that state %d values, want none", document.by, blocks, values)
		}
	}
	for path, now := range read() {
		if now != answers[path] {
			t.Errorf("GET %s answers another body after the command:\n  %s\nwant\n  %s", path, now, answers[path])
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
