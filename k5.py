from gitw import *
import subprocess
K = open(S + '/k4.head').read().strip(); P, T = D + 'itemblocks/place.go', D + 'itemblocks/place_test.go'
p = sub(sub(show(K, P), [
      ('''// turn, since the first line that is no definition is most often the first one without. ok is false
// where the hashes are not those of body's blocks, or finding them takes more work than placeWork:
// in a text of up to about 170 lines each such line gets its try, and in a longer one not the last
// ones.
''', '''// turn, since the first line that is no definition is most often the first one without. The end of
// body is tried after them: a body of definitions alone has no block. ok is false where the hashes
// are not those of body's blocks, or finding them takes more work than placeWork. A try costs the
// size of body, and hashWork for each of its lines. So each start of a small text gets its try, and
// of a large one, in bytes or in lines, at least the first of each kind.
'''),
      ('tries := 3 + placeWork/', 'tries := 4 + placeWork/'),
      ('''		if !definition || ending < 0 {
			return starts
		}
''', '''		if !definition {
			return starts
		}
		if ending < 0 {
			return append(starts, len(body))
		}
'''),
     ]), [
 ('''// own. So nothing but blank lines stands between two blocks, and the definition of a link that
''', '''// own. The Go parser reads a line of blanks that ends in a lone carriage return as the first line of
// code, so a block can start there too. Nothing but blank lines stands between two blocks, and the definition of a link that
'''),
 ('''		from = lineOfWords(body, len(body)-len(rest))
''', '''		from = len(body) - len(rest)
'''),
 ('''		from = lineOfWords(body, from)
		to, ok := blockEnd(body, from, hash)
		if !ok {
			return nil, false
		}
		spans = append(spans, Span{From: from, To: to})
		from = to
''', '''		start := lineOfWords(body, from)
		to, ok := blockEnd(body, start, hash)
		if behindFeed := from + strings.LastIndexByte(body[from:start], '\\n') + 1; !ok && behindFeed < start {
			start = behindFeed
			to, ok = blockEnd(body, start, hash)
		}
		if !ok {
			return nil, false
		}
		spans = append(spans, Span{From: start, To: to})
		from = to
''')]).decode()
# rewrap the comment
a = p.index('// Place is where the blocks stand'); b = p.index('func Place(')
import textwrap
words = ' '.join(l[3:] for l in p[a:b].strip().split('\n'))
p = p[:a] + '\n'.join('// ' + l for l in textwrap.wrap(words, 97, break_long_words=False, break_on_hyphens=False)) + '\n' + p[b:]
print(p[a:p.index('func Place(')])
t = sub(sub(show(K, T), [
      ('''		{"nothing but a definition", "[1]: /u\\n", nil, nil},
''', '''		{"nothing but a definition", "[1]: /u\\n", nil, nil},
		{"nothing but a definition, on a line without an end", "[1]: /u", nil, nil},
		{"nothing but definitions under a mark", "\\ufeff\\n[1]: /u\\n[2]:\\n/v", nil, nil},
		{"each kind of start, in a long text", "\\ufeff\\n[1]: /u\\nSee [a][1]:\\n" + endless, []string{"See [a][1]:", endless}, nil},
'''),
      ('''	long := "| a |\\n|---|" + strings.Repeat("\\n| 1 |", 200)
''', '''	long := "| a |\\n|---|" + strings.Repeat("\\n| 1 |", 200)
	endless := "| a |\\n|---|" + strings.Repeat("\\n| 1 |", 2*placeWork/hashWork)
'''),
     ]), [
 ('''		{"the same text two times", ''', '''		{"code behind blanks and a lone carriage return", "a\\n\\n\\t\\rx", []string{"a", "\\t\\rx"}, nil},
		{"such code under a mark", "\\ufeff\\n    \\rx", []string{"    \\rx"}, nil},
		{"the same text two times", '''),
 ('"\\ufeff\\nx", ', '"\\ufeff\\nx", "\\t\\rx", ')])
for f in (p.encode(), t): assert subprocess.run(['gofmt', '-l'], input=f, capture_output=True, check=True).stdout.strip() == b''
N = commit(K, {P: p.encode(), T: t}, 'fix(dispatch): code behind blanks and a lone carriage return keeps its blocks\n\nThe Go parser ends no line at a lone carriage return, so it takes the\nblanks before one for the indent of code. Such a block was not found,\nits item listed no blocks and was owed an index at each tick.\n\nA text of definitions alone whose last line has no end is found too, and\na long text gets the try of each kind of start under a mark.')
open(S + '/k5.head', 'w').write(N); print(N)
zz = b'''package itemblocks

import (
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestZZ(t *testing.T) {
	alphabet := []string{" ", "  ", "    ", "\\t", "\\r", "\\r", "\\n", "\\n", "\\n\\n", "\\r\\n", "\\f", "\\v", "\\x00", "\\ufeff", "\\u0085", "\\u00a0", "\\u2028", "-", "- ", "1. ", "> ", "# ", "#", "`", "```", "~~~", "| a |", "|---|", ":", "::", ":::", ":::ask{#q1}", "::::callout{#k}", "[1]:", " /u", "[^1]: ", "x", "y", "<!--", "-->", "<div>", "</div>", "\\\\", "=", "===", "---", "&nbsp;", "{", "}", "*", "_", "\\x80", "$$"}
	deadline := time.Now().Add(9 * time.Minute)
	var guard sync.Mutex
	var failed []string
	total := 0
	var group sync.WaitGroup
	for worker := range 8 {
		group.Go(func() {
			draw := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), uint64(worker)))
			count := 0
			for time.Now().Before(deadline) {
				count++
				var made strings.Builder
				for range 1 + draw.IntN(10) {
					made.WriteString(alphabet[draw.IntN(len(alphabet))])
				}
				body := made.String()
				var hashes []string
				var want []Span
				for _, block := range Split(body) {
					hashes, want = append(hashes, block.Hash), append(want, Span{From: block.From, To: block.To})
				}
				starts := firstLines(body)[:1]
				if strings.HasPrefix(body, "\\ufeff") {
					starts = firstLines(body)[:2]
				}
				found := false
				for _, start := range starts {
					if spans, ok := placeFrom(body, start, hashes); ok {
						found = slices.Equal(spans, want)
						break
					}
				}
				if !found {
					guard.Lock()
					failed = append(failed, body)
					guard.Unlock()
				}
			}
			guard.Lock()
			total += count
			guard.Unlock()
		})
	}
	group.Wait()
	slices.SortFunc(failed, func(a, b string) int { return len(a) - len(b) })
	t.Logf("ZZ %d texts, %d not found", total, len(failed))
	for index, body := range failed {
		if index == 25 {
			break
		}
		t.Errorf("ZZ not found: %q, want %v", body, Split(body))
	}
}
'''
job = b'''cd packages/envoy/internal/dispatch/itemblocks
go test -tags testhooks -count=1 -skip TestZZ . 2>&1 | grep -v '^go: down' | cut -c1-300 | tail -20
go test -tags testhooks -count=1 -v -timeout 15m -run TestZZ . 2>&1 | grep -E 'ZZ|^ok|^FAIL' | cut -c1-500 | head -40
echo "LOOP fuzz $(date -u +%T)"
go test -tags testhooks -run '^$' -fuzz FuzzPlaceFindsWhatSplitReadsWithoutALimit -fuzztime 960s . 2>&1 | tee /work/tmp/fz.txt | grep -E 'place_test|FAIL|^ok|PASS|Failing' | cut -c1-900 | head -20
echo "LOOP execs $(grep -oE 'execs: [0-9]+' /work/tmp/fz.txt | tail -1)"
'''
F = open(S + '/lp.head').read().strip()
t = tree(N, {'.job.sh': job, D + 'itemblocks/zz_first_try_test.go': zz})
L = git('commit-tree', t, '-p', F, '-p', N, data=('scratch: short texts at the head of the kept blocks' + TR).encode()).decode().strip()
open(S + '/fz.head', 'w').write(L)
git('push', '-q', 'origin', f'{L}:refs/heads/legion/INFRA-8402.small-texts-loop'); print('loop', L)
