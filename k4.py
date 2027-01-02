from gitw import *
K = '655ef94a5c7d87403da8618369b69a58ed09815f'; T = D + 'itemblocks/place_test.go'
s = show(K, T).decode()
a = s.index('func FuzzPlaceFindsWhatSplitReadsAtItsFirstTry'); b = s.index('\n}\n', a) + 3
body = s[a:b]
new = body.replace('FuzzPlaceFindsWhatSplitReadsAtItsFirstTry', 'FuzzPlaceFindsWhatSplitReadsWithoutALimit')
new = sub(new.encode(), [
 ('''"\\ufeff# H\\n\\nx", ''', '''"\\ufeff# H\\n\\nx", "\\ufeff\\nx", '''),
 ('''		if spans, ok := placeFrom(body, 0, hashes); !ok || !slices.Equal(spans, want) {
			t.Errorf("placeFrom(%q) = %v, %v, want %v", body, spans, ok, want)
		}
''', '''		starts := firstLines(body)[:1]
		if strings.HasPrefix(body, "\\ufeff") {
			starts = firstLines(body)[:2]
		}
		for _, start := range starts {
			if spans, ok := placeFrom(body, start, hashes); ok {
				if !slices.Equal(spans, want) {
					t.Errorf("placeFrom(%q, %d) = %v, want %v", body, start, spans, want)
				}
				return
			}
		}
		t.Errorf("no block of %q is found from %v, want %v", body, starts, want)
''')]).decode()
print(new)
s = s[:a] + new + s[b:]
import subprocess
assert subprocess.run(['gofmt', '-l'], input=s.encode(), capture_output=True, check=True).stdout.strip() == b''
N = commit(K, {T: s.encode()}, 'test(dispatch): the fuzz test of stored blocks knows a byte order mark\n\nA mark alone on the first line stands above the first block, so those\nblocks are found at the second start, which has no limit either.')
open(S + '/k4.head', 'w').write(N); print(N)
job = b'''cd packages/envoy/internal/dispatch/itemblocks
go test -tags testhooks -count=1 . 2>&1 | grep -v '^go: down' | cut -c1-300 | tail -20
for n in 1 2; do
  echo "LOOP fuzz $n $(date -u +%T)"
  rm -rf testdata/fuzz
  go test -tags testhooks -run '^$' -fuzz FuzzPlaceFindsWhatSplitReadsWithoutALimit -fuzztime 480s . 2>&1 | tee /work/tmp/fz.txt | grep -E 'place_test|FAIL|^ok|PASS|Failing' | cut -c1-900 | head -20
  echo "LOOP execs $(grep -oE 'execs: [0-9]+' /work/tmp/fz.txt | tail -1)"
done
'''
F = open(S + '/fz.head').read().strip()
t = tree(N, {'.job.sh': job})
L = git('commit-tree', t, '-p', F, '-p', N, data=('scratch: the fuzz test at the head of the kept blocks' + TR).encode()).decode().strip()
open(S + '/fz.head', 'w').write(L)
git('push', '-q', 'origin', f'{L}:refs/heads/legion/INFRA-8402.small-texts-loop'); print('loop', L)
