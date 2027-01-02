"""bz.py <base> <commit>: the deps that the changed Go packages import and their BUILD.bazel does not name, and the reverse, per rule."""
import os, re, subprocess, sys
GD='/legion/repos/github.com/cybermonklabs/legion/.git'
sys.path.insert(0, os.environ['TMPDIR'] + '/st')
from gitw import *
E = 'packages/envoy/'; M = 'github.com/sjawhar/envoy/'
def rules(s):
    out = []
    for m in re.finditer(r'^(go_library|go_test|go_tagged_test|go_test_part|go_binary)\(\n(.*?)^\)\n', s, re.M | re.S):
        b = m.group(2)
        def lst(a):
            x = re.search(r'^    %s = (\[.*?\])(,| \+|$)' % a, b, re.M | re.S)
            return re.findall(r'"([^"]+)"', x.group(1)) if x else []
        n = re.search(r'name = "([^"]+)"', b)
        out.append((m.group(1), n.group(1), lst('srcs'), lst('deps'), lst('embed'), m.start(), m.end()))
    return out
def batch(C, paths):
    r = subprocess.run(['git', '--git-dir', GD, 'cat-file', '--batch'], input=''.join(f'{C}:{p}\n' for p in paths).encode(), capture_output=True).stdout
    out, i = {}, 0
    for p in paths:
        e = r.index(b'\n', i); h = r[i:e].split()
        if h[-1] == b'missing': i = e + 1; continue
        n = int(h[2]); out[p] = r[e+1:e+1+n].decode(); i = e + 2 + n
    return out
def check(base, C):
    names = lambda b: {l for l in git('diff', '--name-only', b, C, '--', E).decode().split('\n') if l.endswith('.go') or l.endswith('BUILD.bazel')}
    dirs = sorted({os.path.dirname(l) for l in names(base) & names('053fd35fd13aabe020a398c0a491bed83d570ea1')})
    print(len(dirs), 'packages', flush=True)
    found = []
    every = {}
    for l in git('ls-tree', '-r', '--name-only', C, '--', E).decode().split('\n'): every.setdefault(os.path.dirname(l), []).append(l)
    held = batch(C, [n for d in dirs for n in every.get(d, []) if n.endswith('.go') or n.endswith('/BUILD.bazel')])
    for d in dirs:
        b = held.get(d + '/BUILD.bazel')
        if b is None: print('no BUILD file', d); continue
        src = {os.path.basename(n): held[n] for n in every[d] if n.endswith('.go')}
        for test in (False, True):
            files = [f for f in src if f.endswith('_test.go') == test]
            group = [r for r in rules(b) if (r[0] != 'go_library' and r[0] != 'go_binary') == test and not (r[0] in ('go_tagged_test', 'go_test_part') and not r[2])]
            if not group: continue
            listed = {x for r in group for x in r[2]}
            if 'glob(' not in b:
                found += [(d, group[0][1], 'src not listed', f) for f in files if f not in listed]
                found += [(d, r[1], 'src gone', x) for r in group for x in r[2] if x.endswith('.go') and ':' not in x and x not in src]
            want = {}
            for f in files:
                imp = re.search(r'^import \((.*?)^\)', src[f], re.M | re.S)
                text = imp.group(1) if imp else '\n'.join(re.findall(r'^import .*$', src[f], re.M))
                for p in re.findall(r'"%s([^"]+)"' % re.escape(M), text): want.setdefault('//' + E + p, []).append(f)
            have = {x.split(':')[0]: x for r in group for x in r[3] if x.startswith('//' + E)}
            for w in sorted(set(want) - set(have) - {'//' + d}):
                rule = next((r[1] for r in group if want[w][0] in r[2]), group[0][1]); found.append((d, rule, 'missing', w))
            for h in sorted(set(have) - set(want) - {'//' + d}):
                found.append((d, next(r[1] for r in group if have[h] in r[3]), 'unused', have[h]))
    return found
if __name__ == '__main__':
    for x in check(sys.argv[1], sys.argv[2]): print(*x)
