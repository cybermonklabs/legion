package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

// A `run watch` that `legion gh` runs polls at most once a minute (ghRunWatchFloor). With no
// interval, or with a last one under 60 seconds in any of pflag's spellings and wherever it
// stands, the real gh gets `--interval 60` added last (before a `--`) and every argument the
// caller gave as given, and standard error gets one line naming the interval and the daemon's
// wake when CI on the role's head settles. A last interval of 60 seconds or more, and any other
// command (`run view`), reach gh untouched, with nothing on standard error.
func TestLegionGhRunWatchIntervalFloor(t *testing.T) {
	t.Parallel()
	root, defaultDir := gitCredentialBundle(t)
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(t.TempDir(), "gh")
	if err := execfile.Write(stub, []byte(ghStandInPrefix(help)+"printf '<%s>\\n' \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
		"PUBLIC_LEAK_CHECK": leakguardtest.Write(t, t.TempDir(), ghCheckPasses),
		"PATH":              ghWrapperDir(t) + ":" + os.Getenv("PATH"),
	}
	for _, tc := range []struct {
		name   string
		args   []string
		want   string
		raised bool
	}{
		{"default", []string{"run", "watch", "42"}, "<run>\n<watch>\n<42>\n<--interval>\n<60>\n", true},
		{"short", []string{"run", "watch", "-i", "3", "42"}, "<run>\n<watch>\n<-i>\n<3>\n<42>\n<--interval>\n<60>\n", true},
		{"short equals", []string{"run", "watch", "-i=3", "42"}, "<run>\n<watch>\n<-i=3>\n<42>\n<--interval>\n<60>\n", true},
		{"short attached", []string{"run", "watch", "-i3", "42"}, "<run>\n<watch>\n<-i3>\n<42>\n<--interval>\n<60>\n", true},
		{"long equals", []string{"run", "watch", "--interval=5", "42"}, "<run>\n<watch>\n<--interval=5>\n<42>\n<--interval>\n<60>\n", true},
		{"slower", []string{"run", "watch", "--interval", "120", "42"}, "<run>\n<watch>\n<--interval>\n<120>\n<42>\n", false},
		{"at floor", []string{"run", "watch", "-i=60", "42"}, "<run>\n<watch>\n<-i=60>\n<42>\n", false},
		{"after run id", []string{"run", "watch", "42", "--exit-status", "--interval", "5", "--compact"}, "<run>\n<watch>\n<42>\n<--exit-status>\n<--interval>\n<5>\n<--compact>\n<--interval>\n<60>\n", true},
		{"last interval wins", []string{"run", "watch", "42", "--interval=120", "-i", "3"}, "<run>\n<watch>\n<42>\n<--interval=120>\n<-i>\n<3>\n<--interval>\n<60>\n", true},
		{"last interval slower", []string{"run", "watch", "42", "-i", "3", "--interval=120"}, "<run>\n<watch>\n<42>\n<-i>\n<3>\n<--interval=120>\n", false},
		{"global repository flag", []string{"-R", "acme/widgets", "run", "watch", "42"}, "<-R>\n<acme/widgets>\n<run>\n<watch>\n<42>\n<--interval>\n<60>\n", true},
		{"end of flags", []string{"run", "watch", "--", "42"}, "<run>\n<watch>\n<--interval>\n<60>\n<-->\n<42>\n", true},
		{"not watching", []string{"run", "view", "42", "--json", "jobs"}, "<run>\n<view>\n<42>\n<--json>\n<jobs>\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := legionGh(t, env, tc.args...)
			if code != 0 || stdout != tc.want {
				t.Errorf("legion gh %q = exit %d, argv %q, stderr %q; want exit 0 and argv %q", tc.args, code, stdout, stderr, tc.want)
			}
			if tc.raised {
				if !strings.Contains(stderr, "60 seconds") || !strings.Contains(stderr, "daemon wakes the role when CI on its head settles") || strings.Count(stderr, "\n") != 1 {
					t.Errorf("stderr = %q; want one line naming 60 seconds and the daemon's CI wake", stderr)
				}
			} else if stderr != "" {
				t.Errorf("stderr = %q; want no interval notice", stderr)
			}
		})
	}
}

// ghRunWatchArgs reads an interval as pflag reads an int, so it raises every interval under 60
// seconds: 0 and a negative one, at which gh's watch does not sleep between polls, and one written
// in another base. A value pflag refuses, an empty one and a flag with no value after it get
// nothing added, and gh refuses them itself.
func TestGhRunWatchArgsReadsTheIntervalAsPflagDoes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args   []string
		raised bool
	}{
		{[]string{"run", "watch", "42", "-i", "0"}, true},
		{[]string{"run", "watch", "42", "--interval=-1"}, true},
		{[]string{"run", "watch", "42", "-i", "0x3"}, true},
		{[]string{"run", "watch", "42", "--interval", "0x3c"}, false},
		{[]string{"run", "watch", "42", "-i", "x"}, false},
		{[]string{"run", "watch", "42", "--interval="}, false},
		{[]string{"run", "watch", "42", "-i"}, false},
	} {
		want := tc.args
		if tc.raised {
			want = append(slices.Clone(tc.args), "--interval", "60")
		}
		if got, raised := ghRunWatchArgs(slices.Clone(tc.args)); raised != tc.raised || !slices.Equal(got, want) {
			t.Errorf("ghRunWatchArgs(%q) = %q, %t; want %q, %t", tc.args, got, raised, want, tc.raised)
		}
	}
}

// ghRunWatchArgs rests on two facts of gh's help of `run watch`: -i/--interval and the inherited
// -R/--repo are the only options that take a value, and the interval's default is 3. Every saved
// help of it, one for each gh release saved, still says so. A release that adds an option fails
// here until a person reads whether ghRunWatchArgs could take that option's value for an interval.
func TestGhRunWatchHelpIsWhatGhRunWatchArgsReads(t *testing.T) {
	t.Parallel()
	helps, err := filepath.Glob(filepath.Join(ghHelpWalkDir, "*", "run_watch.txt"))
	if err != nil {
		t.Fatal(err)
	}
	helps = append(helps, filepath.Join(ghHelpDir, "run_watch.txt"))
	if len(helps) < 2 {
		t.Fatalf("read %q: no release's help of `gh run watch` under %s", helps, ghHelpWalkDir)
	}
	option := regexp.MustCompile(`(?m)^ +(?:-[a-zA-Z], )?--([a-z-]+)`)
	interval := regexp.MustCompile(`(?m)^  -i, --interval int +.*\(default 3\)$`)
	for _, path := range helps {
		help, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, match := range option.FindAllStringSubmatch(string(help), -1) {
			names = append(names, match[1])
		}
		slices.Sort(names)
		if want := []string{"compact", "exit-status", "help", "interval", "repo"}; !slices.Equal(names, want) {
			t.Errorf("%s lists the options %q, want %q", path, names, want)
		}
		if !interval.Match(help) {
			t.Errorf("%s does not list `-i, --interval int` with a default of 3", path)
		}
	}
}
