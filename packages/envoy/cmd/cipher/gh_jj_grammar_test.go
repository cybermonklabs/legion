// packages/envoy/cmd/cipher/gh_jj_grammar_test.go
//
// The argument grammar of the jj step (gh_jj.go), carried with knives gh's own tests of it
// (src/commands/gh.rs at knives 2e8b005a5705: a_double_dash_that_is_a_flag_value_does_not_terminate
// _the_scans, the_pr_scans_stop_at_the_terminator, the_pr_subcommand_is_found_past_intervening_flags,
// positional_targets_are_detected_through_value_taking_flags,
// head_flags_include_the_inline_value_form, the_bookmark_lands_directly_after_the_subcommand). The
// rows of those tests that read knives' owner routing (repo_flag, owner_from_api_args) are not
// carried: cipher chooses the account, and the step routes nothing.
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
		if !ghHasPositionalTarget(row.subcommand, []string{"pr", row.subcommand, row.flag, "123"}) {
			t.Errorf("pr %s %s 123: %s is boolean there, so 123 is the target", row.subcommand, row.flag, row.flag)
		}
	}
	for _, row := range []struct {
		subcommand string
		args       []string
	}{
		{"edit", []string{"pr", "edit", "-m", "v1"}},
		{"checks", []string{"pr", "checks", "-i", "5"}},
		{"view", []string{"pr", "view", "--json", "x"}},
		{"view", []string{"pr", "view", "-t", "tpl"}},
	} {
		if ghHasPositionalTarget(row.subcommand, row.args) {
			t.Errorf("%q: the flag's value is no target", row.args)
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
		if subcommand, found := ghPRSubcommand(args); found {
			t.Errorf("%q: pr subcommand %q, want none: words after `--` are never the subcommand", args, subcommand)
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
		if got := ghHasPositionalTarget("view", row.args); got != row.want {
			t.Errorf("%q: positional target %v, want %v", row.args, got, row.want)
		}
	}
}

// TestThePrSubcommandIsFoundPastInterveningFlags: flags between `pr` and the subcommand are
// skipped, and a call that is no pr call has none.
func TestThePrSubcommandIsFoundPastInterveningFlags(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		args []string
		want string
	}{
		{[]string{"pr", "view", "123"}, "view"},
		{[]string{"pr", "-R", "create"}, "create"},
		{[]string{"issue", "list"}, ""},
		{[]string{"api", "repos/a/b"}, ""},
	} {
		if got, _ := ghPRSubcommand(row.args); got != row.want {
			t.Errorf("%q: pr subcommand %q, want %q", row.args, got, row.want)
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
		if got := ghHasPositionalTarget("view", row.args); got != row.want {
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

// TestTheBookmarkLandsDirectlyAfterTheSubcommand: the bookmark is the word right after the
// subcommand, before the subcommand's flags.
func TestTheBookmarkLandsDirectlyAfterTheSubcommand(t *testing.T) {
	t.Parallel()
	got := ghInjectPositional([]string{"pr", "view", "--json", "title"}, "view", "feat/x")
	if want := []string{"pr", "view", "feat/x", "--json", "title"}; !slices.Equal(got, want) {
		t.Errorf("injected %q, want %q", got, want)
	}
}
