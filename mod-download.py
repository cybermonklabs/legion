"""mod-download.py <not read> <out dir> side=<name>: the modules of a program are fetched before its build. The kit's build shows the first 20 lines alone (head -20), so where more than 20 modules are missing the compiler is ended by its own next line. The tree stands from the build that failed."""
import os, subprocess, sys
opt = dict(a.split('=', 1) for a in sys.argv[3:]); d = f"/work/tmp/own{opt['side']}/packages/envoy"
if not os.path.exists(d + '/go.mod'): print('PROVES NOTHING: no tree of', opt['side']); sys.exit(2)
g = subprocess.run(['go', 'mod', 'download'], cwd=d, capture_output=True, text=True); print('MODULES fetched, go ends', g.returncode, '|', g.stderr.strip()[-300:], flush=True); sys.exit(2 if g.returncode else 0)
