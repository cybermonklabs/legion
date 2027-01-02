//go:build twobuild && testhooks

package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The previous release serves beside this tree's migrations while a release rolls, and it serves
// them alone after a rollback.
func TestThePreviousReleaseServesTheSchemaOfThisTree(t *testing.T) {
	t.Parallel()
	build := openPreviousBuild(t)
	b := twoBuildsOn(t, build, twoBuildCurrentBeside(t, build), storetest.Open(t))
	facts.DropHandWrittenRows(t, b.database.Pool)
	t.Cleanup(func() {
		for _, process := range []*dispatchProcess{b.previous(), b.current()} {
			if t.Failed() && process != nil {
				t.Logf("the %s's output:\n%s", b.buildName(process), process.Output.String())
			}
		}
	})
	dispatchSlots.reserve(t, 2)
	wakes := map[string]string{blockIndexWakeSetting: "1"}
	previous := b.startPrevious(t, wakes)
	waitReadyz(t, previous)
	t.Logf("the build of %s is ready", shortCommit(build.commit))
	requireWordCountRefreshSkipped(t, b, previous)
	options := b.options(wakes)
	options.WebDist = lanePage(t)
	b.b = b.executable.start(t, b.databaseURL(t), options)
	issue, document := seedThroughTheEarlierBuild(t, previous, b.databaseURL(t))
	previous.call(t, http.MethodPost, "/api/v2/priorities", `{"id":"prev","title":"Written by the previous release"}`, http.StatusCreated)
	for _, page := range []string{
		"/",
		"/api/v1/inbox",
		"/api/v2/broadcasts",
		"/api/v1/priorities",
		"/api/v1/projects",
		"/api/v1/projects/" + seedProject + "/artifacts",
		"/api/v1/issues?project=" + seedProject,
		"/api/v1/issues/" + issue,
		"/api/v1/issues/" + issue + "/comments",
		"/api/v1/issues/" + issue + "/asks",
		"/api/v1/issues/" + issue + "/artifacts",
		"/api/v1/artifacts/" + document,
		"/api/v1/search?q=upgrade",
		"/api/v2/issues?project=" + seedProject,
	} {
		if _, err := previous.tryCall(http.MethodGet, page, "", http.StatusOK); err != nil {
			t.Error(err)
		}
	}
	previous.documentText(t, document)
	waitTwoBuildReady(t, b.current())
	requireWritesFoundBySearch(t, b.previousName(), previous, "before")
	requireWritesFoundBySearch(t, b.currentName(), b.current(), "after")
	items := writeItemsFromBothBuildsAtOnce(t, b)
	stop(t, previous, b.current())
	requireVectorsOfTheNewestTexts(t, b, items)
	requireNoMissingObjectLogged(t, b)
}

type embeddedItem struct{ kind, owner, newest string }

func writeItemsFromBothBuildsAtOnce(t *testing.T, b *twoBuilds) []embeddedItem {
	t.Helper()
	const hostTitle, spec = "The issue that both builds write on", "A spec that no build edits."
	host, _ := b.previous().createIssueIn(t, seedProject, hostTitle, "No text.\n")
	onHost := "/api/v1/issues/" + host
	kinds := []struct {
		word, kind, create, id, edit, field string
		fixed                               map[string]any
		owner                               func(id string) string
		text                                func(words string) string
	}{
		{
			word: "issue", kind: "issue", create: "/api/v1/issues", id: "key", edit: "/api/v1/issues/", field: "title",
			fixed: map[string]any{"project": seedProject, "spec": spec, "force": true},
			owner: func(key string) string { return key },
			text:  func(title string) string { return title + "\n\n" + spec },
		},
		{
			word: "comment", kind: refs.ItemComment.WindowKind(), create: onHost + "/comments", id: "id", edit: "/api/v1/comments/", field: "body",
			owner: refs.ItemComment.WindowOwnerKey,
			text:  func(body string) string { return hostTitle + "\n\n" + body },
		},
		{
			word: "ask", kind: refs.ItemAsk.WindowKind(), create: onHost + "/asks", id: "id", edit: "/api/v1/asks/", field: "question",
			fixed: map[string]any{"options": []map[string]string{{"label": "It does"}, {"label": "It does not"}}},
			owner: refs.ItemAsk.WindowOwnerKey,
			text:  func(question string) string { return question + "\n\n" + question + "\n\nIt does\n\nIt does not" },
		},
		{
			word: "message", kind: refs.ItemMessage.WindowKind(), create: onHost + "/messages", id: "id", edit: "/api/v1/messages/", field: "body",
			fixed: map[string]any{"target": "session:" + seedAsker, "delivery": "aside"},
			owner: refs.ItemMessage.WindowOwnerKey,
			text:  func(body string) string { return hostTitle + "\n\n" + body },
		},
	}
	creates := []rollJob{{build: "previous", process: b.previous()}, {build: "current", process: b.current()}}
	edits := slices.Clone(creates)
	words := func(job rollJob, word, round string) string { return "The " + word + job.build + round }
	for at := range creates {
		for _, kind := range kinds {
			body := maps.Clone(kind.fixed)
			if body == nil {
				body = map[string]any{}
			}
			body[kind.field] = words(creates[at], kind.word, "first")
			creates[at].requests = append(creates[at].requests, rollRequest{http.MethodPost, kind.create, jsonBody(t, body), http.StatusCreated})
		}
	}
	writes := &rollWrites{}
	created := writes.atOnce(creates)
	writes.requireLanded(t, "the creates of both builds")
	writes.requireOverlap(t)
	waitForNoItemOwedWindows(t, b)
	var items []embeddedItem
	for at := range edits {
		writer := 1 - at
		for n, kind := range kinds {
			var answer map[string]any
			if err := json.Unmarshal(created[writer][n], &answer); err != nil {
				t.Fatalf("read the %s that the %s build created: %v: %s", kind.word, creates[writer].build, err, created[writer][n])
			}
			id, _ := answer[kind.id].(string)
			if id == "" {
				t.Fatalf("the %s that the %s build created has no %s: %s", kind.word, creates[writer].build, kind.id, created[writer][n])
			}
			newest := words(creates[writer], kind.word, "newest")
			edits[at].requests = append(edits[at].requests, rollRequest{http.MethodPatch, kind.edit + id, jsonBody(t, map[string]string{kind.field: newest}), http.StatusOK})
			items = append(items, embeddedItem{kind: kind.kind, owner: kind.owner(id), newest: kind.text(newest)})
		}
	}
	writes.atOnce(edits)
	writes.requireLanded(t, "the edits of both builds")
	writes.requireOverlap(t)
	waitForNoItemOwedWindows(t, b)
	return items
}

func waitForNoItemOwedWindows(t *testing.T, b *twoBuilds) {
	t.Helper()
	waitForBlockIndex(t, b.database, "the block index to owe no comment, ask or message its windows", `select `+noItemOwedWindows)
}

func requireVectorsOfTheNewestTexts(t *testing.T, b *twoBuilds, items []embeddedItem) {
	t.Helper()
	apitest.ProcessAllPending(t, b.database, embed.NewDev())
	var waiting []string
	if err := b.database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(format('%s %s: %s', kind, id, text_snapshot)), '{}') from embedding_queue`).Scan(&waiting); err != nil {
		t.Fatalf("read the queue of texts without a vector: %v", err)
	}
	if len(waiting) > 0 {
		t.Errorf("once the queue was worked off it holds\n%s", strings.Join(waiting, "\n"))
	}
	requireNewestVectors(t, b, items)
}

func requireNewestVectors(t *testing.T, b *twoBuilds, items []embeddedItem) {
	t.Helper()
	texts := make([]string, len(items))
	for i, item := range items {
		texts[i] = item.newest
	}
	vectors, err := embed.NewDev().Embed(t.Context(), texts, embed.InputDocument)
	if err != nil {
		t.Fatalf("embed the newest texts: %v", err)
	}
	for i, item := range items {
		var held []string
		var newest bool
		if err := b.database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(text_snapshot), '{}'), coalesce(bool_and(embedding = $3::vector), false)
			from embeddings where kind = $1 and split_part(id, '#', 1) = $2`, item.kind, item.owner, embed.Literal(vectors[i])).Scan(&held, &newest); err != nil {
			t.Fatalf("read the vector of %s %s: %v", item.kind, item.owner, err)
		}
		if len(held) != 1 || !newest {
			t.Errorf("%s %s holds vectors beside the texts %q, want the vector of %q alone", item.kind, item.owner, held, item.newest)
		}
	}
}

func requireNoMissingObjectLogged(t *testing.T, b *twoBuilds) {
	t.Helper()
	_, dropped := b.database.Pool.Exec(t.Context(), `select search from issues`)
	if dropped == nil {
		t.Fatal("control: a statement on issues.search succeeds, want the column dropped")
	}
	control := cloudLogForm.info(t, "dispatch: a statement on a dropped column", slog.String("error", dropped.Error()))
	for _, process := range []*dispatchProcess{b.previous(), b.current()} {
		output := process.Output.String()
		missing := loggedMissingObjects(output)
		if len(missing) > 0 {
			t.Errorf("the %s logged a missing table, column or function:\n%s", b.buildName(process), strings.Join(missing, "\n"))
		}
		if found := loggedMissingObjects(output + control); len(found) != len(missing)+1 {
			t.Errorf("control: the %s's output with the line %q added has %d such lines, want %d", b.buildName(process), control, len(found), len(missing)+1)
		}
	}
}

func requireWritesFoundBySearch(t *testing.T, name string, server *dispatchProcess, tag string) {
	t.Helper()
	found := func(what, word, id string) {
		t.Helper()
		word += tag
		testwait.Until(t, "a search of the "+name+" for "+word+" to find "+what, func() (string, bool) {
			answer := server.call(t, http.MethodGet, "/api/v1/search?keywords_only=true&q="+word, "", http.StatusOK)
			var page struct{ Results []struct{ ID string } }
			if err := json.Unmarshal(answer, &page); err != nil {
				t.Fatalf("read the search for %s: %v: %s", word, err, answer)
			}
			return string(answer), slices.ContainsFunc(page.Results, func(hit struct{ ID string }) bool { return hit.ID == id })
		})
	}
	issue, spec := server.createIssueIn(t, seedProject, "Quokkaline"+tag+" ledger"+tag, "The heron"+tag+" waits at the lock.\n")
	found("the new issue by its title", "quokkaline", issue)
	found("the new issue's spec", "heron", spec)
	server.call(t, http.MethodPatch, "/api/v1/issues/"+issue, `{"title":"Narwhaline`+tag+` ledger`+tag+`"}`, http.StatusOK)
	found("the issue by its changed title", "narwhaline", issue)
	server.call(t, http.MethodPost, "/api/v1/artifacts/"+spec+"/edits", `{"ops":[{"op":"replace","find":"heron`+tag+`","with":"axolotline`+tag+`"}]}`, http.StatusOK)
	found("the spec by a word of its new version", "axolotline", spec)
	comment := seededID(t, "the comment", server.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", `{"body":"The pangoline`+tag+` sleeps."}`, http.StatusCreated))
	found("the new comment", "pangoline", comment)
	ask := seededID(t, "the ask", seedAgentCall(t, server, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": "Does the ocelotline" + tag + " wake" + tag + "?",
		"options":  []map[string]string{{"label": "It does"}, {"label": "It does not"}},
		"actor":    seedSession(seedAsker),
	}, http.StatusCreated))
	found("the new ask", "ocelotline", ask)
	message := seededID(t, "the message", server.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/messages",
		jsonBody(t, map[string]string{"body": "The capybaraline" + tag + " swims.", "target": "session:" + seedAsker, "delivery": "aside"}), http.StatusCreated))
	found("the new message", "capybaraline", message)
}

func requireWordCountRefreshSkipped(t *testing.T, b *twoBuilds, previous *dispatchProcess) {
	t.Helper()
	const skipped = "the search term statistics refresh reads and writes nothing, since an input it reads is gone"
	server, err := os.ReadFile(b.build.path("envoy-dispatch"))
	if err != nil {
		t.Fatalf("read the previous release's server: %v", err)
	}
	if !bytes.Contains(server, []byte(skipped)) {
		t.Log("the previous release holds no refresh of the older word counts")
		return
	}
	testwait.Until(t, "the previous release's refresh of the older word counts, which one process a period runs, to skip itself", func() (withOutput[string], bool) {
		return readWith("its output", previous.Output), strings.Contains(previous.Output.String(), skipped)
	})
	var counted int
	if err := b.database.Pool.QueryRow(t.Context(), `select count(*) from search_term_totals`).Scan(&counted); err != nil {
		t.Fatalf("count the older word counts: %v", err)
	}
	if counted != 0 {
		t.Errorf("the refresh that skips itself counted %d projects, want none", counted)
	}
}
