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

// TestThePreviousReleaseWritesLinksWhileThisBuildCopiesThem: the previous release writes documents, comments and
// messages. Then text_links is empty, as it is before the fill, and the previous release goes on writing beside the
// fill of this build. At last a server of this build writes the same kinds of text in turn with it. At the end both
// places hold the same links.
func TestThePreviousReleaseWritesLinksWhileThisBuildCopiesThem(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	noJobs := map[string]string{"DISPATCH_TABLE_COPIES": "off"}
	previous, pool := builds.startPrevious(t, noJobs), builds.database.Pool
	project := uniqueProjectKey(t, "TL")
	previous.createProject(t, project, "Links copied")
	target, _ := createDocument(t, previous, project, "The target", "# The target\n\n:::requirement{#r1}\nA requirement.\n:::\n")
	write := func(server *dispatchProcess, round int) {
		cites := fmt.Sprintf("Round %d cites dispatch://%s and dispatch://%s/spec#b-r1.", round, target, target)
		issue, _ := createDocument(t, server, project, fmt.Sprintf("Cites in round %d", round), "# Cites\n\n"+cites+"\n\nAgain: dispatch://"+target+"\n")
		for _, kind := range blockItemKinds {
			kind.write(t, server, issue, cites)
		}
		owner := "/api/v1/issues/" + issue + "/artifacts"
		uploadText(t, server, owner, "spec.md", "# Cites\n\nOnly dispatch://"+target+" now.\n", server.uploadBase(t, owner, "spec.md"))
	}

	for round := range 5 {
		write(previous, round)
	}
	builds.beginTableCopy(t, refs.TextLinksCopy)

	steps := tablecopytest.Of(t, pool, refs.TextLinksCopy, func() tablecopytest.Job {
		log := slog.New(slog.DiscardHandler)
		return builds.database.NewTableCopyJob(refs.TextLinksCopy, refs.NewTextLinks(log), log, clock.Real(), 0)
	})
	filled := make(chan error, 1)
	go func() { filled <- steps.Run(testwait.Context(t)) }()
	for round := range 5 {
		write(previous, 5+round)
	}
	if err := testwait.Receive(t, "the fill beside the previous release", filled); err != nil {
		t.Fatalf("fill text_links: %v", err)
	}
	current := builds.startCurrent(t, noJobs)
	for round := range 5 {
		write(current, 10+2*round)
		write(previous, 11+2*round)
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
	if links < 60 {
		t.Errorf("the comparison read %d links, want at least the 60 that the two releases wrote", links)
	}
}
