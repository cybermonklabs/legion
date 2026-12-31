//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The release before reads a document and a conversation whose rows are in the shorter form, as it does after a
// rollback. It logs each answer beside this build's, first with every row whole and then with the shorter rows, and
// fails on its own set-up alone.
func TestTheReleaseBeforeReadsTheShorterRows(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, upkeepBlockIndexWake())
	current := builds.startCurrent(t, upkeepBlockIndexWake())
	project := uniqueProjectKey(t, "RBK")
	current.createProject(t, project, "The rows that the release before reads")
	issue, artifact := createDocument(t, current, project, "A document of shorter rows",
		"An opening paragraph.\n\n:::requirement{#r1}\nEvery write is idempotent.\n:::\n")
	appendParagraph(t, current, artifact, "A block of the second version.")
	current.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		jsonBody(t, map[string]any{"body": "See dispatch://" + issue + "/spec#b-r1."}), http.StatusCreated)
	var message struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(current.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/messages",
		jsonBody(t, map[string]any{"body": "Every write keeps its order."}), http.StatusCreated), &message); err != nil || message.ID == "" {
		t.Fatalf("read the id of the message: %q, %v", message.ID, err)
	}

	type node struct {
		Address  string `json:"address"`
		State    string `json:"state"`
		Revision string `json:"revision"`
	}
	operations := "/api/v2/issues/" + issue + "/node-operations"
	ask := func(p *dispatchProcess, header http.Header, op map[string]any) httpAnswer {
		t.Helper()
		body := map[string]any{"ops": []map[string]any{op}}
		if header.Get("Authorization") != "" {
			body["actor"] = map[string]string{"kind": "session", "id": "ses_rollback_reader"}
		}
		return p.send(t, http.MethodPost, operations, jsonBody(t, body), header)
	}
	operate := func(header http.Header, op map[string]any) node {
		t.Helper()
		answer := ask(current, header, op)
		var wrote struct {
			Nodes []node `json:"nodes"`
		}
		if err := json.Unmarshal(answer.body, &wrote); err != nil || answer.status != http.StatusOK || len(wrote.Nodes) != 1 {
			t.Fatalf("the operation %v answers %s (%v), want one node", op, answer, err)
		}
		return wrote.Nodes[0]
	}
	propose := func(header http.Header, text string) node {
		t.Helper()
		return operate(header, map[string]any{"op": "create", "kind": "requirement", "text": text, "under": "dispatch://" + issue + "/message/" + message.ID})
	}
	person, agent := asUser(dispatchTestLogin), agentBearer()
	reworded := propose(agent, "A requirement that a person rewords.")
	operate(person, map[string]any{"op": "text", "node": reworded.Address, "revision": reworded.Revision, "text": "The words of a person."})
	for _, drop := range []struct {
		by   http.Header
		text string
	}{{person, "A requirement that its writer withdraws."}, {agent, "A requirement that a person rejects."}} {
		made := propose(drop.by, drop.text)
		if gone := operate(person, map[string]any{"op": "delete", "node": made.Address, "revision": made.Revision}); gone.State != "gone" {
			t.Fatalf("the deleted requirement %q is %s, want gone", drop.text, gone.State)
		}
	}

	waitForSettled(t, builds, artifact)
	wakeTwoBuildBlockIndex(t, builds.database)
	awaitReferencesSettled(t, builds, artifact)
	waitForNoOwnerOwedWindows(t, builds.database)

	past := "as_of=" + url.QueryEscape(databaseCutNow(t, builds.database).String())
	document, block := url.QueryEscape("dispatch://"+issue+"/spec"), url.QueryEscape("dispatch://"+issue+"/spec#b-r1")
	compare := func(rows string) {
		t.Helper()
		log := func(what string, before, now httpAnswer) {
			verdict := "SAME"
			if before.String() != now.String() {
				verdict = "DIFFERS"
			}
			t.Logf("ROLLBACK %s, %s, %s\n  %s: %s\n  %s: %s", verdict, rows, what, builds.previousName(), before, builds.currentName(), now)
		}
		for _, path := range []string{
			"/api/v1/issues/" + issue + "/artifacts/spec/blocks",
			"/api/v1/issues/" + issue + "/artifacts/spec/blocks?" + past,
			"/api/v1/artifacts/" + artifact + "/text?blocks=true",
			"/api/v1/artifacts/" + artifact + "/text?blocks=true&" + past,
			"/api/v1/references?to=" + document,
			"/api/v1/references?to=" + block,
			"/api/v1/references?from=" + block,
			"/api/v2/references?to=" + document,
			"/api/v2/references?to=" + document + "&kind=part_of",
			"/api/v2/references?to=" + block,
			"/api/v1/issues/" + issue,
			"/api/v2/issues/" + issue + "/nodes",
			"/api/v2/issues/" + issue + "/tree?view=conversation",
		} {
			log("GET "+path, previous.send(t, http.MethodGet, path, "", person), current.send(t, http.MethodGet, path, "", person))
		}
		blind := map[string]any{"op": "text", "node": reworded.Address, "text": "The words of an agent that read no revision."}
		log("POST "+operations+", which this build refuses", ask(previous, agent, blind), ask(current, agent, blind))
	}
	compare("every row whole")
	storetest.LeaveWritersToEvents(t, builds.database)
	storetest.LeaveFirstRowsToPlacements(t, builds.database)
	compare("the shorter rows")
}

func TestTwoBuildsReadTheBlocksOfEachOthersDocumentsAlike(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	execV1(t, builds.database, "pause the key fill before it begins, so that graph-copies may delete", `update key_fill_control set paused = true`)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, upkeepBlockIndexWake())
	current := builds.startCurrent(t, upkeepBlockIndexWake())
	project := uniqueProjectKey(t, "BLK")
	current.createProject(t, project, "Two builds' document blocks")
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
	states := map[*dispatchProcess]int{}
	for _, build := range []struct{ writer, other *dispatchProcess }{{previous, current}, {current, previous}} {
		by, other := builds.buildName(build.writer), builds.buildName(build.other)
		issue, artifact := createDocument(t, build.writer, project, "A document of the "+by, spec)
		documents = append(documents, written{by, issue, artifact})
		blocks, values := stated(artifact)
		if build.writer == previous && values != 0 {
			states[previous] = 2
		}
		if blocks == 0 || values != states[build.writer]*blocks {
			t.Fatalf("the %s wrote %d blocks that state %d values, want blocks that state %d each", by, blocks, values, states[build.writer])
		}
		appendParagraph(t, build.other, artifact, "A block that the "+other+" added.")
		if after, still := stated(artifact); after != blocks+1 || still != values+states[build.other] {
			t.Errorf("once the %s added a block, the document of the %s has %d blocks that state %d values, want %d and %d",
				other, by, after, still, blocks+1, values+states[build.other])
		}
		build.writer.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			jsonBody(t, map[string]any{"body": "See dispatch://" + issue + "/spec#b-r1."}), http.StatusCreated)
	}
	for _, document := range documents {
		waitForSettled(t, builds, document.artifact)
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
	if deleted := runCurrentCommand(t, builds, []int{0}, "graph-copies", "--delete"); states[previous] != 0 && strings.Contains(deleted, "graph-copies: 0 project rows and 0 visibility rows deleted") {
		t.Errorf("the blocks that the %s wrote state values of their own, and the command deleted none:\n%s", builds.previousName(), deleted)
	}
	for _, document := range documents {
		if blocks, values := stated(document.artifact); blocks == 0 || values != 0 {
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
