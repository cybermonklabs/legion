package shimwire

import (
	"strings"
	"testing"
)

// A start wrapper that is not nested is the work and then the exec, as the wrapper of a gVisor pod
// always was. A nested one runs that same work, word for word, in the shell that nestUnder starts,
// passing on its own $0 and parameters, with stdin from /dev/null and stdout on stderr. Then it
// shifts the count and the setup words away itself and execs the agent: nothing else runs in the
// shim's namespace. first carries a single quote, which the nested script must carry through its
// own quoting.
func TestANestedStartScriptRunsTheSameWorkUnderUnshare(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"", "mkdir -p -- '/state/it'\\''s dir'\n(\n  echo \"$HOME\"\n) 1>&2\n"} {
		plain := StartScript(first, false)
		if want := "set -eu\n" + first + setupBlock + "exec \"$@\"\n"; plain != want {
			t.Fatalf("StartScript(%q, false) =\n%s\nwant\n%s", first, plain, want)
		}
		nested := StartScript(first, true)
		head := "set -eu\n/usr/bin/unshare --user --map-current-user -- /bin/sh -c '"
		tail := "' \"$0\" \"$@\" </dev/null 1>&2\nshift \"$(($1 + 1))\"\nexec \"$@\"\n"
		if !strings.HasPrefix(nested, head) || !strings.HasSuffix(nested, tail) {
			t.Fatalf("StartScript(%q, true) =\n%s\nwant it to begin %q and end %q", first, nested, head, tail)
		}
		quoted := nested[len(head) : len(nested)-len(tail)]
		if strings.Contains(strings.ReplaceAll(quoted, `'\''`, ""), "'") {
			t.Fatalf("the nested work %q holds a quote that ends the shell word early", quoted)
		}
		if work := strings.ReplaceAll(quoted, `'\''`, "'"); work != strings.TrimSuffix(plain, startExec) {
			t.Errorf("the nested shell runs\n%s\nwant the work the plain wrapper runs before its exec\n%s", work, strings.TrimSuffix(plain, startExec))
		}
	}
}
