//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestThePreviousReleaseEditsWhileThisBuildCopiesEditions: the previous release writes, edits, answers
// and deletes comments and questions, first without the triggers of text_editions, so that only the old
// tables have their editions, and then beside the fill of this build. At the end both places hold the
// same editions.
func TestThePreviousReleaseEditsWhileThisBuildCopiesEditions(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 1)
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
			if _, err := pool.Exec(testwait.Context(t), `alter table `+table+` `+mode+` trigger text_editions_follow`); err != nil {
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

	editions := &refs.TextEditions{}
	step := func(run func(tx pgx.Tx) error) error {
		return pool.InBackground(testwait.Context(t), store.BackgroundStep{
			Name: "table-copies", Hold: -1,
			Opening: func(_ context.Context, tx pgx.Tx, _ int) error { return run(tx) },
			Work:    func(context.Context, pgx.Tx) error { return nil },
		})
	}
	filled := make(chan error, 1)
	go func() {
		var place json.RawMessage
		for done := false; !done; {
			var next json.RawMessage
			if err := step(func(tx pgx.Tx) (err error) {
				next, _, done, err = editions.Fill(testwait.Context(t), tx, place)
				return err
			}); err != nil {
				filled <- err
				return
			}
			place = next
		}
		filled <- nil
	}()
	for round := range 4 {
		write(4 + round)
	}
	if err := testwait.Receive(t, "the fill beside the previous release", filled); err != nil {
		t.Fatalf("fill text_editions: %v", err)
	}
	var open []store.OpenTableCopyItem
	if err := step(func(tx pgx.Tx) (err error) {
		open, err = store.ReadTableCopyOpen(testwait.Context(t), tx, refs.TextEditionsCopy, []string{store.TableCopyFailed, store.TableCopyToBuild}, store.OpenTableCopyItem{}, 100)
		return err
	}); err != nil {
		t.Fatalf("read the texts that stand open: %v", err)
	}
	for _, item := range open {
		if err := step(func(tx pgx.Tx) error { return editions.Again(testwait.Context(t), tx, item) }); err != nil {
			t.Fatalf("copy %s %s again: %v", item.Kind, item.ID, err)
		}
	}

	var place json.RawMessage
	counts := map[string]int64{}
	for done := false; !done; {
		if err := step(func(tx pgx.Tx) error {
			compared, err := editions.Compare(testwait.Context(t), tx, place)
			if err != nil {
				return err
			}
			for _, item := range compared.Differs {
				t.Errorf("the editions of %s %s differ: %s", item.Kind, item.ID, item.Detail)
			}
			if compared.Waits {
				t.Errorf("a text still stands open")
			}
			for name, count := range compared.Counts {
				counts[name] += count
			}
			place, done = compared.Next, compared.Done
			return nil
		}); err != nil {
			t.Fatalf("compare text_editions: %v", err)
		}
	}
	if counts["editions"] < 60 || counts["lost"] > 0 || counts["behind"] > 0 {
		t.Errorf("the comparison counted %v, want at least 60 editions, each with its words", counts)
	}
}
