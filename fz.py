from gitw import *
L = open(S + '/lp.head').read().strip()
T = D + 'itemblocks/zz_first_try_test.go'
test = b'''package itemblocks

import (
	"fmt"
	"slices"
	"testing"
)

func TestZZ(t *testing.T) {
	seps := []string{"\\f", "\\v", "\\x00", "\\u0085", "\\u00a0", "\\u2028", "\\ufeff", "\\x1c", "\\\\", "<!-- x -->", "[^1]: n", "[1]: /u", ":::", "---", "```", "&nbsp;", "\\x80", ">", "-", "#", "<p>", "1.", "- [1]: /u", "> [1]: /u", "[1]:"}
	bodies := []string{}
	for _, s := range seps {
		for _, f := range []string{"%s\\n\\na", "%s\\na", "a\\n\\n%s", "a\\n%s", "a\\n\\n%s\\n\\nb", "a\\n%s\\nb", "%sa\\n\\nb", "a%s\\n\\nb", "a\\n\\n%sb", "a\\r%s\\rb", "[1]: /u\\n%s\\n\\na", "%s\\n[1]: /u\\n\\na", " %s \\n\\na", "%s\\n\\n%s\\n\\na", "a\\n\\n %s\\nb\\n\\nc", "\\t%s\\n\\na", "a\\n    %s\\n\\nb", "%s\\r\\n\\r\\na", "%s"} {
			args := []any{s}
			if f == "%s\\n\\n%s\\n\\na" {
				args = append(args, s)
			}
			bodies = append(bodies, fmt.Sprintf(f, args...))
		}
	}
	for _, body := range bodies {
		var hashes []string
		var want []Span
		for _, block := range splitOf(t, body) {
			hashes, want = append(hashes, block.Hash), append(want, Span{From: block.From, To: block.To})
		}
		if spans, ok := placeFrom(body, 0, hashes); !ok || !slices.Equal(spans, want) {
			_, placed := Place(body, hashes)
			t.Errorf("placeFrom(%q) = %v, %v, want %v; Place finds them: %v", body, spans, ok, want, placed)
		}
	}
}
'''
job = b'''export GOFLAGS=
cd packages/envoy/internal/dispatch/itemblocks
go test -tags testhooks -count=1 -run TestZZ . 2>&1 | grep -v '^go: down' | cut -c1-300 | head -120
for n in 1 2 3; do
  echo "LOOP fuzz $n $(date -u +%T)"
  rm -rf testdata/fuzz
  go test -tags testhooks -run '^$' -fuzz FuzzPlaceFindsWhatSplitReadsAtItsFirstTry -fuzztime 400s . 2>&1 | grep -E 'placeFrom|FAIL|^ok|PASS|Failing' | cut -c1-900 | head -20
done
'''
t = tree(L, {'.job.sh': job, T: test})
N = git('commit-tree', t, '-p', L, data=('scratch: texts that the first try misses' + TR).encode()).decode().strip()
open(S + '/fz.head', 'w').write(N)
git('push', '-q', 'origin', f'{N}:refs/heads/legion/INFRA-8402.small-texts-loop'); print(N)
