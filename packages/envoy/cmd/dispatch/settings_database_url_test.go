package main

import (
	"slices"
	"strings"
	"testing"
)

// databaseURLReaders are the subcommands that read DATABASE_URL.
var databaseURLReaders = []string{
	"backfill-block-ids",
	"backfill-anchor-blocks",
	"backfill-graph-store",
	"restore-answered-asks", // kept for one release: decisions-step
	"convert-decisions",     // kept for one release: decisions-step
	"rebuild-refs",
	"redeliver-webhooks",
	"census",
	"versions",
	"backfill-files",
	"lens-kind-add",
	"premortem-convert",
	"keyword-versions-restore",
	"stored-order",
	"delivery-audit",
	"project-owner",
	"issue-records",
	"merge-window-tail",
}

// The DATABASE_URL setting names each subcommand that reads it, so the settings table tells an
// operator every command that needs the database; each name listed is a subcommand.
func TestTheDatabaseURLSettingNamesEachSubcommandThatReadsIt(t *testing.T) {
	var description string
	for _, each := range settings() {
		if each.Name == "DATABASE_URL" {
			description = each.Description
		}
	}
	if description == "" {
		t.Fatal("no setting is DATABASE_URL")
	}
	for _, name := range databaseURLReaders {
		if !slices.ContainsFunc(subcommands, func(command subcommand) bool { return command.name == name }) {
			t.Errorf("%s is listed as a reader of DATABASE_URL, and is no subcommand", name)
		}
		if !strings.Contains(description, "`"+name+"`") {
			t.Errorf("%s reads DATABASE_URL, and the setting's description does not name it", name)
		}
	}
}
