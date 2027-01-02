"""keep-program.py <not read> <out dir> side=<built side> as=<new name>: keeps the program that a side has now under another name, beside the folder that it runs in, so that two programs can be asked on one database."""
import os, re, shutil, subprocess, sys
opt = dict(a.split('=', 1) for a in sys.argv[3:]); side, new = opt['side'], opt['as']; PLACE = 'packages/envoy/internal/dispatch/api/tests/ztester'
if not re.fullmatch(r'[a-z]+', side + new) or side == new: print('PROVES NOTHING: two different names of letters are needed'); sys.exit(2)
a, b = (f'/work/tmp/bins/own{n}.test' for n in (side, new)); c, d = (f'/work/tmp/own{n}/packages/envoy' for n in (side, new))
if not os.path.exists(a) or not os.path.isdir(f'/work/tmp/own{side}/{PLACE}'): print('PROVES NOTHING: the side is not built'); sys.exit(2)
shutil.rmtree(f'/work/tmp/own{new}', ignore_errors=True); os.makedirs(os.path.dirname(d)); subprocess.run(['cp', '-a', c, d], check=True); shutil.copy2(a, b)
same = subprocess.run(['cmp', a, b]).returncode == 0; print(f'KEPT: the program of {side} as {new}, {os.path.getsize(b) // 2**20} MB, the same file: {same}', flush=True); sys.exit(0 if same else 2)
