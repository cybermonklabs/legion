package main

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
)

type programCall struct {
	exit           int
	stdout, stderr string
}

func callWith(table []migrationRow, args ...string) programCall {
	program := newProgram(table)
	var stdout, stderr bytes.Buffer
	program.Root.SetOut(&stdout)
	program.Root.SetErr(&stderr)
	exit := program.Run(context.Background(), args)
	return programCall{exit, stdout.String(), stderr.String()}
}

// oldForms states, apart from the table, what each form of the old shell script does now.
var oldForms = []struct {
	args []string
	exit int
	want []string
}{
	{[]string{"help"}, 0, []string{"Usage:"}},
	{[]string{"-h"}, 0, []string{"Usage:"}},
	{[]string{"--help"}, 0, []string{"Usage:"}},
	{[]string{"ps"}, 2, []string{"envoy session list"}},
	{[]string{"ps", "--json", "--local", "--sub-agents"}, 2, []string{"envoy session list", "--machine", "--subagents", "--all"}},
	{[]string{"ps", "--subagents"}, 2, []string{"envoy session list"}},
	{[]string{"send", "11111111-1111-1111-1111-111111111111", "hello"}, 2, []string{"envoy session send SESSION --message-file -"}},
	{[]string{"send", "--message-file", "body.txt", "11111111-1111-1111-1111-111111111111"}, 2, []string{"envoy session send SESSION --message-file -"}},
	{[]string{"send", "notifications.team.example", "hello"}, 2, []string{"envoy topic publish TOPIC --message-file -"}},
	{[]string{"send", "--source", "envoy", "notifications.team.example", "hello"}, 2, []string{"envoy topic publish TOPIC --message-file -", "source agent"}},
	{[]string{"send", "--source", "human", "notifications.team.example", "hello"}, 2, []string{"source agent"}},
	{[]string{"send", "--source", "other", "11111111-1111-1111-1111-111111111111", "hello"}, 2, []string{"envoy session send SESSION --message-file -", "source agent"}},
	{[]string{"notify", "notifications.team.example", "hello"}, 2, []string{"envoy topic publish TOPIC --message-file -", "credential"}},
	{[]string{"notify", "--source", "envoy", "notifications.team.example", "hello"}, 2, []string{"envoy topic publish TOPIC --message-file -", "source agent"}},
	{[]string{"notify", "--source", "human", "notifications.team.example", "hello"}, 2, []string{"source agent"}},
	{[]string{"broadcast", "-n", "--all-machines", "--untitled", "--dir", "src", "hello"}, 2, []string{"envoy session broadcast", "--dry-run", "--all-machines", "--untitled", "--dir"}},
	{[]string{"broadcast", "--machine", "box", "--message-file", "-"}, 2, []string{"envoy session broadcast", "--machine"}},
	{[]string{"role", "ops-lead"}, 2, []string{"envoy role view ROLE"}},
	{[]string{"role", "--json", "ops-lead"}, 2, []string{"envoy role view ROLE"}},
	{[]string{"config-path"}, 2, []string{"envoy config view --fields path"}},
	{[]string{"config-check", "envoy.json"}, 2, []string{"envoy config check --config FILE"}},
	{[]string{"bearer-check", "envoy.json"}, 2, []string{"envoy config view --config FILE --fields bearer"}},
	{[]string{"seed-check", "envoy.json"}, 2, []string{"envoy config view --config FILE --fields seed"}},
	{[]string{"topic", "publish", "notifications.team.example", "--source", "envoy", "--message-file", "-"}, 2, []string{"source agent"}},
	{[]string{"topic", "publish", "notifications.team.example", "--source", "human", "--message-file", "-"}, 2, []string{"source agent"}},
	{[]string{"session", "send", "11111111-1111-1111-1111-111111111111", "--source=human", "--message-file", "-"}, 2, []string{"source agent"}},
}

// migrationProblems checks a table against the command tree it builds and against oldForms.
func migrationProblems(table []migrationRow) []string {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	root := newProgram(table).Root
	seen := map[string]bool{}
	for _, row := range table {
		if seen[row.Command] {
			add("%s: more than one row", row.Command)
		}
		seen[row.Command] = true
		switch row.Class {
		case unchanged:
			if len(row.Replacements) != 0 {
				add("%s: an unchanged row names new forms %q", row.Command, row.Replacements)
			}
		case retired:
			if len(row.Replacements) == 0 {
				add("%s: a retired row names no new form", row.Command)
			}
		case split:
			if len(row.Replacements) < 2 {
				add("%s: a split row names %d new forms, want at least 2", row.Command, len(row.Replacements))
			}
		default:
			add("%s: unknown class %q", row.Command, row.Class)
		}
		for _, form := range row.Replacements {
			words := strings.Fields(form)
			if len(words) < 2 || words[0] != "envoy" {
				add("%s: new form %q does not start with envoy", row.Command, form)
				continue
			}
			target, rest, err := root.Find(words[1:])
			if err != nil || target == root || target.HasSubCommands() || slices.Equal(rest, words[1:]) {
				add("%s: new form %q names no command of the tree", row.Command, form)
			}
		}
		call := callWith(table, row.Command, "example")
		if row.Class == unchanged {
			call = callWith(table, row.Command)
			if call.exit != 0 || call.stdout == "" || call.stderr != "" {
				add("%s: an unchanged row exits %d with stdout %q and stderr %q, want help and exit 0", row.Command, call.exit, call.stdout, call.stderr)
			}
			continue
		}
		if call.exit != 2 || call.stdout != "" {
			add("%s example: exit %d with stdout %q, want exit 2 and nothing on stdout", row.Command, call.exit, call.stdout)
		}
		for _, form := range row.Replacements {
			if !strings.Contains(call.stderr, form) {
				add("%s example: stderr does not name %q: %s", row.Command, form, call.stderr)
			}
		}
	}
	for _, form := range oldForms {
		call := callWith(table, form.args...)
		if call.exit != form.exit || (form.exit == 2 && call.stdout != "") {
			add("%q: exit %d with stdout %q, want exit %d", form.args, call.exit, call.stdout, form.exit)
		}
		for _, want := range form.want {
			if !strings.Contains(call.stdout+call.stderr, want) {
				add("%q: output does not name %q: %s", form.args, want, call.stderr)
			}
		}
	}
	return problems
}

func TestMigrationTable(t *testing.T) {
	if len(migration) == 0 {
		t.Fatal("the migration table has no rows: UNKNOWN")
	}
	for _, problem := range migrationProblems(migration) {
		t.Error(problem)
	}
}

func TestMigrationTableControls(t *testing.T) {
	for _, tc := range []struct {
		name  string
		plant func([]migrationRow)
	}{
		{"unchanged help refused", func(table []migrationRow) {
			at := slices.IndexFunc(table, func(row migrationRow) bool { return row.Command == "help" })
			table[at].Class, table[at].Replacements = retired, []string{"envoy session list"}
		}},
		{"split send without topic publish", func(table []migrationRow) {
			at := slices.IndexFunc(table, func(row migrationRow) bool { return row.Command == "send" })
			table[at].Replacements = slices.DeleteFunc(slices.Clone(table[at].Replacements), func(form string) bool {
				return strings.HasPrefix(form, "envoy topic publish")
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			planted := slices.Clone(migration)
			tc.plant(planted)
			problems := migrationProblems(planted)
			if len(problems) == 0 {
				t.Fatal("the planted table passed the checks")
			}
			for _, problem := range problems {
				t.Logf("caught: %s", problem)
			}
		})
	}
}
