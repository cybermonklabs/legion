//go:build twobuild && testhooks

package main

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/testwait"
)

func withoutEmbedder() map[string]string { return map[string]string{"DISPATCH_TEST_EMBEDDER_OFF": "1"} }

func withDevEmbedder() map[string]string { return map[string]string{"DISPATCH_DEV_EMBEDDER": "1"} }

func TestATextThatWaitsForItsVectorGetsItFromTheNextRelease(t *testing.T) {
	t.Parallel()
	b := newTwoBuildsOnThePreviousSchema(t)
	previous := b.startPrevious(t, withoutEmbedder())
	items := leaveTextsWithoutVectors(t, b, previous)
	stop(t, previous)
	b.migrateLane(t, b.executable)
	b.startCurrent(t, withDevEmbedder())
	requireWaitingTextsGetVectors(t, b, items)
}

func TestATextThatWaitsForItsVectorGetsItFromThePreviousReleaseAfterARollback(t *testing.T) {
	t.Parallel()
	b := newTwoBuilds(t)
	current := b.startCurrent(t, withoutEmbedder())
	items := leaveTextsWithoutVectors(t, b, current)
	stop(t, current)
	b.startPrevious(t, withDevEmbedder())
	requireWaitingTextsGetVectors(t, b, items)
}

func leaveTextsWithoutVectors(t *testing.T, b *twoBuilds, writer *dispatchProcess) []embeddedItem {
	t.Helper()
	const spec, title, body = "A spec that stays as it is.", "The title that waits for its vector", "The words that wait for their vector."
	project := uniqueProjectKey(t, "QTXT")
	writer.createProject(t, project, "Texts that wait through a change of release")
	issue, _ := writer.createIssueIn(t, project, "The first title", spec)
	comment := seededID(t, "the comment", writer.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", `{"body":"The first words."}`, http.StatusCreated))
	writer.call(t, http.MethodPatch, "/api/v1/issues/"+issue, jsonBody(t, map[string]string{"title": title}), http.StatusOK)
	writer.call(t, http.MethodPatch, "/api/v1/comments/"+comment, jsonBody(t, map[string]string{"body": body}), http.StatusOK)
	items := []embeddedItem{
		{kind: refs.ItemComment.WindowKind(), owner: refs.ItemComment.WindowOwnerKey(comment), newest: title + "\n\n" + body},
		{kind: "issue", owner: issue, newest: title + "\n\n" + spec},
	}
	want := []string{items[0].newest, items[1].newest}
	testwait.Until(t, "the newest text of the comment and of the issue, and no older one, to wait for a vector", func() (string, bool) {
		queued, stored := waitingAndStoredTexts(t, b, items)
		return fmt.Sprintf("waiting %q, with a vector %q", queued, stored), slices.Equal(queued, want) && len(stored) == 0
	})
	return items
}

func requireWaitingTextsGetVectors(t *testing.T, b *twoBuilds, items []embeddedItem) {
	t.Helper()
	testwait.Until(t, "no text of the comment or the issue to wait for a vector", func() (string, bool) {
		queued, stored := waitingAndStoredTexts(t, b, items)
		return fmt.Sprintf("waiting %q, with a vector %q", queued, stored), len(queued) == 0
	})
	requireNewestVectors(t, b, items)
}

func waitingAndStoredTexts(t *testing.T, b *twoBuilds, items []embeddedItem) (queued, stored []string) {
	t.Helper()
	kinds, owners := make([]string, len(items)), make([]string, len(items))
	for i, item := range items {
		kinds[i], owners[i] = item.kind, item.owner
	}
	if err := b.database.Pool.QueryRow(t.Context(), `with items as (select * from unnest($1::text[], $2::text[]) as i(kind, owner))
		select (select coalesce(array_agg(q.text_snapshot order by i.kind, q.id), '{}') from embedding_queue q
				join items i on i.kind = q.kind and i.owner = split_part(q.id, '#', 1)),
			(select coalesce(array_agg(e.text_snapshot order by i.kind, e.id), '{}') from embeddings e
				join items i on i.kind = e.kind and i.owner = split_part(e.id, '#', 1) where e.embedding is not null)`,
		kinds, owners).Scan(&queued, &stored); err != nil {
		t.Fatalf("read the texts that wait for a vector: %v", err)
	}
	return queued, stored
}
