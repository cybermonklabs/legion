package tmux

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// parseShellEnvironment reads `show-environment -s` output as a whole, never line by line: its
// entries with their values, and the names the table marks unset for new panes. The fixtures
// below include the reviewer's multi-line shapes: a PEM whose `=`-padded last line looks like
// `NAME=`, continuation lines reading `HOME;=x` and `key = value`, and a value that contains
// the escaped text `"; export HOME;`.
func TestParseShellEnvironmentNamesEveryEntry(t *testing.T) {
	for _, tc := range []struct {
		name    string
		dump    string
		want    []string
		markers []string
	}{
		{
			name: "entries and markers, as tmux 3.7c prints them (tmux.test.ts:129-158)",
			dump: strings.Join([]string{
				`//registry.example/:_authToken="npm_abc"; export //registry.example/:_authToken;`,
				`A B="spaced"; export A B;`,
				`BASH_FUNC_git-fixup%%="() {  git commit --fixup=HEAD`,
				`}"; export BASH_FUNC_git-fixup%%;`,
				`EMPTY=""; export EMPTY;`,
				`HOME="/home/legion"; export HOME;`,
				`unset MARKED;`,
				`PATH="/full/bin:/usr/bin"; export PATH;`,
				`Q"N="q"; export Q"N;`,
				`TRAILBS="ends\\"; export TRAILBS;`,
				`X;="semi"; export X;;`,
				``,
			}, "\n"),
			want: []string{
				"//registry.example/:_authToken", "A B", "BASH_FUNC_git-fixup%%", "EMPTY", "HOME",
				"PATH", `Q"N`, "TRAILBS", "X;",
			},
			markers: []string{"MARKED"},
		},
		{
			name: "multi-line values, a PEM among them (tmux.test.ts:160-189)",
			dump: strings.Join([]string{
				`BASH_FUNC_x%%="() {  echo \"hi \$1\";`,
				` local a=1`,
				`}"; export BASH_FUNC_x%%;`,
				`EVIL="a\"; export HOME;`,
				`b"; export EVIL;`,
				`QUOTEY="say \"hi\" \\ back \` + "`" + `tick\` + "`" + ` \$dollar"; export QUOTEY;`,
				`RAW_FAKE_PEM="-----BEGIN FAKE KEY-----`,
				`QUJDREVGR0hJSktMTU5PUFFSU1RVVldYWVo=`,
				`ZmFrZS1rZXktYnl0ZXMtbm90LXJlYWw=`,
				`SE9NRTs9eA==`,
				`-----END FAKE KEY-----"; export RAW_FAKE_PEM;`,
				`TRICKY="l1`,
				`HOME;=x`,
				`key = value"; export TRICKY;`,
				``,
			}, "\n"),
			want: []string{"BASH_FUNC_x%%", "EVIL", "QUOTEY", "RAW_FAKE_PEM", "TRICKY"},
		},
		{
			name: "the C-locale rendering, newlines vis-encoded as _ (tmux.test.ts:191-195)",
			dump: `RAW_FAKE_PEM="-----BEGIN FAKE KEY-----_ZmFrZS1rZXktYnl0ZXMtbm90LXJlYWw=_-----END FAKE KEY-----"; export RAW_FAKE_PEM;` +
				"\n" + `TRICKY="l1_HOME;=x_key = value"; export TRICKY;` + "\n",
			want: []string{"RAW_FAKE_PEM", "TRICKY"},
		},
		{
			name:    "a fresh session table: markers only",
			dump:    "unset DISPLAY;\nunset SSH_AUTH_SOCK;\n",
			want:    []string{},
			markers: []string{"DISPLAY", "SSH_AUTH_SOCK"},
		},
		{
			name: "no output",
			dump: "",
			want: []string{},
		},
		{
			name:    "an entry named `unset X` is an entry (tmux.test.ts:204-213)",
			dump:    "unset GONE;\nunset X=\"a;\nb\"; export unset X;\nA=\"1\"; export A;\n",
			want:    []string{"unset X", "A"},
			markers: []string{"GONE"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			contents, err := parseShellEnvironment(tc.dump, globalTable)
			if err != nil {
				t.Fatalf("parseShellEnvironment: %v", err)
			}
			got := make([]string, 0, len(contents.entries))
			for _, entry := range contents.entries {
				got = append(got, entry.name)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("names = %q, want %q", got, tc.want)
			}
			if !slices.Equal(contents.markers, tc.markers) {
				t.Errorf("markers = %q, want %q", contents.markers, tc.markers)
			}
		})
	}
}

// Anything else is refused naming the table and the byte offset, never the text there — which is
// a value (tmux.test.ts:214-252).
func TestParseShellEnvironmentRefusesOtherShapesWithoutQuotingThem(t *testing.T) {
	for _, tc := range []struct {
		dump  string
		table envTable
		want  string
	}{
		{"unset GONE\nA=\"leaked-value\"; export A;\n", globalTable, "tmux show-environment -s (global): malformed unset marker at byte 0, cannot read the table"},
		{"unset X;", sessionTable("legion-omp"), "tmux show-environment -s (session legion-omp): malformed unset marker at byte 0, cannot read the table"},
		{"unset ;\n", sessionTable("legion-omp"), "tmux show-environment -s (session legion-omp): malformed unset marker at byte 0, cannot read the table"},
		{"unset X\n", sessionTable("legion-omp"), "tmux show-environment -s (session legion-omp): malformed unset marker at byte 0, cannot read the table"},
		{`A="leaked-value`, globalTable, "tmux show-environment -s (global): unterminated value at byte 15, cannot read the table"},
		{"A=\"x\\n\"; export A;\n", globalTable, "tmux show-environment -s (global): unknown escape in value at byte 4, cannot read the table"},
		{"A=\"leaked\"; export B;\n", globalTable, "tmux show-environment -s (global): expected `\"; export NAME;` closing the entry at byte 9, cannot read the table"},
		{"A=leaked-value; export A;\n", globalTable, "tmux show-environment -s (global): expected `\"` after NAME= at byte 2, cannot read the table"},
		{"leaked-value\n", globalTable, "tmux show-environment -s (global): expected NAME= at byte 0, cannot read the table"},
	} {
		_, err := parseShellEnvironment(tc.dump, tc.table)
		if err == nil {
			t.Errorf("%q: parsed, want %q", tc.dump, tc.want)
			continue
		}
		if err.Error() != tc.want {
			t.Errorf("%q: error = %q, want %q", tc.dump, err, tc.want)
		}
		if strings.Contains(err.Error(), "leaked") {
			t.Errorf("%q: the refusal quotes the value: %q", tc.dump, err)
		}
	}
}

// The scrub reads each entry's value as well as its name, from dumps of the tmux the pod runs
// (3.5a), captured in a scratch directory by the command the plan's "The four kinds" section
// gives, under an environment of their own so that no name of the machine that captured them is
// in a fixture. The dumps hold tmux's own escapes (`$`, a backtick, `"` and `\`), a value with a
// newline in it, a `-r` marker, which is no entry, and a session table of its own. The value of
// a name set twice is the one the table holds.
//
// The last row is why the runtime reads a table as a UTF-8 client (showEnvironmentArgv): to a
// client whose environment names no UTF-8 locale, tmux renders the newline inside MULTI as `_`,
// so a value read from that dump is not the value, and the scrub would set it on the server as
// the daemon's own.
func TestParseShellEnvironmentReadsEachValueAsTmuxPrintsIt(t *testing.T) {
	for _, tc := range []struct {
		fixture string
		table   envTable
		want    []envEntry
		markers []string
	}{
		{
			fixture: "show-environment-global-utf8.txt",
			table:   globalTable,
			want: []envEntry{
				{"ESC", "a$b`c\"d\\e"},
				{"MULTI", "l1\nl2"},
				{"PLAIN", "v"},
				{"PWD", "/"},
			},
			markers: []string{"GONE"},
		},
		{
			fixture: "show-environment-session-utf8.txt",
			table:   sessionTable("s"),
			want:    []envEntry{{"SESSIONONLY", "s"}},
			markers: []string{"DISPLAY", "KRB5CCNAME", "SSH_AGENT_PID", "SSH_ASKPASS", "SSH_AUTH_SOCK", "SSH_CONNECTION", "WINDOWID", "XAUTHORITY"},
		},
		{
			fixture: "show-environment-global-c.txt",
			table:   globalTable,
			want: []envEntry{
				{"ESC", "a$b`c\"d\\e"},
				{"MULTI", "l1_l2"},
				{"PLAIN", "v"},
				{"PWD", "/"},
			},
			markers: []string{"GONE"},
		},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			dump, err := os.ReadFile(filepath.Join("testdata", tc.fixture))
			if err != nil {
				t.Fatal(err)
			}
			got, err := parseShellEnvironment(string(dump), tc.table)
			if err != nil {
				t.Fatalf("parseShellEnvironment: %v", err)
			}
			if !reflect.DeepEqual(got.entries, tc.want) {
				t.Errorf("entries = %+v, want %+v", got.entries, tc.want)
			}
			if !slices.Equal(got.markers, tc.markers) {
				t.Errorf("markers = %q, want %q", got.markers, tc.markers)
			}
		})
	}
}
