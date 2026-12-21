// packages/envoy/cmd/cipher/gh_jj_grammar_test.go
//
// These tests cover the jj step's command words, flags and terminators. The grammar rows come
// from knives gh (src/commands/gh.rs at 2e8b005a5705), except its owner routing: cipher chooses
// the account.
package main

import (
	"slices"
	"testing"
)

// TestADoubleDashThatIsAFlagValueDoesNotTerminateTheScans: gh reads `--` right after a flag that
// takes a value, written without `=`, as that value; a flag that is boolean somewhere never takes
// it; and a pr subcommand's own value flags are read as taking one.
func TestADoubleDashThatIsAFlagValueDoesNotTerminateTheScans(t *testing.T) {
	t.Parallel()
	if !ghHasHeadFlag([]string{"pr", "create", "--title", "--", "--head", "x"}) {
		t.Error("--title takes the `--` after it as its value, so --head x is before the terminator")
	}
	for _, row := range []struct{ subcommand, flag string }{{"merge", "-r"}, {"merge", "-m"}, {"view", "-c"}} {
		if !ghHasPositionalTarget([]string{"pr", row.subcommand, row.flag, "123"}, 1) {
			t.Errorf("pr %s %s 123: %s is boolean there, so 123 is the target", row.subcommand, row.flag, row.flag)
		}
	}
	for _, args := range [][]string{
		{"pr", "edit", "-m", "v1"},
		{"pr", "checks", "-i", "5"},
		{"pr", "view", "--json", "x"},
		{"pr", "view", "-t", "tpl"},
	} {
		if ghHasPositionalTarget(args, 1) {
			t.Errorf("%q: the flag's value is no target", args)
		}
	}
}

// TestATerminatorEndsTheFlagsWhereGhReadsOne: the flags gh parses end at the first `--` gh reads
// as a terminator. A `--` right after a flag that takes a value is that value (`--body --`);
// `--body=--` is one word, so the bare `--` after it ends the flags; and a flag that is boolean in
// some gh command never swallows the `--` after it: `--web`, the short flags -r, -m and -c after
// pr merge and pr view, and `issue develop -l`, `workflow run --json`, `secret set --user`, `auth
// status -t`, `repo edit --template` and `codespace create --status`. knives' rows that read the
// repository or owner after the terminator are carried as the flags they end with.
func TestATerminatorEndsTheFlagsWhereGhReadsOne(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ args, want []string }{
		{[]string{"pr", "comment", "5", "--body", "--", "-R", "acme/w"}, []string{"pr", "comment", "5", "--body", "--", "-R", "acme/w"}},
		{[]string{"search", "issues", "--title", "--", "--owner", "acme"}, []string{"search", "issues", "--title", "--", "--owner", "acme"}},
		{[]string{"pr", "comment", "--body=--", "--", "-R", "acme/w"}, []string{"pr", "comment", "--body=--"}},
		{[]string{"pr", "comment", "--web", "--", "-R", "acme/w"}, []string{"pr", "comment", "--web"}},
		{[]string{"pr", "merge", "-r", "--", "-R", "acme/w"}, []string{"pr", "merge", "-r"}},
		{[]string{"pr", "merge", "-m", "--", "-R", "acme/w"}, []string{"pr", "merge", "-m"}},
		{[]string{"pr", "view", "-c", "--", "-R", "acme/w"}, []string{"pr", "view", "-c"}},
		{[]string{"issue", "develop", "-l", "--", "-R", "acme/w"}, []string{"issue", "develop", "-l"}},
		{[]string{"workflow", "run", "--json", "--", "-R", "acme/w"}, []string{"workflow", "run", "--json"}},
		{[]string{"secret", "set", "--user", "--", "-R", "acme/w"}, []string{"secret", "set", "--user"}},
		{[]string{"auth", "status", "-t", "--", "-R", "acme/w"}, []string{"auth", "status", "-t"}},
		{[]string{"repo", "edit", "--template", "--", "-R", "acme/w"}, []string{"repo", "edit", "--template"}},
		{[]string{"codespace", "create", "--status", "--", "-R", "acme/w"}, []string{"codespace", "create", "--status"}},
	} {
		if got := ghBeforeTerminator(row.args); !slices.Equal(got, row.want) {
			t.Errorf("%q: the flags end at %q, want %q", row.args, got, row.want)
		}
	}
}

// TestThePrScansStopAtTheTerminator: words after `--` are never the pr subcommand, a --head, or a
// flag; the first word after it is a positional target.
func TestThePrScansStopAtTheTerminator(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"search", "issues", "--", "pr", "view"}, {"pr", "--", "view"}} {
		group, at := ghCommandPositions(args)
		if at >= 0 && args[group] == "pr" {
			t.Errorf("%q: pr subcommand %q, want none: words after `--` are never the subcommand", args, args[at])
		}
	}
	if ghHasHeadFlag([]string{"pr", "create", "--", "--head", "x"}) {
		t.Error("pr create -- --head x: --head after `--` is a positional, not the flag")
	}
	if !ghHasHeadFlag([]string{"pr", "create", "--head", "x", "--"}) {
		t.Error("pr create --head x --: --head before `--` is the flag")
	}
	for _, row := range []struct {
		args []string
		want bool
	}{
		{[]string{"pr", "view", "--", "123"}, true},
		{[]string{"pr", "view", "--"}, false},
		{[]string{"pr", "view", "--json", "x", "--"}, false},
		{[]string{"pr", "--", "view"}, false},
		{[]string{"pr", "view", "--json", "--", "123"}, true},
	} {
		_, at := ghCommandPositions(row.args)
		if got := ghHasPositionalTarget(row.args, at); got != row.want {
			t.Errorf("%q: positional target %v, want %v", row.args, got, row.want)
		}
	}
}

func TestGhCommandPositionsSkipFlagValues(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		args       []string
		group, sub int
	}{
		{[]string{"pr", "view", "123"}, 0, 1},
		{[]string{"pr", "-R", "acme/widget", "view"}, 0, 3},
		{[]string{"-R", "acme/widget", "pr", "view"}, 2, 3},
		{[]string{"-R", "pr", "issue", "list"}, 2, 3},
		{[]string{"issue", "create", "--title", "pr", "--body", "create"}, 0, 1},
		{[]string{"api", "repos/a/b"}, 0, 1},
		{[]string{"pr", "--", "view"}, 0, -1},
		{nil, -1, -1},
	} {
		if group, sub := ghCommandPositions(row.args); group != row.group || sub != row.sub {
			t.Errorf("%q: command positions (%d, %d), want (%d, %d)", row.args, group, sub, row.group, row.sub)
		}
	}
}

// TestPositionalTargetsAreDetectedThroughValueTakingFlags: a flag's value is never the target,
// whether it follows the flag or is written after `=`.
func TestPositionalTargetsAreDetectedThroughValueTakingFlags(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		args []string
		want bool
	}{
		{[]string{"pr", "view", "--repo", "acme/work"}, false},
		{[]string{"pr", "view", "123"}, true},
		{[]string{"pr", "view", "--repo", "acme/work", "123"}, true},
		{[]string{"pr", "view", "--json=title"}, false},
	} {
		if got := ghHasPositionalTarget(row.args, 1); got != row.want {
			t.Errorf("%q: positional target %v, want %v", row.args, got, row.want)
		}
	}
}

// TestHeadFlagsIncludeTheInlineValueForm: --head x and --head=x are both the caller's head.
func TestHeadFlagsIncludeTheInlineValueForm(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		args []string
		want bool
	}{
		{[]string{"pr", "create"}, false},
		{[]string{"pr", "create", "--head", "feat/x"}, true},
		{[]string{"pr", "create", "--head=feat/x"}, true},
	} {
		if got := ghHasHeadFlag(row.args); got != row.want {
			t.Errorf("%q: head flag %v, want %v", row.args, got, row.want)
		}
	}
}
