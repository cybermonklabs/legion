package main

import (
	"regexp"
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
	"history-floor-drain",
	"issue-search-widen",
	"document-search-rebuild",
	"stored-order",
	"delivery-audit",
	"project-owner",
	"issue-records",
	"merge-window-tail",
}

// databaseURLNonReaders are the subcommands that do not read DATABASE_URL.
var databaseURLNonReaders = []string{
	"settings",
	"routes",
	"mounted-paths",
	"operating-limits",
	"openapi",
	"long-transactions",
	"production-hour",
	"serving-processes",
	"cause-paths",
}

// commandName is a backquoted word of the DATABASE_URL description that names a command, as every
// subcommand's name is spelled.
var commandName = regexp.MustCompile("`([a-z]+(?:-[a-z]+)*)`")

// Each subcommand is listed once, as a reader of DATABASE_URL or as no reader, and the setting names
// each reader and no other command, so the settings table tells an operator every command that needs
// the database: a new subcommand fails here until it is listed, and a gone one until it is struck
// from its list and from the description.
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
	listed := slices.Concat(databaseURLReaders, databaseURLNonReaders)
	times := map[string]int{}
	for _, name := range listed {
		times[name]++
	}
	for _, command := range subcommands {
		if count := times[command.name]; count != 1 {
			t.Errorf("%s is listed %d times among the readers and the non-readers of DATABASE_URL, want once", command.name, count)
		}
	}
	for _, name := range listed {
		if !slices.ContainsFunc(subcommands, func(command subcommand) bool { return command.name == name }) {
			t.Errorf("%s is listed among the readers or the non-readers of DATABASE_URL, and is no subcommand", name)
		}
	}
	for _, name := range databaseURLReaders {
		if !strings.Contains(description, "`"+name+"`") {
			t.Errorf("%s reads DATABASE_URL, and the setting's description does not name it", name)
		}
	}
	for _, match := range commandName.FindAllStringSubmatch(description, -1) {
		if !slices.Contains(databaseURLReaders, match[1]) {
			t.Errorf("the setting's description names %s, which is no listed reader of DATABASE_URL", match[1])
		}
	}
}
