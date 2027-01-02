package main

import (
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const rolePushCopiedWarning = "Your repo appears to have been copied"

const rolePushOverridesWarning = "Cannot define an alias that overrides the built-in command"

var rolePushSGR = regexp.MustCompile("\x1b\\[[0-9;]*m")

func (f *rolePushFixture) aloneLine(args []string) []string {
	if f.form == rolePushPod {
		return slices.Concat([]string{f.podForces[0], "--config-file=/dev/null"}, args)
	}
	return args
}

func TestAWarningJJPrintsOnceReachesTheRoleOnce(t *testing.T) {
	t.Parallel()
	impl := rolePushImplementer
	for _, row := range []struct {
		name       string
		args, next []string
		push       bool
		outside    bool
	}{
		{name: "jj st", args: []string{"st"}, next: []string{"st"}},
		{name: "jj status", args: []string{"status"}, next: []string{"status"}},
		{name: "jj git push -b b", args: []string{"git", "push", "-b", "b"}, next: []string{"st"}, push: true},
		{name: "jj -R <copy> git push -b b from outside the copy", args: []string{"-R", "<copy>", "git", "push", "-b", "b"}, next: []string{"-R", "<copy>", "st"}, push: true, outside: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rolePushEachForm(t, func(t *testing.T, form rolePushForm) {
				made := func(f *rolePushFixture) rolePushChange {
					f.configure("[ui]\neditor = \"true\"")
					if row.push {
						return f.workAndB()
					}
					return rolePushChange{}
				}
				copyOf := func(f *rolePushFixture, name string) (dir, where string) {
					t.Helper()
					dir = filepath.Join(f.root, name)
					f.runner(f.setupPath, impl).Run(f.root, "cp", "-a", f.repo, dir)
					if row.outside {
						return dir, f.root
					}
					return dir, dir
				}
				in := func(args []string, dir string) []string {
					words := slices.Clone(args)
					for i, word := range words {
						if word == "<copy>" {
							words[i] = dir
						}
					}
					return words
				}
				f := newRolePushFixture(t, form, rolePushRecords)
				c := made(f)
				twin := f
				var divergent map[string]int
				if row.push {
					twin = newRolePushFixture(t, form, "")
					made(twin)
					divergent = f.divergence()
				}
				aloneDir, aloneWhere := copyOf(twin, "alone")
				line := twin.aloneLine(in(row.args, aloneDir))
				code, _, stderr := twin.aloneIn(aloneWhere, impl, nil, line...)
				if n := strings.Count(stderr, rolePushCopiedWarning); code != 0 || n != 1 {
					t.Fatalf("jj alone's first %q in a copy exited %d and printed %q %d times, want 0 and once:\n%s", line, code, rolePushCopiedWarning, n, stderr)
				}
				dir, where := copyOf(f, "copy")
				args, next := in(row.args, dir), in(row.next, dir)
				code, _, stderr = f.runIn(f.path, where, impl, nil, args...)
				nextCode, _, nextErr := f.runIn(f.path, where, impl, nil, next...)
				for i, run := range []struct {
					args   []string
					code   int
					stderr string
				}{{args, code, stderr}, {next, nextCode, nextErr}} {
					n := strings.Count(run.stderr, rolePushCopiedWarning)
					t.Logf("command %d in the copy, %q, printed %q %d times", i+1, run.args, rolePushCopiedWarning, n)
					if want := 1 - i; run.code != 0 || n != want {
						t.Errorf("command %d in the copy, %q, exited %d and printed %q %d times, want 0 and %d times, as jj alone prints it:\n%s", i+1, run.args, run.code, rolePushCopiedWarning, n, want, run.stderr)
					}
				}
				if row.push {
					f.repo = dir
					f.check(rolePushSends("b", c, "implementer", impl), args, code, stderr, divergent, 0)
				}
			})
		})
	}
}

func TestAWarningJJPrintsOnEveryCommandPrintsAsOftenAsJJAlonePrintsIt(t *testing.T) {
	t.Parallel()
	impl := rolePushImplementer
	const toml = "[aliases]\nlog = [\"log\", \"-r\", \"@\"]"
	for _, row := range []struct {
		name   string
		args   []string
		push   bool
		colour bool
	}{
		{name: "jj st", args: []string{"st"}},
		{name: "jj status", args: []string{"status"}},
		{name: "jj git push -b b", args: []string{"git", "push", "-b", "b"}, push: true},
		{name: "jj st with ui.color always", args: []string{"st"}, colour: true},
		{name: "jj status with ui.color always", args: []string{"status"}, colour: true},
		{name: "jj git push -b b with ui.color always", args: []string{"git", "push", "-b", "b"}, push: true, colour: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rolePushEachForm(t, func(t *testing.T, form rolePushForm) {
				colour := func(f *rolePushFixture) {
					if row.colour {
						f.configure("[ui]\ncolor = \"always\"")
					}
				}
				twin := newRolePushFixture(t, form, "")
				twin.configureIn("--user", toml)
				twin.workAndB()
				colour(twin)
				line := twin.aloneLine(row.args)
				code, _, aloneErr := twin.alone(impl, line...)
				alone := strings.Count(aloneErr, rolePushOverridesWarning)
				if code != 0 || alone == 0 {
					t.Fatalf("jj alone exited %d on %q and printed %q %d times, want 0 and at least once:\n%s", code, line, rolePushOverridesWarning, alone, aloneErr)
				}
				if row.colour && !rolePushSGR.MatchString(aloneErr) {
					t.Fatalf("jj alone printed no colours on %q with ui.color = \"always\":\n%s", line, aloneErr)
				}
				f := newRolePushFixture(t, form, rolePushRecords)
				f.configureIn("--user", toml)
				c := f.workAndB()
				var divergent map[string]int
				if row.push {
					divergent = f.divergence()
				}
				colour(f)
				code, _, stderr := f.push(impl, row.args...)
				n := strings.Count(stderr, rolePushOverridesWarning)
				t.Logf("jj alone printed %q %d times for %q, and the form's jj %d times for %q", rolePushOverridesWarning, alone, line, n, row.args)
				if n != alone {
					t.Errorf("the command printed %q %d times, want %d, as jj alone prints it for %q:\n%s", rolePushOverridesWarning, n, alone, line, stderr)
				}
				if !row.push {
					if code != 0 {
						t.Errorf("the command exited %d, want 0:\n%s", code, stderr)
					}
					return
				}
				want := rolePushSends("b", c, "implementer", impl)
				want.snapshots = rolePushTakesOneSnapshot
				f.jj(impl, "config", "unset", "--user", "aliases.log")
				if row.colour {
					f.jj(impl, "config", "unset", "--repo", "ui.color")
				}
				f.check(want, row.args, code, stderr, divergent, 0)
			})
		})
	}
}

func TestACommandWhoseReadsFindNoKeyPrintsNoWarningJJAloneDoesNotPrint(t *testing.T) {
	t.Parallel()
	impl := rolePushImplementer
	warnings := func(stderr string) map[string]int {
		counts := map[string]int{}
		for line := range strings.SplitSeq(rolePushSGR.ReplaceAllString(stderr, ""), "\n") {
			if strings.HasPrefix(line, "Warning:") {
				counts[line]++
			}
		}
		return counts
	}
	for _, row := range []struct {
		name string
		args []string
	}{
		{name: "jj", args: nil},
		{name: "jj nosuch", args: []string{"nosuch"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rolePushEachForm(t, func(t *testing.T, form rolePushForm) {
				f := newRolePushFixture(t, form, "")
				line := f.aloneLine(row.args)
				aloneCode, _, aloneErr := f.alone(impl, line...)
				code, _, stderr := f.push(impl, row.args...)
				alone, got := warnings(aloneErr), warnings(stderr)
				t.Logf("jj alone exited %d and printed the warnings %v for %q, and the form's jj exited %d and printed %v for %q", aloneCode, alone, line, code, got, row.args)
				if code != aloneCode || !maps.Equal(got, alone) {
					t.Errorf("the command exited %d and printed the warnings %v, want %d and %v, as jj alone does for %q:\n%s", code, got, aloneCode, alone, line, stderr)
				}
			})
		})
	}
}
