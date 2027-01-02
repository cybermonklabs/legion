//go:build twobuild

package main

import (
	"fmt"
	"log/slog"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/tablecopytest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestThePreviousReleaseWritesLinksWhileThisBuildCopiesThem: the previous release writes documents,
// comments and messages, first without the triggers of text_links, so that only the old tables have
// their links, and then beside the fill of this build. At the end both places hold the same links.
//
// The copy begins again first. Where this build is also the earlier one, its server has already run the
// job on the empty database, and the job only compares a copy that is filled.
func TestThePreviousReleaseWritesLinksWhileThisBuildCopiesThem(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 1)
	builds.beginTableCopy(t, refs.TextLinksCopy)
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
			if _, err := pool.Exec(testwait.Context(t), `alter table `+table+` `+mode+` trigger text_links_follow_insert, `+mode+` trigger text_links_follow_update, `+mode+` trigger text_links_follow_delete`); err != nil {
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

	steps := tablecopytest.Of(t, pool, refs.TextLinksCopy, func() tablecopytest.Job {
		log := slog.New(slog.DiscardHandler)
		return builds.database.NewTableCopyJob(refs.TextLinksCopy, refs.NewTextLinks(log), log, clock.Real(), 0)
	})
	filled := make(chan error, 1)
	go func() { filled <- steps.Run(testwait.Context(t)) }()
	for round := range 5 {
		write(5 + round)
	}
	if err := testwait.Receive(t, "the fill beside the previous release", filled); err != nil {
		t.Fatalf("fill text_links: %v", err)
	}
	if _, err := pool.Exec(testwait.Context(t), `update table_copies set place = place - 'compare_ended_at' where copy = $1`, refs.TextLinksCopy); err != nil {
		t.Fatalf("ask for another comparison: %v", err)
	}
	if err := steps.Run(testwait.Context(t)); err != nil {
		t.Fatalf("copy the open texts again and compare text_links: %v", err)
	}
	var equal bool
	var links int
	var open string
	if err := pool.QueryRow(testwait.Context(t), `
		select compared_at is not null, coalesce((counts ->> 'links')::int, 0),
			(select coalesce(string_agg(concat_ws(' ', kind, id, why, detail), ', '), '') from table_copy_open where table_copy_open.copy = table_copies.copy)
		from table_copies where copy = $1`, refs.TextLinksCopy).Scan(&equal, &links, &open); err != nil {
		t.Fatalf("read the comparison of text_links: %v", err)
	}
	if !equal || open != "" {
		t.Errorf("the comparison found equal: %t, and open are %q", equal, open)
	}
	if links < 30 {
		t.Errorf("the comparison read %d links, want at least the 30 that the previous release wrote", links)
	}
}
