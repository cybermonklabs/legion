"""buildtry.py <list> <folder> tree=<name>: builds the test program of a tree that the kit has laid out, and prints every error of the compiler. It changes no database."""
import os, re, subprocess, sys, time
opt = dict(a.split('=', 1) for a in sys.argv[3:]); d = f"/work/tmp/{opt['tree']}/packages/envoy"
if not os.path.isdir(d): sys.exit(print('PROVES NOTHING: no such tree') or 2)
bad = 0
for what in (['go', 'test', '-tags', 'testhooks', '-gcflags=-e', '-c', '-o', '/work/tmp/buildtry.test', './internal/dispatch/api/tests/ztester'], ['go', 'build', '-tags', 'testhooks', '-o', '/work/tmp/buildtry.marks', './cmd/z-tester-marks']):
    t = time.time(); g = subprocess.run(what, cwd=d, capture_output=True, text=True); lines = [l for l in (g.stdout + g.stderr).split('\n') if l.strip() and not l.startswith('go: downloading')]
    print('BUILD', what[-1], 'ends', g.returncode, f'{time.time() - t:.0f} s,', len(lines), 'lines', flush=True); bad += g.returncode != 0
    for l in lines[:80]: print('  ', l[:330], flush=True)
for f in ('/work/tmp/buildtry.test', '/work/tmp/buildtry.marks'):
    if os.path.exists(f): os.remove(f)
sys.exit(0)
