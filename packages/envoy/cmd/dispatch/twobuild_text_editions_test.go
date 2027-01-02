//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestThePreviousReleaseEditsWhileThisBuildCopiesEditions: the previous release writes, edits, answers
// and deletes comments and questions, first without the triggers of text_editions, so that only the old
// tables have their editions, and then beside the fill of this build. At the end both places hold the
// same editions.
func TestThePreviousReleaseEditsWhileThisBuildCopiesEditions(t *testing.T) {
	t.Parallel()
	openReleaseBeforeBuild(t)
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 1)
	builds.beginTableCopy(t, refs.TextEditionsCopy)
	previous, pool := builds.startPrevious(t, map[string]string{"DISPATCH_TABLE_COPIES": "off"}), builds.database.Pool
	project := uniqueProjectKey(t, "TE")
	previous.createProject(t, project, "Editions copied")
	issue, _ := createDocument(t, previous, project, "Edited texts", "# Edited\n\nWords.\n")
	created := func(route, body string) string {
		var made struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(previous.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/"+route, body, http.StatusCreated), &made); err != nil || made.ID == "" {
			t.Fatalf("decode the answer to a new one of the %s: %v", route, err)
		}
		return made.ID
	}
	comments, asks := []string{}, []string{}
	edit := func(round int) {
		words := fmt.Sprintf("Round %d.\n\nA part that stays.\n\n- one\n- two in round %d\n", round, round)
		for _, id := range comments {
			previous.call(t, http.MethodPatch, "/api/v1/comments/"+id, jsonBody(t, map[string]string{"body": words}), http.StatusOK)
		}
		for index, id := range asks {
			previous.call(t, http.MethodPatch, "/api/v1/asks/"+id, jsonBody(t, map[string]any{
				"question": fmt.Sprintf("Which one in round %d?", round), "options": []map[string]string{{"label": "no"}, {"label": "yes", "description": fmt.Sprint(index)}},
			}), http.StatusOK)
		}
	}
	write := func(round int) {
		comments = append(comments, created("comments", jsonBody(t, map[string]string{"body": "First words.\n\nA part that stays.\n"})))
		asks = append(asks, created("asks", `{"question":"Which one?","options":[{"label":"yes"},{"label":"no"}]}`))
		edit(round)
		gone := created("comments", jsonBody(t, map[string]string{"body": "Words that go."}))
		previous.call(t, http.MethodDelete, "/api/v1/comments/"+gone, "", http.StatusOK)
		answered := created("asks", `{"question":"Shall we?","options":[{"label":"yes"},{"label":"no"}]}`)
		previous.call(t, http.MethodPost, "/api/v1/asks/"+answered+"/answer", `{"selected":["yes"],"text":"At once.","expected_edited_at":null}`, http.StatusOK)
	}
	follow := func(mode string) {
		for _, table := range []string{"comment_block_state", "ask_block_state", "post_body_history", "comment_block_texts"} {
			if _, err := pool.Exec(testwait.Context(t), `alter table `+table+` `+mode+` trigger text_editions_follow_once`); err != nil {
				t.Fatalf("%s the trigger of %s: %v", mode, table, err)
			}
		}
	}

	follow("disable")
	for round := range 4 {
		write(round)
	}
	follow("enable always")
	var copied int
	if err := pool.QueryRow(testwait.Context(t), `select count(*) from text_editions`).Scan(&copied); err != nil || copied != 0 {
		t.Fatalf("before the fill text_editions holds %d rows (%v), want none", copied, err)
	}

	ctx, stop := context.WithCancel(t.Context())
	job := builds.database.NewTableCopyJob(refs.TextEditionsCopy, &refs.TextEditions{}, slog.New(slog.NewTextHandler(t.Output(), nil)), clock.Real(), 10*time.Millisecond)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		job.Run(ctx)
	}()
	defer func() {
		stop()
		testwait.ReceiveInCleanup(t, "the end of the job", ended)
	}()
	for round := range 4 {
		write(4 + round)
	}

	written := time.Now()
	var equal bool
	var differs string
	var counts map[string]int64
	testwait.Eventually(t, "a comparison that began after the last write", func() bool {
		if _, err := pool.Exec(t.Context(), `update table_copies set place = place - 'compare_ended_at' where copy = $1 and compare_started_at < $2`, refs.TextEditionsCopy, written); err != nil {
			t.Fatal(err)
		}
		var done bool
		if err := pool.QueryRow(t.Context(), `
			select coalesce(compare_started_at >= $2 and (place ->> 'compare_ended_at')::timestamptz >= compare_started_at, false), compared_at is not null, coalesce(counts, '{}'),
				(select coalesce(string_agg(concat_ws(' ', o.kind, o.id, o.detail), ', '), '') from table_copy_open o where o.copy = $1 and o.why = 'differs')
			from table_copies where copy = $1`, refs.TextEditionsCopy, written).Scan(&done, &equal, &counts, &differs); err != nil {
			t.Fatal(err)
		}
		return done && (equal || differs != "")
	})
	if differs != "" {
		t.Errorf("the editions of these texts differ: %s", differs)
	}
	if counts["editions"] < 60 || counts["lost"] > 0 || counts["behind"] > 0 {
		t.Errorf("the comparison counted %v, want at least 60 editions, each with its words", counts)
	}
}
