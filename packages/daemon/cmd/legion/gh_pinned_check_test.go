package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghroute/ghroutetest"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

func ghCheckReadingLikeThePinnedCheck(args []string) string {
	script := "cat >/dev/null 2>&1\n"
	if !ghroutetest.PinnedCheckReads(args) {
		script += `if [ -n "${LEAK_CHECK_STANDIN_TARGET-}" ]; then
	printf 'lookup %s\n' "$LEAK_CHECK_STANDIN_TARGET" >>"${LEAK_CHECK_RECORD:-/dev/null}"
	started=$(date +%s%N)
	said=$(PUBLIC_LEAK_CHECK_VISIBILITY_READ=$LEAK_CHECK_STANDIN_TARGET GH_HOST=github.com \
		gh api --hostname github.com "repos/$LEAK_CHECK_STANDIN_TARGET" --jq .visibility 2>&1 </dev/null)
	status=$?
	printf 'read exit %s started %s ended %s said %s\n' "$status" "$started" "$(date +%s%N)" "$(printf '%s' "$said" | tr '\n' ' ')" >>"${LEAK_CHECK_RECORD:-/dev/null}"
fi
`
	}
	return leakguardtest.Recording(script + "exit 0\n")
}

type ghCheckRead struct {
	status  int
	ran     time.Duration
	printed string
}

func ghCheckReadOf(t *testing.T, checked string) (ghCheckRead, bool) {
	t.Helper()
	for line := range strings.Lines(checked) {
		rest, ok := strings.CutPrefix(line, "read exit ")
		if !ok {
			continue
		}
		head, printed, _ := strings.Cut(strings.TrimSuffix(rest, "\n"), " said ")
		var read ghCheckRead
		var started, ended int64
		if _, err := fmt.Sscanf(head, "%d started %d ended %d", &read.status, &started, &ended); err != nil {
			t.Fatalf("the shared check recorded its visibility read as %q, which this cannot read: %v", line, err)
		}
		read.ran, read.printed = time.Duration(ended-started), strings.TrimSpace(printed)
		return read, true
	}
	return ghCheckRead{}, false
}

const ghBoundStop = "was stopped by its bound"

func (r ghCheckRead) failure() string {
	switch {
	case strings.Contains(r.printed, ghBoundStop):
		return fmt.Sprintf("the shared check's visibility read was stopped by its bound after %.1f s: %q", r.ran.Seconds(), r.printed)
	case r.status != 0 || r.printed != "public":
		return fmt.Sprintf("the shared check's visibility read exited %d after %.1f s and printed %q; want exit 0 and public, the stand-in gh's answer, which `legion gh` hands back from the guard's REST read", r.status, r.ran.Seconds(), r.printed)
	}
	return ""
}

const ghGuardLookup = "visibility api --hostname github.com repos/acme/widgets --include --jq .visibility\n"

// A call counts as a read only where the shared check counts it as one, so no read spends a
// visibility read in the check either. That every call ghroute admits as a read is one the pinned
// check reads as a read too, over generated spellings and without a process, is ghroute's
// TestGhReadsOnlyWhatTheSharedCheckReadsAsARead.
//
// And end to end, against ghCheckReadingLikeThePinnedCheck, a call outside the read grammar is
// guarded whole. Where the check reads it as no read — a listed leaf by its alias `pr ls`, a gh
// api endpoint written as a whole URL, GitHub's GraphQL endpoint with a query or a fragment after
// it (`graphql?x=1`, `/graphql#x`), `-i=` with a false value, which collect reads as `-f`, `--`
// before a word collect reads as a method, an empty value before a second option collect then
// takes as that value, so that the word after it is the method or the endpoint, a method other
// than GET, a field and an input — the check looks up its target's visibility, and the guard reads
// it too where the call names acme/widgets, so it costs what it cost on main and no less. Where
// the check reads it as a read — `--` before an endpoint, an empty value before a method, which
// collect takes as that value while gh sends the method, a value after `=` or joined to its short
// option (`--method=GET`, `-XGET`), an empty header and one beginning with `-`, and a listed leaf
// given a value after `=` — it costs the guard's read alone. The shared check's lookup reaches gh
// as the guard's REST read, which `legion gh` answers it with, and the check records it. A lookup
// that did not answer public fails as what it was, stopped by visibilityAnswerBound after so many
// seconds or ending with its own status and words, and not as a read missing from gh's count.
func TestLegionGhReadsOnlyWhatTheSharedCheckReadsAsARead(t *testing.T) {
	t.Parallel()
	run := ghGuardRig(t, leakguardtest.WriteRules(t, t.TempDir()))
	for _, tc := range []struct {
		args                   []string
		checkLooks, guardLooks bool
	}{
		{[]string{"pr", "ls", "-R", "acme/widgets"}, true, true},
		{[]string{"api", "https://api.github.com/repos/acme/widgets/pulls"}, true, true},
		{[]string{"api", "graphql?x=1"}, true, false},
		{[]string{"api", "/graphql#x"}, true, false},
		{[]string{"api", "-i=false", "repos/acme/widgets/pulls"}, true, true},
		{[]string{"api", "repos/acme/widgets/pulls", "-i=f"}, true, true},
		{[]string{"api", "-i=F", "repos/acme/widgets/pulls"}, true, true},
		{[]string{"api", "-i=FALSE", "repos/acme/widgets/pulls"}, true, true},
		{[]string{"api", "-i=False", "repos/acme/widgets/pulls"}, true, true},
		{[]string{"api", "--", "-XPOST"}, true, false},
		{[]string{"api", "--", "repos/acme/widgets/pulls"}, false, true},
		{[]string{"api", "-q", "", "-q", "-XPOST", "repos/acme/widgets/pulls"}, true, true},
		{[]string{"api", "--jq", "", "--jq", "graphql", "repos/acme/widgets/pulls"}, true, true},
		{[]string{"api", "repos/acme/widgets/pulls", "--jq", "", "-XPOST"}, false, true},
		{[]string{"api", "--jq=.x", "repos/acme/widgets/pulls"}, false, true},
		{[]string{"api", "-q.x", "repos/acme/widgets/pulls"}, false, true},
		{[]string{"api", "-H", "", "repos/acme/widgets/pulls"}, false, true},
		{[]string{"api", "-H", "-x", "repos/acme/widgets/pulls"}, false, true},
		{[]string{"api", "--method=GET", "repos/acme/widgets/pulls"}, false, true},
		{[]string{"api", "-XGET", "repos/acme/widgets/pulls"}, false, true},
		{[]string{"api", "-X", "POST", "repos/acme/widgets/pulls"}, true, true},
		{[]string{"api", "-f", "x=y", "repos/acme/widgets/pulls"}, true, true},
		{[]string{"api", "--input", "-", "repos/acme/widgets/pulls"}, true, true},
		{[]string{"pr", "view", "1", "--repo=acme/widgets"}, false, true},
	} {
		t.Run("guarded whole: "+strings.Join(tc.args, " "), func(t *testing.T) {
			got := run(t, ghCheckAt(t, ghCheckReadingLikeThePinnedCheck(tc.args)), "", tc.args...)
			if got.code != 7 {
				t.Errorf("legion gh %q = exit %d, stderr %q; want gh's own 7", tc.args, got.code, got.stderr)
			}
			if want := ghGuardRun(tc.args); !strings.HasPrefix(got.checked, want) {
				t.Errorf("the shared check recorded %q, want its run of the call first, %q", got.checked, want)
			}
			looked := strings.Contains(got.checked, "lookup acme/widgets\n")
			if looked != tc.checkLooks {
				t.Errorf("the shared check read the visibility: %v, want %v: %q", looked, tc.checkLooks, got.checked)
			}
			read, recorded := ghCheckReadOf(t, got.checked)
			if looked && !recorded {
				t.Errorf("the shared check looked up the visibility and recorded no read after it, so what that read did cannot be told: %q", got.checked)
			}
			wantReads := 0
			for _, looks := range []bool{tc.checkLooks, tc.guardLooks} {
				if looks {
					wantReads++
				}
			}
			if recorded && read.failure() != "" {
				t.Error(read.failure())
			} else if reads := strings.Count(got.gh, ghGuardLookup); reads != wantReads {
				t.Errorf("gh was asked the visibility %d times, want %d (the check's read %v, the guard's %v): %q", reads, wantReads, tc.checkLooks, tc.guardLooks, got.gh)
			}
			if strings.Contains(got.log, `visibility="checked-only"`) {
				t.Errorf("the call log reads a call the guard read whole as checked-only: %q", got.log)
			}
		})
	}
}
