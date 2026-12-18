package main

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"
)

// The DATABASE_URL setting names each subcommand that refuses to run without it, so the settings
// table tells an operator every command that needs the database. Each subcommand runs with no
// argument and no setting, which a command that reads DATABASE_URL first answers with
// "<name>: DATABASE_URL is required".
func TestTheDatabaseURLSettingNamesEachSubcommandThatRefusesItsAbsence(t *testing.T) {
	var description string
	for _, each := range settings() {
		if each.Name == "DATABASE_URL" {
			description = each.Description
		}
	}
	if description == "" {
		t.Fatal("no setting is DATABASE_URL")
	}
	env := envGetter(map[string]string{})
	var refusing []string
	for _, command := range subcommands {
		var stdout, stderr bytes.Buffer
		runSubcommand(context.Background(), []string{command.name}, env, &stdout, &stderr)
		if !strings.Contains(stdout.String()+stderr.String(), command.name+": DATABASE_URL is required") {
			continue
		}
		refusing = append(refusing, command.name)
		if !strings.Contains(description, "`"+command.name+"`") {
			t.Errorf("%s refuses to run without DATABASE_URL, and the setting's description does not name it", command.name)
		}
	}
	if !slices.Contains(refusing, "issue-records") {
		t.Errorf("the subcommands that refused to run without DATABASE_URL are %v, and issue-records, which does, is not among them", refusing)
	}
}
