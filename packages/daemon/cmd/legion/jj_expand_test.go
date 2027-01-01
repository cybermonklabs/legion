package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const rolePushPodRefusalPrefix = "LEAK CHECK SETUP ERROR: the push: "

func (f *rolePushFixture) configure(toml string) {
	f.t.Helper()
	f.configureIn("--repo", toml)
}

func (f *rolePushFixture) configureIn(scope, toml string) {
	f.t.Helper()
	path := strings.TrimSpace(f.jj(rolePushImplementer, "config", "path", scope))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		f.t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := file.WriteString("\n" + toml + "\n"); err != nil {
		f.t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		f.t.Fatal(err)
	}
}

func (c rolePushCall) isConfigRead() bool {
	return c.pair() == [2]string{"config", "list"} && !slices.ContainsFunc(c.args, func(arg string) bool {
		return strings.HasPrefix(arg, "aliases.") || arg == "ui.default-command"
	})
}

func (f *rolePushFixture) workAndB() rolePushChange {
	f.t.Helper()
	c := f.commitOn(rolePushReviewer, rolePushImplementer, "main", rolePushMessage("work", "implementer"))
	f.bookmark("b", c.commit)
	return c
}

func rolePushBAbsent(c rolePushChange) rolePushWant {
	return rolePushWant{
		refs: []rolePushRef{{ref: "refs/heads/b", absent: true}},
		same: map[string]rolePushIdentity{c.commit: rolePushReviewer},
	}
}

func rolePushBAsItWas(c rolePushChange) rolePushWant {
	return rolePushWant{
		refs: []rolePushRef{{ref: "refs/heads/b", commits: []rolePushCommit{{change: c.change, author: rolePushReviewer, commit: c.commit}}}},
		same: map[string]rolePushIdentity{c.commit: rolePushReviewer},
	}
}

type rolePushExpandedRow struct {
	name  string
	setup func(f *rolePushFixture) (args []string, want rolePushWant)
}

func rolePushExpandsTo(toml string, args, expanded []string) func(f *rolePushFixture) ([]string, rolePushWant) {
	return func(f *rolePushFixture) ([]string, rolePushWant) {
		f.configure(toml)
		c := f.workAndB()
		want := rolePushSends("b", c, "implementer", rolePushImplementer)
		want.pushed = f.pushedAfterSnapshot(expanded)
		return args, want
	}
}

func rolePushChain(n int) string {
	var toml strings.Builder
	toml.WriteString("[aliases]\n")
	for i := 1; i < n; i++ {
		fmt.Fprintf(&toml, "c%02d = [\"c%02d\"]\n", i, i+1)
	}
	fmt.Fprintf(&toml, "c%02d = [\"git\", \"push\", \"-b\", \"b\"]\n", n)
	return toml.String()
}

func rolePushExpandedRows() []rolePushExpandedRow {
	impl, rev := rolePushImplementer, rolePushReviewer
	pushB := []string{"git", "push", "-b", "b"}
	return []rolePushExpandedRow{
		{name: "jj pp -b b, aliases.pp = ['p'] and aliases.p = ['git', 'push']", setup: rolePushExpandsTo("[aliases]\npp = [\"p\"]\np = [\"git\", \"push\"]", []string{"pp", "-b", "b"}, pushB)},
		{name: "jj -b b, ui.default-command = ['git', 'push']", setup: rolePushExpandsTo("[ui]\ndefault-command = [\"git\", \"push\"]", []string{"-b", "b"}, pushB)},
		{name: "jj -b b, ui.default-command = 'p' and aliases.p = ['git', 'push']", setup: rolePushExpandsTo("[ui]\ndefault-command = \"p\"\n[aliases]\np = [\"git\", \"push\"]", []string{"-b", "b"}, pushB)},
		{name: "jj --, ui.default-command = ['git', 'push', '-b', 'b']", setup: rolePushExpandsTo("[ui]\ndefault-command = [\"git\", \"push\", \"-b\", \"b\"]", []string{"--"}, []string{"git", "push", "-b", "b", "--"})},
		{name: "jj m, aliases.m = ['git', 'push', '-r', 'mine()'], the step rewriting a commit mine() names", setup: func(f *rolePushFixture) ([]string, rolePushWant) {
			f.configure("[aliases]\nm = [\"git\", \"push\", \"-r\", \"mine()\"]")
			f.track("r")
			r := f.commitOn(impl, impl, "main", rolePushMessage("R", "reviewer"))
			f.jj(rev, "new", "main")
			f.bookmark("r", r.commit)
			if got := f.read("mine()"); got.commit != r.commit {
				f.t.Fatalf("the implementer's mine() names %s before the push, want R, %s, alone", got.commit, r.commit)
			}
			want := rolePushSends("r", r, "reviewer", rev)
			want.ids = []rolePushIDs{rolePushOneIDLine("mine()")}
			want.pushed = func(words []string) {
				f.pushedAfterSnapshot([]string{"git", "push", "-r", f.read(r.change).commit})(words)
			}
			return []string{"m"}, want
		}},
		{name: "jj x -b b, [aliases.x] definition = ['git', 'push']", setup: rolePushExpandsTo("[aliases.x]\ndefinition = [\"git\", \"push\"]", []string{"x", "-b", "b"}, pushB)},
		{name: "jj q q git push -b b, aliases.q = ['--quiet']", setup: rolePushQuietTwice("[aliases]\nq = [\"--quiet\"]", []string{"q", "q", "git", "push", "-b", "b"})},
		{name: "jj v v git push -b b, aliases.v = ['q'] and aliases.q = ['--quiet']", setup: rolePushQuietTwice("[aliases]\nv = [\"q\"]\nq = [\"--quiet\"]", []string{"v", "v", "git", "push", "-b", "b"})},
		{name: "jj q, aliases.q = ['--quiet'] and ui.default-command = ['git', 'push', '-b', 'b']", setup: rolePushExpandsTo("[aliases]\nq = [\"--quiet\"]\n[ui]\ndefault-command = [\"git\", \"push\", \"-b\", \"b\"]", []string{"q"}, []string{"git", "push", "-b", "b", "--quiet"})},
		{name: "a chain of 34 aliases ending in ['git', 'push', '-b', 'b']", setup: func(f *rolePushFixture) ([]string, rolePushWant) {
			if f.form == rolePushPod {
				f.configure(rolePushChain(34))
				want := rolePushBAbsent(f.workAndB())
				want.exit, want.noMetaedit = 2, true
				return []string{"c01"}, want
			}
			return rolePushExpandsTo(rolePushChain(34), []string{"c01"}, pushB)(f)
		}},
	}
}

func rolePushQuietTwice(toml string, args []string) func(f *rolePushFixture) ([]string, rolePushWant) {
	return func(f *rolePushFixture) ([]string, rolePushWant) {
		f.configure(toml)
		c := f.workAndB()
		if f.form == rolePushPod {
			want := rolePushBAbsent(c)
			want.exit, want.noMetaedit = 2, true
			return args, want
		}
		expanded := []string{"--quiet", "--quiet", "git", "push", "-b", "b"}
		if code, _ := f.aloneSends(expanded); code != 0 {
			want := rolePushBAbsent(c)
			want.exit, want.same, want.others, want.metaedits = code, nil, true, 1
			return args, want
		}
		want := rolePushSends("b", c, "implementer", rolePushImplementer)
		want.pushed = f.pushedAfterSnapshot(expanded)
		return args, want
	}
}

func TestAnExpandedPushRunsTheStepOnTheExpandedLine(t *testing.T) {
	t.Parallel()
	for _, row := range rolePushExpandedRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rolePushEachForm(t, func(t *testing.T, form rolePushForm) {
				f := newRolePushFixture(t, form, rolePushRecords)
				args, want := row.setup(f)
				edits := 0
				if want.metaedits != 0 {
					edits = f.metaedits()
				}
				divergent := f.divergence()
				code, _, stderr := f.push(rolePushImplementer, args...)
				f.check(want, args, code, stderr, divergent, edits)
				switch {
				case want.exit == 2 && form == rolePushPod:
					if !strings.Contains(stderr, rolePushPodRefusalPrefix) {
						t.Errorf("the push printed\n%s\nwant the pod's wrapper's refusal, %q", stderr, rolePushPodRefusalPrefix)
					}
				case want.exit != 0:
					if !strings.Contains(stderr, "the argument '--quiet' cannot be used multiple times") {
						t.Errorf("the push printed\n%s\nwant jj's refusal of --quiet twice", stderr)
					}
				}
			})
		})
	}
}

func (f *rolePushFixture) ranAsWritten(calls []rolePushCall, reads int, args []string) {
	f.t.Helper()
	if len(calls) != reads+1 || !slices.Equal(calls[len(calls)-1].args, args) || slices.ContainsFunc(calls[:len(calls)-1], func(c rolePushCall) bool { return !c.isConfigRead() }) {
		f.t.Errorf("the recording jj ran %v, want %d `jj config list` read(s), then the role's words %q, and nothing else", calls, reads, args)
	}
}

func (f *rolePushFixture) noStepLine(stderr string) {
	f.t.Helper()
	for line := range strings.SplitSeq(stderr, "\n") {
		if strings.HasPrefix(line, "legion jj:") {
			f.t.Errorf("the command printed %q, want no line of legion jj's", line)
		}
	}
}

const rolePushHelpDefault = "[ui]\ndefault-command = [\"git\", \"push\", \"-b\", \"b\"]"

type rolePushAsWrittenRow struct {
	name      string
	args      []string
	toml      string
	reads     int
	extra     []string
	elsewhere bool
	noTable   bool
	sends     bool
}

var rolePushAsWrittenRows = []rolePushAsWrittenRow{
	{name: "jj l, aliases.l = ['log', '-r', '@']", args: []string{"l"}, toml: "[aliases]\nl = [\"log\", \"-r\", \"@\"]", reads: 1},
	{name: "jj log", args: []string{"log"}},
	{name: "jj --help", args: []string{"--help"}, toml: rolePushHelpDefault},
	{name: "jj -h", args: []string{"-h"}, toml: rolePushHelpDefault},
	{name: "jj --version", args: []string{"--version"}, toml: rolePushHelpDefault},
	{name: "jj -V", args: []string{"-V"}, toml: rolePushHelpDefault},
	{name: "jj -hV", args: []string{"-hV"}, toml: rolePushHelpDefault},
	{name: "COMPLETE=bash jj p", args: []string{"p"}, toml: "[aliases]\np = [\"git\", \"push\"]", extra: []string{"COMPLETE=bash"}},
	{name: "jj q -b b, aliases.q = ['git', 'push'] only in the repository -R names, run from another directory", args: []string{"-R", "repo", "q", "-b", "b"}, toml: "[aliases]\nq = [\"git\", \"push\"]", reads: 1, elsewhere: true},
	{name: `jj --config 'aliases.q=["git","push"]' q -b b`, args: []string{"--config", `aliases.q=["git","push"]`, "q", "-b", "b"}, reads: 1},
	{name: "no table, jj p -b b", args: []string{"p", "-b", "b"}, toml: "[aliases]\np = [\"git\", \"push\"]", noTable: true, sends: true},
}

func TestACommandThatIsNoPushRunsAsTheRoleWroteIt(t *testing.T) {
	t.Parallel()
	for _, row := range rolePushAsWrittenRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := newRolePushFixture(t, rolePushTmux, rolePushRecords)
			if row.toml != "" {
				f.configure(row.toml)
			}
			c := f.workAndB()
			dir := f.repo
			if row.elsewhere {
				dir = f.root
			}
			want := rolePushBAbsent(c)
			if row.sends {
				want = rolePushBAsItWas(c)
			}
			if row.noTable {
				f.table = nil
			} else {
				aloneCode, aloneOut, aloneErr := f.aloneIn(dir, rolePushImplementer, row.extra, row.args...)
				if aloneCode != 0 {
					want.exit = aloneCode
				}
				code, stdout, stderr := f.runIn(f.path, dir, rolePushImplementer, row.extra, row.args...)
				if code != aloneCode || stdout != aloneOut || stderr != aloneErr {
					t.Errorf("the command exited %d and printed\n%s\n%s\nwant %d and\n%s\n%s\nas jj alone", code, stdout, stderr, aloneCode, aloneOut, aloneErr)
				}
				f.check(want, row.args, code, stderr, f.divergence(), 0)
				f.ranAsWritten(f.calls(), row.reads, row.args)
				return
			}
			code, _, stderr := f.runIn(f.path, dir, rolePushImplementer, row.extra, row.args...)
			f.check(want, row.args, code, stderr, f.divergence(), 0)
			f.noStepLine(stderr)
			f.ranAsWritten(f.calls(), row.reads, row.args)
		})
	}
	t.Run("jj git push --bookmark legion/K-1", func(t *testing.T) {
		t.Parallel()
		f := newRolePushFixture(t, rolePushTmux, rolePushRecords)
		c := f.commitOn(rolePushReviewer, rolePushImplementer, "main", rolePushMessage("work", "implementer"))
		f.bookmark("legion/K-1", c.commit)
		f.pushAndCheck(rolePushBookmark, rolePushSends("legion/K-1", c, "implementer", rolePushImplementer))
		calls := f.calls()
		read := []string{"--ignore-working-copy", "--color=never", "config", "list", "-T", `""`}
		reads := 0
		for _, call := range calls {
			if call.isConfigRead() {
				reads++
			}
		}
		if reads != 1 || !slices.Equal(calls[0].args, read) {
			t.Errorf("the recording jj ran %v, want one `jj config list` before a push written as git push, first, with the words %q: the read of the push's configuration, and no read of the aliases", calls, read)
		}
	})
}

var rolePushUnexpandableRows = []struct {
	name, toml string
	args       []string
	line       string
	podRefuses bool
}{
	{name: "aliases.x = 'git push' (a string)", toml: "[aliases]\nx = \"git push\"", args: []string{"x", "-b", "b"}, podRefuses: true,
		line: `legion jj: could not expand aliases.x: it is "git push", which is no list of strings; the command runs as written`},
	{name: "aliases.x = [1, 2]", toml: "[aliases]\nx = [1, 2]", args: []string{"x", "-b", "b"}, podRefuses: true,
		line: "legion jj: could not expand aliases.x: it is [1,2], which is no list of strings; the command runs as written"},
	{name: "aliases.a = ['b'] and aliases.b = ['a'] (a cycle)", toml: "[aliases]\na = [\"b\"]\nb = [\"a\"]", args: []string{"a", "-b", "b"}, podRefuses: true,
		line: "legion jj: could not expand aliases.a: jj would expand it again inside its own expansion, a cycle jj refuses; the command runs as written"},
	{name: "[aliases.x] definition = ['git', 'push', '-b', 'b'] and enabled = false", toml: "[aliases.x]\ndefinition = [\"git\", \"push\", \"-b\", \"b\"]\nenabled = false", args: []string{"x"},
		line: "legion jj: could not expand aliases.x: its enabled is false, which jj 0.45.1-sami ignores and jj 0.46.0 obeys; the command runs as written"},
}

// A role with no identity table gets its words expanded by legion jj, to find a Lattice publish
// that an alias hides, only in a Lattice issue workspace: the launcher names that workspace in
// LEGION_LATTICE_WORKSPACE. An operator's LEGION_LATTICE_SERVER alone, which a Git role gets as
// before Lattice, leaves the command as the role wrote it, with no read of its configuration.
func TestTheJJWrapperReadsALatticeWorkspaceFromTheLaunchersVariableOnly(t *testing.T) {
	t.Parallel()
	const operator = "LEGION_LATTICE_SERVER=https://lattice.operator.example"
	for _, tc := range []struct {
		name      string
		workspace bool
		reads     int
	}{
		{name: "an operator's LEGION_LATTICE_SERVER in a Git role"},
		{name: "the launcher's LEGION_LATTICE_WORKSPACE in a Lattice role", workspace: true, reads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRolePushFixture(t, rolePushTmux, rolePushRecords)
			f.configure("[aliases]\nl = [\"log\", \"-r\", \"@\"]")
			f.table = nil
			extra := []string{operator}
			if tc.workspace {
				extra = append(extra, "LEGION_LATTICE_WORKSPACE="+f.repo)
			}
			args := []string{"l"}
			code, _, stderr := f.runIn(f.path, f.repo, rolePushImplementer, extra, args...)
			if code != 0 {
				t.Errorf("jj l exited %d: %s", code, stderr)
			}
			f.noStepLine(stderr)
			f.ranAsWritten(f.calls(), tc.reads, args)
		})
	}
}

func TestAnAliasThePaneCannotExpandRunsAsWritten(t *testing.T) {
	t.Parallel()
	for _, row := range rolePushUnexpandableRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rolePushEachForm(t, func(t *testing.T, form rolePushForm) {
				f := newRolePushFixture(t, form, rolePushRecords)
				f.configure(row.toml)
				c := f.workAndB()
				want := rolePushBAbsent(c)
				want.noMetaedit = true
				aloneCode, aloneErr := 0, ""
				if code, _, _ := f.alone(rolePushImplementer, append(slices.Clone(row.args), "--dry-run", "--ignore-working-copy")...); code == 0 {
					want = rolePushBAsItWas(c)
					want.noMetaedit = true
				} else {
					aloneCode, _, aloneErr = f.alone(rolePushImplementer, row.args...)
					want.exit = aloneCode
				}
				if form == rolePushPod && row.podRefuses {
					want = rolePushBAbsent(c)
					want.exit, want.noMetaedit = 2, true
				}
				code, _, stderr := f.push(rolePushImplementer, row.args...)
				first, rest, _ := strings.Cut(stderr, "\n")
				switch {
				case form == rolePushTmux:
					if first != row.line {
						t.Errorf("the push's first line is %q, want %q", first, row.line)
					}
					if want.exit != 0 && rest != aloneErr {
						t.Errorf("the push printed after its line\n%s\nwant what jj alone prints\n%s", rest, aloneErr)
					}
					f.check(want, row.args, code, rest, f.divergence(), 0)
					f.ranAsWritten(f.calls(), 1, row.args)
				case row.podRefuses:
					if !strings.HasPrefix(stderr, rolePushPodRefusalPrefix) {
						t.Errorf("the push printed\n%s\nwant the pod's wrapper's refusal, %q", stderr, rolePushPodRefusalPrefix)
					}
					f.check(want, row.args, code, stderr, f.divergence(), 0)
				default:
					f.noStepLine(stderr)
					f.check(want, row.args, code, stderr, f.divergence(), 0)
				}
			})
		})
	}
}

func rolePushCapturedWarning(t *testing.T, real, name string) string {
	t.Helper()
	version, err := exec.Command(real, "--version").Output()
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(version))
	if len(fields) < 2 {
		t.Fatalf("jj --version printed %q", version)
	}
	release := capturedConfigListRelease(t, fields[1])
	data, err := os.ReadFile(filepath.Join(capturedConfigLists, release, "builtin.txt"))
	if err != nil {
		t.Fatal(err)
	}
	_, stderr, _ := strings.Cut(string(data), "\n--- stderr\n")
	warning, _, _ := strings.Cut(stderr, "\n")
	if !strings.Contains(warning, "'log'") {
		t.Fatalf("%s/builtin.txt's warning %q names no 'log'", release, warning)
	}
	return strings.Replace(warning, "'log'", "'"+name+"'", 1)
}

func TestACommandWordJJTakesForBuiltinIsNeverExpanded(t *testing.T) {
	t.Parallel()
	warning := rolePushCapturedWarning(t, rolePushRealJJ(t), "fakebuiltin")
	if strings.ContainsAny(warning, "\"$`\\") {
		t.Fatalf("the captured warning %q holds a character the recording jj's shell would read", warning)
	}
	behaviour := `case " $* " in *" config list "*) "$real" "$@"; status=$?; echo "` + warning + `" >&2; ran=1 ;; esac`
	f := newRolePushFixture(t, rolePushTmux, behaviour)
	f.configure("[aliases]\nfakebuiltin = [\"git\", \"push\"]")
	c := f.workAndB()
	args := []string{"fakebuiltin", "-b", "b"}
	code, _, stderr := f.push(rolePushImplementer, args...)
	f.check(rolePushBAsItWas(c), args, code, stderr, f.divergence(), 0)
	f.noStepLine(stderr)
	f.ranAsWritten(f.calls(), 1, args)
}

var rolePushHelpRows = []struct {
	name        string
	args        []string
	podPushHelp bool
}{
	{name: "jj -hV, ui.default-command = ['git', 'push', '-b', 'b']", args: []string{"-hV"}, podPushHelp: true},
	{name: "jj git push -b b -hV", args: []string{"git", "push", "-b", "b", "-hV"}},
	{name: "jj git push -hb b", args: []string{"git", "push", "-hb", "b"}},
}

func TestAHelpOrVersionClusterRunsNoStep(t *testing.T) {
	t.Parallel()
	for _, row := range rolePushHelpRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rolePushEachForm(t, func(t *testing.T, form rolePushForm) {
				f := newRolePushFixture(t, form, rolePushRecords)
				f.configure(rolePushHelpDefault)
				c := f.workAndB()
				aloneArgs := row.args
				if form == rolePushPod && row.podPushHelp {
					aloneArgs = append([]string{"git", "push", "-b", "b"}, row.args...)
				}
				aloneCode, aloneOut, _ := f.alone(rolePushImplementer, aloneArgs...)
				code, stdout, stderr := f.push(rolePushImplementer, row.args...)
				if code != aloneCode || stdout != aloneOut {
					t.Errorf("the command exited %d and printed\n%s\nwant %d and\n%s\nas jj alone prints for %q", code, stdout, aloneCode, aloneOut, aloneArgs)
				}
				want := rolePushBAbsent(c)
				want.exit, want.noMetaedit = aloneCode, true
				f.check(want, row.args, code, stderr, f.divergence(), 0)
				f.noStepLine(stderr)
			})
		})
	}
}

func TestACommandThroughAHostJJScriptIsReadOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, toml, line string
		args             []string
	}{
		{name: "jj l, aliases.l = ['log', '-r', '@', '--no-graph']", toml: "[aliases]\nl = [\"log\", \"-r\", \"@\", \"--no-graph\"]", args: []string{"l"}},
		{name: "jj x -b b, aliases.x = 'git push'", toml: "[aliases]\nx = \"git push\"", args: []string{"x", "-b", "b"},
			line: `legion jj: could not expand aliases.x: it is "git push", which is no list of strings; the command runs as written`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := newRolePushFixture(t, rolePushTmux, rolePushRecords)
			f.configure(row.toml)
			c := f.workAndB()
			aloneCode, aloneOut, aloneErr := f.alone(rolePushImplementer, row.args...)
			code, stdout, stderr := f.pushOn(rolePushHostPath(f), rolePushImplementer, row.args...)
			wantErr := aloneErr
			if row.line != "" {
				wantErr = row.line + "\n" + aloneErr
			}
			if code != aloneCode || stdout != aloneOut || stderr != wantErr {
				t.Errorf("the command exited %d and printed\n%s\n%s\nwant %d and\n%s\n%s", code, stdout, stderr, aloneCode, aloneOut, wantErr)
			}
			want := rolePushBAbsent(c)
			want.exit, want.noMetaedit = aloneCode, true
			f.check(want, row.args, code, strings.TrimPrefix(stderr, row.line), f.divergence(), 0)
			f.ranAsWritten(f.calls(), 1, row.args)
		})
	}
}
