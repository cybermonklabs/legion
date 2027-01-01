package leakguard

import (
	"cmp"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixtureenv"
)

func ghAnswers(reads string, exit int, lines ...string) string {
	return "echo read >> " + shQuote(reads) + "\n" + printsToStderr(lines...) + fmt.Sprintf("exit %d\n", exit)
}

func TestOnlyLegionGhsRefusalOfTheOwnerIsReadWithNoCredential(t *testing.T) {
	t.Parallel()
	const owners = "/var/run/invented/gh"
	theRefusal := ownerNotServedLine("invented-org", owners)
	renameRefusal := "legion gh: the configured rename invented-org/invented-repo -> moved-org/invented-repo serves invented-org/invented-repo " +
		"from moved-org's gh directory, and " + (&OwnerNotServedError{Owner: "moved-org", OwnersDir: owners}).Error() +
		"; GitHub holds the repository under the name it moved to, so no other token of this bundle reaches it"
	notFound := printsResponse("HTTP/2.0 404 Not Found", nil, `{"message":"Not Found","status":"404"}`)
	for _, tc := range []struct {
		name   string
		slug   string
		exit   int
		stdout string
		lines  []string
		env    []string
		public bool
		fails  string
		says   string
	}{
		{name: "the refusal", exit: 2, lines: []string{theRefusal}, public: true},
		{name: "the refusal of an owner spelled in capitals", slug: "Invented-Org/invented-repo", exit: 2, lines: []string{theRefusal}, public: true},
		{
			name: "another refusal of legion gh", exit: 2,
			lines: []string{"legion gh: GH_CONFIG_DIR is unset: a Legion pane or pod sets it, and nothing else runs this gh"},
			fails: "exited 2: legion gh: GH_CONFIG_DIR is unset",
		},
		{name: "the refusal of another owner", exit: 2, lines: []string{ownerNotServedLine("other-owner", owners)}, fails: "exited 2: " + ownerNotServedLine("other-owner", owners)},
		{name: "the refusal for another bundle", exit: 2, lines: []string{ownerNotServedLine("invented-org", "/var/run/other/gh")}, fails: "exited 2: " + ownerNotServedLine("invented-org", "/var/run/other/gh")},
		{name: "the refusal under exit 1", exit: 1, lines: []string{theRefusal}, fails: "exited 1: " + theRefusal},
		{name: "the refusal and another line after it", exit: 2, lines: []string{theRefusal, "usage: legion gh"}, fails: "exited 2: " + theRefusal},
		{name: "another line and the refusal after it", exit: 2, lines: []string{"warning: invented", theRefusal}, fails: "exited 2: warning: invented"},
		{
			name: "the refusal with no legion gh in front", exit: 2, lines: []string{strings.TrimPrefix(theRefusal, "legion gh: ")},
			fails: "exited 2: " + (&OwnerNotServedError{Owner: "invented-org", OwnersDir: owners}).Error(),
		},
		{
			name: "the refusal of a configured rename whose new owner has no directory", exit: 2,
			lines: []string{renameRefusal}, fails: "exited 2: " + renameRefusal,
		},
		{name: "GitHub's own 404", exit: 1, stdout: notFound, lines: []string{"gh: Not Found (HTTP 404)"}, says: "GitHub answers 404 for " + theRepo},
		{name: "the refusal where no bundle is named", exit: 2, lines: []string{theRefusal}, env: []string{"LEGION_GH_OWNERS_DIR="}, fails: "exited 2: " + theRefusal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			slug := cmp.Or(tc.slug, theRepo)
			env := tc.env
			if env == nil {
				env = []string{"LEGION_GH_OWNERS_DIR=" + owners}
			}
			bin, records := t.TempDir(), t.TempDir()
			reads, record := filepath.Join(records, "reads"), filepath.Join(records, "git")
			writeProgram(t, bin, "gh", tc.stdout+ghAnswers(reads, tc.exit, tc.lines...))
			writeProgram(t, bin, "git", recordsItsCall(record)+answersTheRefs)
			visibility, err := New(Options{
				Env: append(append(fixtureenv.Isolated(t.TempDir()), pathWith(bin), "XDG_STATE_HOME="+t.TempDir()), env...),
			}).FreshVisibility(bound(t), slug)
			calls := readCalls(t, record)
			if tc.public {
				if err != nil || visibility != Public {
					t.Fatalf("read %q, %v; want public from ls-remote", visibility, err)
				}
				if len(calls) != 1 || !strings.Contains(calls[0]["argv"], " ls-remote "+githubOrigin+"/"+slug+".git HEAD") {
					t.Errorf("git ran as %q, want one ls-remote of %s", calls, slug)
				}
			} else {
				want := cmp.Or(tc.says, "gh api repos/"+slug+" "+tc.fails)
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("read %q, %v; want the read refused saying %q", visibility, err, want)
				}
				if len(calls) != 0 {
					t.Errorf("git ran %d times, want never: only the refusal of the owner is read with no credential", len(calls))
				}
			}
			if got := countLines(t, reads); got != 1 {
				t.Errorf("gh's REST read ran %d times, want once", got)
			}
		})
	}
}
