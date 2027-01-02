from gitw import *
import subprocess
K4 = open(S + '/k4.head').read().strip(); K5 = open(S + '/k5.head').read().strip(); P, T = D + 'itemblocks/place.go', D + 'itemblocks/place_test.go'
p = sub(show(K5, P), [
 ('	"encoding/hex"\n	"io"\n', '	"encoding/hex"\n	stdhash "hash"\n	"io"\n'),
 ('''		start := lineOfWords(body, from)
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
''', '''		starts := []int{lineOfWords(body, from)}
		if behindFeed := from + strings.LastIndexByte(body[from:starts[0]], '\\n') + 1; behindFeed < starts[0] {
			starts = append(starts, behindFeed)
		}
		span, ok := blockOn(body, starts, hash)
		if !ok {
			return nil, false
		}
		spans = append(spans, span)
		from = span.To
'''),
 ('''func blockEnd(body string, from int, hash string) (int, bool) {
	want, err := hex.DecodeString(hash)
	if err != nil {
		return 0, false
	}
	read := sha256.New()
	var sum [sha256.Size]byte
	for from < len(body) {
''', '''func blockOn(body string, starts []int, hash string) (Span, bool) {
	want, err := hex.DecodeString(hash)
	if err != nil {
		return Span{}, false
	}
	reads := make([]stdhash.Hash, len(starts))
	for index, start := range starts {
		reads[index] = sha256.New()
		_, _ = io.WriteString(reads[index], body[start:starts[0]])
	}
	var sum [sha256.Size]byte
	for from := starts[0]; from < len(body); {
'''),
 ('''			_, _ = io.WriteString(read, body[from:to])
			if bytes.Equal(read.Sum(sum[:0]), want) {
				return to, true
			}
			from = to
''', '''			for index, read := range reads {
				_, _ = io.WriteString(read, body[from:to])
				if bytes.Equal(read.Sum(sum[:0]), want) {
					return Span{From: starts[index], To: to}, true
				}
			}
			from = to
'''),
 ('''		if end < len(body) {
			_, _ = io.WriteString(read, body[end:end+1])
		}
		from = end + 1
	}
	return 0, false
''', '''		for _, read := range reads {
			_, _ = io.WriteString(read, body[end:min(end+1, len(body))])
		}
		from = end + 1
	}
	return Span{}, false
'''),
])
t = sub(show(K5, T), [('''		{"such code under a mark", ''', '''		{"such code many times in a long text", strings.Repeat("# a\\n\\t\\rx\\n", 20_000), slices.Repeat([]string{"# a", "\\t\\rx"}, 20_000), nil},
		{"such code under a mark", ''')])
t = t.replace(b'''t.Errorf("%s: Place(%.99q) = %q, %v, want %q", test.name, test.body, texts, ok, want)''', b'''t.Errorf("%s: Place(%.99q) = %.999q, %v, want %.999q", test.name, test.body, texts, ok, want)''')
for f in (p, t):
    r = subprocess.run(['gofmt', '-l'], input=f, capture_output=True); assert r.returncode == 0 and not r.stdout.strip(), r.stderr
msg = git('log', '-1', '--format=%B', K5).decode().split('\n\nOmp-Session')[0].strip() + '\n\nBoth starts of a block are read in one pass, so a try still costs the\nsize of the text.'
N = commit(K4, {P: p, T: t}, msg)
open(S + '/k6.head', 'w').write(N); print(N)
L0 = open(S + '/fz.head').read().strip()
tr = tree(N, {'.job.sh': show(L0, '.job.sh'), D + 'itemblocks/zz_first_try_test.go': show(L0, D + 'itemblocks/zz_first_try_test.go')})
L = git('commit-tree', tr, '-p', L0, '-p', N, data=('scratch: short texts at the head of the kept blocks' + TR).encode()).decode().strip()
git('push', '-q', 'origin', f'{L}:refs/heads/legion/INFRA-8402.small-texts-loop')
open(S + '/fz.head', 'w').write(L); print('loop', L)
