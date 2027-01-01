//go:build twobuild

package main

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestThePreviousReleaseWritesLinksWhileThisBuildCopiesThem: the previous release writes documents,
// comments and messages, first without the triggers of text_links, so that only the old tables have
// their links, and then beside the fill of this build. At the end both places hold the same links.
func TestThePreviousReleaseWritesLinksWhileThisBuildCopiesThem(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 1)
	previous, pool := builds.startPrevious(t, map[string]string{"DISPATCH_TABLE_COPIES": "off"}), builds.database.Pool
	project := uniqueProjectKey(t, "TL")
	previous.createProject(t, project, "Links copied")
	target, _ := createDocument(t, previous, project, "The target", "# The target\n\n:::requirement{#r1}\nA requirement.\n:::\n")
	write := func(round int) {
		cites := fmt.Sprintf("Round %d cites dispatch://%s and dispatch://%s/spec#b-r1.", round, target, target)
		issue, _ := createDocument(t, previous, project, fmt.Sprintf("Cites in round %d", round), "# Cites\n\n"+cites+"\n\nAgain: dispatch://"+target+"\n")
		for _, kind := range blockItemKinds {
			kind.write(t, previous, issue, cites)
		}
		owner := "/api/v1/issues/" + issue + "/artifacts"
		uploadText(t, previous, owner, "spec.md", "# Cites\n\nOnly dispatch://"+target+" now.\n", previous.uploadBase(t, owner, "spec.md"))
	}
	follow := func(mode string) {
		for _, table := range []string{"refs", "block_refs", "comment_block_refs", "message_block_refs", "ask_block_refs"} {
			if _, err := pool.Exec(testwait.Context(t), `alter table `+table+` `+mode+` trigger text_links_follow`); err != nil {
				t.Fatalf("%s the trigger of %s: %v", mode, table, err)
			}
		}
	}

	follow("disable")
	for round := range 5 {
		write(round)
	}
	follow("enable always")
	var copied int
	if err := pool.QueryRow(testwait.Context(t), `select count(*) from text_links where to_id like $1 || '%'`, target).Scan(&copied); err != nil || copied != 0 {
		t.Fatalf("before the fill text_links holds %d links to %s (%v), want none", copied, target, err)
	}

	links := &refs.TextLinks{}
	step := func(run func(tx pgx.Tx) error) error { return pgx.BeginFunc(testwait.Context(t), pool, run) }
	filled := make(chan error, 1)
	go func() {
		var place json.RawMessage
		for done := false; !done; {
			if err := step(func(tx pgx.Tx) (err error) {
				place, _, done, err = links.Fill(testwait.Context(t), tx, place)
				return err
			}); err != nil {
				filled <- err
				return
			}
		}
		filled <- nil
	}()
	for round := range 5 {
		write(5 + round)
	}
	if err := testwait.Receive(t, "the fill beside the previous release", filled); err != nil {
		t.Fatalf("fill text_links: %v", err)
	}
	if err := step(func(tx pgx.Tx) error {
		open, err := store.ReadTableCopyOpen(testwait.Context(t), tx, refs.TextLinksCopy, []string{store.TableCopyFailed, store.TableCopyToBuild}, store.OpenTableCopyItem{}, 100)
		for _, item := range open {
			if err := links.Again(testwait.Context(t), tx, item); err != nil {
				return err
			}
		}
		return err
	}); err != nil {
		t.Fatalf("copy the texts again that stand open: %v", err)
	}

	var place json.RawMessage
	counts := map[string]int64{}
	for done := false; !done; {
		if err := step(func(tx pgx.Tx) error {
			compared, err := links.Compare(testwait.Context(t), tx, place)
			if err != nil {
				return err
			}
			for _, item := range compared.Differs {
				t.Errorf("the links of %s %s differ: %s", item.Kind, item.ID, item.Detail)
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
			t.Fatalf("compare text_links: %v", err)
		}
	}
	if counts["links"] < 30 {
		t.Errorf("the comparison read %d links, want at least the 30 that the previous release wrote", counts["links"])
	}
}
